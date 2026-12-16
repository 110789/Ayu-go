package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type Paths struct {
	Root string
}

func loadPaths() Paths {
	return Paths{Root: os.Getenv("AYU_ROOT")}
}

func (p Paths) ConfDir() string    { return filepath.Join(p.Root, "配置") }
func (p Paths) RunDir() string     { return filepath.Join(p.Root, "运行状态") }
func (p Paths) BootLogDir() string { return filepath.Join(p.Root, "开机") }
func (p Paths) TaskLogDir() string { return filepath.Join(p.Root, "定时任务") }
func (p Paths) ProgLogDir() string { return filepath.Join(p.Root, "自定义程序") }
func (p Paths) StorageLocatorFile() string {
	legacy := filepath.Join(p.Root, "storage.json")
	if _, err := os.Lstat(legacy); err == nil {
		return legacy
	}
	return filepath.Join(p.Root, "运行状态", "storage.json")
}
func (p Paths) ConfigFileStrict() (string, error) {
	storage, err := p.StorageDirStrict()
	if err != nil {
		return "", err
	}
	if storage != "" {
		loc, err := p.readStorageLocator()
		if err != nil {
			return "", err
		}
		return storageConfigPath(storage, loc.Layout), nil
	}
	return filepath.Join(p.ConfDir(), "ayu.json"), nil
}

// ConfigFile is retained for path display and compatibility; file I/O must use ConfigFileStrict.
func (p Paths) ConfigFile() string {
	path, err := p.ConfigFileStrict()
	if err != nil {
		return filepath.Join(p.ConfDir(), "ayu.json")
	}
	return path
}
func (p Paths) StateFile() string {
	loc, err := p.readStorageLocator()
	if err == nil && loc.Layout == categorizedLayout {
		return filepath.Join(loc.StorageDir, "运行状态", "state.json")
	}
	return filepath.Join(p.RunDir(), "state.json")
}
func (p Paths) LegacySock() string { return filepath.Join(p.RunDir(), "ayu.sock") }

func (p Paths) Sock() string {
	root := p.Root
	if abs, err := filepath.Abs(root); err == nil {
		root = abs
	}
	root = canonicalRoot(root)
	sum := sha256.Sum256([]byte(fmt.Sprintf("%d:%s", os.Geteuid(), root)))
	return "@ayu-" + hex.EncodeToString(sum[:6])
}
func (p Paths) LockFile() string { return filepath.Join(p.RunDir(), "ayud.lock") }

func (p Paths) ensure() error {
	if p.Root == "" || !filepath.IsAbs(p.Root) {
		return fmt.Errorf("请先显式选择配置与日志共同存放的绝对目录")
	}
	// "/" 与只有一级的目录不接受：根目录可写时守护进程会在 / 写
	// ayu.json、日志与运行状态；配置目录至少要两级（与 Java 侧
	// saveDir 同一规则）。
	depth := 0
	for _, part := range strings.Split(filepath.Clean(p.Root), string(filepath.Separator)) {
		if part != "" {
			depth++
		}
	}
	if depth < 2 {
		return fmt.Errorf("配置目录至少要两级，比如 /data/user_de/0/com.ayugo.manager/Ayu-go-app")
	}
	storage, err := p.StorageDirStrict()
	if err != nil {
		return err
	}
	dirs := []string{p.Root, p.RunDir()}
	if storage == "" {
		dirs = append(dirs, p.ConfDir(), p.BootLogDir(), p.TaskLogDir(), p.ProgLogDir())
	}
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return fmt.Errorf("创建目录失败 %s: %w", d, err)
		}
	}
	return nil
}

