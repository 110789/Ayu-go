package main

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

func (d *Daemon) waitGone(s Service, max time.Duration) bool {
	end := time.Now().Add(max)
	for time.Now().Before(end) {
		if len(d.pidsOf(s)) == 0 {
			return true
		}
		time.Sleep(200 * time.Millisecond)
	}
	return len(d.pidsOf(s)) == 0
}

// killSvc 给一个服务的进程发信号：守护进程自己拉起的直系子进程是
// Setsid 的组首，杀整个进程组才干净；认领来的进程不一定是组首，
// 只杀单个 PID，免得误伤同组无关进程。SIGKILL 只杀传入的 pids 列表
// 本身（stopSvc 算好的最初 targets 交集），绝不因直系子进程存活
// 就改杀整个组。非 KILL 信号的组杀也只在直系子进程属于传入的 pids
// 时才走，否则 stopSvc 快照之后新起的服务会被旧停止流程误杀。
func (d *Daemon) killSvc(id string, pids []int, sig syscall.Signal) {
	if sig == syscall.SIGKILL {
		for _, p := range pids {
			syscall.Kill(p, sig)
		}
		return
	}
	d.mu.Lock()
	child, own := d.children[id]
	d.mu.Unlock()
	inTargets := false
	for _, p := range pids {
		if p == child.PID {
			inTargets = true
			break
		}
	}
	if own && inTargets && procAlive(child.PID, child.Start) {
		killGroup(child.PID, sig)
		// 组杀完不直接返回：认领来的 app 进程可能不在该组里，
		// 也要给它们发一次信号，否则正主收不到 TERM、只能等满
		// 超时后 SIGKILL。已在组里的进程会收到两次同一信号，无害。
		for _, p := range pids {
			if p != child.PID {
				syscall.Kill(p, sig)
			}
		}
		return
	}
	for _, p := range pids {
		syscall.Kill(p, sig)
	}
}

func (d *Daemon) stopSvc(id string) (string, error) {
	return d.stopSvcMode(id, false)
}

// stopSvcMode keepDesired=true 是条件停止：关进程不关开关，
// desired 保留，条件翻转回来自动拉起。
func (d *Daemon) stopSvcMode(id string, keepDesired bool) (string, error) {
	releaseSvcOp := d.acquireSvcOp(id)
	defer releaseSvcOp()
	return d.stopSvcModeLocked(id, keepDesired)
}

