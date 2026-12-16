package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"ayu/internal/store"
)

type procInfo struct {
	PID   int    `json:"pid"`
	Start string `json:"start"`
	At    int64  `json:"at"`
}

type TaskState struct {
	LastUnix int64  `json:"last_unix"`
	Day      string `json:"day"`
	HM       string `json:"hm"`
	RC       int    `json:"rc"`
	Running  bool   `json:"running"`
	LogPath  string `json:"log_path,omitempty"`
	// StartedUnix 是本次执行开始时间：LastUnix 是调度基线，手动执行
	// 不更新它，不能再拿它算已运行秒数（G-P1-9）；RunningSec 改用它。
	StartedUnix int64 `json:"started_unix,omitempty"`
	// SchedDay 是上次**定时触发**的日期（手动 task.run 不更新它），
	// 与展示用的 Day（上次任何一次执行）分开，免得手动跑一次就
	// 吃掉当天那次定时触发。
	SchedDay string `json:"sched_day,omitempty"`
	// Interrupted 表示上次执行是被守护进程退出打断的，下次启动
	// 应标为“上次未完成”而不是失败 RC 255。
	Interrupted bool `json:"interrupted,omitempty"`
	// PendingCond 表示任务已到点但执行条件未满足、在等条件补跑
	// （CondMiss=wait）。持久化，守护进程重启后继续等。
	PendingCond bool `json:"pending_cond,omitempty"`
}

type stateFile struct {
	BootID   string                 `json:"boot_id,omitempty"`
	Desired  map[string]bool        `json:"desired,omitempty"`
	Restarts map[string]restartInfo `json:"restarts,omitempty"`
	Procs    map[string]procInfo    `json:"procs"`
	Tasks    map[string]TaskState   `json:"tasks"`
	// Alerts 是 GaveUp 跃迁时留下的持久告警（服务 ID → 时间+原因），
	// 只靠 daemon.log 一行会被刷掉，state 里留着，status/report 能看到。
	Alerts map[string]string `json:"alerts,omitempty"`
	// Exits 是上次退出原因（服务 ID → 时间+原因），与 Alerts 同款
	// 持久化：守护进程每次升级都重启，崩溃原因不能跟着丢（G-P2-4）。
	Exits map[string]string `json:"exits,omitempty"`
	// LastLogCleanupUnix 是上次日志自动清理的时间（秒，1.0.144 起）：
	// 每天最多清一次，守护进程重启后靠它接着算，不重复清。
	LastLogCleanupUnix int64 `json:"last_log_cleanup_unix,omitempty"`
	// 条件运行标记（1.0.192）：跨守护进程重启保留（同一次开机内）。
	// 只在内存时，打开 App 触发守护进程升级重启，首轮条件评估
	// condPrev 为空被当成翻转，外杀无守护的服务又被拉起。
	CondPrev map[string]bool     `json:"cond_prev,omitempty"`
	Phase    map[string]svcPhase `json:"phase,omitempty"`
	// 旧版四标记字段只读迁移（1.0.193 起不再写入）。
	CondManaged  map[string]bool `json:"cond_managed,omitempty"`
	CondSuppress map[string]bool `json:"cond_suppress,omitempty"`
	CycleStarted map[string]bool `json:"cycle_started,omitempty"`
	PendingGate  map[string]bool `json:"pending_gate,omitempty"`
}

type restartInfo struct {
	Count      int       `json:"count"`
	NextTry    time.Time `json:"next_try"`
	GaveUp     bool      `json:"gave_up"`
	Pending    bool      `json:"pending"`
	Starting   bool      `json:"starting"`
	LastLaunch time.Time `json:"last_launch"`
}

type Daemon struct {
	events *processEvents
	paths  Paths
	// 全局加锁顺序（写死，任何新代码都按这个顺序拿锁，绝不能反过来）：
	// logMu → stMu → opMu → mu。mu 永远最后拿；拿着 mu 时绝不
	// 再拿其他三把锁。saveState 先拿 stMu 再拿 mu；cmdSetStorage
	// 提交时三把锁只做改名 + 指针切换，Marshal 与写盘都在持锁前
	// 预写好临时文件，免得一次迁移冻住全部 IPC。
	// cleanupMu 只在日志清理里拿（cleanupLogs 内部再拿 logMu 做截断），
	// 顺序在 logMu 之前（cleanupMu → logMu），其余代码绝不拿它；
	// mu 与 cleanupMu 从不同时持有（maybeCleanupLogs 先后拿，不嵌套）。
	mu         sync.Mutex
	stMu       sync.Mutex
	opMu       sync.Mutex
	cleanupMu  sync.Mutex // 串行化日志清理（定时 + 手动立即清理互斥）
	cfg        Config
	procs      map[string]procInfo
	children   map[string]procInfo
	discovered map[string][]procInfo
	portOwn    map[string]portOwnEntry // 端口归属缓存（2.1.33）：服务 ID → 上次认领结果，内存里，不持久化
	desired    map[string]bool
	bootDone   map[string]bool // bootSequence 已处理过的自启服务（成功或 3 次失败均算）
	booting    map[string]bool // 正在由开机/重载路径拉起的服务（bootStartWithRetry 进行中，含后台重试）：监督器跳过它，免得把它当崩溃（1.0.159，监督与启动竞态）
	exits      map[string]string
	rst        map[string]*restartInfo
	tstate     map[string]TaskState
	running    map[string]bool
	supReq     bool
	// 环境事件源按类记录（mu 保护）：哪类事件源活着，哪类条件
	// 才走事件触发 + 5 分钟漏报兜底；缺哪类，哪类沿用 15 秒
	// 兜底评估。WiFi 只认 RTNETLINK（uevent 关联时常不发）。
	envWifiOn     bool        // RTNETLINK 链路/地址事件
	envChargeOn   bool        // uevent 电源事件
	envUnlockOn   bool        // inotify 盯 CE 父目录（解锁）
	condForce     atomic.Bool // 环境事件/规则变更要求立即评估条件
	condWifiFresh atomic.Bool // 环境事件要求本轮失效 WiFi 缓存现读（envKick 置位）
	coldStart     bool
	quit          context.CancelFunc
	ctx           context.Context // runDaemon 的退出 ctx，tryRestart 的退避等待用它打断
	opsWG         sync.WaitGroup  // 在途 startSvc/stopSvc/tryRestart/bootSequence/mainLoop：quit 时等它们收敛（有宽限）
	opsMu         sync.Mutex      // 串行化 opsAdd 与“退出开始”标志（见 opsAdd）
	opsQuitting   bool            // 退出已开始：新的 start/stop/reload 直接拒绝，不再 Add
	boot          time.Time
	createdTicks  int64     // Daemon 结构体创建时刻的时钟滴答（/proc/uptime，单调）：F3 只认此时刻之后出现的进程（H1）
	sysBoot       time.Time // 系统开机时间（/proc/stat btime），boot@ 任务的基线
	wake          chan struct{}
	// 卸载看门（1.0.147）：uninstallCh 是 inotify 信号（buffered 1），
	// uninstalling 一旦立起来，saveState 与一切新启动（服务/开机
	// 序列/任务）都停掉，删完的文件不会再长出来；taskProcs 记在跑
	// 任务的 shell PID（组首），卸载清理直接按组杀。三个字段都由 mu 保护。
	uninstallCh      chan struct{}
	uninstalling     bool
	uninstallWatcher *uninstallWatcher // 当前卸载看门（复核不通过时重建，mu 保护）
	taskProcs        map[string]int
	taskProcStarts   map[string]string // 任务 shell 登记 PID 的 starttime（卸载杀前验活，防 PID 复用误杀）
	lg               *log.Logger
	logMu            sync.Mutex        // serializes logger file replacement, separate from cfg
	alerts           map[string]string // GaveUp 持久告警：服务 ID → 时间+原因

	lastState          []byte
	lastStatePath      string
	logFile            *os.File
	wakeErrLast        time.Time
	eventsErr          string        // 上一次进程退出监听失败的报错；只在变化时记日志
	alarmErrLast       string        // 上一次唤醒闹钟布防失败的报错；只在变化时记日志
	alarmDead          bool          // 唤醒闹钟已死（loop 连续 5 次失败退出，或创建/重建失败）；report() 暴露（A7-P2-29）
	lastLogCleanupUnix int64         // 上次日志自动清理时间（秒，1.0.144 起；mu 保护，state 持久化）
	feat               *featureState // 1.0.182 新功能运行时状态（mu 保护，懒初始化）
	wifiMu             sync.Mutex    // WiFi 读数单飞（cachedWifiSSID），锁顺序 wifiMu → mu
	svcOpsMu           sync.Mutex    // 保护 svcOps 表本身
	svcOps             map[string]*svcOpEntry
	pidsNeg            map[string]pidsNegEntry // pidsOf 负结果短 TTL 缓存（mu 保护）
	removedSvc         map[string]Service      // reload 删除但进程还在跑的服务登记（进程死后清残留，mu 保护）

	// Test seams for the boot sequence; nil/zero in production.
	bootStartFn   func(id string) (string, error)
	bootRetryWait time.Duration
}

func newDaemon(p Paths) (*Daemon, error) {
	// 定位文件缺失/损坏时先处理（备份优先恢复，恢复不了 fail-closed），
	// 否则下面的 ensure() 会在 StorageDirStrict 上直接失败，守护进程起不来。
	if err := recoverStorageLocator(p); err != nil {
		return nil, err
	}
	if err := p.ensure(); err != nil {
		return nil, err
	}
	// boot@ 任务的基线是系统开机时间，不是守护进程启动时间：
	// 否则守护进程一重启，boot@ 任务就会再跑一次。
	sysBoot := systemBootTime()
	sysBootUnknown := sysBoot.IsZero()
	if sysBootUnknown {
		sysBoot = time.Now()
	}
	d := &Daemon{
		paths:          p,
		procs:          map[string]procInfo{},
		children:       map[string]procInfo{},
		discovered:     map[string][]procInfo{},
		portOwn:        map[string]portOwnEntry{},
		desired:        map[string]bool{},
		bootDone:       map[string]bool{},
		booting:        map[string]bool{},
		exits:          map[string]string{},
		rst:            map[string]*restartInfo{},
		tstate:         map[string]TaskState{},
		running:        map[string]bool{},
		boot:           time.Now(),
		createdTicks:   uptimeTicks(),
		sysBoot:        sysBoot,
		wake:           make(chan struct{}, 1),
		uninstallCh:    make(chan struct{}, 1),
		taskProcs:      map[string]int{},
		taskProcStarts: map[string]string{},
		alerts:         map[string]string{},
	}
	d.lg = log.New(os.Stderr, "", log.LstdFlags)
	if sysBootUnknown {
		// 读不到 btime 时 sysBoot 已回退到守护进程启动时间：
		// boot@ 退化成“守护进程启动 + 延迟”，每次重启都可能重跑，
		// 记一笔明确日志，别静默。
		d.lg.Printf("读不到系统开机时间（/proc/stat 无 btime），boot@ 任务以守护进程启动时间为基线")
	}
	if err := d.loadConfig(); err != nil {
		return nil, err
	}
	c := d.snapshot()
	// 日志是辅助、监督是主业：日志目录/文件打不开时降级为只打 stderr，
	// 守护进程照常起来，不因日志问题拒绝启动。
	if err := prepareLogRoot(p, c); err != nil {
		d.lg.Printf("日志目录准备失败，仅写 stderr，守护进程照常启动: %v", err)
	} else if f, err := openLogFile(filepath.Join(managerLogDir(p, c), "daemon.log")); err != nil {
		d.lg.Printf("管理器日志打不开，仅写 stderr，守护进程照常启动: %v", err)
	} else {
		// A6-P2-20：installManagerLog 要求调用方持有 logMu（见
		// log_paths.go），reload/cmdSetLogRoot/cmdSetStorage 都照做，
		// 只有这里例外——启动时虽是单线程，契约还是要守。
		d.logMu.Lock()
		d.installManagerLog(f)
		d.logMu.Unlock()
	}
	d.loadState()
	if d.coldStart {
		// 冷启动 desired 重置立即落盘（1.0.199）：state 里换成
		// 本次开机标识 + 非自启服务 desired=false。否则冷启动
		// 守护进程在任何 saveState 之前退出，下一次启动仍读到
		// 上次开机的 state，desired 语义靠反复冷启动判定兜底；
		// 落盘后同一次开机内守护进程重启走非冷启动恢复，
		// 非自启服务也不会把重启前的 desired 带回来。
		d.saveState()
	}
	// 只在非冷启动时认领外部进程：冷启动下 desired 为空，停机期间
	// 用户手动起的同名应用会被误认领并纳入崩溃重启；管理器重启时
	// desired 已从 state 恢复，已停的服务因 desired 已知而不会被认领。
	if !d.coldStart {
		d.adoptApps()
	}
	return d, nil
}

