package main

// 1.0.182 五项新功能的守护进程侧：健康探活、解锁后启动、依赖服务、
// 条件运行（应用模板只在 App 表单里生成命令，守护进程不参与）。
//
// 状态逻辑顺序（各机制叠加时以此为准）：
//   手动停止 > 手动启动 > 条件门（充电/WiFi/定时）> 解锁门 >
//   依赖门 > 启动延迟 > 真正启动。
//   - 手动停止优先级最高：停后探活/条件/依赖/崩溃守护都不拉起，
//     直到手动启动、改条件值重新保存，或下次开机自启。手动停
//     同时禁用条件规则（CondDisabled），条件翻转本身不解除抑制。
//   - 手动启动只表达运行意图，不绕任何门（1.0.188 起硬门，
//     1.0.189 收口到 startSvc）：条件/解锁/依赖任一未满足就进入
//     等待状态，状态里显示等什么，门开后自动启动。
//   - 任一门未满足时服务处于等待（phase=waiting），不假装已启动，
//     等待原因只在变化时记日志，不反复重试刷日志。
//   - 探活只对运行中且期望运行（或被期望运行的下级依赖）的服务
//     做；探活判定假死后杀进程，由崩溃守护按同一套退避/上限计数
//     重启，不双重计数；重启期间进程不在，探活自然跳过。
//   - 条件翻转防抖（事件确认最小驻留）：新状态候选出现后
//     2 秒采样确认，两次已知读数一致且跨度满 condDwell
//     （2 秒）才动作；事件到达→首次新鲜读数约 0-1 秒，
//     总驻留约 3 秒。未知读数不翻转、不计数、不取消候选；
//     读数抖回旧状态立即取消候选。条件停止走正常停止命令
//     与超时（stopSvc）。
//   - 依赖链按拓扑序启动；依赖崩溃/被手动停不连带停下级，
//     下级状态提示依赖已停。
//   - 任务：到点先看执行条件，满足执行、不满足按用户选的
//     跳过/补跑；补跑只补一次不积压；执行中条件翻转不中断任务。
//
// 共同原则：
//   - 全部默认关，旧配置行为不变；新字段 omitempty。
//   - 全部启动路径统一过 startGate（手动/开机/监督/探活重启/
//     条件与依赖拉起），没有哪条路能绕门。
//   - 不拿唤醒锁、不设唤醒闹钟：主循环定时器息屏挂起时自然停，
//     探活/条件检查只在 CPU 本来醒着时跑，不新增唤醒。
//   - 读不到状态（充电/WiFi 解析失败）按“未知”处理、保持现状，
//     绝不因为读不到就误停服务。

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ---- 配置校验 ----

// parseHHMM 解析 "HH:MM" 为当天分钟数，格式不对返回 false。
func parseHHMM(s string) (int, bool) {
	parts := strings.Split(s, ":")
	if len(parts) != 2 {
		return 0, false
	}
	h, err1 := strconv.Atoi(parts[0])
	m, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, false
	}
	// 要求两位数写法与表单一致，避免 "8:5" 这类含糊值进配置。
	if len(parts[0]) != 2 || len(parts[1]) != 2 {
		return 0, false
	}
	return h*60 + m, true
}

// validAppPackage 包名只认字母/数字/点/下划线：包名会拼进
// normalizeAppStartCmd 的 shell 模板、也会拿去和 argv0 精确比对，
// 带空格/分号/斜杠/冒号的值两边都对不上，只会误判或拼出别的命令。
func validAppPackage(pkg string) bool {
	if pkg == "" || len(pkg) > 256 {
		return false
	}
	for _, r := range pkg {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' {
			continue
		}
		return false
	}
	return !strings.HasPrefix(pkg, ".") && !strings.HasSuffix(pkg, ".") && !strings.Contains(pkg, "..")
}

// validAppServiceClass 服务类名同款字符集，另许内部类的 $ 与
// 相对类名的前导点。
func validAppServiceClass(cls string) bool {
	if cls == "" || len(cls) > 512 {
		return false
	}
	for _, r := range cls {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '$' {
			continue
		}
		return false
	}
	return !strings.HasSuffix(cls, ".") && !strings.Contains(cls, "..")
}

// validateServiceFeatures 校验单个服务的新功能字段（svc.add 保存时用，
// 返回给用户看的错误）。依赖的跨服务校验（存在/循环）见
// validateDependsOn，在合并后的整份配置上做。
func validateServiceFeatures(s Service) error {
	switch s.HealthKind {
	case "":
	case "port":
		n, err := strconv.Atoi(strings.TrimSpace(s.HealthTarget))
		if err != nil || n < 1 || n > 65535 {
			return fmt.Errorf("探活端口要填 1-65535 的数字")
		}
	case "url":
		u := strings.TrimSpace(s.HealthTarget)
		if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
			return fmt.Errorf("探活网址要以 http:// 或 https:// 开头")
		}
		if len([]rune(u)) > 2048 || hasControlRune(u) {
			return fmt.Errorf("探活网址太长或含控制字符")
		}
	default:
		return fmt.Errorf("不认识的探活方式: %s", s.HealthKind)
	}
	if s.HealthIntervalSec < 0 || s.HealthIntervalSec > 3600 {
		return fmt.Errorf("探活间隔要在 0-3600 秒之间（0 表示默认 60 秒）")
	}
	if s.HealthFailLimit < 0 || s.HealthFailLimit > 100 {
		return fmt.Errorf("探活连续失败次数要在 0-100 之间（0 表示默认 3 次）")
	}
	if len([]rune(s.CondWifiSSID)) > 64 || hasControlRune(s.CondWifiSSID) {
		return fmt.Errorf("WiFi 名称太长或含控制字符")
	}
	if (s.CondTimeStart == "") != (s.CondTimeEnd == "") {
		return fmt.Errorf("定时运行的开始和结束时间要一起填")
	}
	if s.CondTimeStart != "" {
		st, ok1 := parseHHMM(s.CondTimeStart)
		en, ok2 := parseHHMM(s.CondTimeEnd)
		if !ok1 || !ok2 {
			return fmt.Errorf("定时运行时间要写成 HH:MM，比如 08:00")
		}
		if st == en {
			return fmt.Errorf("定时运行的开始和结束时间不能相同")
		}
	}
	if s.DependsOn == s.ID && s.DependsOn != "" {
		return fmt.Errorf("依赖服务不能选自己")
	}
	switch s.AppBgMode {
	case "", "home", "service":
	default:
		return fmt.Errorf("不认识的应用后台启动模式: %s", s.AppBgMode)
	}
	if s.AppPackage != "" && !validAppPackage(s.AppPackage) {
		return fmt.Errorf("应用包名只能用字母、数字、点和下划线")
	}
	if s.AppServiceClass != "" && !validAppServiceClass(s.AppServiceClass) {
		return fmt.Errorf("应用服务类名只能用字母、数字、点、下划线和 $")
	}
	return nil
}

// validateDependsOn 在整份配置上校验依赖关系：依赖不存在、循环依赖
// 都拒绝。svc.add 保存前调用；手改配置走 sanitizeDependsOn 清理。
func validateDependsOn(c Config) error {
	byID := map[string]Service{}
	for _, s := range c.Services {
		byID[s.ID] = s
	}
	for _, s := range c.Services {
		if s.DependsOn == "" {
			continue
		}
		if _, ok := byID[s.DependsOn]; !ok {
			return fmt.Errorf("服务 %s 依赖的服务 %s 不存在", s.Name, s.DependsOn)
		}
		// 沿依赖链走，回到自己就是循环。
		seen := map[string]bool{s.ID: true}
		cur := s
		for cur.DependsOn != "" {
			if seen[cur.DependsOn] {
				return fmt.Errorf("依赖关系成环了：%s 不能这样依赖", s.Name)
			}
			seen[cur.DependsOn] = true
			cur = byID[cur.DependsOn]
		}
	}
	return nil
}

// sanitizeDependsOn 给手改/导入的配置兜底：依赖不存在、自依赖、
// 循环依赖的，把 DependsOn 清掉并记日志，绝不让守护进程死锁在
// 互相等待里。clampConfigRanges 调用。
func (d *Daemon) sanitizeDependsOn(c *Config) {
	byID := map[string]*Service{}
	for i := range c.Services {
		byID[c.Services[i].ID] = &c.Services[i]
	}
	// 先把全部无效依赖找出来再统一清：边找边清会把环拆掉一半，
	// 环上剩下的服务就查不出来了。
	clear := map[string]string{}
	for i := range c.Services {
		s := &c.Services[i]
		if s.DependsOn == "" {
			continue
		}
		if s.DependsOn == s.ID {
			clear[s.ID] = "依赖了自己"
			continue
		}
		if _, ok := byID[s.DependsOn]; !ok {
			clear[s.ID] = "依赖的服务不存在"
			continue
		}
		seen := map[string]bool{s.ID: true}
		cur := s
		for cur.DependsOn != "" {
			if seen[cur.DependsOn] {
				clear[s.ID] = "依赖关系成环"
				break
			}
			seen[cur.DependsOn] = true
			next, ok := byID[cur.DependsOn]
			if !ok {
				break
			}
			cur = next
		}
	}
	for i := range c.Services {
		s := &c.Services[i]
		if why, bad := clear[s.ID]; bad {
			d.lg.Printf("服务 %s 的依赖配置无效（%s），已忽略依赖", s.ID, why)
			s.DependsOn = ""
		}
	}
}

// clampServiceFeatures 把手改配置里的新功能数值钳到安全范围、
// 无效枚举清掉（与 clampConfigRanges 同款思路：不拒绝整份配置）。
func (d *Daemon) clampServiceFeatures(s *Service) {
	switch s.HealthKind {
	case "", "port", "url":
	default:
		d.lg.Printf("服务 %s 的探活方式 %q 不认识，已关闭探活", s.ID, s.HealthKind)
		s.HealthKind = ""
	}
	if s.HealthKind == "port" {
		if n, err := strconv.Atoi(strings.TrimSpace(s.HealthTarget)); err != nil || n < 1 || n > 65535 {
			d.lg.Printf("服务 %s 的探活端口 %q 无效，已关闭探活", s.ID, s.HealthTarget)
			s.HealthKind = ""
		}
	}
	if s.HealthKind == "url" {
		u := strings.TrimSpace(s.HealthTarget)
		if (!strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://")) ||
			len([]rune(u)) > 2048 || hasControlRune(u) {
			d.lg.Printf("服务 %s 的探活网址无效，已关闭探活", s.ID)
			s.HealthKind = ""
		}
	}
	switch s.AppBgMode {
	case "", "home", "service":
	default:
		s.AppBgMode = ""
	}
	if s.AppPackage != "" && !validAppPackage(s.AppPackage) {
		d.lg.Printf("服务 %s 的应用包名 %q 无效，已忽略包名判定", s.ID, s.AppPackage)
		s.AppPackage = ""
	}
	if s.AppServiceClass != "" && !validAppServiceClass(s.AppServiceClass) {
		d.lg.Printf("服务 %s 的应用服务类名无效，已忽略", s.ID)
		s.AppServiceClass = ""
	}
	if len([]rune(s.CondWifiSSID)) > 64 || hasControlRune(s.CondWifiSSID) {
		d.lg.Printf("服务 %s 的 WiFi 条件名称无效，已忽略该条件", s.ID)
		s.CondWifiSSID = ""
	}
	if s.HealthIntervalSec < 0 || s.HealthIntervalSec > 3600 {
		s.HealthIntervalSec = 0
	}
	if s.HealthFailLimit < 0 || s.HealthFailLimit > 100 {
		s.HealthFailLimit = 0
	}
	if (s.CondTimeStart == "") != (s.CondTimeEnd == "") {
		s.CondTimeStart, s.CondTimeEnd = "", ""
	} else if s.CondTimeStart != "" {
		st, ok1 := parseHHMM(s.CondTimeStart)
		en, ok2 := parseHHMM(s.CondTimeEnd)
		if !ok1 || !ok2 || st == en {
			d.lg.Printf("服务 %s 的定时运行时间无效，已忽略", s.ID)
			s.CondTimeStart, s.CondTimeEnd = "", ""
		}
	}
}

func (s Service) healthInterval() time.Duration {
	if s.HealthIntervalSec <= 0 {
		return 60 * time.Second
	}
	return time.Duration(s.HealthIntervalSec) * time.Second
}

func (s Service) healthFailLimit() int {
	if s.HealthFailLimit <= 0 {
		return 3
	}
	return s.HealthFailLimit
}

func (s Service) hasConditions() bool {
	return s.CondCharging || s.CondWifiSSID != "" || s.CondTimeStart != ""
}

func (t Task) hasConditions() bool {
	return t.CondCharging || t.CondWifiSSID != "" || t.CondUnlock
}

// ---- 解锁判据 ----

// ceAppDataDir 是凭据加密区的 App 数据目录：重启后首次解锁前 CE
// 还没挂好，这个目录不存在；解锁后存在。与卸载判定共用同一路径
// 语义（uninstallAppCEDataDir），测试可覆盖。
var ceAppDataDir = "/data/data/com.ayugo.manager"

// ceAvailableProp 读 sys.user.0.ce_available（测试可注入）。
var ceAvailableProp = func() (string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "getprop", "sys.user.0.ce_available").Output()
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(string(out)), true
}