// stopSvcModeLocked 调用方须已持有该服务的 svcOp（删除/隐藏全程持锁用）。
func (d *Daemon) stopSvcModeLocked(id string, keepDesired bool) (string, error) {
	// 退出已开始时直接拒绝：不再往可能已归零的 WaitGroup 上 Add。
	if !d.opsAdd() {
		return "", fmt.Errorf("守护进程正在退出")
	}
	defer d.opsWG.Done()
	defer func() { d.invalidatePidsNeg(id) }()
	defer d.saveState()
	s, found := d.svcByID(id)
	if !found {
		return "", fmt.Errorf("没有这个服务: %s", id)
	}
	// 只改状态的那几行持 opMu；StopCmd 与等进程退出的等待不在锁里，
	// 不阻塞其他变更 IPC。
	d.opMu.Lock()
	d.mu.Lock()
	prevDesired := d.desired[id]
	// resetBackoff 会清掉重启预算与告警：先快照，停失败时恢复，
	// 免得一次停失败就让长期崩溃的服务白拿一套新的 8 次预算。
	var prevRst *restartInfo
	if ri := d.rst[id]; ri != nil {
		cp := *ri
		prevRst = &cp
	}
	prevAlert, hadAlert := d.alerts[id]
	// 等门/探活标记同样先快照再清：停止就是取消“等门开自动
	// 启动”的意图，phase=waiting 留着会在门开时把刚停掉的服务
	// 又拉起来（desired 已清时 featureTick 会删它，但条件翻转
	// 路径不看 desired、看 phase/Auto，窗口真实存在）；
	// 探活结论是旧进程的，停后不能再给依赖判定用。停失败时
	// 与预算/告警一起恢复。
	var prevPhase svcPhase
	var prevHealthSeen, prevHealthOK bool
	var prevGateLogged string
	var prevHealthFails int
	if d.feat != nil {
		prevPhase = d.feat.phase[id]
		prevGateLogged = d.feat.gateLogged[id]
		prevHealthSeen = d.feat.healthSeen[id]
		prevHealthOK = d.feat.healthOK[id]
		prevHealthFails = d.feat.healthFails[id]
		if d.feat.phase[id] == phaseWaiting {
			delete(d.feat.phase, id)
		}
		delete(d.feat.gateLogged, id)
		delete(d.feat.healthSeen, id)
		delete(d.feat.healthOK, id)
		delete(d.feat.healthFails, id)
	}
	d.mu.Unlock()
	if !keepDesired {
		d.markDesired(id, false)
	}
	d.resetBackoff(id)
	pids := d.pidsOf(s)
	d.opMu.Unlock()
	if len(pids) == 0 {
		// 服务没在跑：直接返回，不跑自定义停止命令。
		d.noteAppStopped(s)
		d.dropProc(id)
		return fmt.Sprintf("%s 未在运行", s.Name), nil
	}
	if s.StopCmd != "" {
		d.runStopCmd(s)
		// 停止命令自己可能已经把进程停了，再查一次，免得对已停的
		// 进程再发信号。
		pids = d.pidsOf(s)
		if len(pids) == 0 {
			d.noteAppStopped(s)
			d.dropProc(id)
			d.svcLog(s, "%s 已停止", s.Name)
			return fmt.Sprintf("已停止 %s", s.Name), nil
		}
	}
	// 记下这次要停的进程集合并记日志：直系子进程存活时 killSvc 杀的是
	// 整个进程组，同组内等待期间新起的进程也会被带走；只有认领来的
	// 进程（无直系子进程）才按单个 PID 杀，SIGKILL 也只补最初这批。
	targets := pids
	d.opMu.Lock()
	d.killSvc(id, targets, s.stopSig())
	d.opMu.Unlock()
	if !d.waitGone(s, s.stopTimeout()) {
		d.opMu.Lock()
		left := d.pidsOf(s)
		var kill []int
		for _, p := range left {
			for _, t := range targets {
				if p == t {
					kill = append(kill, p)
					break
				}
			}
		}
		d.killSvc(id, kill, syscall.SIGKILL)
		d.opMu.Unlock()
		d.waitGone(s, 2*time.Second)
	}
	if left := d.pidsOf(s); len(left) > 0 {
		// 停失败：进程仍在，按调用前的值恢复 desired，否则服务
		// “在跑但不被守护”，之后崩了也不会自动重启；同时恢复
		// 入口处被 resetBackoff 清掉的重启预算与告警。
		if prevDesired {
			d.markDesired(id, true)
		}
		d.restoreStopSnapshot(id, prevRst, prevAlert, hadAlert)
		d.mu.Lock()
		if d.feat != nil {
			if prevPhase == phaseWaiting {
				d.feat.phase[id] = phaseWaiting
			}
			if prevGateLogged != "" {
				d.feat.gateLogged[id] = prevGateLogged
			}
			if prevHealthSeen {
				d.feat.healthSeen[id] = true
				d.feat.healthOK[id] = prevHealthOK
			}
			if prevHealthFails > 0 {
				d.feat.healthFails[id] = prevHealthFails
			}
		}
		d.mu.Unlock()
		d.noteAppLaunchedPIDs(s, left)
		return "", fmt.Errorf("%s 仍在运行 PID %v", s.Name, left)
	}
	d.noteAppStopped(s)
	d.dropProc(id)
	d.saveState()
	d.svcLog(s, "%s 已停止", s.Name)
	return fmt.Sprintf("已停止 %s", s.Name), nil
}

