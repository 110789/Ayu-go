package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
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
	cfgMu              sync.Mutex    // 配置串行锁：mutate/reload/import 互斥，锁顺序 cfgMu → mu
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
	d.cfgMu.Lock()
	defer d.cfgMu.Unlock()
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