// 解锁判据缓存：解锁在一次开机内单调（CE 可用后不会再变回
// 不可用），确认已解锁后本进程内不再 stat/fork。未解锁时
// getprop 是 fork 外部命令，等门复核/report 频繁调用会反复
// fork，负结果缓存 3 秒（CE 目录一出现 stat 立即判解锁，
// 不受负缓存影响；只有 prop 路径最多晚 3 秒）。缓存按
// ceAppDataDir 取值区分，测试换目录即失效。
var unlockCache struct {
	sync.Mutex
	dir      string
	unlocked bool
	negAt    time.Time
}

const unlockNegTTL = 3 * time.Second

// deviceUnlocked 判据：CE 数据目录存在即已解锁（便宜，一次 stat）；
// 不存在时再问 sys.user.0.ce_available，明确 true 才算解锁。
// 两条都拿不到（非安卓环境）按未解锁处理——解锁后启动的服务在
// 这种环境里就一直等，手动启动不受影响。
func deviceUnlocked() bool {
	unlockCache.Lock()
	if unlockCache.dir != ceAppDataDir {
		unlockCache.dir, unlockCache.unlocked, unlockCache.negAt = ceAppDataDir, false, time.Time{}
	}
	if unlockCache.unlocked {
		unlockCache.Unlock()
		return true
	}
	negFresh := !unlockCache.negAt.IsZero() && time.Since(unlockCache.negAt) < unlockNegTTL
	unlockCache.Unlock()
	if _, err := os.Stat(ceAppDataDir); err == nil {
		unlockCache.Lock()
		unlockCache.unlocked = true
		unlockCache.Unlock()
		return true
	}
	if negFresh {
		return false
	}
	unlocked := false
	if v, ok := ceAvailableProp(); ok && v == "true" {
		unlocked = true
	}
	unlockCache.Lock()
	if unlocked {
		unlockCache.unlocked = true
	} else {
		unlockCache.negAt = time.Now()
	}
	unlockCache.Unlock()
	return unlocked
}

// ---- 条件读取（充电 / WiFi），测试可注入 ----

// chargingState 返回 (是否充电, 是否读到)。读 /sys/class/power_supply
// 下各电源的 online/status，纯文件读取、低开销；一个都读不到时
// 返回未知，调用方保持现状不误停。
var chargingState = func() (bool, bool) {
	entries, err := os.ReadDir("/sys/class/power_supply")
	if err != nil {
		return false, false
	}
	readAny := false
	for _, e := range entries {
		base := filepath.Join("/sys/class/power_supply", e.Name())
		if b, err := os.ReadFile(filepath.Join(base, "online")); err == nil {
			readAny = true
			if strings.TrimSpace(string(b)) == "1" {
				return true, true
			}
			continue
		}
		if b, err := os.ReadFile(filepath.Join(base, "status")); err == nil {
			readAny = true
			st := strings.TrimSpace(string(b))
			if st == "Charging" || st == "Full" {
				return true, true
			}
		}
	}
	return false, readAny
}

// wifiSSIDsRaw 现读 cmd wifi status 并返回全部 SSID 候选
// （双 WiFi/多 ClientModeManager 时可有多个真连接）。
func wifiSSIDsRaw() ([]string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "cmd", "wifi", "status").Output()
	if err != nil {
		return nil, false
	}
	return parseWifiStatusAll(string(out))
}

// wifiSSID 返回 (当前 SSID, 是否读到)：候选集合的第一个，
// 供只需单值的旧调用与测试注入。条件判定走候选集合任一命中
// （cachedWifiSSIDs），双 WiFi 时第二个连接也能满足条件。
var defaultWifiSSID = func() (string, bool) {
	list, known := wifiSSIDsRaw()
	if len(list) > 0 {
		return list[0], known
	}
	return "", known
}

var wifiSSID = defaultWifiSSID

// wifiSSIDStubbed 测试把 wifiSSID 换成注入函数时为真：此时
// 候选集合只认注入的单值，不去现读 cmd wifi status。
func wifiSSIDStubbed() bool {
	return reflect.ValueOf(wifiSSID).Pointer() != reflect.ValueOf(defaultWifiSSID).Pointer()
}

// parseWifiStatus 返回候选集合的第一个（优先级见
// parseWifiStatusAll）。
func parseWifiStatus(out string) (string, bool) {
	list, known := parseWifiStatusAll(out)
	if len(list) > 0 {
		return list[0], known
	}
	return "", known
}

// parseWifiStatusAll 全篇收集候选再按优先级下结论（1.0.197）：
// 真机 cmd wifi status 同一份输出里 connected 真 SSID、
// WifiInfo 真 SSID 与 NetworkCapabilities 的 <unknown ssid>
// 并存，多 ClientModeManager/双 WiFi 时还会先出现某个实例的
// not connected/disabled。逐行首个结论返回会漏掉后面的真
// 连接、把 unknown 当结论。优先级：
//  1. Wifi is connected to "X"（X 非 unknown）
//  2. WifiInfo: SSID: "X"（非 NetworkCapabilities 行内）
//  3. NetworkCapabilities 行内 SSID: "X"
//
// 同一优先级内全部候选都保留（去重）：双 WiFi 两个连接的
// SSID 都在集合里，条件任一命中即满足。unknown 一律忽略、
// 不覆盖真实 SSID；只有 disabled 或 not connected 且全篇无
// 任何 connected/SSID 候选，才是已知未连接；
// enabled/connecting/scanning 等中间态无候选判未知，调用方
// 保持现状（1.0.196）。
func parseWifiStatusAll(out string) ([]string, bool) {
	var connected, wifiInfo, netCaps []string
	disabled, notConnected := false, false
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "Wifi is connected to "):
			if v := wifiSSIDValue(strings.TrimPrefix(line, "Wifi is connected to ")); v != "" {
				connected = append(connected, v)
			}
		case strings.HasPrefix(line, "Wifi is not connected"):
			notConnected = true
		case strings.HasPrefix(line, "Wifi is disabled"):
			disabled = true
		}
		if strings.Contains(line, "NetworkCapabilities") {
			if v := wifiInfoSSID(line); v != "" {
				netCaps = append(netCaps, v)
			}
		} else if strings.Contains(line, "WifiInfo") {
			if v := wifiInfoSSID(line); v != "" {
				wifiInfo = append(wifiInfo, v)
			}
		}
	}
	var list []string
	seen := map[string]bool{}
	for _, group := range [][]string{connected, wifiInfo, netCaps} {
		for _, cand := range group {
			if !seen[cand] {
				seen[cand] = true
				list = append(list, cand)
			}
		}
	}
	if len(list) > 0 {
		return list, true
	}
	if disabled || notConnected {
		return nil, true
	}
	return nil, false
}

// wifiSSIDValue 清洗一个 SSID 候选值：去引号/尾随逗号，
// 空与 <unknown ssid>（带不带引号）一律当没有候选。
func wifiSSIDValue(v string) string {
	v = strings.TrimSpace(v)
	quoted := strings.HasPrefix(v, "\"")
	if quoted {
		// 引号内 \" 与 \\ 是转义（SSID 本身含引号/反斜杠时
		// WifiInfo 这样输出）：扫到未转义的闭引号为止并还原，
		// 旧版在第一个引号处截断，这类 SSID 永远匹配不上条件。
		var b strings.Builder
		closed := false
		for i := 1; i < len(v); i++ {
			if v[i] == '\\' && i+1 < len(v) && (v[i+1] == '"' || v[i+1] == '\\') {
				b.WriteByte(v[i+1])
				i++
				continue
			}
			if v[i] == '"' {
				closed = true
				break
			}
			b.WriteByte(v[i])
		}
		if closed {
			v = b.String()
		} else {
			v = strings.Trim(v, "\"")
		}
	} else if i := strings.Index(v, ","); i >= 0 {
		v = strings.TrimSpace(v[:i])
	}
	// <unknown ssid> 可能带尾随的 ]/}（NetworkCapabilities
	// 行尾无逗号），按前缀判；裸值尾随的括号一并去掉。
	if v == "" || strings.HasPrefix(v, "<unknown") {
		return ""
	}
	if !quoted {
		v = strings.TrimSpace(strings.TrimRight(v, "]}"))
	}
	return v
}

// wifiInfoSSID 从一行 WifiInfo/NetworkCapabilities 文本里取
// SSID: 后面的值（引号或裸值），unknown 返回空。
func wifiInfoSSID(line string) string {
	i := strings.Index(line, "SSID:")
	if i < 0 {
		return ""
	}
	return wifiSSIDValue(line[i+len("SSID:"):])
}

// inTimeWindow 判断 now 是否在 [start,end) 窗口内，start>end 跨天。
func inTimeWindow(now time.Time, start, end string) bool {
	st, ok1 := parseHHMM(start)
	en, ok2 := parseHHMM(end)
	if !ok1 || !ok2 || st == en {
		return false
	}
	cur := now.Hour()*60 + now.Minute()
	if st < en {
		return cur >= st && cur < en
	}
	return cur >= st || cur < en
}

// condSet 是服务条件与任务执行条件共用的判断输入。
type condSet struct {
	charging  bool
	wifiSSID  string
	unlock    bool
	timeStart string
	timeEnd   string
}

func serviceCondSet(s Service) condSet {
	return condSet{charging: s.CondCharging, wifiSSID: s.CondWifiSSID, timeStart: s.CondTimeStart, timeEnd: s.CondTimeEnd}
}

func taskCondSet(t Task) condSet {
	return condSet{charging: t.CondCharging, wifiSSID: t.CondWifiSSID, unlock: t.CondUnlock}
}

// evalCondSetKind 评估全部条件：返回 (是否满足, 是否可知,
// 判定原因, 不满足的是哪个条件 unlock/charging/wifi/time)。
// 任一条件读不到状态时整体未知，调用方保持现状（未知绝不
// 算不满足，WiFi 扫描/漫游中的读数抖动不翻转）。等待原因按
// failKind 写，不再拿第一个配置的条件冒充。unlock 可注入，
// 一轮评估共用一次解锁读数快照。
func evalCondSetKind(c condSet, now time.Time, charging func() (bool, bool), ssid func() (string, bool), unlock func() bool) (bool, bool, string, string) {
	return evalCondSetKindMulti(c, now, charging, func() ([]string, bool) {
		v, known := ssid()
		if v == "" {
			return nil, known
		}
		return []string{v}, known
	}, unlock)
}

// evalCondSetKindMulti 同 evalCondSetKind，WiFi 读数是候选集合
// （双 WiFi 多个连接），任一命中要求 SSID 即满足。
func evalCondSetKindMulti(c condSet, now time.Time, charging func() (bool, bool), ssids func() ([]string, bool), unlock func() bool) (bool, bool, string, string) {
	var ok []string
	if c.unlock {
		if !unlock() {
			return false, true, "未解锁", "unlock"
		}
		ok = append(ok, "已解锁")
	}
	if c.charging {
		on, known := charging()
		if !known {
			return false, false, "充电状态读不到", ""
		}
		if !on {
			return false, true, "未充电", "charging"
		}
		ok = append(ok, "充电中")
	}
	if c.wifiSSID != "" {
		curs, known := ssids()
		if !known {
			return false, false, "WiFi 状态读不到（扫描/漫游中）", ""
		}
		hit := false
		for _, cur := range curs {
			if cur == c.wifiSSID {
				hit = true
				break
			}
		}
		if !hit {
			if len(curs) == 0 {
				return false, true, "WiFi 未连接，要求 " + c.wifiSSID, "wifi"
			}
			return false, true, "WiFi 当前 " + strings.Join(curs, "/") + "，要求 " + c.wifiSSID, "wifi"
		}
		ok = append(ok, "WiFi "+c.wifiSSID)
	}
	if c.timeStart != "" {
		if !inTimeWindow(now, c.timeStart, c.timeEnd) {
			return false, true, "定时窗口 " + c.timeStart + "-" + c.timeEnd + " 外", "time"
		}
		ok = append(ok, "定时窗口内")
	}
	return true, true, strings.Join(ok, "、"), ""
}