// restoreStopSnapshot 把 stopSvc 入口处快照的重启预算与告警写回去：
// 只恢复预算字段（Count/NextTry/GaveUp/LastLaunch），Starting/
// Pending 置 false——快照里的 Starting/Pending 是入口那一刻的旧
// 状态，原样写回会让 tryRestart 以为重启还在进行中、跳过下一轮
// 重试，服务永久卡在“等重启”里。
func (d *Daemon) restoreStopSnapshot(id string, prevRst *restartInfo, prevAlert string, hadAlert bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if prevRst != nil {
		prevRst.Starting = false
		prevRst.Pending = false
		d.rst[id] = prevRst
	}
	if hadAlert {
		if d.alerts == nil {
			d.alerts = map[string]string{}
		}
		d.alerts[id] = prevAlert
	}
}

// runStopCmd 执行服务自定义的停止命令。命令超时或退出异常都不报错：
// 它只是先给服务一个自己收尾的机会，进程还在的话后面照常发信号杀掉。
// 失败时把命令的输出（前几行）记到日志里，光看退出错误猜不出原因。
func (d *Daemon) runStopCmd(s Service) {
	ctx, cancel := context.WithTimeout(context.Background(), s.stopTimeout())
	defer cancel()
	cmd := exec.CommandContext(ctx, taskShell(), "-c", s.StopCmd)
	cmd.Dir = s.Dir
	if cmd.Dir == "" {
		// 与 buildCmd 同款：StopCmd 服务 Dir 为空时默认配置根目录。
		cmd.Dir = d.paths.Root
	}
	cmd.Env = childEnv(s.Env)
	// 与 buildCmd/execTask 一致进新会话组：超时只杀 shell 会漏掉
	// StopCmd 后台起的孙进程，超时时按组杀干净。
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	// 输出接有上限的 tailBuf（4096），不用无界 bytes.Buffer，
	// 免得输出大的停止命令在最长超时内把内存顶上去。
	out := &tailBuf{max: 4096}
	cmd.Stdout = out
	cmd.Stderr = out
	// 后台孙进程持有 pipe 时不无限挂住停止流程（1.0.221）；
	// 超时按进程组杀，不只杀 shell。
	cmd.WaitDelay = time.Second
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			killGroup(cmd.Process.Pid, syscall.SIGKILL)
		}
		return nil
	}
	if err := cmd.Run(); err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		// CommandContext 超时只杀直接子进程：组里残留的自己清。
		if ctx.Err() == context.DeadlineExceeded && cmd.Process != nil {
			killGroup(cmd.Process.Pid, syscall.SIGKILL)
		}
		// 只记一句失败原因，不转储命令输出。
		if trimmed := strings.TrimSpace(out.String()); trimmed != "" {
			first, _, _ := strings.Cut(trimmed, "\n")
			d.svcLog(s, "%s 停止命令失败: %v（%s）", s.Name, err, first)
		} else {
			d.svcLog(s, "%s 停止命令失败: %v", s.Name, err)
		}
	}
}

// observeAppProcess 维护应用服务进程代际（1.0.195/1.0.197）：
// 存活基线、Ayu-go 拉起记录、外杀压制标记。不记日志（1.0.203
// 只留结果行，进程出现/消失不是结果）。
//
// 消失须连续 2 次观察确认才置压制/清代际：pidsOf 一轮扫描
// 瞬时为空（进程切换、扫描竞态）时，旧版一轮就清掉
// appAyuPIDs/appLaunchAt 并置 appSuppress，下一轮同一
// Ayu-go 拉起的 PID 重现会被认成外部复活 force-stop 自己。
// 单轮消失不动作、代际原样保留；进程重现清计数。真划卡
// 连续两轮扫不到照常确认，之后外部新 PID 仍被压制，手动
// 打开界面仍放行。两次观察须隔开 appGoneConfirmGap：主循环
// 同一轮里 superviseOnce 与 featureTick 背靠背各观察一次，
// 两次扫描落在同一瞬时空窗里不算两轮确认。
const appGoneConfirmGap = 2 * time.Second