func (d *Daemon) loadConfig() error {
	c, path, err := readConfigAtPaths(d.paths)
	_, locErr := d.paths.StorageDirStrict()
	if locErr != nil {
		return locErr
	}
	if errors.Is(err, os.ErrNotExist) && path != "" {
		// 配置文件缺失就重建默认配置，不论 storage 是否已设置：
		// 用户删 ayu.json 想重置、或迁移后配置丢失，都不应卡在这里。
		// 但定位文件明确指向一个空目录时 fail-closed：目录可能尚未
		// 挂载，在里面新建一份空配置会把真实配置孤立（P0-4）。
		if dir, derr := d.paths.StorageDirStrict(); derr == nil && dir != "" {
			if entries, rerr := os.ReadDir(dir); rerr == nil && len(entries) == 0 {
				return fmt.Errorf("存储目录 %s 为空，拒绝新建配置（定位文件 %s；目录可能尚未挂载或已被清空，请用 `storage set <旧目录>` 指回原目录）", dir, d.paths.StorageLocatorFile())
			}
		}
		c = defaultConfig(d.paths)
		if werr := store.WriteJSON(path, c); werr != nil {
			return werr
		}
	} else if err != nil {
		return fmt.Errorf("读取配置失败 %s（文件可能损坏，可备份后删除让它重新生成）: %w", path, err)
	}
	if convertLegacyCores(&c, path) {
		if werr := store.WriteJSON(path, c); werr != nil {
			return werr
		}
		fmt.Fprintf(os.Stderr, "已把旧核心登记转换为普通程序（启动参数保持不变）: %s\n", path)
	}
	d.clampConfigRanges(&c)
	d.mu.Lock()
	d.cfg = c
	d.mu.Unlock()
	return nil
}

// clampConfigRanges 把磁盘读入的数值字段钳制到 validTune 同款范围：
// 磁盘配置绕过 svc.add/svc.tune 的校验，BackoffMaxSec 这类值乘上
// time.Second 会回绕成负数、让退避/停止等待失效。超限按默认（0）处理并记日志。
func (d *Daemon) clampConfigRanges(c *Config) {
	// 手改/导入的配置绕过 svc.add/task.add 校验：非法 ID（拼进
	// 日志路径有穿越风险）与重复 ID（desired/procs/report 按 ID
	// 索引会互相串扰）的条目在这里丢弃并记日志，保留第一条。
	// 这是全部配置入口（load/reload/import/legacy）的共同收口。
	{
		seen := map[string]bool{}
		kept := c.Services[:0]
		for _, s := range c.Services {
			if !validID(s.ID) {
				d.lg.Printf("配置里服务标识 %q 不合法，已丢弃该服务", s.ID)
				continue
			}
			if seen[s.ID] {
				d.lg.Printf("配置里服务标识 %s 重复，已丢弃后面的条目", s.ID)
				continue
			}
			seen[s.ID] = true
			kept = append(kept, s)
		}
		c.Services = kept
		seen = map[string]bool{}
		keptT := c.Tasks[:0]
		for _, t := range c.Tasks {
			if !validID(t.ID) {
				d.lg.Printf("配置里任务标识 %q 不合法，已丢弃该任务", t.ID)
				continue
			}
			if seen[t.ID] {
				d.lg.Printf("配置里任务标识 %s 重复，已丢弃后面的条目", t.ID)
				continue
			}
			seen[t.ID] = true
			keptT = append(keptT, t)
		}
		c.Tasks = keptT
	}
	if c.CheckSec < 10 || c.CheckSec > 3600 {
		d.lg.Printf("配置后台检查间隔 %d 超出 10-3600 秒，按默认 60 秒处理", c.CheckSec)
		c.CheckSec = 60
	}
	// 日志自动清理（1.0.144）：旧配置没有这两个字段时默认开启、保留 30 天。
	// Days==0 意味着“从没配过”，此时 Enabled 也一并按默认开启处理
	// （bool 零值 false 是“没写”不是“关掉”）；Days 已配但超限只钳天数，
	// 不动开关——App 保存时两个字段一起写，手改配置只写天数也不会被误关。
	if c.LogCleanupDays == 0 {
		c.LogCleanupDays = 30
		c.LogCleanupEnabled = true
	} else if c.LogCleanupDays < 1 || c.LogCleanupDays > 365 {
		d.lg.Printf("日志清理保留天数 %d 超出 1-365 天，按默认 30 天处理", c.LogCleanupDays)
		c.LogCleanupDays = 30
	}
	for i := range c.Services {
		s := &c.Services[i]
		if s.MaxRestarts < -1 || s.MaxRestarts > 1000 {
			d.lg.Printf("服务 %s 的最大重启次数 %d 超出 -1-1000，按默认处理", s.ID, s.MaxRestarts)
			s.MaxRestarts = 0
		}
		if s.BackoffMaxSec < 0 || s.BackoffMaxSec > 3600 {
			d.lg.Printf("服务 %s 的退避上限 %d 超出 0-3600 秒，按默认处理", s.ID, s.BackoffMaxSec)
			s.BackoffMaxSec = 0
		}
		if s.StableSec < 0 || s.StableSec > 3600 {
			d.lg.Printf("服务 %s 的稳定判定 %d 超出 0-3600 秒，按默认处理", s.ID, s.StableSec)
			s.StableSec = 0
		}
		if s.StopTimeoutSec < 0 || s.StopTimeoutSec > 300 {
			d.lg.Printf("服务 %s 的停止等待 %d 超出 0-300 秒，按默认处理", s.ID, s.StopTimeoutSec)
			s.StopTimeoutSec = 0
		}
		if s.StartDelaySec < 0 || s.StartDelaySec > 600 {
			d.lg.Printf("服务 %s 的开机延迟 %d 超出 0-600 秒，按默认处理", s.ID, s.StartDelaySec)
			s.StartDelaySec = 0
		}
		if s.Port < 0 || s.Port > 65535 {
			d.lg.Printf("服务 %s 的端口 %d 超出 0-65535，按默认处理", s.ID, s.Port)
			s.Port = 0
		}
		switch s.Kind {
		case "program", "script", "app":
		default:
			d.lg.Printf("服务 %s 的类型 %q 不认识，按程序/脚本处理", s.ID, s.Kind)
			if isScriptFile(s.Exe) {
				s.Kind = "script"
			} else {
				s.Kind = "program"
			}
		}
		switch strings.ToUpper(strings.TrimSpace(s.StopSignal)) {
		case "", "TERM", "INT", "HUP", "QUIT":
		default:
			d.lg.Printf("服务 %s 的停止信号 %q 不认识，按 TERM 处理", s.ID, s.StopSignal)
			s.StopSignal = ""
		}
		d.clampServiceFeatures(s)
	}
	d.sanitizeDependsOn(c)
	for i := range c.Tasks {
		t := &c.Tasks[i]
		if t.TimeoutSec < 0 || t.TimeoutSec > 86400 {
			// 超限不钳成 0（不限时）：上限钳到 86400，负数
			// 按默认 1800，绝不把有限超时放大成不限时。
			d.lg.Printf("任务 %s 的超时 %d 超出 0-86400 秒，已钳制", t.ID, t.TimeoutSec)
			if t.TimeoutSec > 86400 {
				t.TimeoutSec = 86400
			} else {
				t.TimeoutSec = 1800
			}
		}
		if t.CondMiss != "" && t.CondMiss != "wait" && t.CondMiss != "skip" {
			d.lg.Printf("任务 %s 的条件不满足处理 %q 不认识，按等条件补跑处理", t.ID, t.CondMiss)
			t.CondMiss = ""
		}
		if len([]rune(t.CondWifiSSID)) > 64 || hasControlRune(t.CondWifiSSID) {
			d.lg.Printf("任务 %s 的 WiFi 条件名称无效，已忽略该条件", t.ID)
			t.CondWifiSSID = ""
		}
	}
}

// clampServiceTuneFields 把服务的调参数字钳制到 validTune 同款范围：
// MaxRestarts -1..1000、BackoffMaxSec 0..3600、StableSec 0..3600、
// StopTimeoutSec 0..300、StartDelaySec 0..600；超限按默认 0 处理，
// 与 clampConfigRanges（加载/reload 路）一致。svc.add 是第三条写入
// 路径，之前完全绕过校验（A6-P1-4）：BackoffMaxSec=10^10 这类值
// 会在活的守护进程上把 time.Duration 乘法溢出成负数，退避/停止
// 等待当场失效。钳制不用拒绝：UPSERT 编辑时未发送的字段沿用旧值，
// 旧配置里已有的超限值若被拒绝会导致该服务永远编辑不了。
func clampServiceTuneFields(s *Service) {
	if s.MaxRestarts < -1 || s.MaxRestarts > 1000 {
		s.MaxRestarts = 0
	}
	if s.BackoffMaxSec < 0 || s.BackoffMaxSec > 3600 {
		s.BackoffMaxSec = 0
	}
	if s.StableSec < 0 || s.StableSec > 3600 {
		s.StableSec = 0
	}
	if s.StopTimeoutSec < 0 || s.StopTimeoutSec > 300 {
		s.StopTimeoutSec = 0
	}
	if s.StartDelaySec < 0 || s.StartDelaySec > 600 {
		s.StartDelaySec = 0
	}
}

func (d *Daemon) mutate(fn func(c *Config) error) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.mutateLocked(fn)
}

// mutateLocked 是 mutate 的不加锁版：调用方须已持有 d.mu，供
// cmdDelTask 把 running 检查、配置删除、tstate 删除做成原子段。
func (d *Daemon) mutateLocked(fn func(c *Config) error) error {
	c := cloneConfig(d.cfg)
	if err := fn(&c); err != nil {
		return err
	}
	// G-P2-2：写盘前先重验存储定位——定位文件运行中被删/被改时，
	// ConfigFileStrict 会静默回落到默认路径，改动就分叉了；对不
	// 上就拒绝，别写。
	if err := verifyStorageLocator(d.paths, c.StorageDir); err != nil {
		return err
	}
	path, err := d.paths.ConfigFileStrict()
	if err != nil {
		return err
	}
	if err := store.WriteJSON(path, c); err != nil {
		return err
	}
	d.cfg = c
	return nil
}

func (d *Daemon) snapshot() Config {
	d.mu.Lock()
	defer d.mu.Unlock()
	return cloneConfig(d.cfg)
}

// currentStateFile 从内存状态拼一份 stateFile。调用方须已持有 d.mu。
func (d *Daemon) currentStateFile() stateFile {
	st := stateFile{
		BootID:             systemBootID(),
		Procs:              map[string]procInfo{},
		Tasks:              map[string]TaskState{},
		Desired:            map[string]bool{},
		Restarts:           map[string]restartInfo{},
		Alerts:             map[string]string{},
		Exits:              map[string]string{},
		LastLogCleanupUnix: d.lastLogCleanupUnix,
	}
	for k, v := range d.procs {
		st.Procs[k] = v
	}
	for k, v := range d.tstate {
		st.Tasks[k] = v
	}
	for k, v := range d.desired {
		st.Desired[k] = v
	}
	for k, v := range d.rst {
		st.Restarts[k] = *v
	}
	for k, v := range d.alerts {
		st.Alerts[k] = v
	}
	for k, v := range d.exits {
		st.Exits[k] = v
	}
	if d.feat != nil {
		st.CondPrev = map[string]bool{}
		for k := range d.feat.condKnown {
			if d.feat.condKnown[k] {
				st.CondPrev[k] = d.feat.condPrev[k]
			}
		}
		st.Phase = map[string]svcPhase{}
		for k, v := range d.feat.phase {
			if v != "" {
				st.Phase[k] = v
			}
		}
	}
	return st
}

// isUninstalling 报告卸载清理是否已开始（进行中或已完成）。
func (d *Daemon) isUninstalling() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.uninstalling
}

func (d *Daemon) saveState() {
	d.stMu.Lock()
	defer d.stMu.Unlock()
	d.mu.Lock()
	// 卸载清理一旦开始就不再写状态：守护进程正在退出收尾，写状态
	// 没有意义；在途任务的 finishTask、stopSvc 的收尾 saveState
	// 也一样压住。
	if d.uninstalling {
		d.mu.Unlock()
		return
	}
	st := d.currentStateFile()
	storageDir := d.cfg.StorageDir
	d.mu.Unlock()
	// G-P2-2：定位丢了就拒绝保存，别把状态写进默认 RunDir。
	if err := verifyStorageLocator(d.paths, storageDir); err != nil {
		d.lg.Printf("保存状态已拒绝: %v", err)
		return
	}
	path := d.paths.StateFile()
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		d.lg.Printf("保存状态失败: %v", err)
		return
	}
	if path == d.lastStatePath && bytes.Equal(data, d.lastState) {
		if _, err := os.Stat(path); err == nil {
			return
		}
	}
	if err := store.WriteBytes(path, data); err != nil {
		d.lg.Printf("保存状态失败: %v", err)
		return
	}
	d.lastState, d.lastStatePath = data, path
}