// condDwell 条件翻转最小驻留（事件确认最小值）：候选新状态
// 首次读到后 2 秒采样确认，两次已知读数一致且跨度满 2 秒
// 才确认动作。事件到达→唤醒→首次新鲜读数（环境事件会失效
// WiFi 缓存，见 envKick）约 0-1 秒，加上 2 秒确认采样，
// 事件到动作总驻留约 3 秒。
//
// 旧版驻留 min(2×条件间隔, 30 秒)（默认间隔 15 秒时为
// 30 秒）是 WiFi 触发慢的主因：事件即使即时到达也要再等
// 30 秒才启停。抗抖不靠长驻留、靠三条保留规则：①必须两次
// 已知读数一致且跨满 2 秒，单次抖动读数不动作；②未知读数
// （扫描/漫游/连接中）不翻转、不计数、不取消候选，中间态
// 不冒充断开；③确认采样读数抖回旧状态立即取消候选，本轮
// 不动作，下次真翻转重新计时。
//
// 驻留与旧条件检查间隔无关：候选出现后一律按
// condSampleEvery 采样确认，不会被旧配置拖慢。
const condDwell = 2 * time.Second

// ---- 探活 ----

// probeHealth 做一次探活。端口=本机 TCP 连接；网址=HTTP GET，
// 状态码 <500 算通（4xx 说明服务在应答），5xx 与连接失败算不通。
// 超时短（3 秒），不跟随重定向到外网的长链（最多 3 跳）。
func probeHealth(s Service) bool {
	switch s.HealthKind {
	case "port":
		n, err := strconv.Atoi(strings.TrimSpace(s.HealthTarget))
		if err != nil {
			return false
		}
		conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(n)), 3*time.Second)
		if err != nil {
			return false
		}
		conn.Close()
		return true
	case "url":
		client := &http.Client{
			Timeout: 3 * time.Second,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 3 {
					return http.ErrUseLastResponse
				}
				return nil
			},
		}
		resp, err := client.Get(strings.TrimSpace(s.HealthTarget))
		if err != nil {
			return false
		}
		io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		return resp.StatusCode < 500
	}
	return true
}

// condSampleEvery 防抖驻留期内的采样间隔：候选出现后
// 2 秒采样确认（与 condDwell 同值，确认采样即驻留终点），
// 抖动回到旧状态立刻取消候选。服务条件与事件触发任务
// 共用同一采样节奏，候选存在时 nextFeatureWait 把主循环
// 唤醒提前到确认时点，不等条件间隔/兜底间隔。
const condSampleEvery = 2 * time.Second

// svcPhase 是每服务唯一的触发阶段（1.0.193 最小状态机，参考
// Tasker/Automate profile：开关=启用(desired)，条件=运行许可）。
// 旧四张标记表 condManaged/pendingGate/cycleStarted/condSuppress
// 合并为这一个枚举，同一时刻只能处于一个阶段，不再互相残留：
//   - ""（idle）：未启用或本轮已结束，无自动动作。
//   - waiting：已启用、门未开，等门开自动启动。
//   - started：本轮条件周期已启动过；进程消失时没开崩溃守护
//     不复活（外杀语义），条件变不满足时回到 idle（新周期）。
//   - suppressed：手动停；手动启动或改条件值重新保存才解除
//     （手动停同时禁用条件规则，条件翻转不解除）。
//
// 状态转移表见 README「触发机制」。
type svcPhase string

const (
	phaseWaiting    svcPhase = "waiting"
	phaseStarted    svcPhase = "started"
	phaseSuppressed svcPhase = "suppressed"
)

// featureState 是新功能的运行时状态，全部由 d.mu 保护。
type featureState struct {
	healthFails      map[string]int          // 连续探活失败次数
	healthNext       map[string]time.Time    // 下次探活时刻
	healthOK         map[string]bool         // 最近一次探活结果（依赖判定用）
	healthAlerted    map[string]bool         // 本轮探活失败已通知（dep-only/未开守护不重复通知，探活恢复清）
	healthSeen       map[string]bool         // 是否探过（没探过时依赖判定按未就绪）
	phase            map[string]svcPhase     // 每服务唯一触发阶段（见 svcPhase 状态机）
	appSeen          map[string]bool         // 应用服务进程存活是否已建立观察基线（1.0.195 来源日志）
	appAlive         map[string]bool         // 应用服务上次确认的进程存活状态（消失须连续 2 次观察才确认，1.0.197）
	appGoneMisses    map[string]int          // 应用进程连续未扫到的次数，满 2 才记退出/置压制（1.0.197）
	appGoneAt        map[string]time.Time    // 第一次未扫到的时刻：第二次须与它隔开 appGoneConfirmGap 才计数
	appAyuPIDs       map[string]map[int]bool // Ayu-go 拉起时认到的应用进程 PID（区分外部进程）
	appLaunchAt      map[string]time.Time    // Ayu-go 最近一次拉起应用服务的时刻（慢启动宽限）
	appSuppress      map[string]bool         // 本轮外杀/手动停后无界面复活要压制（1.0.196 通用压制）
	appUserOpened    map[string]bool         // 本代进程是用户手动打开界面放行的，不压制
	appSuppressing   map[string]bool         // 压制 force-stop 在途，防重复执行
	suppressLogAt    map[string]time.Time    // 上次压制日志时刻（60 秒内去重，只去日志不去压制）
	gateLogged       map[string]string       // 上次记的等待原因，避免刷日志
	condPrev         map[string]bool         // 上次条件评估是否满足
	condKnown        map[string]bool         // 上次评估是否可知
	condFailKind     map[string]string       // 上次确认不满足的是哪个条件（等待原因用）
	startInFlight    map[string]bool         // 条件/等门触发的启动在途，防重复拉起堆积
	startFailCount   map[string]int          // 条件/等门启动连续失败次数（退避重试用）
	startRetryAt     map[string]time.Time    // 条件/等门启动失败后下次重试时刻
	stopInFlight     map[string]bool         // 条件触发的停止在途，防停止命令并发重跑
	taskEventPrev    map[string]bool         // 事件触发任务上次状态（防重复）
	taskEventKnown   map[string]bool         // 事件状态是否已建立基线
	condCandidate    map[string]bool         // 条件防抖：待确认的新状态
	condCandCount    map[string]int          // 条件防抖：新状态连续出现次数
	condCandAt       map[string]time.Time    // 防抖候选首次出现时刻（驻留计时起点）
	taskEventCand    map[string]bool         // 事件防抖：待确认的新状态
	taskEventCandN   map[string]int          // 事件防抖：连续次数
	taskEventCandAt  map[string]time.Time    // 事件防抖候选首次出现时刻（驻留计时/采样唤醒）
	lastCondTick     time.Time               // 上次条件评估时刻（事件驱动为主，间隔为兜底）
	lastWaitingAt    time.Time               // 上次等门复核时刻（非条件轮限频，见 featureTick）
	lastSuppressAt   time.Time               // 上次压制观察时刻（短周期观察，见 featureTick）
	waitingRecheckAt time.Time               // 等门复核被 1 秒限频跳过时的一次性补唤醒时刻（不轮询）
	wifiCacheAt      time.Time
	wifiCache        string
	wifiCacheList    []string
	wifiKnown        bool
}

func (d *Daemon) features() *featureState {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.ensureFeatLocked()
}

// ensureFeatLocked 调用方须已持有 d.mu。
func (d *Daemon) ensureFeatLocked() *featureState {
	if d.feat == nil {
		d.feat = &featureState{
			healthFails:     map[string]int{},
			healthNext:      map[string]time.Time{},
			healthOK:        map[string]bool{},
			healthAlerted:   map[string]bool{},
			healthSeen:      map[string]bool{},
			phase:           map[string]svcPhase{},
			appSeen:         map[string]bool{},
			appAlive:        map[string]bool{},
			appGoneMisses:   map[string]int{},
			appGoneAt:       map[string]time.Time{},
			appAyuPIDs:      map[string]map[int]bool{},
			appLaunchAt:     map[string]time.Time{},
			appSuppress:     map[string]bool{},
			appUserOpened:   map[string]bool{},
			appSuppressing:  map[string]bool{},
			suppressLogAt:   map[string]time.Time{},
			gateLogged:      map[string]string{},
			condPrev:        map[string]bool{},
			condKnown:       map[string]bool{},
			condFailKind:    map[string]string{},
			startInFlight:   map[string]bool{},
			startFailCount:  map[string]int{},
			startRetryAt:    map[string]time.Time{},
			stopInFlight:    map[string]bool{},
			taskEventPrev:   map[string]bool{},
			taskEventKnown:  map[string]bool{},
			condCandidate:   map[string]bool{},
			condCandCount:   map[string]int{},
			condCandAt:      map[string]time.Time{},
			taskEventCand:   map[string]bool{},
			taskEventCandN:  map[string]int{},
			taskEventCandAt: map[string]time.Time{},
		}
	}
	return d.feat
}

// forgetServiceFeatureStateLocked 清掉一个服务的全部新功能运行时
// 标记。调用方须已持有 d.mu。服务被删除（svc.del / reload 删掉）
// 时必须走这里：标记留着的话，重建同 ID 的服务会继承旧的
// phase（抑制/等待/已启动）、压制代际与探活计数，行为全错。
func (d *Daemon) forgetServiceFeatureStateLocked(id string) {
	if d.feat == nil {
		return
	}
	f := d.feat
	delete(f.healthFails, id)
	delete(f.healthNext, id)
	delete(f.healthOK, id)
	delete(f.healthAlerted, id)
	delete(f.healthSeen, id)
	delete(f.phase, id)
	delete(f.appSeen, id)
	delete(f.appAlive, id)
	delete(f.appGoneMisses, id)
	delete(f.appGoneAt, id)
	delete(f.appAyuPIDs, id)
	delete(f.appLaunchAt, id)
	delete(f.appSuppress, id)
	delete(f.appUserOpened, id)
	delete(f.appSuppressing, id)
	delete(f.suppressLogAt, id)
	delete(f.gateLogged, id)
	delete(f.condPrev, id)
	delete(f.condKnown, id)
	delete(f.condFailKind, id)
	delete(f.startInFlight, id)
	delete(f.startFailCount, id)
	delete(f.startRetryAt, id)
	delete(f.stopInFlight, id)
	delete(f.condCandidate, id)
	delete(f.condCandCount, id)
	delete(f.condCandAt, id)
}

// forgetTaskFeatureStateLocked 清掉一个任务的事件触发基线与防抖
// 标记。调用方须已持有 d.mu。任务被删除、改触发方式或重新启用
// 时走这里：旧基线留着的话，重建/改触发/重新启用后第一次观察
// 就可能被误判成“刚翻转”而立刻执行，或把真翻转吞掉。
func (d *Daemon) forgetTaskFeatureStateLocked(id string) {
	if d.feat == nil {
		return
	}
	f := d.feat
	delete(f.taskEventPrev, id)
	delete(f.taskEventKnown, id)
	delete(f.taskEventCand, id)
	delete(f.taskEventCandN, id)
	delete(f.taskEventCandAt, id)
}

// resetTaskFeatureStateOnEdit 任务被编辑后按改动清标记，与
// cmdAddTask 同口径，供 reload/import（手改配置）共用：旧版
// reload 只清已删任务，改了触发/条件/启用的任务留着旧事件
// 基线与待补跑，第一次观察就可能误触发或补跑过期执行。
// 调用方不持锁。
func (d *Daemon) resetTaskFeatureStateOnEdit(old, next Task) {
	triggerChanged := old.Trigger != next.Trigger
	condChanged := old.CondCharging != next.CondCharging ||
		old.CondWifiSSID != next.CondWifiSSID ||
		old.CondUnlock != next.CondUnlock
	disabledNow := old.Enabled && !next.Enabled
	if !triggerChanged && !condChanged && !disabledNow {
		return
	}
	d.mu.Lock()
	if triggerChanged || condChanged {
		d.forgetTaskFeatureStateLocked(next.ID)
	}
	if ts, ok := d.tstate[next.ID]; ok {
		if triggerChanged {
			ts.SchedDay = ""
			ts.PendingCond = false
		}
		if disabledNow {
			ts.PendingCond = false
		}
		d.tstate[next.ID] = ts
	}
	d.mu.Unlock()
	d.saveState()
}