func (d *Daemon) observeAppProcess(s Service, pids []int) {
	if s.Kind != "app" || s.Hidden {
		return
	}
	f := d.features()
	d.mu.Lock()
	defer d.mu.Unlock()
	phase := f.phase[s.ID]
	alive := len(pids) > 0
	seen, wasAlive := f.appSeen[s.ID], f.appAlive[s.ID]
	f.appSeen[s.ID] = true
	if alive {
		delete(f.appGoneMisses, s.ID)
		delete(f.appGoneAt, s.ID)
		f.appAlive[s.ID] = true
	} else if seen && wasAlive {
		if f.appGoneMisses[s.ID] == 0 {
			f.appGoneMisses[s.ID] = 1
			f.appGoneAt[s.ID] = time.Now()
			// 单轮漏扫：不记退出、不置压制、不清代际，
			// appAlive 保持已确认的在跑，等下一轮复核。
			return
		}
		if time.Since(f.appGoneAt[s.ID]) < appGoneConfirmGap {
			// 与第一次消失观察太近（同一主循环轮次的重复
			// 观察）：不计数，等真正隔开的下一轮。
			return
		}
		// 连续两轮消失确认这一代进程结束：拉起记录一并
		// 清掉，下次出现时按新进程判来源，旧 PID 被复用
		// 也不会误认成 Ayu-go 拉起。
		delete(f.appGoneMisses, s.ID)
		delete(f.appGoneAt, s.ID)
		f.appAlive[s.ID] = false
		delete(f.appAyuPIDs, s.ID)
		delete(f.appLaunchAt, s.ID)
		delete(f.appUserOpened, s.ID)
		if phase == phaseStarted && !s.Restart {
			// 本轮已启动过被外部杀掉（划卡/进程管理）：本轮
			// 周期内无界面复活一律压制（1.0.196 通用压制），
			// 直到条件真实翻转一轮或手动启动/手动打开界面。
			f.appSuppress[s.ID] = true
		}
	} else {
		// 首次观察或已确认不在跑：基线就是不在跑。
		delete(f.appGoneMisses, s.ID)
		delete(f.appGoneAt, s.ID)
		f.appAlive[s.ID] = false
	}
}

// topActivityPkg 返回当前前台 Activity 的包名（dumpsys 解析）。
// 读不到返回未知，压制判定按“无前台界面”处理前须先确认
// 进程不是用户刚打开的——读不到时不压制，避免误杀用户
// 正在用的应用（fail-safe）。
var topActivityPkg = func() (string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "dumpsys", "activity", "activities").Output()
	if err != nil {
		return "", false
	}
	return parseTopActivity(string(out))
}

func parseTopActivity(out string) (string, bool) {
	for _, line := range strings.Split(out, "\n") {
		for _, key := range []string{"topResumedActivity=", "mResumedActivity:", "ResumedActivity:"} {
			i := strings.Index(line, key)
			if i < 0 {
				continue
			}
			rest := line[i+len(key):]
			// 形如 ActivityRecord{hash u0 com.pkg/.MainActivity t123}
			for _, field := range strings.Fields(rest) {
				if j := strings.Index(field, "/"); j > 0 && strings.Contains(field[:j], ".") {
					return field[:j], true
				}
			}
		}
	}
	return "", false
}

// forceStopApp 通用压制的执行动作：force-stop 整个包。
var forceStopApp = func(pkg string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, "cmd", "activity", "force-stop", pkg).Run()
}

// topLookup 是前台 Activity 查询：一轮观察里多个候选共用
// 一次 dumpsys（fork 外部命令），不每个服务各查一次。
type topLookup func() (string, bool)