func (d *Daemon) loadState() {
	var st stateFile
	// state.json 损坏不再静默当空状态：记日志并改名备份，desired/任务
	// 上次执行记录丢了也有据可查。
	if err := store.ReadJSON(d.paths.StateFile(), &st); err != nil && !errors.Is(err, os.ErrNotExist) {
		backup, rerr := quarantineFile(d.paths.StateFile())
		if rerr == nil {
			d.lg.Printf("运行状态文件已损坏 %s，已备份为 %s，按空状态启动", d.paths.StateFile(), backup)
		} else {
			d.lg.Printf("运行状态文件已损坏 %s，且无法备份为 %s: %v", d.paths.StateFile(), backup, rerr)
		}
		st = stateFile{}
	}
	d.mu.Lock()
	defer d.mu.Unlock()

	// 用系统启动标识区分两类情况：
	// 1. 手机重启：BootID 变了 → 冷启动，只走开机自启，不恢复崩溃接管。
	// 2. 管理器重启：BootID 相同 → 接管旧进程并恢复运行目标/重试预算。
	// 读不到启动标识时宁可按冷启动处理（别把手机重启误判为管理器重启）。
	bootID := systemBootID()
	if bootID == "" {
		d.coldStart = true
		d.lg.Printf("无法读取系统启动标识，按冷启动处理")
	} else {
		// 无 state 文件（st.BootID==""）也是冷启动：首次启动时
		// desired 为空，语义与注释“读不到按冷启动处理”一致。
		d.coldStart = st.BootID == "" || st.BootID != bootID
	}

	if d.coldStart {
		// 冷启动 desired 语义（1.0.199）：开机自启关的服务，
		// 重启手机后 desired 重置为关，条件满足也不自动启动，
		// 直到用户手动打开开关；开机自启开的服务由开机序列
		// 按条件门启动并记 desired。显式写 false 而不是留空，
		// 免得后续认领/翻转路径把“无记录”当成待恢复意图。
		for _, s := range d.cfg.Services {
			if s.hasConditions() && !s.CondDisabled {
				// 条件规则本身就是启用意图（1.0.200）：保存规则
				// 即启用，冷启动条件满足自动启动，不必手动开开关；
				// 手动关开关置 CondDisabled 才禁用规则。
				d.desired[s.ID] = true
			} else if !s.Auto {
				d.desired[s.ID] = false
			}
		}
	}
	// Procs 接管只在非冷启动时做：冷启动下旧 PID+starttime 碰撞
	// （概率低）会把无关进程认成服务，且 desired 不应被接管带起来。
	if !d.coldStart {
		for id, pi := range st.Procs {
			if procAlive(pi.PID, pi.Start) {
				d.procs[id] = pi
				// children 随 procs 一起恢复（G-P1-1）：直系子进程
				// 的身份与 procs 是同一条，重启后不恢复它，组杀
				//（killSvc）就找不到组首，多进程服务停不掉。
				d.children[id] = pi
				d.desired[id] = true
			}
		}
	}
	if !d.coldStart {
		for id, want := range st.Desired {
			if d.cfg.service(id) != nil {
				d.desired[id] = want
			}
		}
		for id, saved := range st.Restarts {
			if s := d.cfg.service(id); s != nil && d.desired[id] && s.Restart {
				copy := saved
				copy.Starting = false
				d.rst[id] = &copy
			}
		}
	}
	if !d.coldStart {
		// 恢复条件标记：守护进程重启（打开 App 升级/被杀重拉）后
		// 首轮评估不再是假翻转，外杀抑制与手动停抑制继续生效。
		// 冷启动（手机重启）不恢复，新一轮开机周期重新判定。
		f := d.ensureFeatLocked()
		for id, sat := range st.CondPrev {
			if d.cfg.service(id) != nil {
				f.condPrev[id] = sat
				f.condKnown[id] = true
			}
		}
		for id, ph := range st.Phase {
			if d.cfg.service(id) != nil {
				switch ph {
				case phaseWaiting, phaseStarted, phaseSuppressed:
					f.phase[id] = ph
				}
			}
		}
		// 旧版四标记只读迁移：按优先级抑制 > 已启动 > 等待 >
		// 托管(按已启动) 填空位。state 里已有新版 phase 时
		// 不覆盖——新旧字段并存（升降级混写）以新版为准，
		// 旧标记只是还没被下一次 saveState 清掉的残留。
		legacy := func(src map[string]bool, ph svcPhase) {
			for id, v := range src {
				if v && d.cfg.service(id) != nil && f.phase[id] == "" {
					f.phase[id] = ph
				}
			}
		}
		legacy(st.CondSuppress, phaseSuppressed)
		legacy(st.CycleStarted, phaseStarted)
		legacy(st.PendingGate, phaseWaiting)
		legacy(st.CondManaged, phaseStarted)
	}
	if d.alerts == nil {
		d.alerts = map[string]string{}
	}
	for id, msg := range st.Alerts {
		// 只恢复配置里还存在的服务：已删服务重建同 ID 时不应
		// 继承旧告警。
		if d.cfg.service(id) == nil {
			continue
		}
		d.alerts[id] = msg
	}
	if d.exits == nil {
		d.exits = map[string]string{}
	}
	for id, msg := range st.Exits {
		// 与 Alerts 同款：只恢复配置里还存在的服务（G-P2-4）。
		if d.cfg.service(id) == nil {
			continue
		}
		d.exits[id] = msg
	}
	for id, ts := range st.Tasks {
		// 与 desired/alerts/exits 同款过滤：配置里已删任务的
		// 状态不恢复，否则永久留在 state 里，重建同 ID 任务会
		// 继承旧 LastUnix/SchedDay/PendingCond 误补跑或吃掉定时。
		if d.cfg.task(id) == nil {
			continue
		}
		ts.Running = false
		// RC==-1 的任务一律按“未完成”展示（lastText 已有 RC==-1 →
		// "未完成"的分支）：不要把它折算成 255，否则一次守护进程
		// 退出打断、或一次未完成的旧记录，看起来都像执行失败。
		d.tstate[id] = ts
	}
	for _, t := range d.cfg.Tasks {
		if _, found := d.tstate[t.ID]; found {
			continue
		}
		if ts, ok := legacyTaskState(d.paths, t.ID); ok {
			d.tstate[t.ID] = ts
		}
	}
	// 上次日志自动清理时间（1.0.144 起）：重启后接着算，不重复清。
	d.lastLogCleanupUnix = st.LastLogCleanupUnix
}

// kick 只唤醒主循环，不强制评估条件：监督/任务/设置等普通
// 唤醒不该顺带 fork cmd wifi status 重评一遍条件（事件驱动
// 主路径下那是隐藏轮询）。条件评估由 envKick/condKick 触发，
// 或按兜底节奏到期（见 featureTick 的 doCond）。
func (d *Daemon) kick() {
	select {
	case d.wake <- struct{}{}:
	default:
	}
}

// condKick 规则/任务配置变更后立即评估条件（保存即启用、
// 事件基线建立），不等兜底节奏。
func (d *Daemon) condKick() {
	d.condForce.Store(true)
	d.kick()
}

// envKick 环境事件（WiFi/充电/解锁变化）专用唤醒：除立即
// 评估外，还要求 featureTick 失效 WiFi 1 秒缓存现读。事件
// 到达前刚读过的旧 SSID 若被缓存命中，本轮评估看不到翻转、
// 不产生候选，之后无新事件就要等兜底——事件驱动却仍慢的
// 隐藏一环。事件本身不记日志（1.0.203：日志只留结果行）。
func (d *Daemon) envKick() {
	d.condWifiFresh.Store(true)
	d.condKick()
}

func runDaemon(p Paths) error {
	// 先补 PATH：经 su/开机脚本拉起时没有 PREFIX，不补服务就找不到
	// node 这类 Termux 里的命令（exit status 127）。
	ensureBinPath()
	// 启动自检（1.0.147）：App 数据目录已经没了 = App 已卸载，
	// 在建任何东西（监听、启动目录、mainLoop、bootSequence）之前
	// 直接走清理并 return，不拉服务。
	if isAppDataDirGone() {
		return runStartupUninstall(p)
	}
	// 1.0.153：DE 迁移（默认 Root /tmp → App 设备加密区），在建
	// 监听/读配置/开日志之前跑一次；best-effort，失败不拦启动。
	// 必须在 migrateLayout152 与 net.Listen 之前：Root 变了，
	// 布局迁移与 socket 名（由 Root 算）都要跟新 Root 走。
	migrateDE153(&p)
	// 1.0.156：删掉旧版留下的 <Root>/备份 目录（备份功能已移除，
	// 改成配置导出与导入）；只删 Root 里那个确切目录，别的不动。
	removeLegacyConfigBackups(p)
	// 1.0.152：布局迁移（日志目录改名 + 边车文件进运行状态），
	// 在建监听/读配置/开日志之前跑一次；best-effort，失败不拦启动。
	migrateLayout152(p)
	listener, err := net.Listen("unix", p.Sock())
	if err != nil {
		return fmt.Errorf("已有管理实例或管理端口不可用，未启动服务: %w", err)
	}
	defer listener.Close()
	if err := prepareStartupDirectory(p); err != nil {
		return err
	}
	if err := p.ensure(); err != nil {
		return err
	}
	lock, err := os.OpenFile(p.LockFile(), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return errors.New("守护进程已经在运行")
	}
	// 同一份配置只能有一个守护进程：直接跑 `Ayu-go daemon` 绕过了
	// ensureDaemon 的去重，不同 Root 经定位文件指向同一份配置时
	// 在这里再清一次（自己除外，当前进程的 cmdline 就是 daemon）。
	if err := retireDuplicateDaemons(p, os.Getpid()); err != nil {
		return err
	}
	_ = os.Remove(p.LegacySock())
	d, err := newDaemon(p)
	if err != nil {
		// 启动失败不只打 stderr：写进默认管理器日志，App/用户在
		// daemon.log 里能看到原因（此时 IPC 还没起来，读不到状态）。
		appendStartupFailure(p, err)
		return err
	}
	defer d.closeManagerLog()
	// 竞态补查：自检与建 Daemon 之间 App 刚被卸载时，watch 还没建、
	// 不会再有事件；这里再 stat 一次，命中就地清理后 return。
	if isAppDataDirGone() {
		d.performUninstallCleanup("startup")
		return nil
	}
	// 卸载看门（1.0.147）：盯 /data/data，事件驱动、零稳态开销。
	// 建不起来（没 /data/data、fd 失败）只记 warning，守护进程主
	// 功能照常跑，卸载清理退回“下次启动自检”兜底。
	watcher, werr := newUninstallWatcher(uninstallAppDataParentDir, d.uninstallCh)
	if werr != nil {
		d.lg.Printf("卸载看门启动失败（App 卸载后需手动清理）: %v", werr)
	} else {
		d.mu.Lock()
		d.uninstallWatcher = watcher
		d.mu.Unlock()
		defer func() {
			d.mu.Lock()
			w := d.uninstallWatcher
			d.mu.Unlock()
			if w != nil {
				w.Close()
			}
		}()
	}
	// Upgrade known flat unified instances under the exclusive instance lock.
	if cfg := d.snapshot(); cfg.StorageDir != "" && cfg.StorageLayout == "" {
		if response := d.cmdSetStorage(Request{Cmd: "storage.set", Args: []string{cfg.StorageDir}}); !response.OK {
			d.lg.Printf("保留原目录布局：%s", response.Msg)
		}
	}
	// SIGHUP 直接忽略：经 Termux 手动跑时关掉终端不应杀死守护进程。
	signal.Ignore(syscall.SIGHUP)
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer cancel()
	d.quit = cancel
	d.ctx = ctx
	if err := rememberDirectory(p); err != nil {
		d.lg.Printf("目录记录保存失败: %v", err)
	}
	// 1.0.152：选择文件等边车已搬进 Root/运行状态/，顺手删掉二进制旁的旧版
	// 遗留文件（best-effort；卸载清理还会再收一遍）。
	removeLegacySideFiles(p)
	// 唤醒锁探测必须在 mainLoop/bootSequence 启动之前做：探测走引用
	// 计数的 acquire/release，若在任务执行期间探测、直接写
	// wake_unlock，会把任务正持有的同名内核锁解掉。
	// 日志只留结果行（1.0.203）：启动成功不记，唤醒锁/冻结
	// 只在不可用（失败）时记一句。
	if !wakeLockSupported() {
		d.lg.Printf("唤醒锁不可用：息屏任务可能被系统再次挂起")
	}
	if fs := freezerState(); strings.HasPrefix(fs, "frozen") {
		d.lg.Printf("守护进程被冻结，定时任务无法执行")
	}
	// 1.0.157：启动认领（adoption bug）——冷启动时 procs 记录为空，
	// 监督器认不出已在运行的自启服务，会反复重拉并撞端口守卫。
	// 先于 mainLoop/bootSequence 认领已在运行的实例（只进
	// discovered 缓存），bootSequence 的 startSvc 随后会看到
	// “已在运行”而不重复拉起。
	d.adoptRunningAtStartup()
	d.opsWG.Add(1)
	go func() {
		defer d.opsWG.Done()
		d.mainLoop(ctx)
	}()
	d.opsWG.Add(1)
	go func() {
		defer d.opsWG.Done()
		d.bootSequence()
	}()
	err = d.serveListener(ctx, listener)
	// 退出已开始：此后 dispatch 入口不再接新的 start/stop/reload，
	// 在途的等下面两步收敛。标志必须在 waitInFlightOps 之前立起来：
	// serveListener 返回后、Wait 开始前的窗口里，一个并发进来的
	// start 仍可能往已归零的 WaitGroup 上 Add，直接 panic
	//（虽被连接的 recover 接住，但操作丢失）；立了标志再 Wait，
	// 通过检查的操作一定在 Wait 开始前完成了 Add。
	d.stopAcceptingOps()
	// quit 不保证任务完成：在途任务最多再等 10 秒，超时仍在跑的
	// 记一笔“被守护退出打断”，下次启动标为“上次未完成”而不是 RC 255；
	// 任务子进程是 Setsid 的，守护退出后它继续跑，但 finishTask 不会
	// 再执行，下个触发点可能再起一份。
	d.waitRunningTasks(10 * time.Second)
	// 再等在途的启动/停止/重启与开机序列收敛（最多 10 秒）：不等的话
	// os.Exit 会截断 startSvc/stopSvc 中间的登记与 saveState，服务
	// 状态与实际进程脱节（重复拉起 / 停了又起）。超时则先 saveState
	// 再退出，未完成的登记已尽量落盘。
	d.waitInFlightOps(10 * time.Second)
	if d.isUninstalling() {
		// 卸载清理已在主循环里同步做完、文件已删：这里绝不能再
		// saveState，否则状态文件会把刚删掉的配置根重建出来。
		d.lg.Printf("守护进程已退出")
		return err
	}
	d.saveState()
	d.lg.Printf("守护进程已退出")
	return err
}