// resetServiceFeatureStateOnEdit 在服务配置被编辑后，按改了什么
// 清掉对应的运行时标记（调用方不持锁）：条件/依赖/解锁改了，
// 旧的条件评估、防抖与 phase 都是按旧配置算的，留着会误启
// 误停；探活改了，旧探活结论不能再给依赖判定用；身份特征
// （kind/exe/match/port/start_cmd/app_package）改了，discovered
// 缓存、端口归属与应用代际认的是旧进程，一并清掉。清完落盘：
// 不落盘的话守护进程重启会把 state 里的旧 phase/condPrev
// 恢复回来，编辑重置等于没做。
func (d *Daemon) resetServiceFeatureStateOnEdit(old, next Service) {
	condChanged := old.CondCharging != next.CondCharging ||
		old.CondWifiSSID != next.CondWifiSSID ||
		old.CondTimeStart != next.CondTimeStart ||
		old.CondTimeEnd != next.CondTimeEnd ||
		old.CondDisabled != next.CondDisabled ||
		old.DependsOn != next.DependsOn ||
		old.StartAfterUnlock != next.StartAfterUnlock
	healthChanged := old.HealthKind != next.HealthKind ||
		old.HealthTarget != next.HealthTarget ||
		old.HealthIntervalSec != next.HealthIntervalSec ||
		old.HealthFailLimit != next.HealthFailLimit
	identityChanged := old.Kind != next.Kind || old.Exe != next.Exe ||
		old.Match != next.Match || old.Port != next.Port ||
		old.StartCmd != next.StartCmd || old.AppPackage != next.AppPackage
	if !condChanged && !healthChanged && !identityChanged {
		return
	}
	d.mu.Lock()
	if d.feat != nil {
		f := d.feat
		if condChanged {
			delete(f.condPrev, next.ID)
			delete(f.condKnown, next.ID)
			delete(f.condFailKind, next.ID)
			delete(f.condCandidate, next.ID)
			delete(f.condCandCount, next.ID)
			delete(f.condCandAt, next.ID)
			delete(f.phase, next.ID)
			delete(f.gateLogged, next.ID)
			delete(f.startFailCount, next.ID)
			delete(f.startRetryAt, next.ID)
		}
		if identityChanged {
			delete(f.appSeen, next.ID)
			delete(f.appAlive, next.ID)
			delete(f.appGoneMisses, next.ID)
			delete(f.appGoneAt, next.ID)
			delete(f.appAyuPIDs, next.ID)
			delete(f.appLaunchAt, next.ID)
			delete(f.appSuppress, next.ID)
			delete(f.appUserOpened, next.ID)
		}
		if healthChanged {
			delete(f.healthFails, next.ID)
			delete(f.healthNext, next.ID)
			delete(f.healthOK, next.ID)
			delete(f.healthSeen, next.ID)
			delete(f.healthAlerted, next.ID)
		}
	}
	if identityChanged {
		delete(d.discovered, next.ID)
		delete(d.portOwn, next.ID)
	}
	d.mu.Unlock()
	d.saveState()
}

// condReaders 一轮条件评估的读数快照：WiFi 走 1 秒单飞缓存，
// 充电/解锁本轮只读一次，全部服务/任务看到同一份读数。
func (d *Daemon) condReaders() (ssidFn func() (string, bool), chargingFn func() (bool, bool), unlockFn func() bool) {
	_, chargingFn, unlockFn = d.condReadersMulti()
	return d.cachedWifiSSID, chargingFn, unlockFn
}

// condReadersMulti 同 condReaders，WiFi 是候选集合（双 WiFi
// 任一命中），生产路径用它。
func (d *Daemon) condReadersMulti() (ssidsFn func() ([]string, bool), chargingFn func() (bool, bool), unlockFn func() bool) {
	chargingRead := false
	var chargingVal, chargingKnown bool
	chargingFn = func() (bool, bool) {
		if !chargingRead {
			chargingRead = true
			chargingVal, chargingKnown = chargingState()
		}
		return chargingVal, chargingKnown
	}
	unlockRead := false
	unlockVal := false
	unlockFn = func() bool {
		if !unlockRead {
			unlockRead = true
			unlockVal = deviceUnlocked()
		}
		return unlockVal
	}
	return d.cachedWifiSSIDs, chargingFn, unlockFn
}

// cachedWifiSSID 带 1 秒缓存与单飞的 WiFi 读数（候选集合的
// 第一个）：cmd wifi status 是 fork 外部命令，同一轮多个
// 服务/任务、startAll 并发手动门共用一次读数，不各 fork
// 一次。缓存只活 1 秒，手动启动的新鲜判定最多吃 1 秒前的
// 读数（条件硬门不变，驻留防抖仍在）。
// 锁顺序 wifiMu → mu，调用方不得持 mu 调用。
func (d *Daemon) cachedWifiSSID() (string, bool) {
	list, known := d.cachedWifiSSIDs()
	if len(list) > 0 {
		return list[0], known
	}
	return "", known
}

// cachedWifiSSIDs 同 cachedWifiSSID，返回全部候选（双 WiFi）。
func (d *Daemon) cachedWifiSSIDs() ([]string, bool) {
	d.wifiMu.Lock()
	defer d.wifiMu.Unlock()
	f := d.features()
	d.mu.Lock()
	if !f.wifiCacheAt.IsZero() && time.Since(f.wifiCacheAt) < time.Second {
		v, k := append([]string(nil), f.wifiCacheList...), f.wifiKnown
		d.mu.Unlock()
		return v, k
	}
	d.mu.Unlock()
	var list []string
	var known bool
	if wifiSSIDStubbed() {
		v, k := wifiSSID()
		known = k
		if v != "" {
			list = []string{v}
		}
	} else {
		list, known = wifiSSIDsRaw()
	}
	d.mu.Lock()
	f.wifiCacheList, f.wifiKnown, f.wifiCacheAt = append([]string(nil), list...), known, time.Now()
	f.wifiCache = ""
	if len(list) > 0 {
		f.wifiCache = list[0]
	}
	d.mu.Unlock()
	return list, known
}

// dependencyReadyWithApp 依赖服务是否就绪：运行中，且配了探活时
// 最近一次探活通过。没探过时把它的探活提前到现在，由
// featureTick 尽快探。appFound 是本轮包名扫描快照，依赖是
// 应用服务时不再单独全扫 /proc。
func (d *Daemon) dependencyReadyWithApp(depID string, appFound map[string][]int) bool {
	dep, found := d.svcByID(depID)
	if !found {
		return true // 配置已被清理过依赖，这里不拦
	}
	if len(d.pidsOfWithApp(dep, nil, appFound)) == 0 {
		return false
	}
	if dep.HealthKind == "" {
		return true
	}
	f := d.features()
	d.mu.Lock()
	seen, ok := f.healthSeen[depID], f.healthOK[depID]
	if !seen {
		f.healthNext[depID] = time.Now()
	}
	d.mu.Unlock()
	return seen && ok
}

// startGate 启动门控（1.0.188 起硬门）：手动启动只表达意图，
// 条件/解锁/依赖门统一判定，不再绕过。条件未满足返回具体原因，
// 服务进等待状态，条件满足后由 featureTick 自动拉起。
func (d *Daemon) startGate(s Service) (bool, string) {
	return d.startGateMode(s, false)
}

// startGateWithApp 同 startGate，依赖判定共用本轮包名快照。
func (d *Daemon) startGateWithApp(s Service, appFound map[string][]int) (bool, string) {
	return d.startGateModeApp(s, false, appFound)
}

// startGateMode 是 startGate 的实现。fresh=true（手动启动/重启）
// 时条件现评一次、不吃 condPrev 缓存：缓存最旧可达一个条件检查
// 间隔（用户可设到 3600 秒）再加 WiFi 缓存，拿它判手动启动会
// 在 WiFi 已断开时仍放行、启动后再被自动停，硬门形同虚设。
// 自动路径用缓存，保留防抖语义，不因一次抖动读数就启动。
func (d *Daemon) startGateMode(s Service, fresh bool) (bool, string) {
	return d.startGateModeApp(s, fresh, nil)
}

func (d *Daemon) startGateModeApp(s Service, fresh bool, appFound map[string][]int) (bool, string) {
	// 顺序与状态逻辑一致：条件门 > 解锁门 > 依赖门，等待原因
	// 报最先没过的那道门。CondDisabled（手动关禁用规则）时
	// 条件不作门：规则已关，启动与否只看 desired/Auto/手动，
	// 条件翻转也不再自动启停（见 featureTick）。
	if s.hasConditions() && !s.CondDisabled {
		f := d.features()
		d.mu.Lock()
		known, sat, failKind := f.condKnown[s.ID], f.condPrev[s.ID], f.condFailKind[s.ID]
		d.mu.Unlock()
		if fresh || !known {
			// 还没评估过（手动启动赶在首轮条件检查前）或手动
			// 启动要求新鲜读数：现评一次，结果记回缓存，避免
			// 没连 WiFi 也先启动再被停。
			sat2, known2, _, kind2 := evalCondSetKindMulti(serviceCondSet(s), time.Now(), chargingState, d.cachedWifiSSIDs, deviceUnlocked)
			if !known && known2 {
				// 还没有确认基线：现评结果作基线。已有基线时
				// 单次新鲜读数只判本次手动启动，不覆盖已确认
				// 状态——抖动读数写回 condPrev 会绕过驻留防抖
				// 制造假翻转（1.0.196）。
				d.mu.Lock()
				f.condPrev[s.ID], f.condKnown[s.ID], f.condFailKind[s.ID] = sat2, true, kind2
				d.mu.Unlock()
			}
			known, sat, failKind = known2, sat2, kind2
		}
		if !known || !sat {
			return false, condWaitReasonKind(s, failKind)
		}
	}
	if s.StartAfterUnlock && !deviceUnlocked() {
		return false, "等待解锁"
	}
	if s.DependsOn != "" && !d.dependencyReadyWithApp(s.DependsOn, appFound) {
		dep, _ := d.svcByID(s.DependsOn)
		return false, "等待依赖服务 " + dep.Name + " 就绪"
	}
	return true, ""
}

// condWaitReason 条件未满足时给具体等待原因，状态里直接显示。
// kind 是实际不满足的那个条件；未知（读不到/旧状态无记录）
// 时退回按配置顺序猜一个。
func condWaitReasonKind(s Service, kind string) string {
	switch kind {
	case "wifi":
		return "等待 WiFi " + s.CondWifiSSID
	case "charging":
		return "等待充电"
	case "time":
		return "等待定时窗口 " + s.CondTimeStart + "-" + s.CondTimeEnd
	}
	if s.CondWifiSSID != "" {
		return "等待 WiFi " + s.CondWifiSSID
	}
	if s.CondCharging {
		return "等待充电"
	}
	if s.CondTimeStart != "" {
		return "等待定时窗口 " + s.CondTimeStart + "-" + s.CondTimeEnd
	}
	return "运行条件未满足"
}

// gateBlocked 记录一次被门控挡住的启动：记 phase=waiting 等门
// 开后由 featureTick 拉起，等待原因只在变化时记日志。已启动
// （started）与手动停抑制（suppressed）不覆盖：抑制被等门
// 覆盖的话，停失败恢复 desired 后门一开就会把手动停的服务
// 又拉起来。阶段变化落盘，守护进程重启不丢等待意图。
func (d *Daemon) gateBlocked(s Service, reason string) {
	f := d.features()
	d.mu.Lock()
	if f.phase[s.ID] == phaseSuppressed {
		// 手动停抑制中：不记等待、不记日志，门开也不拉起，
		// 直到手动启动或改条件值重新保存解除抑制。
		d.mu.Unlock()
		return
	}
	phaseChanged := false
	if f.phase[s.ID] != phaseStarted && f.phase[s.ID] != phaseWaiting {
		f.phase[s.ID] = phaseWaiting
		phaseChanged = true
	}
	changed := f.gateLogged[s.ID] != reason
	f.gateLogged[s.ID] = reason
	d.mu.Unlock()
	if changed {
		d.svcLog(s, "%s %s", s.Name, reason)
	}
	if phaseChanged {
		d.saveState()
	}
}

// earliestCandidateAtLocked 服务条件/事件任务候选里最早的
// 首次出现时刻。调用方须持有 d.mu。候选确认时点由它决定：
// 旧版只看服务候选，wifi@ 任务候选没有采样唤醒，事件驱动
// 下第二票要等 5 分钟兜底轮询才确认，任务触发同样慢。
func earliestCandidateAtLocked(f *featureState) (time.Time, bool) {
	var earliest time.Time
	for _, at := range f.condCandAt {
		if earliest.IsZero() || at.Before(earliest) {
			earliest = at
		}
	}
	for _, at := range f.taskEventCandAt {
		if earliest.IsZero() || at.Before(earliest) {
			earliest = at
		}
	}
	return earliest, !earliest.IsZero()
}