func lazyTopLookup() topLookup {
	called := false
	var top string
	var known bool
	return func() (string, bool) {
		if !called {
			called = true
			top, known = topActivityPkg()
		}
		return top, known
	}
}

// maybeSuppressApp 通用压制（1.0.196，用户要求不能只针对性
// 修复）：应用服务进程在跑，但不该在跑时 force-stop：
//   - 带条件且已确认条件不满足（真实持续翻转后），或
//   - 本轮外杀/手动停后无界面复活（appSuppress，含粘性
//     服务被系统重启、应用自启拉起等一切外部来源）。
//
// 放行：Ayu-go 自己拉起的进程（正常停止路径处理）、用户
// 手动点图标打开界面（前台 Activity 是该包，本代进程记
// appUserOpened，之后切后台也不压制）、前台读不到（不误杀）。
// 只对应用类服务、只在候选出现时才查前台，不常驻轮询。
func (d *Daemon) maybeSuppressAppTop(s Service, pids []int, topFn topLookup) {
	pkg := appPkgOf(s)
	if s.Kind != "app" || s.Hidden || pkg == "" || len(pids) == 0 {
		return
	}
	f := d.features()
	d.mu.Lock()
	phase := f.phase[s.ID]
	suppress := f.appSuppress[s.ID] || phase == phaseSuppressed
	condUnsat := s.hasConditions() && !s.CondDisabled && f.condKnown[s.ID] && !f.condPrev[s.ID]
	userOpened := f.appUserOpened[s.ID]
	ayuPIDs := f.appAyuPIDs[s.ID]
	launchAt := f.appLaunchAt[s.ID]
	already := f.appSuppressing[s.ID]
	d.mu.Unlock()
	if userOpened || already || (!suppress && !condUnsat) {
		return
	}
	for _, pid := range pids {
		if ayuPIDs[pid] {
			return // Ayu-go 拉起的，条件停走正常停止路径
		}
	}
	if !launchAt.IsZero() && time.Since(launchAt) < time.Minute {
		return // Ayu-go 拉起慢启动宽限内
	}
	top, known := topFn()
	if !known {
		return
	}
	if top == pkg {
		// 用户手动打开界面：放行本代进程，解除压制。
		d.mu.Lock()
		f.appUserOpened[s.ID] = true
		delete(f.appSuppress, s.ID)
		d.mu.Unlock()
		return
	}
	d.mu.Lock()
	if f.appSuppressing[s.ID] {
		d.mu.Unlock()
		return
	}
	f.appSuppressing[s.ID] = true
	d.mu.Unlock()
	if !d.opsAdd() {
		d.mu.Lock()
		delete(f.appSuppressing, s.ID)
		d.mu.Unlock()
		return
	}
	go func() {
		defer d.opsWG.Done()
		defer func() {
			d.mu.Lock()
			delete(f.appSuppressing, s.ID)
			d.mu.Unlock()
		}()
		// 执行前复核：判定与 force-stop 之间用户可能已手动
		// 启动/打开界面、条件可能已翻转满足、服务可能已删
		// 或改包名。旧版直接 force-stop，会把刚手动打开的
		// 应用杀掉。状态与前台都复核，前台读不到不压制。
		if !d.suppressStillValid(s, pids) {
			return
		}
		top, known := topActivityPkg()
		if !known {
			return
		}
		if top == pkg {
			d.mu.Lock()
			f.appUserOpened[s.ID] = true
			delete(f.appSuppress, s.ID)
			d.mu.Unlock()
			return
		}
		err := forceStopApp(pkg)
		// 压制照常执行，日志 60 秒冷却去重：应用反复无界面
		// 复活时不刷屏，冷却后下一次压制再记一行。
		d.mu.Lock()
		logDue := time.Since(f.suppressLogAt[s.ID]) >= time.Minute
		if logDue {
			f.suppressLogAt[s.ID] = time.Now()
		}
		d.mu.Unlock()
		if logDue {
			if err != nil {
				d.svcLog(s, "%s 压制失败: %v", s.Name, err)
			} else {
				d.svcLog(s, "%s 已压制", s.Name)
			}
		}
	}()
}