type Service struct {
	ID   string   `json:"id"`
	Name string   `json:"name"`
	Kind string   `json:"kind"`
	Dir  string   `json:"dir,omitempty"`
	Exe  string   `json:"exe"`
	Args []string `json:"args,omitempty"`
	// StartCmd/StopCmd 为空时走上面的 Exe/Args；填了则启动/停止都改走这条 shell 命令。
	StartCmd string `json:"start_cmd,omitempty"`
	StopCmd  string `json:"stop_cmd,omitempty"`
	// Icon 是服务在 App 里显示的图标名（1.0.74 起，1.0.76 扩到 37 个内置图标）：""=自动按名字推断，
	// "none"=不显示图标只留圆点，其余是内置图标名或 "letter"（首字母）。
	Icon string `json:"icon,omitempty"`
	// Group 是服务页分组名（1.0.205）：只为界面分组显示，守护进程透传不读。
	Group   string `json:"group,omitempty"`
	Port    int    `json:"port,omitempty"`
	URL     string `json:"url,omitempty"`
	Match   string `json:"match,omitempty"`
	Hidden  bool   `json:"hidden,omitempty"`
	Auto    bool   `json:"auto"`
	Restart bool   `json:"restart"`
	Log     bool   `json:"log"`
	LogDir  string `json:"log_dir,omitempty"`

	MaxRestarts    int      `json:"max_restarts,omitempty"`
	BackoffMaxSec  int      `json:"backoff_max_sec,omitempty"`
	StableSec      int      `json:"stable_sec,omitempty"`
	StopTimeoutSec int      `json:"stop_timeout_sec,omitempty"`
	StopSignal     string   `json:"stop_signal,omitempty"`
	StartDelaySec  int      `json:"start_delay_sec,omitempty"`
	Env            []string `json:"env,omitempty"`

	// 1.0.182 新增（全部 omitempty，旧配置读进来行为不变）：
	// AppPackage/AppBackground 是应用模板选中的应用包名与后台启动开关，
	// 只为表单回填，守护进程不读它启动（启动走 StartCmd）。
	AppPackage    string `json:"app_package,omitempty"`
	AppBackground bool   `json:"app_background,omitempty"`
	// AppBgMode 后台启动模式："" / "home"=打开后回桌面，
	// "service"=服务入口不弹界面；AppServiceClass 服务类名。
	AppBgMode       string `json:"app_bg_mode,omitempty"`
	AppServiceClass string `json:"app_service_class,omitempty"`
	// 健康探活：HealthKind ""=关、"port"=本机 TCP、"url"=HTTP GET；
	// HealthTarget 端口探活填端口号、网址探活填完整 URL；
	// 间隔与连续失败次数全部由用户填，0 时按默认 60 秒 / 3 次。
	HealthKind        string `json:"health_kind,omitempty"`
	HealthTarget      string `json:"health_target,omitempty"`
	HealthIntervalSec int    `json:"health_interval_sec,omitempty"`
	HealthFailLimit   int    `json:"health_fail_limit,omitempty"`
	// StartAfterUnlock：开机未解锁时先等，解锁后再自动拉起。
	StartAfterUnlock bool `json:"start_after_unlock,omitempty"`
	// DependsOn：依赖的服务 ID（""=不依赖）。等它运行中且探活通过
	//（若配了探活）才启动自己；只管启动顺序，不连带停止。
	DependsOn string `json:"depends_on,omitempty"`
	// 条件运行（多项同时填时全部满足才运行）：
	// CondCharging 充电时运行；CondWifiSSID 连上该 WiFi 时运行；
	// CondTimeStart/CondTimeEnd 定时运行 HH:MM，起>止表示跨天。
	CondCharging  bool   `json:"cond_charging,omitempty"`
	CondWifiSSID  string `json:"cond_wifi_ssid,omitempty"`
	CondTimeStart string `json:"cond_time_start,omitempty"`
	CondTimeEnd   string `json:"cond_time_end,omitempty"`
	// CondDisabled：用户手动关开关禁用条件规则（1.0.200）。
	// 设了条件即启用规则，保存即生效、冷启动条件满足自动启动；
	// 只有手动关开关才置 true，手动开/重新保存条件清掉。
	CondDisabled bool `json:"cond_disabled,omitempty"`
}

// validIcon 校验服务/任务图标名（1.0.74 起，1.0.76 扩到 37 个内置图标，1.0.130
// 再扩 59 个）：""=自动，"none"=无图标，其余只能是 App 内置的图标名或 "letter"（首字母）。
func validIcon(icon string) bool {
	switch icon {
	case "", "none", "letter",
		"globe", "wifi", "signal", "link", "shield", "server", "cloud", "radar", "key", "lock",
		"db", "folder", "drive", "archive", "dl", "upload",
		"chat", "mail", "bell", "phone",
		"music", "play", "image", "mic", "headphones",
		"term", "gear", "slider", "wrench", "chip", "battery", "clock",
		"spark", "robot", "star", "bookmark", "home",
		// 1.0.130 新增 59 个：五大官方 logo 类 + 代理/去广告/脚本/媒体/设备/生活类。
		"singbox", "mihomo", "adguard", "substore", "magpie",
		"tunnel", "proxy", "shieldglobe", "vpn", "dns", "globearrow",
		"block", "megablock", "shieldblock", "filter", "purify", "eyeoff",
		"code", "scroll", "gearplay", "scriptdoc", "termplay", "fingerprint", "satellite",
		"film", "tv", "podcast", "camera", "game", "dice", "trophy",
		"bulb", "thermostat", "smartlock", "heart", "run",
		"wallet", "card", "chart", "coin",
		"map", "compass", "plane", "car", "calc", "hammer", "brush", "bug",
		"note", "book", "doc", "sun", "rain", "snow",
		"user", "share", "cart", "gift", "tag":
		return true
	}
	return false
}