// waitRunningTasks 等在途任务跑完，最多等 grace；超时仍在跑的任务
// 在状态里记 Interrupted（下次启动标“上次未完成”）。
func (d *Daemon) waitRunningTasks(grace time.Duration) {
	deadline := time.Now().Add(grace)
	for {
		d.mu.Lock()
		n := len(d.running)
		d.mu.Unlock()
		if n == 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for id := range d.running {
		if ts, ok := d.tstate[id]; ok {
			ts.Running = false
			ts.Interrupted = true
			d.tstate[id] = ts
			d.lg.Printf("任务 %s 被守护进程退出打断（上次未完成）", id)
		}
		delete(d.running, id)
	}
}

// opsAdd 在在途操作计数里加一。退出已开始时拒绝（返回 false），
// 调用方直接报错、不再 Add。Add 与“退出开始”标志的读写共用
// opsMu 串行化：通过检查的操作一定在 Wait 开始前完成了 Add，
// Wait 开始后不再有新的 Add，WaitGroup misuse panic 不可能发生。
// mainLoop/bootSequence 启动时的两次 Add 在监听开始前做，不走这里。
func (d *Daemon) opsAdd() bool {
	d.opsMu.Lock()
	defer d.opsMu.Unlock()
	if d.opsQuitting {
		return false
	}
	d.opsWG.Add(1)
	return true
}

// stopAcceptingOps 标记退出已开始：此后 dispatch 入口的
// start/stop/reload 不再接新操作。runDaemon 在 serveListener 返回
// 后、等在途操作之前调它。
func (d *Daemon) stopAcceptingOps() {
	d.opsMu.Lock()
	d.opsQuitting = true
	d.opsMu.Unlock()
}

// waitInFlightOps 等在途的启动/停止/重启与开机序列完成，最多等 grace；
// 超时只记一笔就返回，调用方随后 saveState 再退出。
func (d *Daemon) waitInFlightOps(grace time.Duration) {
	done := make(chan struct{})
	go func() {
		d.opsWG.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(grace):
		d.lg.Printf("退出等待超时：仍有进行中的启动/停止/重启操作未完成，已先保存状态再退出")
	}
}

// appendStartupFailure 把启动失败的原因追加进默认管理器日志
// （managerLogDir 的 daemon.log），不只打 stderr。
func appendStartupFailure(p Paths, err error) {
	path := filepath.Join(managerLogDir(p, Config{}), "daemon.log")
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	trimLog(path)
	f, ferr := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if ferr != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "[%s] 守护进程启动失败: %v\n", time.Now().Format("2006-01-02 15:04:05"), err)
}

func (d *Daemon) serveListener(ctx context.Context, ln net.Listener) error {
	defer ln.Close()
	go func() {
		<-ctx.Done()
		ln.Close()
	}()
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if errors.Is(err, net.ErrClosed) {
				return err
			}
			// 瞬时错误（fd 耗尽、信号中断等）不致命：记日志、
			// 退避后继续 Accept，不让一次资源紧张杀死整个守护进程。
			d.lg.Printf("接受连接失败（500ms 后重试）: %v", err)
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(500 * time.Millisecond):
			}
			continue
		}
		go d.handleConn(conn)
	}
}

// connSlots 限制并发 IPC 连接数：每连接一个 goroutine、无上限时
// 连接泄漏会耗尽 fd（再叠加 Accept 致命退出就是一次 fd 紧张杀死守护进程）。
var connSlots = make(chan struct{}, 32)

func (d *Daemon) handleConn(c net.Conn) {
	select {
	case connSlots <- struct{}{}:
		defer func() { <-connSlots }()
	default:
		_ = json.NewEncoder(c).Encode(Response{Msg: "连接数已满，请稍后重试"})
		c.Close()
		return
	}
	defer func() {
		// 任一连接的 panic 只记日志、不断整个守护进程。
		if r := recover(); r != nil {
			d.lg.Printf("处理连接时 panic（已恢复）: %v", r)
		}
	}()
	defer c.Close()
	if !peerAllowed(c) {
		_ = json.NewEncoder(c).Encode(Response{Msg: peerRefusedMsg})
		return
	}
	_ = c.SetDeadline(time.Now().Add(15 * time.Minute))
	sc := bufio.NewScanner(c)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	enc := json.NewEncoder(c)
	for sc.Scan() {
		// deadline 按请求刷新：15 分钟从每次请求算起，不是从连接
		// 建立时算起，长连接（如 TUI/桥复用）15 分钟后发请求不再超时失败。
		_ = c.SetDeadline(time.Now().Add(15 * time.Minute))
		var req Request
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			_ = enc.Encode(Response{Msg: "请求格式错误"})
			continue
		}
		if err := enc.Encode(d.dispatch(req)); err != nil {
			return
		}
	}
	// 扫描出错：单行超过 1MB 上限才回“请求过大”，连接重置/超时
	// 是另一回事，别一律误报。
	if err := sc.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			_ = enc.Encode(Response{Msg: "请求过大，单行上限 1MB"})
		} else {
			_ = enc.Encode(Response{Msg: "读取请求失败: " + err.Error()})
		}
	}
}

func (d *Daemon) arg(r Request, i int) string {
	if i < len(r.Args) {
		return r.Args[i]
	}
	return ""
}

func (d *Daemon) dispatch(r Request) Response {
	switch r.Cmd {
	case "ping":
		return okMsg("pong")
	case "daemon.version":
		return okMsg(version)
	case "status":
		return okData("", d.report())
	case "start", "stop", "restart":
		id := d.arg(r, 0)
		if id == "" {
			return Response{Msg: "缺少服务标识"}
		}
		// startSvc/stopSvc 自己在改状态的那几行持 opMu，不再整段包住，
		// 免得一次停止等 5 秒时堵住其他变更 IPC。
		switch r.Cmd {
		case "start":
			// 手动启动只表达意图：条件/解锁/依赖硬门未开时
			// 进入等待状态，门开后自动启动。
			if sv, found := d.svcByID(id); found {
				d.noteManualStart(id)
				if reason := d.manualStartGate(sv); reason != "" && reason != manualAlreadyRunning {
					return okMsg(sv.Name + " " + reason + "，就绪后自动启动")
				}
			}
			msg, err := d.startSvc(id, true)
			if err == nil {
				// 不再补 noteManualStart：会清掉 startSvc 刚记的
				// phase=started（防外杀复活标记）。
				d.resetBackoff(id)
				d.logStartMsg(id, msg)
			}
			return result(msg, err)
		case "stop":
			// 先记手动停抑制再停：stopSvc 等待期间条件翻转的
			// featureTick 不看 desired、看 phase，
			// 停完才记会留一个把刚停的服务又拉起的窗口。停失败
			// 时抑制保留也对：用户已表达停止意图，之后外杀不
			// 应被条件复活，直到条件翻转或手动启动。
			if _, found := d.svcByID(id); found {
				d.noteManualStop(id)
			}
			msg, err := d.stopSvc(id)
			return result(msg, err)
		default:
			// restart：停失败直接返回；启动失败时把 desired 恢复成
			// 调用前的值（服务仍在跑就该继续被守护，别永久失守）。
			// 停之前先快照重启预算与告警（A7-P2-8）：stopSvc 入口
			// 即 resetBackoff 清掉预算，启动失败时不恢复的话，一次
			// 失败的 restart 就让长期崩溃的服务白拿一套新的 8 次预算。
			d.mu.Lock()
			prevDesired := d.desired[id]
			var prevRst *restartInfo
			if ri := d.rst[id]; ri != nil {
				cp := *ri
				prevRst = &cp
			}
			prevAlert, hadAlert := d.alerts[id]
			d.mu.Unlock()
			m1, err := d.stopSvc(id)
			if err != nil {
				return result(m1, err)
			}
			d.noteManualStart(id)
			// restart 与 start 同款手动门（新鲜条件评估）：门未开
			// 进等待、门开自动启动，不吃 condPrev 旧缓存放行。
			if sv, found := d.svcByID(id); found {
				if reason := d.manualStartGate(sv); reason != "" && reason != manualAlreadyRunning {
					d.resetBackoff(id)
					return okMsg(m1 + "\n" + sv.Name + " " + reason + "，就绪后自动启动")
				}
			}
			m2, err := d.startSvc(id, true)
			if err != nil {
				if prevDesired {
					d.markDesired(id, true)
				}
				d.restoreStopSnapshot(id, prevRst, prevAlert, hadAlert)
			}
			if err == nil {
				d.resetBackoff(id)
				d.logStartMsg(id, m2)
			}
			return result(m1+"\n"+m2, err)
		}
	case "startall":
		return okMsg(d.startAll())
	case "stopall":
		return okMsg(d.stopAll())
	case "storage.set":
		return d.cmdSetStorage(r)
	case "logs.set":
		return d.cmdSetLogRoot(r)
	case "logs.service":
		return d.cmdSetServiceLogDir(r)
	case "svc.add":
		return d.cmdAddProgram(r)
	case "svc.del":
		return d.cmdDelService(d.arg(r, 0))
	case "svc.reorder":
		return d.cmdReorderServices(r)
	case "svc.hide", "svc.show":
		return d.cmdHide(d.arg(r, 0), r.Cmd == "svc.hide")
	case "auto":
		if d.arg(r, 1) != "on" && d.arg(r, 1) != "off" {
			return Response{Msg: "用法: auto <服务标识> on|off"}
		}
		return d.cmdAuto(d.arg(r, 0), d.arg(r, 1) == "on")
	case "task.add":
		return d.cmdAddTask(r)
	case "task.del":
		return d.cmdDelTask(d.arg(r, 0))
	case "task.on", "task.off":
		return d.cmdTaskEnable(d.arg(r, 0), r.Cmd == "task.on")
	case "task.run":
		return d.cmdRunTask(d.arg(r, 0))
	case "quit":
		if d.quit != nil {
			go func() {
				time.Sleep(300 * time.Millisecond)
				d.quit()
			}()
		}
		// quit 不保证任务完成：在途任务最多再等 10 秒，超时将被打断，
		// 下次启动标为“上次未完成”而不是失败。
		return okMsg("守护进程即将退出（受管的服务继续运行；在途任务最多再等 10 秒，超时将被打断）")
	case "svc.tune":
		return d.cmdTune(r)
	case "sched.check":
		return d.cmdCheckEvery(r)
	case "cond.check":
		return d.cmdCondCheckEvery(r)
	case "logs.cleanup":
		return d.cmdCleanupLogsNow(r)
	case "logs.cleanup.set":
		return d.cmdSetLogCleanup(r)
	case "config.import":
		return d.cmdConfigImport(r)
	case "config.export":
		return d.cmdConfigExport(r)
	case "legacy.import":
		err := d.mutate(func(c *Config) error {
			importLegacy(d.paths, c, d.lg)
			// 旧版配置同样绕过 svc.add/svc.tune 的校验：导入后按
			// loadConfig 同款钳制一遍，超限记日志按默认处理。
			d.clampConfigRanges(c)
			return nil
		})
		if err != nil {
			return result("", err)
		}
		d.mu.Lock()
		for _, task := range d.cfg.Tasks {
			if _, exists := d.tstate[task.ID]; !exists {
				if state, ok := legacyTaskState(d.paths, task.ID); ok {
					d.tstate[task.ID] = state
				}
			}
		}
		d.mu.Unlock()
		d.saveState()
		d.condKick()
		return okMsg("已按请求导入旧版配置（未自动启动服务）")
	case "reload":
		if err := d.reloadConfigFromDisk(); err != nil {
			return Response{Msg: err.Error()}
		}
		d.condKick()
		return okMsg("已重新读取配置")
	}
	cmd := r.Cmd
	if len([]rune(cmd)) > 64 {
		cmd = string([]rune(cmd)[:64]) + "…"
	}
	return Response{Msg: "未知命令: " + cmd}
}