// suppressStillValid 复核压制前提是否仍成立。
func (d *Daemon) suppressStillValid(s Service, pids []int) bool {
	cur, found := d.svcByID(s.ID)
	if !found || cur.Hidden || cur.Kind != "app" || appPkgOf(cur) != appPkgOf(s) {
		return false
	}
	f := d.features()
	d.mu.Lock()
	defer d.mu.Unlock()
	if f.appUserOpened[s.ID] {
		return false
	}
	suppress := f.appSuppress[s.ID] || f.phase[s.ID] == phaseSuppressed
	condUnsat := cur.hasConditions() && !cur.CondDisabled && f.condKnown[s.ID] && !f.condPrev[s.ID]
	if !suppress && !condUnsat {
		return false
	}
	for _, pid := range pids {
		if f.appAyuPIDs[s.ID][pid] {
			return false
		}
	}
	// 代际复核：判定时的 PID 必须仍是当前包名进程，用户刚手动
	// 打开的新一代进程不能被旧判定 force-stop（1.0.221）。
	// 注意此处持 mu，scanAppPackage 只扫 /proc 不拿 mu。
	curPids := scanAppPackage(appPkgOf(cur))
	curSet := make(map[int]bool, len(curPids))
	for _, pid := range curPids {
		curSet[pid] = true
	}
	if len(curPids) > 0 {
		for _, pid := range pids {
			if !curSet[pid] {
				return false
			}
		}
	}
	if at := f.appLaunchAt[s.ID]; !at.IsZero() && time.Since(at) < time.Minute {
		return false
	}
	return true
}

// noteAppLaunched 记录 Ayu-go 刚拉起应用服务：拉起时刻进宽限
// 判定，waitReady 后认到的应用 PID 记为 Ayu-go 拉起。存活基线
// 先记不在跑：启动命令退出、应用进程还没出现时监督看到的是
// 消失，不能误记“进程已退出”；应用出现时由观察器更新基线。
func (d *Daemon) noteAppLaunched(s Service) {
	if s.Kind != "app" {
		return
	}
	f := d.features()
	d.mu.Lock()
	f.appSeen[s.ID] = true
	f.appAlive[s.ID] = false
	f.appLaunchAt[s.ID] = time.Now()
	delete(f.appAyuPIDs, s.ID)
	delete(f.appGoneMisses, s.ID)
	delete(f.appGoneAt, s.ID)
	d.mu.Unlock()
}

// noteAppLaunchedPIDs 把 startSvc 认到的应用进程 PID 记为
// Ayu-go 拉起并更新存活基线。
func (d *Daemon) noteAppLaunchedPIDs(s Service, pids []int) {
	if s.Kind != "app" || len(pids) == 0 {
		return
	}
	f := d.features()
	d.mu.Lock()
	f.appSeen[s.ID] = true
	f.appAlive[s.ID] = true
	set := map[int]bool{}
	for _, pid := range pids {
		set[pid] = true
	}
	f.appAyuPIDs[s.ID] = set
	delete(f.appGoneMisses, s.ID)
	delete(f.appGoneAt, s.ID)
	d.mu.Unlock()
}

// noteAppStopped 停止应用服务后更新存活基线：手动停/条件停的
// 消失不记“进程已退出”，拉起记录清掉。
func (d *Daemon) noteAppStopped(s Service) {
	if s.Kind != "app" {
		return
	}
	f := d.features()
	d.mu.Lock()
	f.appSeen[s.ID] = true
	f.appAlive[s.ID] = false
	delete(f.appAyuPIDs, s.ID)
	delete(f.appLaunchAt, s.ID)
	delete(f.appUserOpened, s.ID)
	delete(f.appGoneMisses, s.ID)
	delete(f.appGoneAt, s.ID)
	d.mu.Unlock()
}
