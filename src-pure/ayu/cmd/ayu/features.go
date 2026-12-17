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