func (d *Daemon) reloadConfigFromDisk() error {
	// 慢 I/O（读配置、建目录、写探测文件、开日志）先在锁外做完，
	// 再持锁只做“换指针 + 对齐运行状态”，免得慢 I/O 堵住全部 IPC。
	c, _, err := readConfigAtPaths(d.paths)
	if err != nil {
		return fmt.Errorf("读取配置失败: %w", err)
	}
	// 手改配置同样绕过 svc.add/svc.tune 的校验：与 loadConfig 同款，
	// 写进内存前先钳制一遍，超限记日志按默认处理。
	d.clampConfigRanges(&c)
	if err := prepareLogRoot(d.paths, c); err != nil {
		return err
	}
	f, err := openLogFile(filepath.Join(managerLogDir(d.paths, c), "daemon.log"))
	if err != nil {
		return err
	}
	// 手改配置删掉的服务：进程还在跑时不清理登记——program 类服务
	// 的 pidsOf 只认登记 PID，清掉登记就判“未运行”，重建同 ID 会
	// 重复拉起；登记保留，进程退出后 pidsOf 自然判停。
	removedRunning := map[string]Service{}
	for _, s := range d.snapshot().Services {
		if c.service(s.ID) == nil && len(d.pidsOf(s)) > 0 {
			removedRunning[s.ID] = s
		}
	}
	d.logMu.Lock()
	defer d.logMu.Unlock()
	d.mu.Lock()
	old := d.cfg
	d.cfg = c
	d.installManagerLog(f)
	// 换配置的同时把运行状态对齐：磁盘上新增的 Auto=true 服务拉起来，
	// 已不存在的服务清掉 desired/重试/进程残留。拉起不在锁里做，
	// 免得 bootStartWithRetry 的等待堵住其他 IPC。
	var addedAuto []string
	oldIDs := map[string]bool{}
	for _, s := range old.Services {
		oldIDs[s.ID] = true
	}
	for _, s := range c.Services {
		if s.Auto && !oldIDs[s.ID] {
			addedAuto = append(addedAuto, s.ID)
		}
	}
	newIDs := map[string]bool{}
	for _, s := range c.Services {
		newIDs[s.ID] = true
	}
	for id := range oldIDs {
		if !newIDs[id] {
			if svc, running := removedRunning[id]; running {
				// 进程还在跑：登记保留，记入待清理表，进程
				// 退出后 cleanupRemovedRunning 清残留。
				if d.removedSvc == nil {
					d.removedSvc = map[string]Service{}
				}
				d.removedSvc[id] = svc
				continue
			}
			delete(d.removedSvc, id)
			delete(d.desired, id)
			delete(d.rst, id)
			delete(d.procs, id)
			delete(d.discovered, id)
			delete(d.exits, id)
			delete(d.alerts, id)
			delete(d.portOwn, id)
			d.forgetServiceFeatureStateLocked(id)
			// G-P1-1/G-P2-5：与 cmdDelService 对称，children 与
			// bootDone 也清掉。booting 同款：删掉的服务不再被监督，
			// 在途拉起的标记也不留（markBootDone 还会再清一次）。
			delete(d.children, id)
			delete(d.bootDone, id)
			delete(d.booting, id)
		}
	}
	// 手改配置改了条件/探活/身份的服务：与 svc.add 编辑同款，
	// 按旧配置算的运行时标记失效（锁外做，reset 自己持 mu）。
	type svcPair struct{ old, next Service }
	var changed []svcPair
	for _, s := range c.Services {
		if o := old.service(s.ID); o != nil {
			changed = append(changed, svcPair{*o, s})
		}
	}
	// 手改配置删掉的任务：事件基线/tstate/解析错误去重记录清掉，
	// 重建同 ID 不继承。正在执行的任务只清基线，tstate 留给
	// finishTask 收尾（它会因配置里没这个任务而删掉）。
	newTaskIDs := map[string]bool{}
	for _, t := range c.Tasks {
		newTaskIDs[t.ID] = true
	}
	var removedTasks []string
	for _, t := range old.Tasks {
		if !newTaskIDs[t.ID] {
			removedTasks = append(removedTasks, t.ID)
		}
	}
	// 手改配置改了触发/条件/启用的任务：与 task.add 编辑同款
	// 清事件基线与待补跑，不拿旧基线判新触发。
	type taskPair struct{ old, next Task }
	var changedTasks []taskPair
	for _, t := range c.Tasks {
		if o := old.task(t.ID); o != nil {
			changedTasks = append(changedTasks, taskPair{*o, t})
		}
	}
	d.mu.Unlock()
	for _, pr := range changed {
		d.resetServiceFeatureStateOnEdit(pr.old, pr.next)
	}
	for _, pr := range changedTasks {
		d.resetTaskFeatureStateOnEdit(pr.old, pr.next)
	}
	if len(removedTasks) > 0 {
		d.mu.Lock()
		for _, id := range removedTasks {
			d.forgetTaskFeatureStateLocked(id)
			if !d.running[id] {
				delete(d.tstate, id)
			}
		}
		d.mu.Unlock()
		schedParseLoggedMu.Lock()
		for _, id := range removedTasks {
			delete(schedParseLogged, id)
		}
		schedParseLoggedMu.Unlock()
	}
	for id := range removedRunning {
		d.lg.Printf("配置已删除服务 %s，但其进程仍在运行，已保留进程登记（重建同 ID 不会重复拉起）", id)
	}
	// 删除/重置对齐后的运行状态落盘：不落盘的话守护进程重启
	// 会把 state 里已删服务的 desired/phase 恢复回来。
	d.saveState()
	for _, id := range addedAuto {
		d.goBootStartWithRetry(id)
	}
	return nil
}