// condCandidateMaxAge 候选存活上限：读数长期未知（WiFi 一直
// 扫描/漫游、充电读不到）时，候选不能无限滞留把主循环拖在
// 1-2 秒采样上反复 fork cmd wifi status。超过上限丢弃候选、
// 保持上次确认状态，之后靠事件/兜底评估重新发现翻转。
const condCandidateMaxAge = 2 * time.Minute

// candidateSampleInterval 候选确认采样间隔随候选年龄退避：
// 刚出现时 2 秒确认（正常翻转约 3 秒动作不变），未知读数让
// 候选滞留越久采样越疏，不长期 1-2 秒 fork。
func candidateSampleInterval(age time.Duration) time.Duration {
	switch {
	case age < 10*time.Second:
		return condSampleEvery
	case age < 30*time.Second:
		return 5 * time.Second
	case age < time.Minute:
		return 15 * time.Second
	default:
		return 30 * time.Second
	}
}

// candidateConfirmWait 距候选确认采样还要等多久：采样间隔
// （随年龄退避）剩余与驻留终点（候选+condDwell）剩余取小者。
// 驻留已满但距上次评估不足 1 秒时等满 1 秒——WiFi 读数有
// 1 秒缓存，太早采样会拿缓存里的旧值当确认票；候选已滞留
// 进入退避档后不再套这条 1 秒下限。
func candidateConfirmWait(now, lastTick, candAt time.Time) time.Duration {
	interval := candidateSampleInterval(now.Sub(candAt))
	wait := interval - now.Sub(lastTick)
	if dwellWait := candAt.Add(condDwell).Sub(now); dwellWait < wait {
		wait = dwellWait
	}
	if wait <= 0 && interval <= condSampleEvery {
		if fresh := time.Second - now.Sub(lastTick); fresh > wait {
			wait = fresh
		}
	}
	return wait
}

// condSampleDue 候选确认采样是否到点：距上次评估满采样
// 间隔（随候选年龄退避），或驻留已满且距上次评估至少 1 秒
// （缓存已过期、读数新鲜；仅候选刚出现那档）。后者保证事件
// 串把 lastCondTick 推后时确认仍落在候选+2 秒附近，不被
// 采样间隔再拖一轮。
func condSampleDue(now, lastTick, candAt time.Time, hasCandidate bool) bool {
	if !hasCandidate {
		return false
	}
	if now.Sub(lastTick) >= candidateSampleInterval(now.Sub(candAt)) {
		return true
	}
	return now.Sub(candAt) < 10*time.Second &&
		!now.Before(candAt.Add(condDwell)) && now.Sub(lastTick) >= time.Second
}

// condNeeds 本轮真正需要评估的条件类别：决定兜底节奏与
// 是否值得跑一轮条件评估。规则已禁用（CondDisabled）/隐藏
// 服务不算；等补跑任务与应用压制观察也算（事件到达要处理）。
type condNeeds struct {
	wifi, charging, unlock, timeWin bool
	any                             bool // 有任一条件/事件任务/等补跑/压制观察要评估
}

// condNeedsLocked 调用方须持有 d.mu（读 phase/tstate/appSuppress）。
func (d *Daemon) condNeedsLocked(cfg Config, f *featureState) condNeeds {
	var n condNeeds
	for _, s := range cfg.Services {
		if s.Hidden {
			continue
		}
		if s.hasConditions() && !s.CondDisabled {
			n.any = true
			n.wifi = n.wifi || s.CondWifiSSID != ""
			n.charging = n.charging || s.CondCharging
			n.timeWin = n.timeWin || s.CondTimeStart != ""
		}
		if f.phase[s.ID] == phaseWaiting && s.StartAfterUnlock {
			n.any, n.unlock = true, true
		}
		if f.appSuppress[s.ID] {
			n.any = true
		}
	}
	for _, tk := range cfg.Tasks {
		if !tk.Enabled {
			continue
		}
		if tk.hasConditions() || isEventTrigger(tk.Trigger) || d.tstate[tk.ID].PendingCond {
			n.any = true
			n.wifi = n.wifi || tk.CondWifiSSID != "" || len(tk.Trigger) > 5 && tk.Trigger[:5] == "wifi@"
			n.charging = n.charging || tk.CondCharging || tk.Trigger == "charging@"
			n.unlock = n.unlock || tk.CondUnlock || tk.Trigger == "unlock@"
		}
	}
	return n
}

// condFallbackLocked 条件评估兜底间隔（调用方持 mu）：需要的
// 事件源都活着时 5 分钟漏报兜底；缺哪类源，哪类条件沿用
// 15 秒兜底评估（功能不丢）。无条件要评估返回 0。
func (d *Daemon) condFallbackLocked(n condNeeds) time.Duration {
	if !n.any {
		return 0
	}
	if n.wifi && !d.envWifiOn || n.charging && !d.envChargeOn || n.unlock && !d.envUnlockOn {
		return condFallbackEvery
	}
	return 5 * time.Minute
}

// timeWindowBoundaries 一个定时窗口在某天的起止时刻。
func timeWindowBoundaries(s Service, day time.Time) []time.Time {
	var out []time.Time
	for _, hm := range []string{s.CondTimeStart, s.CondTimeEnd} {
		if mins, ok := parseHHMM(hm); ok {
			out = append(out, time.Date(day.Year(), day.Month(), day.Day(), mins/60, mins%60, 0, 0, day.Location()))
		}
	}
	return out
}

// nextTimeBoundary 下一个定时窗口起止时刻：时间条件没有环境
// 事件，靠主循环在边界醒来评估，不靠轮询。无时间条件返回零。
func nextTimeBoundary(cfg Config, now time.Time) (time.Time, bool) {
	var next time.Time
	for _, s := range cfg.Services {
		if s.Hidden || s.CondDisabled || s.CondTimeStart == "" {
			continue
		}
		for _, day := range []time.Time{now, now.AddDate(0, 0, 1)} {
			for _, b := range timeWindowBoundaries(s, day) {
				if b.After(now) && (next.IsZero() || b.Before(next)) {
					next = b
				}
			}
		}
	}
	return next, !next.IsZero()
}

// timeBoundaryCrossed 上次评估后是否跨过定时窗口边界：跨过
// 就评估（主循环在边界被唤醒时不被兜底限频挡住）。
func timeBoundaryCrossed(cfg Config, last, now time.Time) bool {
	if last.IsZero() {
		return false
	}
	for _, s := range cfg.Services {
		if s.Hidden || s.CondDisabled || s.CondTimeStart == "" {
			continue
		}
		for _, day := range []time.Time{last, now} {
			for _, b := range timeWindowBoundaries(s, day) {
				if b.After(last) && !b.After(now) {
					return true
				}
			}
		}
	}
	return false
}

// suppressObserveEvery 压制观察短周期：已置压制/手动停抑制/
// 条件已确认不满足的应用服务，外部无界面复活要在数秒内被
// 压制，不能等条件兜底（事件源活着时 5 分钟）或监督间隔。
const suppressObserveEvery = 2 * time.Second

// needsSuppressObserveLocked 是否有应用服务需要短周期压制
// 观察。调用方须持有 d.mu。只认已进入压制语义的服务
// （appSuppress/抑制/条件不满足/消失待确认），普通运行中
// 的应用服务不因此被 2 秒一扫。
func (d *Daemon) needsSuppressObserveLocked(cfg Config, f *featureState) bool {
	for _, s := range cfg.Services {
		if s.Hidden || s.Kind != "app" || appPkgOf(s) == "" {
			continue
		}
		if f.appSuppress[s.ID] || f.phase[s.ID] == phaseSuppressed || f.appGoneMisses[s.ID] > 0 {
			return true
		}
		if s.hasConditions() && !s.CondDisabled && f.condKnown[s.ID] && !f.condPrev[s.ID] {
			return true
		}
	}
	return false
}

// waitingNextAtLocked 等门服务下一次复核时刻：上次复核后
// 1 秒，启动失败退避中的等到退避到期。无等门服务返回零。
// 调用方须持有 d.mu。
func (d *Daemon) waitingNextAtLocked(f *featureState) time.Time {
	var next time.Time
	for _, s := range d.cfg.Services {
		if s.Hidden || f.phase[s.ID] != phaseWaiting || !d.desired[s.ID] {
			continue
		}
		// 只为依赖/解锁/启动退避/等启动的 waiting 设 1 秒
		// 复核：纯条件 waiting 靠环境事件与兜底评估，不必
		// 每秒醒来扫进程。
		if s.DependsOn == "" && !s.StartAfterUnlock && f.startRetryAt[s.ID].IsZero() &&
			f.gateLogged[s.ID] != "等待启动" {
			continue
		}
		at := f.lastWaitingAt.Add(time.Second)
		if f.lastWaitingAt.IsZero() {
			at = time.Now()
		}
		if retry := f.startRetryAt[s.ID]; retry.After(at) {
			at = retry
		}
		if next.IsZero() || at.Before(next) {
			next = at
		}
	}
	return next
}

// nextFeatureWait 主循环下一次需要醒来的间隔：候选确认、
// 定时窗口边界、条件兜底、等门复核（依赖就绪后约 1 秒
// 拉起）、压制观察、到点探活，取最早；
// 都没有返回 0（不影响原节奏）。定时器不拿唤醒锁，息屏
// 挂起时自然停。
func (d *Daemon) nextFeatureWait() time.Duration {
	// 主循环每轮都调：只在锁内读标量，不深拷贝整份配置
	// （snapshot 会克隆全部服务/任务与字符串切片）。
	f := d.features()
	now := time.Now()
	var wait time.Duration
	consider := func(t time.Duration) {
		if t < 200*time.Millisecond {
			t = 200 * time.Millisecond
		}
		if wait == 0 || t < wait {
			wait = t
		}
	}
	d.mu.Lock()
	lastTick := f.lastCondTick
	needs := d.condNeedsLocked(d.cfg, f)
	every := d.condFallbackLocked(needs)
	// 探活只为期望运行的服务、或被期望运行/等门下级依赖的
	// 服务唤醒：闲置服务的探活不该让主循环按探活间隔空醒。
	neededDeps := map[string]bool{}
	for _, s := range d.cfg.Services {
		if !s.Hidden && s.DependsOn != "" && (d.desired[s.ID] || f.phase[s.ID] == phaseWaiting) {
			neededDeps[s.DependsOn] = true
		}
	}
	var healthWaits []time.Duration
	for _, s := range d.cfg.Services {
		if s.Hidden || s.HealthKind == "" || !d.desired[s.ID] && !neededDeps[s.ID] {
			continue
		}
		if next, ok := f.healthNext[s.ID]; !ok {
			healthWaits = append(healthWaits, time.Second)
		} else if next.After(now) {
			healthWaits = append(healthWaits, time.Until(next))
		} else {
			healthWaits = append(healthWaits, 200*time.Millisecond)
		}
	}
	candAt, hasCandidate := earliestCandidateAtLocked(f)
	recheckAt := f.waitingRecheckAt
	waitingAt := d.waitingNextAtLocked(f)
	suppressObserve := d.needsSuppressObserveLocked(d.cfg, f)
	lastSuppressAt := f.lastSuppressAt
	boundary, hasBoundary := nextTimeBoundary(d.cfg, now)
	d.mu.Unlock()
	if every > 0 {
		// 条件等待按上次评估时刻算剩余，不是从现在起再等满
		// 一个间隔：主循环被别的事频繁唤醒时，满间隔等待会
		// 被反复推后（1.0.191 真机）。
		condWait := every
		if !lastTick.IsZero() {
			condWait = time.Until(lastTick.Add(every))
		}
		// 有候选待确认：唤醒提前到确认采样时点（候选+2 秒），
		// 不等兜底。按绝对时点算剩余，主循环被别的事频繁
		// 唤醒也不会把确认推后。
		if hasCandidate {
			if w := candidateConfirmWait(now, lastTick, candAt); w < condWait {
				condWait = w
			}
		}
		consider(condWait)
	}
	if hasBoundary {
		consider(time.Until(boundary))
	}
	if !recheckAt.IsZero() {
		consider(time.Until(recheckAt))
	}
	if !waitingAt.IsZero() {
		consider(time.Until(waitingAt))
	}
	if suppressObserve {
		if lastSuppressAt.IsZero() {
			consider(200 * time.Millisecond)
		} else {
			consider(time.Until(lastSuppressAt.Add(suppressObserveEvery)))
		}
	}
	for _, w := range healthWaits {
		consider(w)
	}
	return wait
}

