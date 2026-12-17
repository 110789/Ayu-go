package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func (d *Daemon) reloadConfigFromDisk() error {
	// 1.0.221：与 mutate/import 同一把配置串行锁，读盘到换内存
	// 之间并发改动不会被旧快照覆盖丢更新。
	d.cfgMu.Lock()
	defer d.cfgMu.Unlock()
	return d.reloadConfigLocked()
}

func (d *Daemon) reloadConfigLocked() error {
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
	// 1.0.221：编辑只改 exe、没带 kind 时按新 exe 扩展名推断，
	// merged 的 kind 不能留旧值（app 类型不推断）。
	if _, kindGiven := present["kind"]; !kindGiven && merged.Kind != "app" {
		if _, exeGiven := present["exe"]; exeGiven {
			if isScriptFile(merged.Exe) {
				merged.Kind = "script"
			} else {
				merged.Kind = "program"
			}
		}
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
			// 1.0.221：merged 推断的 kind/dir/name 落盘。编辑 exe
			// 改成脚本且请求没带 kind 时，旧 kind 不能留着。
			old.Kind = s.Kind
			old.Dir = s.Dir
			old.Name = s.Name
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
	set("hidden", func() { old.Hidden = s.Hidden })
	// log_dir 也走 svc.add 的 UPSERT（1.0.118 起 App 表单可填）：
	// logs.service 仍可改它，两条路都写同一个字段。
}

func (d *Daemon) cmdDelService(id string) Response {
	s, found := d.svcByID(id)
	if !found {
		return Response{Msg: "没有这个服务: " + id}
	}
	// 1.0.221：停与删全程持 svcOp，并发 start 不能在中间把服务
	// 重新拉起成无人监督的孤儿。
	releaseSvcOp := d.acquireSvcOp(id)
	defer releaseSvcOp()
	if m, err := d.stopSvcModeLocked(id, false); err != nil {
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
	if err != nil {
		// 写盘失败服务还在配置里：不清运行登记，守护关系保留。
		return result("", err)
	}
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
		// 停与隐藏全程持 svcOp，防并发 start 留孤儿（1.0.221）。
		releaseSvcOp := d.acquireSvcOp(id)
		defer releaseSvcOp()
		d.noteManualStop(id)
		if m, err := d.stopSvcModeLocked(id, false); err != nil {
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