// validPanelURL 校验面板地址（1.0.157）：表单只存原始值，打开时由
// PanelActivity.resolvePanelUrl 归一化，所以这里只放行它能处理
// 的形式——空、纯数字端口（如 9090）、:端口（如 :9090）、
// http:// 或 https:// 开头的完整地址；其余一律拒绝。端口须在
// 1-65535 内（99999 这类不是端口）。
func validPanelURL(u string) bool {
	if u == "" {
		return true
	}
	if isAllDigits(u) {
		return validPortNumber(u)
	}
	if strings.HasPrefix(u, ":") {
		rest := u[1:]
		return rest != "" && isAllDigits(rest) && validPortNumber(rest)
	}
	lower := strings.ToLower(u)
	for _, prefix := range []string{"http://", "https://"} {
		// scheme 后面必须还有主机（"http://" 本身没有主机，不是地址）。
		if strings.HasPrefix(lower, prefix) && len(u) > len(prefix) {
			return true
		}
	}
	return false
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func validPortNumber(s string) bool {
	n, err := strconv.Atoi(s)
	return err == nil && n >= 1 && n <= 65535
}

// validateServiceFieldValues 服务字段级校验（svc.add 与
// config.import 共用）：只验字段值本身，不验 exe/dir 在本机
// 是否存在（导入的配置可能来自别的设备，存在性由 svc.add
// 在本机保存时另验）。调参数字超限不在这里拒绝，仍按
// clampServiceTuneFields 钳制（与加载/reload 一致）。
func validateServiceFieldValues(s Service) error {
	if s.Port < 0 || s.Port > 65535 {
		return errors.New("端口范围为 0-65535")
	}
	if !validPanelURL(s.URL) {
		return errors.New("面板地址填端口（如 9090）或 http(s):// 地址")
	}
	if !validIcon(s.Icon) {
		return errors.New("不认识的图标: " + s.Icon)
	}
	// Name 含 NUL 会让 notifyApp 的 exec 直接拒绝传参，该服务
	// 的崩溃/恢复/放弃通知永久发不出去；Name 含换行污染日志
	// 行；Args/Env/StartCmd/StopCmd 不限量会把超大字段写进
	// ayu.json，之后每次 report()/snapshot() 都深拷贝它们。
	if hasControlRune(s.Name) || len([]rune(s.Name)) > 128 {
		return errors.New("服务名不能含控制字符、长度不超过 128 个字符")
	}
	if err := checkStringList("启动参数", s.Args, 128, 4096); err != nil {
		return err
	}
	if err := checkStringList("环境变量", s.Env, 128, 4096); err != nil {
		return err
	}
	for _, e := range s.Env {
		if err := checkEnvEntry(e); err != nil {
			return err
		}
	}
	if len([]rune(s.StartCmd)) > 16384 {
		return errors.New("启动命令太长（不超过 16384 个字符）")
	}
	if len([]rune(s.StopCmd)) > 16384 {
		return errors.New("停止命令太长（不超过 16384 个字符）")
	}
	if strings.Contains(s.Match, "\x00") {
		return errors.New("Match 不能含 NUL 字符")
	}
	for _, f := range []struct {
		name string
		v    string
		max  int
	}{
		{"程序路径", s.Exe, 4096},
		{"工作目录", s.Dir, 4096},
		{"日志路径", s.LogDir, 4096},
		{"面板地址", s.URL, 2048},
		{"Match", s.Match, 512},
	} {
		if len([]rune(f.v)) > f.max || hasControlRune(f.v) {
			return errors.New(f.name + "太长或含控制字符")
		}
	}
	switch strings.ToUpper(strings.TrimSpace(s.StopSignal)) {
	case "", "TERM", "INT", "HUP", "QUIT":
	default:
		return errors.New("停止信号只能填 TERM、INT、HUP 或 QUIT")
	}
	if len([]rune(s.CondWifiSSID)) > 64 || hasControlRune(s.CondWifiSSID) {
		return errors.New("WiFi 名称太长或含控制字符")
	}
	if s.Match != "" && strings.TrimSpace(s.Match) == "" {
		return errors.New("Match 不能全是空白字符")
	}
	if s.Match != "" && len(s.Match) < 3 {
		return errors.New("Match 太短（至少 3 个字符），太通用的串会误伤同名进程")
	}
	if s.Dir != "" && !filepath.IsAbs(s.Dir) {
		return errors.New("工作目录要写绝对路径")
	}
	if s.LogDir != "" && !filepath.IsAbs(s.LogDir) {
		return errors.New("日志路径要写绝对路径")
	}
	if s.StartCmd != "" {
		if s.Exe != "" && !filepath.IsAbs(s.Exe) {
			return errors.New("程序路径要写绝对路径")
		}
	} else if !filepath.IsAbs(s.Exe) {
		return errors.New("程序路径要写绝对路径")
	}
	return validateServiceFeatures(s)
}

func (d *Daemon) cmdAddProgram(r Request) Response {
	var s Service
	if err := json.Unmarshal(r.Data, &s); err != nil {
		return Response{Msg: "参数格式错误"}
	}
	// 请求里带了哪些字段（JSON 里出现了才算显式给出）：UPSERT 时
	// 只改显式给出的字段，免得 CLI/TUI 用默认值把未改的字段静默重置。
	var present map[string]json.RawMessage
	_ = json.Unmarshal(r.Data, &present)
	// kind 只在空/program/script 时才按扩展名推断：App 发的
	// kind="app" 必须保留（app 是真有区别的行为：shell 启动 +
	// Match 扫 cmdline 认活 + 慢启动特殊等待）。
	switch s.Kind {
	case "app":
	case "", "program", "script":
		if isScriptFile(s.Exe) {
			s.Kind = "script"
		} else {
			s.Kind = "program"
		}
	default:
		return Response{Msg: "不认识的服务类型: " + s.Kind}
	}
	// 先算合并后的值（旧服务 + 本次显式给出的字段），再按合并值校验：
	// 新服务要求完整，编辑只校验这次给出的字段（没给的沿用旧值），
	// 否则部分更新（只改 auto、只改 exe）会被没给的字段挡住。
	merged := s
	oldSvc, hasOld := d.svcByID(s.ID)
	if hasOld {
		merged = oldSvc
		applyServiceFields(&merged, s, present)
	}
	if !validID(s.ID) {
		return Response{Msg: "标识只能用小写字母、数字、- 和 _"}
	}
	if merged.Name == "" {
		merged.Name = s.ID
	}
	if err := validateServiceFieldValues(merged); err != nil {
		return Response{Msg: err.Error()}
	}
	if merged.StartCmd == "" {
		if fi, err := os.Stat(merged.Exe); err != nil || fi.IsDir() {
			return Response{Msg: "找不到程序文件: " + merged.Exe}
		}
	}
	// Dir 默认从 Exe 所在目录取：只在 Exe 真实存在时取，StartCmd 服务
	// 填了不存在的 exe 时不拿它的父目录当工作目录（会报目录不存在）。
	if merged.Dir == "" && merged.Exe != "" {
		if fi, err := os.Stat(merged.Exe); err == nil && !fi.IsDir() {
			merged.Dir = filepath.Dir(merged.Exe)
		}
	}
	if merged.Dir != "" {
		if fi, err := os.Stat(merged.Dir); err != nil || !fi.IsDir() {
			return Response{Msg: "工作目录不存在: " + merged.Dir}
		}
	}
	// A6-P1-4：调参数字字段按 validTune/clampConfigRanges 同款范围钳制
	// （不用拒绝：UPSERT 编辑时未发送的字段沿用旧值，旧配置里已有的
	// 超限值若被拒绝会导致该服务永远编辑不了；钳制与加载/reload
	// 行为一致）。不钳制的话，BackoffMaxSec=10^10 这类值会在活的
	// 守护进程上把 time.Duration 乘法溢出成负数，退避/停止等待当场失效。
	// 依赖关系在合并后的整份配置上校验：依赖不存在/循环直接拒绝保存。
	{
		cfg := d.snapshot()
		replaced := false
		for i := range cfg.Services {
			if cfg.Services[i].ID == merged.ID {
				cfg.Services[i] = merged
				replaced = true
			}
		}
		if !replaced {
			cfg.Services = append(cfg.Services, merged)
		}
		if err := validateDependsOn(cfg); err != nil {
			return Response{Msg: err.Error()}
		}
	}
	clampServiceTuneFields(&merged)
	// 保存条件规则即启用（1.0.200），但只认条件值真变化
	// （或新建服务）：App 表单每次发全量字段，只改名字等无关
	// 编辑带着同值条件字段，不能把手动关禁用的规则又启用。
	// 比较新旧条件值，值变才清 CondDisabled。
	condChanged := !hasOld ||
		oldSvc.CondCharging != merged.CondCharging ||
		oldSvc.CondWifiSSID != merged.CondWifiSSID ||
		oldSvc.CondTimeStart != merged.CondTimeStart ||
		oldSvc.CondTimeEnd != merged.CondTimeEnd
	enableRule := merged.hasConditions() && condChanged
	if enableRule {
		merged.CondDisabled = false
	}
	// 校验通过的合并值写回请求，供下面的 mutate 用（Dir 的默认值、
	// Name 的默认值都在这里定）。
	s = merged
	err := d.mutate(func(c *Config) error {
		if old := c.service(s.ID); old != nil {
			if old.Kind != "program" && old.Kind != "script" && old.Kind != "app" {
				return fmt.Errorf("标识 %s 已被其他类型服务占用", s.ID)
			}
			applyServiceFields(old, s, present)
			if enableRule {
				old.CondDisabled = false
			}
			return nil
		}
		// 新服务：没给的字段按 CLI 文档默认值补（restart/log 默认开），
		// 已存在服务走上面的 UPSERT，不补默认值。
		if _, ok := present["restart"]; !ok {
			s.Restart = true
		}
		if _, ok := present["log"]; !ok {
			s.Log = true
		}
		c.Services = append(c.Services, s)
		return nil
	})
	if err == nil && hasOld {
		// 编辑后按改动失效旧运行时标记（条件/探活/身份），
		// 免得旧 phase/healthOK/discovered 继续生效。
		d.resetServiceFeatureStateOnEdit(oldSvc, merged)
	}
	if err == nil && enableRule {
		// 清手动停抑制（改条件值重存时 reset 不清 phase）、记
		// desired、立即评估，不必再手动开一次开关。
		f := d.features()
		d.mu.Lock()
		if f.phase[s.ID] == phaseSuppressed {
			delete(f.phase, s.ID)
		}
		delete(f.appSuppress, s.ID)
		// 清条件基线：改条件值重存时 condPrev 还是旧的满足，
		// 不清的话评估无翻转、保存即启用却不启动，要等条件
		// 翻转一轮才拉起。清掉后首评即按当前条件动作。
		delete(f.condPrev, s.ID)
		delete(f.condKnown, s.ID)
		delete(f.condFailKind, s.ID)
		delete(f.condCandidate, s.ID)
		delete(f.condCandCount, s.ID)
		delete(f.condCandAt, s.ID)
		d.mu.Unlock()
		d.markDesired(s.ID, true)
		d.condKick()
	}
	return result("已保存 "+s.Name, err)
}

// applyServiceFields 把请求里显式给出的字段写到旧服务上，未给出的
// 字段（调参、日志目录等）原样保留。App 每次发全量字段，所以 App
// 的添加/编辑流程不受影响。
func applyServiceFields(old *Service, s Service, present map[string]json.RawMessage) {
	set := func(key string, fn func()) {
		if _, ok := present[key]; ok {
			fn()
		}
	}
	set("name", func() { old.Name = s.Name })
	set("kind", func() { old.Kind = s.Kind })
	set("dir", func() { old.Dir = s.Dir })
	set("exe", func() { old.Exe = s.Exe })
	set("args", func() { old.Args = s.Args })
	set("start_cmd", func() { old.StartCmd = s.StartCmd })
	set("stop_cmd", func() { old.StopCmd = s.StopCmd })
	set("icon", func() { old.Icon = s.Icon })
	set("group", func() { old.Group = s.Group })
	set("port", func() { old.Port = s.Port })
	set("url", func() { old.URL = s.URL })
	set("match", func() { old.Match = s.Match })
	set("auto", func() { old.Auto = s.Auto })
	set("restart", func() { old.Restart = s.Restart })
	set("log", func() { old.Log = s.Log })
	set("max_restarts", func() { old.MaxRestarts = s.MaxRestarts })
	set("backoff_max_sec", func() { old.BackoffMaxSec = s.BackoffMaxSec })
	set("stable_sec", func() { old.StableSec = s.StableSec })
	set("stop_timeout_sec", func() { old.StopTimeoutSec = s.StopTimeoutSec })
	set("stop_signal", func() { old.StopSignal = s.StopSignal })
	set("start_delay_sec", func() { old.StartDelaySec = s.StartDelaySec })
	set("env", func() { old.Env = s.Env })
	set("log_dir", func() { old.LogDir = s.LogDir })
	set("app_package", func() { old.AppPackage = s.AppPackage })
	set("app_background", func() { old.AppBackground = s.AppBackground })
	set("app_bg_mode", func() { old.AppBgMode = s.AppBgMode })
	set("app_service_class", func() { old.AppServiceClass = s.AppServiceClass })
	set("health_kind", func() { old.HealthKind = s.HealthKind })
	set("health_target", func() { old.HealthTarget = s.HealthTarget })
	set("health_interval_sec", func() { old.HealthIntervalSec = s.HealthIntervalSec })
	set("health_fail_limit", func() { old.HealthFailLimit = s.HealthFailLimit })
	set("start_after_unlock", func() { old.StartAfterUnlock = s.StartAfterUnlock })
	set("depends_on", func() { old.DependsOn = s.DependsOn })
	set("cond_charging", func() { old.CondCharging = s.CondCharging })
	set("cond_wifi_ssid", func() { old.CondWifiSSID = s.CondWifiSSID })
	set("cond_time_start", func() { old.CondTimeStart = s.CondTimeStart })
	set("cond_time_end", func() { old.CondTimeEnd = s.CondTimeEnd })
	// log_dir 也走 svc.add 的 UPSERT（1.0.118 起 App 表单可填）：
	// logs.service 仍可改它，两条路都写同一个字段。
}

func (d *Daemon) cmdDelService(id string) Response {
	s, found := d.svcByID(id)
	if !found {
		return Response{Msg: "没有这个服务: " + id}
	}
	if m, err := d.stopSvc(id); err != nil {
		return result(m, err)
	}
	err := d.mutate(func(c *Config) error {
		out := c.Services[:0]
		for _, x := range c.Services {
			if x.ID != id {
				// 下级依赖指向已删服务的一并清掉并落盘：
				// 留着的话下级永远等一个不存在的依赖
				// （dependencyReady 对不存在依赖放行，但
				// 配置里残留、重建同 ID 又会被误认依赖）。
				if x.DependsOn == id {
					x.DependsOn = ""
				}
				out = append(out, x)
			}
		}
		c.Services = out
		return nil
	})
	d.mu.Lock()
	delete(d.procs, id)
	delete(d.desired, id)
	delete(d.rst, id)
	// 告警/退出记录/发现缓存也清掉：删了重建同 ID 服务不应继承旧的。
	delete(d.alerts, id)
	delete(d.exits, id)
	delete(d.discovered, id)
	// G-P1-1/G-P2-5：children 与 bootDone 对称清掉——不留的话，
	// 重启后停/删会按旧组首杀进程、开机延迟门会被绕过。
	// booting 同款清掉（在途拉起的标记不留）。
	delete(d.children, id)
	delete(d.bootDone, id)
	delete(d.booting, id)
	// 新功能标记与端口归属缓存一并清：不清的话重建同 ID 服务会
	// 继承旧 phase/探活计数，
	// 条件满足也不启动，或被旧 pending 残留复活。
	d.forgetServiceFeatureStateLocked(id)
	delete(d.portOwn, id)
	delete(d.pidsNeg, id)
	delete(d.removedSvc, id)
	d.mu.Unlock()
	d.saveState()
	// 依赖已清的下级等门复核立即跑，不等兜底。
	d.condKick()
	return result("已删除 "+s.Name+"（文件没有动）", err)
}

// cmdReorderServices 处理 svc.reorder：按给定的完整服务 ID 顺序重排
// 面板展示顺序（即 cfg.Services 的顺序）。列表可放在 r.Data（JSON 字
// 符串数组，供 App 走 IPC）或 r.Args（供 CLI 逐个传 ID）；Data 优先。
// 校验与重排都在 mutate 闭包里对配置副本做，失败时不写盘、不改内存。
func (d *Daemon) cmdReorderServices(r Request) Response {
	var ids []string
	if len(r.Data) > 0 {
		if err := json.Unmarshal(r.Data, &ids); err != nil {
			return Response{Msg: "参数格式错误"}
		}
	} else {
		ids = r.Args
	}
	if err := d.mutate(func(c *Config) error {
		return reorderServices(c, ids)
	}); err != nil {
		return Response{Msg: err.Error()}
	}
	return okMsg("已调整服务顺序")
}

// reorderServices 按 ids 的顺序重排 c.Services。ids 必须是当前服务
// ID 的精确全排列：空、重复、未知、缺失都拒绝，不做任何猜测补全。
func reorderServices(c *Config, ids []string) error {
	if len(ids) == 0 {
		return errors.New("服务顺序不能为空")
	}
	byID := make(map[string]Service, len(c.Services))
	for _, s := range c.Services {
		byID[s.ID] = s
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if seen[id] {
			return fmt.Errorf("服务顺序里有重复的服务: %s", id)
		}
		seen[id] = true
		if _, ok := byID[id]; !ok {
			return fmt.Errorf("没有这个服务: %s", id)
		}
	}
	if len(ids) != len(c.Services) {
		var missing []string
		for _, s := range c.Services {
			if !seen[s.ID] {
				missing = append(missing, s.ID)
			}
		}
		return fmt.Errorf("服务顺序缺了服务: %s", strings.Join(missing, ", "))
	}
	out := make([]Service, 0, len(ids))
	for _, id := range ids {
		out = append(out, byID[id])
	}
	c.Services = out
	return nil
}

func (d *Daemon) cmdHide(id string, hide bool) Response {
	s, found := d.svcByID(id)
	if !found {
		return Response{Msg: "没有这个服务: " + id}
	}
	if hide {
		// 与手动 stop 同款：先记抑制再停，堵住停止等待期间
		// 条件翻转把服务又拉起的窗口；隐藏后 featureTick 跳过
		// 该服务，恢复显示后抑制仍在，直到手动启动/改条件值重存。
		d.noteManualStop(id)
		if m, err := d.stopSvc(id); err != nil {
			return result(m, err)
		}
	}
	err := d.mutate(func(c *Config) error {
		if x := c.service(id); x != nil {
			x.Hidden = hide
			if hide {
				x.Auto = false
			}
		}
		return nil
	})
	if hide {
		return result("已从面板移除 "+s.Name+"（文件没有动，可恢复）", err)
	}
	return result("已恢复 "+s.Name+"（开机自启默认关闭）", err)
}

func (d *Daemon) cmdAuto(id string, on bool) Response {
	err := d.mutate(func(c *Config) error {
		x := c.service(id)
		if x == nil {
			return fmt.Errorf("没有这个服务: %s", id)
		}
		x.Auto = on
		return nil
	})
	if on {
		return result("已设为开机自启: "+id, err)
	}
	return result("已设为开机不自启: "+id, err)
}

func hasControlRune(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f })
}