// featureTick 主循环周期调用：条件评估、探活、等门服务拉起。
// 阻塞操作（探活网络、WiFi 命令）都在这里做；探活一轮最多
// 一个（单次最坏约 3 秒），其余到点的下一轮（200ms 后）再探，
// 不让 N 个探活串行堵住主循环 N×3 秒。真正的启动/停止放
// goroutine，不堵主循环。一轮内的 WiFi/充电/解锁读数与包名
// 扫描各只做一次，全部服务/任务共用同一份快照。
func (d *Daemon) featureTick(now time.Time) {
	cfg := d.snapshot()
	f := d.features()
	// 条件评估事件触发为主：环境事件/规则变更（condForce）、
	// 候选确认采样、定时窗口边界、兜底到期才评估。主循环因
	// 监督/任务/探活醒来不顺带重评条件（那是隐藏轮询，每次
	// 都 fork cmd wifi status）。探活走自己的间隔（假死只能
	// 主动探）。等门复核限频 1 秒，被限频跳过时记一次性补
	// 唤醒时刻（waitingRecheckAt），依赖刚起来的拉起最多晚
	// 1 秒且不轮询。
	d.mu.Lock()
	if d.condWifiFresh.Swap(false) {
		// 环境事件刚到：失效 WiFi 1 秒缓存，本轮现读。否则事件
		// 唤醒的评估可能吃到事件前的旧 SSID、不产生候选，之后
		// 又没有新事件，翻转要等兜底才被发现。
		f.wifiCacheAt = time.Time{}
	}
	needs := d.condNeedsLocked(cfg, f)
	every := d.condFallbackLocked(needs)
	doCond := needs.any && (d.condForce.Swap(false) || f.lastCondTick.IsZero() ||
		every > 0 && now.Sub(f.lastCondTick) >= every ||
		timeBoundaryCrossed(cfg, f.lastCondTick, now))
	if !needs.any {
		d.condForce.Store(false)
	}
	if !doCond && needs.any {
		candAt, hasCandidate := earliestCandidateAtLocked(f)
		if condSampleDue(now, f.lastCondTick, candAt, hasCandidate) {
			// 防抖驻留采样：候选出现后 2 秒确认采样，读数抖回
			// 旧状态取消候选，未知不翻转（见 condDwell）。
			doCond = true
		}
	}
	if doCond {
		f.lastCondTick = now
	}
	hasWaiting := false
	for _, ph := range f.phase {
		if ph == phaseWaiting {
			hasWaiting = true
			break
		}
	}
	// 压制观察短周期：已进入压制语义的应用服务每 2 秒观察
	// 一次，外部复活不等条件兜底/监督间隔（nextFeatureWait
	// 同步纳入这个时点）。
	doSuppress := d.needsSuppressObserveLocked(cfg, f) &&
		(f.lastSuppressAt.IsZero() || now.Sub(f.lastSuppressAt) >= suppressObserveEvery)
	if doSuppress {
		f.lastSuppressAt = now
	}
	doWaiting := hasWaiting && (f.lastWaitingAt.IsZero() || now.Sub(f.lastWaitingAt) >= time.Second)
	if doWaiting {
		f.lastWaitingAt = now
		f.waitingRecheckAt = time.Time{}
	} else if hasWaiting {
		f.waitingRecheckAt = f.lastWaitingAt.Add(time.Second)
	} else {
		f.waitingRecheckAt = time.Time{}
	}
	// 本轮要扫的包名：观察对象、等门服务、到点探活的应用
	// 服务，以及等门/期望运行服务的依赖应用服务。
	var appPkgs []string
	neededDeps := map[string]bool{}
	for _, s := range cfg.Services {
		if s.Hidden {
			continue
		}
		if s.DependsOn != "" && (d.desired[s.ID] || f.phase[s.ID] == phaseWaiting) {
			neededDeps[s.DependsOn] = true
		}
	}
	for _, s := range cfg.Services {
		if s.Hidden || s.Kind != "app" {
			continue
		}
		pkg := appPkgOf(s)
		if pkg == "" {
			continue
		}
		ph := f.phase[s.ID]
		observe := (doCond || doSuppress) && (d.desired[s.ID] || ph == phaseStarted || ph == phaseWaiting || ph == phaseSuppressed || s.hasConditions() && !s.CondDisabled)
		healthDue := false
		if s.HealthKind != "" && (d.desired[s.ID] || neededDeps[s.ID]) {
			// 首探立即探：还没排过探活时刻的依赖服务不能先
			// 推迟一个间隔，下级等就绪等的是它。
			if next, scheduled := f.healthNext[s.ID]; !scheduled || !now.Before(next) {
				healthDue = true
			}
		}
		if observe || (doWaiting && ph == phaseWaiting) || healthDue || neededDeps[s.ID] {
			appPkgs = append(appPkgs, pkg)
		}
	}
	d.mu.Unlock()
	appFound := scanAppPackages(appPkgs)
	resolved := map[string][]int{}
	resolve := func(s Service) []int {
		if pids, ok := resolved[s.ID]; ok {
			return pids
		}
		pids := d.pidsOfWithApp(s, nil, appFound)
		resolved[s.ID] = pids
		return pids
	}
	topFn := lazyTopLookup()

	ssidsFn, chargingFn, unlockFn := d.condReadersMulti()

	healthProbed := false
	for _, s := range cfg.Services {
		if s.Hidden {
			continue
		}
		// 应用服务通用压制观察（1.0.196）：条件轮或压制短
		// 周期观察轮下观察
		// 包名进程，外部无界面复活及时压制，不等监督间隔
		// （用户监督可设 360 秒）。只观察本轮已启动/等门/抑制
		// 或带条件的应用服务，不扫无关应用。
		if (doCond || doSuppress) && s.Kind == "app" && appPkgOf(s) != "" {
			d.mu.Lock()
			ph := f.phase[s.ID]
			wantObs := d.desired[s.ID]
			d.mu.Unlock()
			if wantObs || ph == phaseStarted || ph == phaseWaiting || ph == phaseSuppressed || s.hasConditions() && !s.CondDisabled {
				pids := resolve(s)
				d.observeAppProcess(s, pids)
				d.maybeSuppressAppTop(s, pids, topFn)
			}
		}

		// 条件评估与启停。规则已禁用（手动关）时整段跳过：
		// 条件翻转不再自动启停，直到手动开/重新保存规则。
		if s.hasConditions() && !s.CondDisabled && doCond {
			sat, known, _, failKind := evalCondSetKindMulti(serviceCondSet(s), now, chargingFn, ssidsFn, unlockFn)
			if known {
				// 防抖驻留（事件确认最小值，见 condDwell）：候选
				// 出现后 2 秒采样确认，两次已知读数一致且跨满
				// 驻留才确认翻转；驻留期内读数回到旧状态取消
				// 候选。首次评估直接确认（开机时条件状态就是
				// 基线，不等驻留）。
				d.mu.Lock()
				prevSat, hadKnown := f.condPrev[s.ID], f.condKnown[s.ID]
				if hadKnown && sat != prevSat {
					if f.condCandidate[s.ID] == sat && f.condCandCount[s.ID] > 0 {
						f.condCandCount[s.ID]++
					} else {
						f.condCandidate[s.ID] = sat
						f.condCandCount[s.ID] = 1
						f.condCandAt[s.ID] = now
					}
					if now.Sub(f.condCandAt[s.ID]) < condDwell || f.condCandCount[s.ID] < 2 {
						known = false // 驻留未满，本轮不动作
					} else {
						f.condCandCount[s.ID] = 0
						delete(f.condCandAt, s.ID)
					}
				} else {
					f.condCandCount[s.ID] = 0
					delete(f.condCandAt, s.ID)
				}
				d.mu.Unlock()
				// 候选出现/取消不记日志（1.0.203 只留结果行）。
			}
			if !known {
				// 未知读数让候选长期滞留时按存活上限丢弃：
				// 保持上次确认状态，采样退避见
				// candidateSampleInterval，不长期 fork。
				d.mu.Lock()
				if at, has := f.condCandAt[s.ID]; has && now.Sub(at) > condCandidateMaxAge {
					f.condCandCount[s.ID] = 0
					delete(f.condCandAt, s.ID)
				}
				d.mu.Unlock()
			}
			// 未知读数：保持上次确认状态，候选驻留不计数不取消
			// （存活上限内），下次已知读数继续判定（1.0.196）。
			if known {
				d.mu.Lock()
				prev, prevKnown := f.condPrev[s.ID], f.condKnown[s.ID]
				f.condPrev[s.ID], f.condKnown[s.ID], f.condFailKind[s.ID] = sat, true, failKind
				phase := f.phase[s.ID]
				suppressed := phase == phaseSuppressed
				d.mu.Unlock()
				transition := sat && (!prevKnown || !prev)
				if prevKnown && sat != prev && sat {
					// 真实持续翻转到满足是新一轮周期：外杀压制
					// 解除，条件拉起照常（手动杀语义③）。
					d.mu.Lock()
					delete(f.appSuppress, s.ID)
					d.mu.Unlock()
				}
				// suppressed 不靠条件翻转解除：手动停同时禁用
				// 条件规则，本段在 CondDisabled 时整段跳过，
				// 翻转解除不可达；解除只走手动启动/改条件重存。
				running := len(resolve(s)) > 0
				if transition && prevKnown && !prev && !running && phase == phaseStarted {
					// 上一轮条件周期已确认结束（prev=false）且进程
					// 不在跑：started 是上一轮的残留，清掉再判本轮
					// 拉起。否则没开崩溃守护的服务会被 started 守卫
					// 挡住、条件翻转回来也不启动。进程还在跑（停止
					// 失败/手动打开）时保留 started。
					d.mu.Lock()
					if f.phase[s.ID] == phaseStarted {
						delete(f.phase, s.ID)
					}
					d.mu.Unlock()
					phase = ""
				}
				if !prevKnown && running && s.Auto && phase != phaseSuppressed {
					// 首次评估时已在跑的自启条件服务（开机序列拉起的）：
					// 记本轮已启动，条件不满足时自动停。
					d.mu.Lock()
					f.phase[s.ID] = phaseStarted
					phase = phaseStarted
					d.mu.Unlock()
				}
				// 只在条件跃迁到满足时拉起：条件持续满足期间服务
				// 崩溃归崩溃守护管，没开守护的不被条件反复复活。
				// 本轮已启动过（phase=started）且没开崩溃守护时，
				// 即使是首轮评估的假翻转（condPrev 缺失）也不拉起：
				// 划卡杀掉的应用只能等条件真翻转一轮或手动启动
				// （1.0.195）。
				if transition && !running && !suppressed && !(phase == phaseStarted && !s.Restart) {
					d.mu.Lock()
					booting := d.booting[s.ID]
					d.mu.Unlock()
					// 规则启用（有条件且未手动禁用）本身就是运行
					// 意图：保存即启用、冷启动条件满足自动启动，
					// 不看 Auto/desired。手动关禁用后整段不评估。
					d.markDesired(s.ID, true)
					if ok, reason := d.startGateWithApp(s, appFound); !ok {
						d.gateBlocked(s, reason)
					} else if booting {
						// 开机拉起在途时条件翻转：记 waiting，
						// 开机流程结束（booting 清掉）后等门
						// 复核拉起，本次翻转不丢。
						d.gateBlocked(s, "等待启动")
					} else if !d.goStartFeature(s) {
						// 上一次启动还在途（waitReady 最长
						// 约 10 秒）：本次翻转不能就此丢掉，
						// 记 waiting 等在途启动收敛后重试。
						d.gateBlocked(s, "等待启动")
					}
				}
				d.mu.Lock()
				wantRun := d.desired[s.ID]
				userOpened := f.appUserOpened[s.ID]
				d.mu.Unlock()
				if !sat && running && (wantRun || phase == phaseStarted) && !userOpened {
					// 条件不满足自动停。phase=started 保留到进程
					// 真正消失才清：停止失败时下一轮靠它重试，
					// 旧版先清 phase、desired 又为假（认领的服务）
					// 时停失败就再也不重试，服务顶着不满足的
					// 条件一直跑。
					// 结果行由 goStopFeature 停成功后记“已停止”，
					// 失败记失败原因，这里不预记。
					d.goStopFeature(s)
				} else if !sat && !running && phase == phaseStarted {
					// 条件周期结束：回到 idle，下个周期翻转重新拉起。
					d.mu.Lock()
					if f.phase[s.ID] == phaseStarted {
						delete(f.phase, s.ID)
					}
					d.mu.Unlock()
				}
			}
		}

		// 健康探活：探 desired 的、被期望运行下级依赖的（依赖
		// 外部在跑但没人探的话，healthSeen 永远为假，下级永远
		// 等不到就绪）；手动停的不探不拉。一轮最多探一个。
		if s.HealthKind != "" {
			d.mu.Lock()
			want := d.desired[s.ID] || neededDeps[s.ID]
			next, scheduled := f.healthNext[s.ID]
			d.mu.Unlock()
			if !scheduled && want {
				// 首探立即探，不先推迟一个间隔：依赖下级
				// 等就绪、desired 服务假死判定都等这一探。
				next, scheduled = now, true
				d.mu.Lock()
				f.healthNext[s.ID] = now
				d.mu.Unlock()
			}
			if scheduled && !now.Before(next) {
				if want && !healthProbed {
					healthProbed = true
					d.runHealthProbePIDs(s, now, resolve(s))
				} else if !want {
					d.mu.Lock()
					f.healthNext[s.ID] = now.Add(s.healthInterval())
					d.mu.Unlock()
				}
				// want 但本轮已探过一个：healthNext 留在过去，
				// nextFeatureWait 200ms 后唤醒再探这一个。
			}
		}
	}

	if doCond {
		d.featureTickTasksMulti(now, ssidsFn, chargingFn, unlockFn)
	}

	// 等门的服务：门开了就拉起。
	if doWaiting {
		d.mu.Lock()
		pendingIDs := make([]string, 0)
		for id, ph := range f.phase {
			if ph == phaseWaiting {
				pendingIDs = append(pendingIDs, id)
			}
		}
		d.mu.Unlock()
		for _, id := range pendingIDs {
			s, found := d.svcByID(id)
			clearWaiting := func() {
				d.mu.Lock()
				if f.phase[id] == phaseWaiting {
					delete(f.phase, id)
				}
				delete(f.gateLogged, id)
				d.mu.Unlock()
			}
			if !found || s.Hidden {
				clearWaiting()
				continue
			}
			d.mu.Lock()
			want := d.desired[id]
			booting := d.booting[id]
			stillWaiting := f.phase[id] == phaseWaiting
			retryAt := f.startRetryAt[id]
			d.mu.Unlock()
			if !stillWaiting {
				continue
			}
			if !want {
				clearWaiting()
				continue
			}
			if pids := resolve(s); len(pids) > 0 {
				// 等门期间进程已在跑（门开前被外部拉起，或 Ayu-go
				// 刚拉起还没来得及消费等门标记）：转 phaseStarted
				// 不删阶段。删掉的话阶段丢失，之后划卡杀掉进程，
				// 开机/条件等路径会把它当新周期误拉起（1.0.195）。
				d.observeAppProcess(s, pids)
				d.mu.Lock()
				if f.phase[id] == phaseWaiting {
					f.phase[id] = phaseStarted
				}
				delete(f.gateLogged, id)
				delete(f.startFailCount, id)
				delete(f.startRetryAt, id)
				d.mu.Unlock()
				d.saveState()
				continue
			}
			if booting {
				continue
			}
			if now.Before(retryAt) {
				// 上次条件/等门启动失败的退避未到期：保留
				// waiting，到期由 nextFeatureWait 唤醒重试。
				continue
			}
			if ok, reason := d.startGateWithApp(s, appFound); ok {
				// 派发后不先清 waiting：启动成功由 startSvc
				// 记 phaseStarted，失败由 goStartFeature 回置
				// waiting 带退避重试，先清会把失败丢掉。
				d.goStartFeature(s)
			} else {
				d.gateBlocked(s, reason)
			}
		}
	}
	if doCond {
		// 条件标记落盘（saveState 对相同内容去重）：守护进程被
		// 重启后靠它恢复，不把首轮评估当翻转复活外杀服务。
		d.saveState()
	}
}