type Task struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Trigger    string `json:"trigger"`
	Dir        string `json:"dir,omitempty"`
	Cmd        string `json:"cmd"`
	TimeoutSec int    `json:"timeout_sec"`
	Enabled    bool   `json:"enabled"`
	// Icon 是任务在 App 里显示的图标名（1.0.130 起，与 Service.Icon 同语义）：
	// ""=自动按名字推断，"none"=不显示图标只留圆点，其余是内置图标名或 "letter"（首字母）。
	Icon string `json:"icon,omitempty"`
	// CreatedUnix 是任务创建时间（秒）：every@ 从未跑过时用它当
	// 计时锚点，而不是守护进程启动时间 d.boot，否则守护进程一重启
	// 就从零重新计时、永远等不满间隔。
	CreatedUnix int64 `json:"created_unix,omitempty"`
	// 1.0.182 执行条件（全部 omitempty，旧任务行为不变）：
	// 到点时条件不满足按 CondMiss 处理："wait"（默认）等条件满足
	// 补跑、"skip" 跳过本次。NotifyFailOff/WakeOff 是反向开关，
	// 旧任务没写时保持原来的发通知/息屏唤醒行为。
	CondCharging  bool   `json:"cond_charging,omitempty"`
	CondWifiSSID  string `json:"cond_wifi_ssid,omitempty"`
	CondUnlock    bool   `json:"cond_unlock,omitempty"`
	CondMiss      string `json:"cond_miss,omitempty"`
	NotifyFailOff bool   `json:"notify_fail_off,omitempty"`
	WakeOff       bool   `json:"wake_off,omitempty"`
}

type Config struct {
	StorageLayout string `json:"storage_layout,omitempty"`
	StorageDir    string `json:"storage_dir,omitempty"`
	LogDir        string `json:"log_dir,omitempty"`
	Version       int    `json:"version"`
	CheckSec      int    `json:"check_sec"`
	// CondCheckSec 旧条件检查间隔（1.0.182-1.0.200）：1.0.201
	// 事件驱动后不再作为评估节奏/驻留参数，仅保留字段兼容
	// 旧配置与导入导出，读到什么值都忽略。
	CondCheckSec int       `json:"cond_check_sec,omitempty"`
	Services     []Service `json:"services"`
	Tasks        []Task    `json:"tasks"`
	// LogCleanupEnabled / LogCleanupDays 是日志自动清理设定（1.0.144 起）：
	// 开启时守护进程每天顺带清一次超过保留天数的服务/任务日志。
	// 旧配置没有这两个字段时 clampConfigRanges 按默认开启、30 天处理
	// （零值 false 是“没写”不是“关掉”，不能直接当开关读）。
	LogCleanupEnabled bool `json:"log_cleanup_enabled,omitempty"`
	LogCleanupDays    int  `json:"log_cleanup_days,omitempty"`
}

func defaultConfig(_ Paths) Config {
	return Config{
		Version:           1,
		CheckSec:          60,
		Services:          []Service{},
		Tasks:             []Task{},
		LogCleanupEnabled: true,
		LogCleanupDays:    30,
	}
}

// condFallbackEvery 事件源不可用时的条件评估兜底节奏（固定
// 15 秒，不再用户可调）：事件可用时主循环等待拉长到 5 分钟
// 安全检查，见 nextFeatureWait。保留兜底是因为 uevent/RTNETLINK
// 在个别 ROM 可能漏报，漏报时功能靠兜底不丢。
const condFallbackEvery = 15 * time.Second

func (c Config) checkEvery() time.Duration {
	n := c.CheckSec
	if n < 10 || n > 3600 {
		n = 60
	}
	return time.Duration(n) * time.Second
}

func cloneConfig(c Config) Config {
	n := c
	n.Services = append([]Service{}, c.Services...)
	for i := range n.Services {
		n.Services[i].Args = append([]string(nil), c.Services[i].Args...)
		n.Services[i].Env = append([]string(nil), c.Services[i].Env...)
	}
	n.Tasks = append([]Task{}, c.Tasks...)
	return n
}

func (c *Config) service(id string) *Service {
	for i := range c.Services {
		if c.Services[i].ID == id {
			return &c.Services[i]
		}
	}
	return nil
}

func (c *Config) task(id string) *Task {
	for i := range c.Tasks {
		if c.Tasks[i].ID == id {
			return &c.Tasks[i]
		}
	}
	return nil
}

func validID(id string) bool {
	// 长度上限：ID 会拼进日志路径、state key 与通知 tag，
	// 无上限时一条 IPC 能写进近 1MB 的 ID，之后每次 report
	// 都带着它，拼路径还会超文件系统单段上限。
	if id == "" || len(id) > 64 {
		return false
	}
	for _, r := range id {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' || r == '-') {
			return false
		}
	}
	return true
}