// checkStringList 限条数与单条长度。
func checkStringList(label string, list []string, maxItems, maxLen int) error {
	if len(list) > maxItems {
		return fmt.Errorf("%s条数太多（不超过 %d 条）", label, maxItems)
	}
	for _, s := range list {
		if len([]rune(s)) > maxLen {
			return fmt.Errorf("%s单条太长（不超过 %d 个字符）", label, maxLen)
		}
	}
	return nil
}

func validTune(t Tune) error {
	// 只校验非 nil 字段：nil 是“没给”，不是 0。
	if t.MaxRestarts != nil && (*t.MaxRestarts < -1 || *t.MaxRestarts > 1000) {
		return errors.New("最大重启次数只能是 -1（不限）或 0-1000（0 表示默认 8 次）")
	}
	if t.BackoffMaxSec != nil && (*t.BackoffMaxSec < 0 || *t.BackoffMaxSec > 3600) {
		return errors.New("退避上限只能是 0-3600 秒（0 表示默认 60 秒）")
	}
	if t.StableSec != nil && (*t.StableSec < 0 || *t.StableSec > 3600) {
		return errors.New("稳定判定只能是 0-3600 秒（0 表示默认 30 秒）")
	}
	if t.StopTimeoutSec != nil && (*t.StopTimeoutSec < 0 || *t.StopTimeoutSec > 300) {
		return errors.New("停止等待只能是 0-300 秒（0 表示默认 5 秒）")
	}
	if t.StartDelaySec != nil && (*t.StartDelaySec < 0 || *t.StartDelaySec > 600) {
		return errors.New("开机延迟只能是 0-600 秒")
	}
	if t.StopSignal != nil {
		switch strings.ToUpper(*t.StopSignal) {
		case "", "TERM", "INT", "HUP", "QUIT":
		default:
			return errors.New("停止信号只能是 TERM、INT、HUP、QUIT")
		}
	}
	if t.Env != nil {
		for _, e := range *t.Env {
			if err := checkEnvEntry(e); err != nil {
				return err
			}
		}
	}
	return nil
}

// checkEnvEntry 是环境变量 KEY=VALUE 的同一段校验，svc.add 与
// svc.tune 共用：没 "="、键为空、键里带空白都拒绝。
func checkEnvEntry(e string) error {
	k, _, ok := strings.Cut(e, "=")
	if !ok || k == "" || strings.ContainsAny(k, " \t") {
		return fmt.Errorf("环境变量要写成 KEY=VALUE: %q", e)
	}
	return nil
}

func (d *Daemon) cmdTune(r Request) Response {
	id := d.arg(r, 0)
	var t Tune
	if err := json.Unmarshal(r.Data, &t); err != nil {
		return Response{Msg: "参数格式错误"}
	}
	if err := validTune(t); err != nil {
		return Response{Msg: err.Error()}
	}
	found := false
	previous, existed := d.svcByID(id)
	if !existed {
		return Response{Msg: "没有这个服务: " + id}
	}
	err := d.mutate(func(c *Config) error {
		s := c.service(id)
		if s == nil {
			return nil
		}
		found = true
		// 只应用非 nil 字段：缺字段的 JSON 不再把其余项重置为默认。
		if t.Restart != nil {
			s.Restart = *t.Restart
		}
		if t.MaxRestarts != nil {
			s.MaxRestarts = *t.MaxRestarts
		}
		if t.BackoffMaxSec != nil {
			s.BackoffMaxSec = *t.BackoffMaxSec
		}
		if t.StableSec != nil {
			s.StableSec = *t.StableSec
		}
		if t.StopTimeoutSec != nil {
			s.StopTimeoutSec = *t.StopTimeoutSec
		}
		if t.StopSignal != nil {
			s.StopSignal = strings.ToUpper(*t.StopSignal)
		}
		if t.StartDelaySec != nil {
			s.StartDelaySec = *t.StartDelaySec
		}
		if t.Env != nil {
			s.Env = *t.Env
		}
		return nil
	})
	if err != nil {
		return Response{Msg: err.Error()}
	}
	if !found {
		return Response{Msg: "没有这个服务: " + id}
	}
	// Enabling the guard on an already running service also repairs stale run
	// intent without implicitly starting a manually stopped service.
	runningNow := false
	if current, ok := d.svcByID(id); ok {
		runningNow = len(d.pidsOf(current)) > 0
	}
	// 没给 Restart 时按旧值算：局部更新不应改变守护开关的语义。
	effectiveRestart := previous.Restart
	if t.Restart != nil {
		effectiveRestart = *t.Restart
	}
	// 只改 desired/rst 的这几行持 opMu：mutate（fsync 写盘）与 pidsOf
	//（app 全机扫描）不再堵住 start/stop。
	d.opMu.Lock()
	d.mu.Lock()
	if effectiveRestart && runningNow {
		d.desired[id] = true
	}
	if !effectiveRestart || !previous.Restart {
		delete(d.rst, id)
		if !effectiveRestart {
			delete(d.alerts, id)
		}
	} else if ri := d.rst[id]; ri != nil {
		current := d.cfg.service(id)
		if ri.GaveUp && ri.Count < current.maxRestarts() {
			ri.GaveUp = false
			ri.Pending = true
			ri.NextTry = time.Now()
			delete(d.alerts, id)
		}
		if limit := time.Now().Add(current.backoffMax()); ri.NextTry.After(limit) {
			ri.NextTry = limit
		}
	}
	d.supReq = true
	d.mu.Unlock()
	d.opMu.Unlock()
	d.saveState()
	d.kick()
	return okMsg("守护设置已保存并生效；环境变量在服务下次启动时生效")
}

func (d *Daemon) cmdCheckEvery(r Request) Response {
	arg := d.arg(r, 0)
	if arg == "" {
		return okMsg(fmt.Sprintf("后台检查间隔 %d 秒", int(d.checkInterval().Seconds())))
	}
	n, err := strconv.Atoi(arg)
	if err != nil || n < 10 || n > 3600 {
		return Response{Msg: "后台检查间隔只能是 10-3600 秒"}
	}
	merr := d.mutate(func(c *Config) error {
		c.CheckSec = n
		return nil
	})
	d.kick()
	return result(fmt.Sprintf("后台检查间隔已设为 %d 秒（任务仍然是到点就执行，这只是兜底校对的最长间隔）", n), merr)
}

// cmdCondCheckEvery 旧条件检查间隔命令（兼容保留）：1.0.201
// 事件驱动后条件评估由环境事件触发、固定兜底节奏，不再可调；
// 旧客户端发来只回说明，不写配置。
func (d *Daemon) cmdCondCheckEvery(r Request) Response {
	return okMsg("条件评估已改事件触发，不再设置检查间隔")
}

// envLoopExited 环境事件某一路 loop 退出（非主动 close）时
// 清对应 env 标志、记一行日志并唤醒主循环：标志不清的话
// condFallbackLocked 还按事件驱动给 5 分钟兜底，那类条件
// 实际已无事件源、翻转要等 5 分钟才被发现。清掉后兜底
// 降级为 15 秒评估生效。
func (d *Daemon) envLoopExited(kind string) {
	d.mu.Lock()
	changed := false
	switch kind {
	case "wifi":
		changed = d.envWifiOn
		d.envWifiOn = false
	case "charge":
		changed = d.envChargeOn
		d.envChargeOn = false
	case "unlock":
		changed = d.envUnlockOn
		d.envUnlockOn = false
	}
	d.mu.Unlock()
	if changed {
		d.lg.Printf("环境事件监听 %s 已退出，该类条件沿用兜底评估", kind)
	}
	d.condKick()
}

// rebuildUninstallWatcher 复核不通过后重建卸载看门：旧
// watcher 发信号后 loop 已退出，关掉换新的继续盯父目录。
func (d *Daemon) rebuildUninstallWatcher() error {
	d.mu.Lock()
	old := d.uninstallWatcher
	d.uninstallWatcher = nil
	d.mu.Unlock()
	if old != nil {
		old.Close()
	}
	w, err := newUninstallWatcher(uninstallAppDataParentDir, d.uninstallCh)
	if err != nil {
		return err
	}
	d.mu.Lock()
	d.uninstallWatcher = w
	d.mu.Unlock()
	return nil
}

// mainLoop 是 runMainLoop 的外壳：panic 后带退避重进，不让一次偶发
// panic（如 /proc 解析越界）把监督与调度静默全停；退避从 1 秒指数
// 涨到 30 秒封顶，避免热循环。ctx 取消时正常退出，不再重进。
func (d *Daemon) mainLoop(ctx context.Context) {
	backoff := time.Second
	for {
		func() {
			defer func() {
				if r := recover(); r != nil {
					d.lg.Printf("主循环 panic（已恢复，%s 后重进）: %v", backoff, r)
				}
			}()
			d.runMainLoop(ctx)
		}()
		if ctx.Err() != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < 30*time.Second {
			backoff *= 2
			if backoff > 30*time.Second {
				backoff = 30 * time.Second
			}
		}
	}
}

// Follow the original event-driven scheduler: Wait exits, pidfd notifications,
// restart deadlines and task deadlines wake a single loop. No one-second scan.
func (d *Daemon) runMainLoop(ctx context.Context) {
	events, err := newProcessEvents(d.requestSupervision)
	d.mu.Lock()
	d.events = events
	d.mu.Unlock()
	defer func() { d.mu.Lock(); d.events = nil; d.mu.Unlock() }()
	if err != nil {
		d.lg.Printf("退出事件监听不可用，沿用检查间隔兜底: %v", err)
	} else {
		defer events.close()
	}
	// 环境事件源按类记录；主循环 panic 重进时先清上一轮标记，
	// 本轮建不起来就不能再按事件驱动拉长兜底。
	d.mu.Lock()
	d.envWifiOn, d.envChargeOn, d.envUnlockOn = false, false, false
	d.mu.Unlock()
	envEv, envErr := newEnvEvents(d.envKick, d.envLoopExited)
	if envErr != nil {
		d.lg.Printf("环境事件监听不可用，条件沿用兜底评估: %v", envErr)
	} else {
		defer func() {
			envEv.close()
			d.mu.Lock()
			d.envWifiOn, d.envChargeOn, d.envUnlockOn = false, false, false
			d.mu.Unlock()
		}()
		d.mu.Lock()
		d.envWifiOn, d.envChargeOn, d.envUnlockOn = envEv.flags()
		d.mu.Unlock()
		if len(envEv.failed) > 0 {
			d.lg.Printf("环境事件监听部分不可用（%s），缺失类条件沿用兜底评估", envEv.describe())
		}
	}
	alarm, alarmErr := newWakeAlarm(d.onWakeAlarm)
	if alarmErr != nil {
		d.lg.Printf("定时任务在息屏时可能延迟到下次亮屏: %v", alarmErr)
		d.setAlarmDead(true)
	}
	// 闹钟的 close 由这里统一管：重建时旧闹钟（已死）先 close 掉再换
	// 新，避免 defer 只关最初那一个、重建的闹钟泄漏 fd。
	defer func() {
		if alarm != nil {
			alarm.close()
		}
	}()
	// tryRebuildAlarm 重建唤醒闹钟：成功返回新闹钟并清掉已死标记；
	// 失败返回 nil、记一笔、留给主循环 60 秒后重试（A7-P2-29）。
	tryRebuildAlarm := func() *wakeAlarm {
		na, aerr := newWakeAlarm(d.onWakeAlarm)
		if aerr != nil {
			d.lg.Printf("唤醒闹钟重建失败，息屏任务到点不再唤醒: %v", aerr)
			d.setAlarmDead(true)
			return nil
		}
		d.setAlarmDead(false)
		return na
	}
	// 闹钟死后/创建失败后每 60 秒重试一次重建。
	var alarmRetryAt time.Time
	if alarm == nil {
		alarmRetryAt = time.Now().Add(time.Minute)
	}
	nextSup := time.Now()
	for {
		now := time.Now()
		if alarm == nil && !alarmRetryAt.IsZero() && !now.Before(alarmRetryAt) {
			if alarm = tryRebuildAlarm(); alarm != nil {
				alarmRetryAt = time.Time{}
			} else {
				alarmRetryAt = now.Add(time.Minute)
			}
		}
		d.mu.Lock()
		req := d.supReq
		d.supReq = false
		d.mu.Unlock()
		if req || !now.Before(nextSup) {
			retry := d.superviseOnce()
			d.refreshProcessEvents(events)
			nextSup = d.nextSupervision(retry)
		}
		d.featureTick(now)
		next, taskNext := d.schedStep(now)
		if alarm != nil {
			// Wake the device for the next task only. Supervision and
			// restart retries deliberately stay off the alarm: the
			// services they watch are frozen while suspended anyway.
			// 布防失败要记一次（只在报错变化时记），不能悄悄吞掉：
			// 否则任务到点不唤醒、无从排查。
			var armErr error
			if taskNext.IsZero() {
				armErr = alarm.arm(0)
			} else {
				armErr = alarm.arm(time.Until(taskNext))
			}
			if armErr != nil {
				msg := armErr.Error()
				d.mu.Lock()
				changed := d.alarmErrLast != msg
				d.alarmErrLast = msg
				d.mu.Unlock()
				if changed {
					d.lg.Printf("唤醒闹钟布防失败: %v", armErr)
				}
			} else {
				d.mu.Lock()
				d.alarmErrLast = ""
				d.mu.Unlock()
			}
		}
		if nextSup.Before(next) {
			next = nextSup
		}
		// 新功能（探活/条件/等门）需要更勤的醒来节奏时缩短等待；
		// 定时器不拿唤醒锁，息屏挂起时自然停，不新增唤醒。
		if fw := d.nextFeatureWait(); fw > 0 {
			if ft := now.Add(fw); ft.Before(next) {
				next = ft
			}
		}
		wait := time.Until(next)
		if wait < 200*time.Millisecond {
			wait = 200 * time.Millisecond
		}
		// 闹钟 loop 退出时 done 关闭：nil 通道在 select 里永久阻塞，
		// 没有闹钟时这一路自然不触发。
		var alarmDone <-chan struct{}
		if alarm != nil {
			alarmDone = alarm.done
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-d.uninstallCh:
			timer.Stop()
			// 信号只是提示，清理前复核：DE 与 CE 数据目录都在
			// （如开机未解锁的瞬时状态）就不清理，继续监督。
			if !isAppDataDirGone() {
				// 复核不通过：旧 watcher 已因发信号退出
				// loop，不重建的话之后真卸载再无信号。
				d.lg.Printf("卸载看门信号复核未通过（App 数据目录还在），重建看门")
				if err := d.rebuildUninstallWatcher(); err != nil {
					d.lg.Printf("卸载看门重建失败（App 卸载后需手动清理）: %v", err)
					continue
				}
				if !isAppDataDirGone() {
					continue
				}
				// 重建窗口里真卸载了：落到下面清理。
			}
			// App 已卸载：清理在主循环里同步做（与 superviseOnce
			// 同一个 goroutine，不和监督抢跑；不新增唤醒、不改
			// 监督间隔）；清完取消 ctx、退出。清理本身会压住
			// saveState，runDaemon 尾部不再写状态。
			d.performUninstallCleanup("watch")
			if d.quit != nil {
				d.quit()
			}
			return
		case <-d.wake:
			timer.Stop()
		case <-timer.C:
		case <-alarmDone:
			timer.Stop()
			if ctx.Err() != nil {
				return
			}
			// 闹钟循环已死（连续 5 次等待失败退出）：立即重建，
			// 恢复息屏唤醒；重建失败则 60 秒后重试，期间 report()
			// 里暴露已死状态（A7-P2-29）。
			alarm.close()
			alarm = nil
			d.setAlarmDead(true)
			if alarm = tryRebuildAlarm(); alarm == nil {
				alarmRetryAt = time.Now().Add(time.Minute)
			}
		}
	}
}