// healthKillTargets 返回 left 与 targets 的交集：探活延迟强杀
// 只认判假死时那批 PID，等待期间新起的进程不在交集里、不误杀。
func healthKillTargets(left, targets []int) []int {
	set := make(map[int]bool, len(targets))
	for _, p := range targets {
		set[p] = true
	}
	var out []int
	for _, p := range left {
		if set[p] {
			out = append(out, p)
		}
	}
	return out
}

// runHealthProbePIDs 做一次探活并处理连续失败：达阈值时杀进程，
// 交给现有监督/退避机制重启（desired 保持 true，重启预算照常计）。
// pids 是调用方本轮已解析的进程集合，不再重复扫进程。
func (d *Daemon) runHealthProbePIDs(s Service, now time.Time, pids []int) {
	// 启动宽限：进程刚起来端口可能还没监听，宽限取探活间隔
	// 与 30 秒的较小值。首探不推迟：立即探，通了依赖下级
	// 马上就绪；宽限内探失败不计数（慢启动不误判假死），
	// 记 healthOK=false 并在宽限内短周期复探。
	grace := s.healthInterval()
	if grace > 30*time.Second {
		grace = 30 * time.Second
	}
	var up time.Duration
	for _, pid := range pids {
		if u := procUptime(pid); u > up {
			up = u
		}
	}
	if len(pids) == 0 {
		// 没在跑不探：崩溃重启归监督器，探活只管假死。旧探活
		// 结论一并清掉：留着的话服务下次起来、还没探过时，
		// dependencyReady 会拿上一轮的 healthOK 放行下级。
		f := d.features()
		d.mu.Lock()
		f.healthNext[s.ID] = now.Add(s.healthInterval())
		f.healthFails[s.ID] = 0
		delete(f.healthSeen, s.ID)
		delete(f.healthOK, s.ID)
		delete(f.healthAlerted, s.ID)
		d.mu.Unlock()
		return
	}
	ok := probeHealth(s)
	if !ok && up > 0 && up < grace {
		f := d.features()
		next := grace - up
		if next > 5*time.Second {
			next = 5 * time.Second
		}
		d.mu.Lock()
		f.healthNext[s.ID] = now.Add(next)
		f.healthSeen[s.ID] = true
		f.healthOK[s.ID] = false
		f.healthFails[s.ID] = 0
		d.mu.Unlock()
		return
	}
	f := d.features()
	d.mu.Lock()
	f.healthNext[s.ID] = now.Add(s.healthInterval())
	f.healthSeen[s.ID] = true
	f.healthOK[s.ID] = ok
	if ok {
		f.healthFails[s.ID] = 0
		delete(f.healthAlerted, s.ID)
		d.mu.Unlock()
		return
	}
	f.healthFails[s.ID]++
	fails := f.healthFails[s.ID]
	d.mu.Unlock()
	// 单次探活失败不记日志，达阈值才记结果行。
	if fails < s.healthFailLimit() {
		return
	}
	// 达阈值：清计数。kill 只对 desired=true 的服务：仅被下级
	// 依赖才探的外部进程（dep-only）不杀，只记 healthOK=false
	// 让下级继续等，通知限频（本轮失败只发一次，探活恢复清）；
	// desired 但没开崩溃守护的同样不杀、不重复通知。
	d.mu.Lock()
	f.healthFails[s.ID] = 0
	f.healthOK[s.ID] = false
	want := d.desired[s.ID]
	alerted := f.healthAlerted[s.ID]
	if !want || !s.Restart {
		f.healthAlerted[s.ID] = true
	}
	d.mu.Unlock()
	if !want {
		if !alerted {
			d.svcLog(s, "%s 探活失败（仅被依赖，未期望运行，不重启）", s.Name)
			d.notifyApp("svc_"+s.ID, "服务异常："+s.Name+" 探活失败", "依赖它的服务在等待它恢复")
		}
		return
	}
	if !s.Restart {
		if !alerted {
			d.svcLog(s, "%s 探活失败，未开崩溃守护", s.Name)
			d.notifyApp("svc_"+s.ID, "服务异常："+s.Name+" 探活失败", "未开崩溃守护，等待手动处理")
		}
		return
	}
	d.svcLog(s, "%s 探活失败，重启", s.Name)
	d.notifyApp("svc_"+s.ID, "服务异常："+s.Name+" 探活失败", "守护进程正在重新启动…")
	killPids := d.pidsOf(s)
	if len(killPids) > 0 {
		d.opMu.Lock()
		d.killSvc(s.ID, killPids, s.stopSig())
		d.opMu.Unlock()
		// 给进程一点退出时间还没退就强杀，避免假死进程占着端口
		// 让监督器拉起的新进程撞端口守卫。只强杀这次判假死的
		// 那批 PID：3 秒里用户可能已手动停掉又重新启动，pidsOf
		// 查到的是新进程，照单全杀会把刚起来的服务杀掉。
		// 纳入 opsWG，守护进程退出时能等它收敛。
		if d.opsAdd() {
			go func(targets []int) {
				defer d.opsWG.Done()
				time.Sleep(3 * time.Second)
				left := healthKillTargets(d.pidsOf(s), targets)
				if len(left) == 0 {
					return
				}
				d.mu.Lock()
				want := d.desired[s.ID]
				d.mu.Unlock()
				if want {
					d.opMu.Lock()
					d.killSvc(s.ID, left, 9)
					d.opMu.Unlock()
				}
			}(killPids)
		}
	}
	d.requestSupervision()
}

// startRetryDelay 条件/等门启动失败退避：5 秒起翻倍，60 秒封顶。
func startRetryDelay(failCount int) time.Duration {
	if failCount < 1 {
		failCount = 1
	}
	shift := failCount - 1
	if shift > 4 {
		shift = 4
	}
	delay := time.Duration(5<<uint(shift)) * time.Second
	if delay > 60*time.Second {
		delay = 60 * time.Second
	}
	return delay
}

// goStartFeature / goStopFeature 把条件/等门触发的启停放 goroutine，
// 纳入 opsWG，退出时能等收敛。同服务已有同类操作在途时不重复
// 派发：条件停止失败后每轮都会重试，停止命令不能并发重跑；
// 启动 waitReady 最长约 10 秒，期间等门/监督再派发只会堆积。
func (d *Daemon) goStartFeature(s Service) bool {
	f := d.features()
	d.mu.Lock()
	if f.startInFlight[s.ID] {
		d.mu.Unlock()
		return false
	}
	f.startInFlight[s.ID] = true
	d.mu.Unlock()
	if !d.opsAdd() {
		d.mu.Lock()
		delete(f.startInFlight, s.ID)
		d.mu.Unlock()
		return false
	}
	go func() {
		defer d.opsWG.Done()
		defer func() {
			d.mu.Lock()
			delete(f.startInFlight, s.ID)
			d.mu.Unlock()
		}()
		if msg, err := d.startSvc(s.ID, false); err != nil {
			d.svcLog(s, "%s 启动失败: %v", s.Name, err)
			// 条件/等门启动失败回置 waiting 带退避重试：不回置
			// 的话 phase 已被消费、desired 还在，没开崩溃守护
			// 的服务就此没人再拉。手动停抑制/已取消 desired
			// 的不复活。退避 5 秒起翻倍、60 秒封顶，
			// nextFeatureWait 纳入重试时点。
			running := false
			if cur, found := d.svcByID(s.ID); found {
				running = len(d.pidsOf(cur)) > 0
			}
			d.mu.Lock()
			want := d.desired[s.ID]
			suppressed := f.phase[s.ID] == phaseSuppressed
			if want && !suppressed && !running {
				f.startFailCount[s.ID]++
				f.startRetryAt[s.ID] = time.Now().Add(startRetryDelay(f.startFailCount[s.ID]))
				f.phase[s.ID] = phaseWaiting
			}
			d.mu.Unlock()
			want = want && !running
			if want && !suppressed {
				d.saveState()
				d.kick()
			}
		} else {
			d.mu.Lock()
			delete(f.startFailCount, s.ID)
			delete(f.startRetryAt, s.ID)
			d.mu.Unlock()
			if !strings.Contains(msg, "等待") {
				// 等待消息已由 gateBlocked 记过一句，不重复。
				d.svcLog(s, "%s", msg)
			}
		}
	}()
	return true
}