// setAlarmDead 记录唤醒闹钟是否已死，供 report() 暴露（A7-P2-29）。
func (d *Daemon) setAlarmDead(dead bool) {
	d.mu.Lock()
	d.alarmDead = dead
	d.mu.Unlock()
}

// portOwnEntry 是端口归属缓存的一项：上次认领时该服务的进程号集合
// （无序比较）与该端口的归属结论。进程号集合与端口都没变，归属结论
// 就不会变（端口只能由当时持有它的进程继续持有，换进程才可能易主），
// 报告时直接用缓存，不扫 fd；只有没缓存、换了端口或进程号变了才重扫。
type portOwnEntry struct {
	port      int
	pids      []int // 展开后的进程号集合（servicePIDsFrom 的结果）
	held      bool  // 上次认领时，该端口的 LISTEN socket 是否由 pids 里的进程持有
	anyListen bool  // 上次认领时，/proc/net 是否显示该端口有 LISTEN socket
}

// samePIDSet 比较两组进程号是否相同（无序、多重集）。
func samePIDSet(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	n := make(map[int]int, len(a))
	for _, x := range a {
		n[x]++
	}
	for _, x := range b {
		if n[x] == 0 {
			return false
		}
		n[x]--
	}
	return true
}

// cachedPortUp 用归属缓存判定端口是否“为该服务而通”。命中时返回
// (结论, true)，不扫 fd；没命中返回 (false, false)，调用方负责扫一次
// 再定。/proc/net 里看不到 LISTEN（监听者在别的网络命名空间）时回落
// 到拨号。
func (d *Daemon) cachedPortUp(s Service, expanded []int) (bool, bool) {
	d.mu.Lock()
	e, ok := d.portOwn[s.ID]
	d.mu.Unlock()
	if !ok || e.port != s.Port || !samePIDSet(e.pids, expanded) {
		return false, false
	}
	if e.anyListen {
		return e.held, true
	}
	return portUp(s.Port), true
}

// attributePort 用一次扫描的结果给服务定归属并写缓存。r 是
// scanPortHolders 对该端口的结果（G-P1-2）。
func (d *Daemon) attributePort(s Service, expanded []int, r portHoldersResult) bool {
	held := false
	if r.anyListen {
		set := make(map[int]bool, len(expanded))
		for _, p := range expanded {
			set[p] = true
		}
		for _, h := range r.holders {
			if set[h] {
				held = true
				break
			}
		}
	}
	d.mu.Lock()
	if d.portOwn == nil {
		d.portOwn = map[string]portOwnEntry{}
	}
	d.portOwn[s.ID] = portOwnEntry{port: s.Port, pids: append([]int(nil), expanded...), held: held, anyListen: r.anyListen}
	d.mu.Unlock()
	if r.anyListen {
		return held
	}
	return portUp(s.Port)
}

func (d *Daemon) report() Report {
	cfg := d.snapshot()
	rep := Report{Version: version, StorageLayout: cfg.StorageLayout, RuntimeDir: filepath.Dir(d.paths.StateFile()), StorageDir: cfg.StorageDir, ConfigPath: d.paths.ConfigFile(), Root: d.paths.Root, LogDir: cfg.LogDir, LogRoot: effectiveLogRoot(d.paths, cfg), CheckSec: int(cfg.checkEvery().Seconds()), CondCheckSec: int(condFallbackEvery.Seconds())}
	// 守护进程自身的 PID 与常驻内存（1.0.73 起，顶栏副标题要显示它；读不到就留 0）。
	rep.DaemonPid = os.Getpid()
	if rss, ok := readProcRSS(os.Getpid()); ok {
		rep.DaemonMemKB = rss
	}
	// ids 与文案一次持锁取完：两段加锁中间被删会追加空字符串。
	d.mu.Lock()
	rep.AlarmDead = d.alarmDead
	rep.LogCleanupEnabled = cfg.LogCleanupEnabled
	rep.LogCleanupDays = cfg.LogCleanupDays
	rep.LastLogCleanup = d.lastLogCleanupUnix
	ids := make([]string, 0, len(d.alerts))
	for id := range d.alerts {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		rep.Alerts = append(rep.Alerts, d.alerts[id])
	}
	d.mu.Unlock()
	// 组展开每份报告只算一次（G-P2-6/O-1）：各服务的 pidsOf 与
	// servicePIDsFrom 共用这份按 PID 记忆化的 pidsInGroup 结果。
	groups := groupCache{}
	// 包名扫描每份报告只扫一次：全部应用服务共用一份快照，
	// 不再每个应用服务（及依赖判定）各全扫一遍 /proc。
	var appPkgs []string
	for _, s := range cfg.Services {
		if s.Kind == "app" {
			if pkg := appPkgOf(s); pkg != "" {
				appPkgs = append(appPkgs, pkg)
			}
		}
	}
	appFound := scanAppPackages(appPkgs)
	// 待（重）认领端口的服务：下标 + 服务 + 展开后的进程号集合。
	// 循环里只做缓存命中判定，缺失的统一记下来、循环外一次扫完再填，
	// 不再一个端口扫一次（2.1.33）。
	type pendingPort struct {
		idx      int
		svc      Service
		expanded []int
	}
	var pending []pendingPort
	for _, s := range cfg.Services {
		st := SvcStatus{
			ID: s.ID, Name: s.Name, Kind: s.Kind, Dir: s.Dir, Exe: s.Exe, Args: quoteArgs(s.Args),
			StartCmd: s.StartCmd, StopCmd: s.StopCmd, Icon: s.Icon, Group: s.Group,
			LogDir: s.LogDir, LogPath: serviceLogPath(d.paths, cfg, s),
			URL: s.URL, Match: s.Match,
			Port: s.Port, Auto: s.Auto, Hidden: s.Hidden, Restart: s.Restart, Log: s.Log,
			MaxRestarts: s.MaxRestarts, BackoffMaxSec: s.BackoffMaxSec, StableSec: s.StableSec, StopTimeoutSec: s.StopTimeoutSec,
			StopSignal: s.StopSignal, StartDelaySec: s.StartDelaySec, Env: s.Env,
			AppPackage: s.AppPackage, AppBackground: s.AppBackground, AppBgMode: s.AppBgMode, AppServiceClass: s.AppServiceClass,
			HealthKind: s.HealthKind, HealthTarget: s.HealthTarget,
			HealthIntervalSec: s.HealthIntervalSec, HealthFailLimit: s.HealthFailLimit,
			StartAfterUnlock: s.StartAfterUnlock, DependsOn: s.DependsOn,
			CondCharging: s.CondCharging, CondWifiSSID: s.CondWifiSSID,
			CondTimeStart: s.CondTimeStart, CondTimeEnd: s.CondTimeEnd, CondDisabled: s.CondDisabled,
		}
		pids := d.pidsOfWithApp(s, groups, appFound)
		st.Running = len(pids) > 0
		st.Waiting = d.waitingReasonWithApp(s, st.Running, appFound)
		st.PIDs = pids
		if st.Running {
			// app 多进程时 pids 顺序是 /proc 遍历顺序：取多个 PID 里
			// 最大的运行时长（最早启动的进程），免得显示跳变。
			var up time.Duration
			for _, pid := range pids {
				if u := procUptime(pid); u > up {
					up = u
				}
			}
			st.Uptime = int64(up.Seconds())
			// 展开后的进程集合（组内子进程也算）同时用于内存统计
			// 与端口归属：监听子进程是组里的一员，端口才算自己的。
			expanded := d.servicePIDsFrom(s, pids, groups)
			if s.Port > 0 {
				if up, ok := d.cachedPortUp(s, expanded); ok {
					st.PortUp = up
				} else {
					// 没缓存或进程号变了：先记下来，循环外一次扫完再填。
					pending = append(pending, pendingPort{idx: len(rep.Services), svc: s, expanded: expanded})
				}
			}
			st.MemKB = d.memFor(s, expanded)
		}
		d.mu.Lock()
		st.Desired = d.desired[s.ID]
		if ri := d.rst[s.ID]; ri != nil {
			st.Restarts = ri.Count
			st.GaveUp = ri.GaveUp
			st.Restarting = ri.Starting
			if ri.Pending && !ri.NextTry.IsZero() {
				st.NextRetry = ri.NextTry.Unix()
			}
		}
		// 上次退出原因：reap() 对所有 kind 都记，app 也不例外
		//（G-P2-3，旧的 kind != "app" 守卫没有注释、直接去掉）。
		st.LastExit = d.exits[s.ID]
		events := d.events
		child, ownChild := d.children[s.ID]
		pi, tracked := d.procs[s.ID]
		d.mu.Unlock()
		if !s.Restart {
			st.GuardMode = "未启用"
		} else if st.Running {
			if ownChild && tracked && sameProcess(child, pi) {
				st.GuardMode = "退出通知（Wait）"
			} else if events != nil {
				st.GuardMode = events.mode(s.ID, int(cfg.checkEvery().Seconds()))
			} else {
				st.GuardMode = fmt.Sprintf("间隔兜底（%d 秒）", int(cfg.checkEvery().Seconds()))
			}
		} else {
			st.GuardMode = "待启动"
		}
		rep.Services = append(rep.Services, st)
	}
	// 一次 fd 扫描，分发给本份报告里所有待（重）认领的服务。
	if len(pending) > 0 {
		ports := make([]int, 0, len(pending))
		for _, p := range pending {
			ports = append(ports, p.svc.Port)
		}
		results := scanPortHolders(ports)
		for _, p := range pending {
			rep.Services[p.idx].PortUp = d.attributePort(p.svc, p.expanded, results[p.svc.Port])
		}
	}
	for _, t := range cfg.Tasks {
		rep.Tasks = append(rep.Tasks, d.taskStatus(t))
	}
	return rep
}