func (d *Daemon) goStopFeature(s Service) bool {
	f := d.features()
	d.mu.Lock()
	if f.stopInFlight[s.ID] {
		d.mu.Unlock()
		return false
	}
	f.stopInFlight[s.ID] = true
	d.mu.Unlock()
	if !d.opsAdd() {
		d.mu.Lock()
		delete(f.stopInFlight, s.ID)
		d.mu.Unlock()
		return false
	}
	go func() {
		defer d.opsWG.Done()
		defer func() {
			d.mu.Lock()
			delete(f.stopInFlight, s.ID)
			d.mu.Unlock()
		}()
		if _, err := d.stopSvcMode(s.ID, true); err != nil {
			d.svcLog(s, "%s 停止失败: %v", s.Name, err)
		} else {
			// 条件停止成功且条件仍不满足：本轮周期结束，phase
			// 回 idle。停止失败时保留 started，下一轮靠它重试；
			// 停止期间条件已翻转满足时不清除 started。
			d.mu.Lock()
			if f.phase[s.ID] == phaseStarted && f.condKnown[s.ID] && !f.condPrev[s.ID] {
				delete(f.phase, s.ID)
			}
			d.mu.Unlock()
			d.saveState()
		}
	}()
	return true
}

// waitingReasonWithApp 状态里显示服务在等什么：期望运行但没在跑
// 且门未开时给出原因；运行中但依赖已停时给出提示；其余为空。
func (d *Daemon) waitingReasonWithApp(s Service, running bool, appFound map[string][]int) string {
	if s.DependsOn != "" {
		if dep, found := d.svcByID(s.DependsOn); found && len(d.pidsOfWithApp(dep, nil, appFound)) == 0 {
			if running {
				return "依赖服务 " + dep.Name + " 已停止"
			}
		}
	}
	if running {
		return ""
	}
	d.mu.Lock()
	want := d.desired[s.ID]
	pending := d.feat != nil && d.feat.phase[s.ID] == phaseWaiting
	d.mu.Unlock()
	if !want && !pending {
		return ""
	}
	if ok, reason := d.startGateWithApp(s, appFound); !ok {
		return reason
	}
	if pending {
		return "等待启动"
	}
	return ""
}

// manualAlreadyRunning manualStartGate 的已在运行哨兵：调用方
// 见到它直接走 startSvc 报已在运行，不按等待处理。
const manualAlreadyRunning = "已在运行"

// manualStartGate 手动启动过全部硬门（条件/解锁/依赖）：已在
// 运行直接报已在运行（不记 waiting、不动 userOpened，条件
// 不满足也不把正在跑的服务记成等门）；门未开时记等待并返回
// 原因，门开后 featureTick 自动拉起；全开返回空串。
func (d *Daemon) manualStartGate(s Service) string {
	// 重取最新配置：调用方传的快照可能在 noteManualStart 清
	// CondDisabled 之前取的，拿旧快照判门会把条件门绕过去。
	if cur, found := d.svcByID(s.ID); found {
		s = cur
	}
	if len(d.pidsOf(s)) > 0 {
		return manualAlreadyRunning
	}
	if ok, reason := d.startGateMode(s, true); !ok {
		d.markDesired(s.ID, true)
		d.gateBlocked(s, reason)
		// desired+waiting 意图落盘：gateBlocked 只在阶段变化
		// 时落盘，阶段已是 waiting 时 desired 的变化也要存，
		// 否则守护进程重启后等待意图丢失。
		d.saveState()
		return reason
	}
	return ""
}

// noteManualStop 用户手动停止时调用：记抑制与压制、清等待
// 原因，并持久化禁用条件规则（手动开/重新保存才解除）。
func (d *Daemon) noteManualStop(id string) {
	f := d.features()
	d.mu.Lock()
	f.phase[id] = phaseSuppressed
	f.appSuppress[id] = true
	delete(f.appUserOpened, id)
	delete(f.appGoneMisses, id)
	delete(f.appGoneAt, id)
	delete(f.gateLogged, id)
	d.mu.Unlock()
	// 手动关开关 = 禁用条件规则，持久化跨冷启动（1.0.200）。
	// 值没变不写配置：每次手动停都 fsync 一遍 ayu.json 是白耗。
	if sv, found := d.svcByID(id); found && sv.hasConditions() && !sv.CondDisabled {
		if err := d.mutate(func(c *Config) error {
			if x := c.service(id); x != nil {
				x.CondDisabled = true
			}
			return nil
		}); err != nil {
			d.lg.Printf("%s 禁用条件规则保存失败: %v", sv.Name, err)
		}
	}
	d.saveState()
}

// noteManualStart 用户手动启动时调用：解除手动停抑制。条件仍是
// 硬门，手动拉起的服务条件不满足时照样自动停。
func (d *Daemon) noteManualStart(id string) {
	f := d.features()
	// 已在运行（用户手动打开界面放行的本代进程）时不清
	// appUserOpened：清掉的话条件不满足的下一轮会把用户正
	// 在用的应用自动停掉。
	running := false
	if sv, found := d.svcByID(id); found {
		running = len(d.pidsOf(sv)) > 0
	}
	d.mu.Lock()
	delete(f.phase, id)
	delete(f.appSuppress, id)
	if !running {
		delete(f.appUserOpened, id)
	}
	delete(f.appGoneMisses, id)
	delete(f.appGoneAt, id)
	d.mu.Unlock()
	if sv, found := d.svcByID(id); found && sv.CondDisabled {
		if err := d.mutate(func(c *Config) error {
			if x := c.service(id); x != nil {
				x.CondDisabled = false
			}
			return nil
		}); err != nil {
			d.lg.Printf("%s 启用条件规则保存失败: %v", sv.Name, err)
		}
	}
	d.saveState()
}

// ---- 定时任务事件触发与执行条件（1.0.182）----

func isEventTrigger(trigger string) bool {
	return strings.HasPrefix(trigger, "charging@") ||
		strings.HasPrefix(trigger, "wifi@") ||
		strings.HasPrefix(trigger, "unlock@")
}

// consumeTaskOccurrence 把本次到点记为已处理：跳过或转入等条件
// 补跑后，同一时刻不再反复判定到点。daily 类记 SchedDay，
// every 类以 LastUnix 为新基线。
func (d *Daemon) consumeTaskOccurrence(t Task, now time.Time, pending bool) {
	d.mu.Lock()
	ts := d.tstate[t.ID]
	ts.SchedDay = now.Format("2006-01-02")
	ts.LastUnix = now.Unix()
	ts.PendingCond = pending
	d.tstate[t.ID] = ts
	d.mu.Unlock()
	d.saveState()
}

// fireTask 任务到点/事件触发后过执行条件门：
//   - 条件满足：立即执行，清掉等补跑标记。
//   - 条件读不到（未知）：转等补跑，不跳过、不误跑。
//   - 条件不满足：CondMiss=skip 跳过本次；否则等条件满足补跑
//     （PendingCond 持久化，守护进程重启后继续等，条件满足即跑，
//     不设过期——用户选了补跑就是要跑到为止，禁用/删除任务可取消）。
func (d *Daemon) fireTask(t Task, now time.Time, ssidFn func() (string, bool), chargingFn func() (bool, bool), unlockFn func() bool) {
	d.fireTaskMulti(t, now, func() ([]string, bool) {
		v, known := ssidFn()
		if v == "" {
			return nil, known
		}
		return []string{v}, known
	}, chargingFn, unlockFn)
}

// fireTaskMulti 同 fireTask，WiFi 候选集合任一命中。
func (d *Daemon) fireTaskMulti(t Task, now time.Time, ssidsFn func() ([]string, bool), chargingFn func() (bool, bool), unlockFn func() bool) {
	if t.hasConditions() {
		sat, known, _, _ := evalCondSetKindMulti(taskCondSet(t), now, chargingFn, ssidsFn, unlockFn)
		if !known {
			d.lg.Printf("任务 %s 等待执行条件", t.Name)
			d.consumeTaskOccurrence(t, now, true)
			return
		}
		if !sat {
			if t.CondMiss == "skip" {
				d.lg.Printf("任务 %s 已跳过（执行条件不满足）", t.Name)
				d.consumeTaskOccurrence(t, now, false)
			} else {
				d.lg.Printf("任务 %s 等待执行条件", t.Name)
				d.consumeTaskOccurrence(t, now, true)
			}
			return
		}
	}
	d.mu.Lock()
	clearedPending := false
	if ts, ok := d.tstate[t.ID]; ok && ts.PendingCond {
		ts.PendingCond = false
		d.tstate[t.ID] = ts
		clearedPending = true
	}
	d.mu.Unlock()
	if d.beginTask(t, false) {
		// 结果行由 execTask 完成时记（已完成/失败），这里不记触发。
		go d.execTask(t, !t.NotifyFailOff)
	} else if clearedPending {
		// beginTask 没起来（已在执行/已删）时它不会落盘，
		// 待补跑清除要自己存，否则重启后又补跑一次。
		d.saveState()
	}
}

// taskEventState 读事件触发的当前状态：(是否满足, 是否可知)。
func taskEventState(t Task, ssidsFn func() ([]string, bool), chargingFn func() (bool, bool), unlockFn func() bool) (bool, bool) {
	switch {
	case strings.HasPrefix(t.Trigger, "charging@"):
		return chargingFn()
	case strings.HasPrefix(t.Trigger, "unlock@"):
		return unlockFn(), true
	case strings.HasPrefix(t.Trigger, "wifi@"):
		want := strings.TrimPrefix(t.Trigger, "wifi@")
		curs, known := ssidsFn()
		for _, cur := range curs {
			if cur == want {
				return known, known
			}
		}
		return false, known
	}
	return false, false
}

// featureTickTasks 事件触发与等补跑任务的检查（搭 featureTick
// 条件轮，事件触发为主、兜底为辅，不拿唤醒锁）。事件只在状态由不满足翻转到满足时跑一次；
// 首次观察只建立基线不触发（守护进程启动时已插电/已解锁不算新事件，
// 开机未解锁时基线为未解锁，解锁翻转会正常触发）。
func (d *Daemon) featureTickTasksMulti(now time.Time, ssidsFn func() ([]string, bool), chargingFn func() (bool, bool), unlockFn func() bool) {
	cfg := d.snapshot()
	f := d.features()
	for _, t := range cfg.Tasks {
		if !t.Enabled {
			continue
		}
		d.mu.Lock()
		busy := d.running[t.ID]
		pending := d.tstate[t.ID].PendingCond
		d.mu.Unlock()
		if busy {
			continue
		}
		if isEventTrigger(t.Trigger) {
			sat, known := taskEventState(t, ssidsFn, chargingFn, unlockFn)
			if known {
				// 防抖同服务条件（事件确认最小驻留）：候选出现后
				// 2 秒采样确认，两次已知读数一致且跨满 condDwell
				// 才确认，WiFi/充电抖动不重复触发；未知不计数不
				// 取消，抖回旧状态取消候选。基线首次直接确认。
				// 候选时刻入 taskEventCandAt，nextFeatureWait 据此
				// 把确认采样唤醒提前到候选+2 秒，不等兜底轮询。
				d.mu.Lock()
				prev, hadPrev := f.taskEventPrev[t.ID], f.taskEventKnown[t.ID]
				confirmed := true
				if hadPrev && sat != prev {
					if f.taskEventCand[t.ID] == sat && f.taskEventCandN[t.ID] > 0 {
						f.taskEventCandN[t.ID]++
					} else {
						f.taskEventCand[t.ID] = sat
						f.taskEventCandN[t.ID] = 1
						f.taskEventCandAt[t.ID] = now
					}
					if f.taskEventCandN[t.ID] < 2 || now.Sub(f.taskEventCandAt[t.ID]) < condDwell {
						confirmed = false
					} else {
						f.taskEventCandN[t.ID] = 0
						delete(f.taskEventCandAt, t.ID)
					}
				} else {
					f.taskEventCandN[t.ID] = 0
					delete(f.taskEventCandAt, t.ID)
				}
				if confirmed {
					f.taskEventPrev[t.ID], f.taskEventKnown[t.ID] = sat, true
				}
				d.mu.Unlock()
				if confirmed && hadPrev && !prev && sat {
					d.fireTaskMulti(t, now, ssidsFn, chargingFn, unlockFn)
					continue
				}
			} else {
				// 未知读数让事件候选长期滞留：按存活上限
				// 丢弃，采样退避见 candidateSampleInterval。
				d.mu.Lock()
				if at, has := f.taskEventCandAt[t.ID]; has && now.Sub(at) > condCandidateMaxAge {
					f.taskEventCandN[t.ID] = 0
					delete(f.taskEventCandAt, t.ID)
				}
				d.mu.Unlock()
			}
		}
		if pending {
			// 等补跑：条件满足才跑；fireTask 里会再过一遍门，
			// 这里先粗判避免每轮都记日志。
			sat, known, _, _ := evalCondSetKindMulti(taskCondSet(t), now, chargingFn, ssidsFn, unlockFn)
			if known && sat {
				d.fireTaskMulti(t, now, ssidsFn, chargingFn, unlockFn)
			}
		}
	}
}
