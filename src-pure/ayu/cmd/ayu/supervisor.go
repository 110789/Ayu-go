package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	defaultMaxRestarts = 8
	defaultStable      = 30 * time.Second
	defaultStopWait    = 5 * time.Second
	defaultBackoffMax  = time.Minute
	readyWaitTick      = 500 * time.Millisecond
)

func (s Service) maxRestarts() int {
	switch {
	case s.MaxRestarts < 0:
		return 1 << 30
	case s.MaxRestarts == 0:
		return defaultMaxRestarts
	}
	return s.MaxRestarts
}

func (s Service) backoffMax() time.Duration {
	if s.BackoffMaxSec <= 0 {
		return defaultBackoffMax
	}
	return time.Duration(s.BackoffMaxSec) * time.Second
}

func (s Service) stableAfter() time.Duration {
	if s.StableSec <= 0 {
		return defaultStable
	}
	return time.Duration(s.StableSec) * time.Second
}

func (s Service) stopTimeout() time.Duration {
	if s.StopTimeoutSec <= 0 {
		return defaultStopWait
	}
	return time.Duration(s.StopTimeoutSec) * time.Second
}

func (s Service) stopSig() syscall.Signal {
	switch strings.ToUpper(s.StopSignal) {
	case "INT":
		return syscall.SIGINT
	case "HUP":
		return syscall.SIGHUP
	case "QUIT":
		return syscall.SIGQUIT
	}
	return syscall.SIGTERM
}

func (d *Daemon) svcByID(id string) (Service, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, s := range d.cfg.Services {
		if s.ID == id {
			return s, true
		}
	}
	return Service{}, false
}

// svcLog 只在服务勾选“保存运行日志”时往 daemon.log 写该服务的
// 生命周期行（1.0.117）：没勾选就不写。配置类诊断（Match 多命中等）
// 与守护进程全局行不走这里，照旧写。例外：重启失败与重启 panic
// 是监督器/守护进程的诊断、不是服务输出（A8-P2-4），改回直接写
// d.lg.Printf——否则 Log=false 的服务反复重启失败时，daemon.log
// 与 report 里都查不到原因。开机流程带服务名的行同理走 bootLogSvc。
func (d *Daemon) svcLog(s Service, format string, a ...any) {
	if !s.Log {
		return
	}
	d.lg.Printf(format, a...)
}

// resolveID is kept as the single place service identifiers pass through;
// the pure edition has no magic aliases such as the old "core".
func (d *Daemon) resolveID(id string) string { return id }

func (d *Daemon) markDesired(id string, v bool) {
	d.mu.Lock()
	d.desired[id] = v
	d.supReq = true
	d.mu.Unlock()
	d.kick()
}

func (d *Daemon) dropProc(id string) {
	d.mu.Lock()
	delete(d.discovered, id)
	delete(d.procs, id)
	d.mu.Unlock()
}

func (d *Daemon) resetBackoff(id string) {
	d.mu.Lock()
	delete(d.rst, id)
	d.mu.Unlock()
	d.clearGaveUp(id)
}

func (d *Daemon) lastExit(id string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if e := d.exits[id]; e != "" {
		return "（" + e + "）"
	}
	return ""
}

// recordGaveUp 在放弃重启跃迁时写一条持久告警进 state 文件（status/
// report 里能看到），只靠 daemon.log 的一行会被刷掉；同时发一条通知。
func (d *Daemon) recordGaveUp(s Service) {
	d.mu.Lock()
	if d.alerts == nil {
		d.alerts = map[string]string{}
	}
	d.alerts[s.ID] = time.Now().Format("2006-01-02 15:04:05") + " " + s.Name + " 已达连续重启上限，等待手动处理"
	d.mu.Unlock()
	d.saveState()
	// 用同一个 tag 更新那条“服务异常”通知，变成“已达上限”。
	d.notifySvcGaveUp(s)
}

func (d *Daemon) clearGaveUp(id string) {
	d.mu.Lock()
	delete(d.alerts, id)
	d.mu.Unlock()
}

func (d *Daemon) pidsOf(s Service) []int {
	d.mu.Lock()
	pi, tracked := d.procs[s.ID]
	cached, discovered := d.discovered[s.ID]
	d.mu.Unlock()
	if tracked {
		if procAlive(pi.PID, pi.Start) {
			return []int{pi.PID}
		}
		// 直系子进程死了，但同进程组里还有活进程：多半是双 fork
		// 守护化（StartCmd 或程序自己后台化），组内活进程即认运行，
		// 免得监督器反复重拉、每轮多留一个副本。
		if left := pidsInGroup(pi.PID); len(left) > 0 {
			var alive []int
			for _, pid := range left {
				if start := procStartTime(pid); start != "" && procAlive(pid, start) {
					alive = append(alive, pid)
				}
			}
			if len(alive) > 0 {
				return alive
			}
		}
		if s.Kind != "app" {
			return nil
		}
		// app 的直系子进程死了：落到下面的发现逻辑再扫一次，
		// 免得 app 还在跑却被判停。
	}
	if discovered {
		var alive []int
		for _, entry := range cached {
			if procAlive(entry.PID, entry.Start) {
				alive = append(alive, entry.PID)
			}
		}
		if len(alive) > 0 {
			return alive
		}
		// 缓存里的进程全死了：删掉过期缓存，落到下面的 scanCmdline
		// 重新扫描（app 服务可能在外部被重启过），免得认不出而重复拉起。
		d.mu.Lock()
		delete(d.discovered, s.ID)
		d.mu.Unlock()
	}
	// Preserve original legacy registrations, but discovery is one-shot and
	// cached. Ordinary programs and exec scripts only use their recorded PID.
	var found []int
	if s.Kind == "app" && s.Match != "" {
		found = scanCmdline(s.Match)
	} else if s.Kind == "app" {
		// 无 Match 的 app 服务没有可扫描的特征：直系子进程（shell）
		// 存活即算运行，否则这类服务启动必失败。
		d.mu.Lock()
		child, hasChild := d.children[s.ID]
		d.mu.Unlock()
		if hasChild && procAlive(child.PID, child.Start) {
			return []int{child.PID}
		}
		return nil
	} else {
		return nil
	}
	if len(found) > 0 {
		// 扫描与返回之间进程可能已死：按 PID+启动时间再验一次，
		// 免得把已死的 PID 当成在跑（后续 stop 会对它发信号）。
		var alive []int
		for _, pid := range found {
			if start := procStartTime(pid); start != "" && procAlive(pid, start) {
				alive = append(alive, pid)
			}
		}
		found = alive
	}
	if len(found) > 0 {
		// 命中多个不同可执行文件：Match 很可能太通用，告警一次，
		// 免得停服务时误伤同名进程。仍返回命中结果（老服务不断），
		// 但日志里留痕。
		exes := scanExes(found)
		distinct := map[string]bool{}
		for _, exe := range exes {
			if exe != "" {
				distinct[exe] = true
			}
		}
		if len(distinct) > 1 {
			d.lg.Printf("服务 %s 的 Match %q 命中多个不同可执行文件 %v，请收紧 Match", s.ID, s.Match, distinct)
		}
		identities := make([]procInfo, 0, len(found))
		for _, pid := range found {
			if start := procStartTime(pid); start != "" {
				identities = append(identities, procInfo{PID: pid, Start: start})
			}
		}
		d.mu.Lock()
		d.discovered[s.ID] = identities
		d.mu.Unlock()
	}
	return found
}

func (d *Daemon) buildCmd(s Service) (*exec.Cmd, *os.File, error) {
	var cmd *exec.Cmd
	var logf *os.File
	switch {
	case s.StartCmd != "":
		// 自定义启动命令优先于程序路径/参数：整条命令交给 shell 跑。
		cmd = exec.Command(taskShell(), "-c", s.StartCmd)
	case s.Kind == "script":
		script := s.Exe
		if !filepath.IsAbs(script) {
			script = filepath.Join(s.Dir, script)
		}
		if _, err := os.Stat(script); err != nil {
			return nil, nil, fmt.Errorf("找不到脚本 %s", script)
		}
		interp, flags, err := scriptInterpreter(script, s.Dir, d.lg.Printf)
		if err != nil {
			return nil, nil, err
		}
		cmd = exec.Command(interp, append(append([]string{}, flags...), append([]string{script}, s.Args...)...)...)
	case s.Kind == "app":
		script := s.Exe
		if !filepath.IsAbs(script) {
			script = filepath.Join(s.Dir, script)
		}
		if _, err := os.Stat(script); err != nil {
			return nil, nil, fmt.Errorf("找不到启动脚本 %s", script)
		}
		cmd = exec.Command(taskShell(), script)
	default:
		fi, err := os.Stat(s.Exe)
		if err != nil || fi.IsDir() {
			return nil, nil, fmt.Errorf("找不到程序 %s", s.Exe)
		}
		if fi.Mode()&0o111 == 0 {
			return nil, nil, fmt.Errorf("文件不可执行，请先 chmod +x: %s", s.Exe)
		}
		cmd = exec.Command(s.Exe, s.Args...)
		if strings.EqualFold(filepath.Ext(s.Exe), ".sh") {
			cmd = exec.Command(taskShell(), append([]string{s.Exe}, s.Args...)...)
		}
	}
	// 1.0.117：服务日志文件只在勾选“保存运行日志”时才开——
	// 没勾选就不建文件、子进程输出直接丢弃（任何 kind 都一样）。
	if s.Log {
		logPath := serviceLogPath(d.paths, d.snapshot(), s)
		f, err := openLogFile(logPath)
		if err != nil {
			return nil, nil, err
		}
		fmt.Fprintf(f, "\n===== %s 启动 =====\n", time.Now().Format("2006-01-02 15:04:05"))
		logf = f
		cmd.Stdout, cmd.Stderr = f, f
	}
	cmd.Dir = s.Dir
	if cmd.Dir == "" && (s.StartCmd != "" || s.Kind == "script" || s.Kind == "app") {
		// StartCmd 服务不走程序路径：Dir 为空时默认取配置根目录
		//（用户选定的配置与日志共同目录），而不是 exe 所在目录
		//（StartCmd 服务的 exe 可能为空或只是个摆设）；停止命令
		// 也用同一默认（见 runStopCmd）。script/app 服务同款
		// （A7-P2-9）：Dir 为空时子进程不再继承守护进程未定义的
		// cwd，与 StartCmd 分支一致。
		cmd.Dir = d.paths.Root
	} else if cmd.Dir == "" && s.Kind == "program" {
		cmd.Dir = filepath.Dir(s.Exe)
	}
	cmd.Env = childEnv(s.Env)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return cmd, logf, nil
}

func (d *Daemon) reap(id string, cmd *exec.Cmd) {
	err := cmd.Wait()
	message := "退出码 0"
	if err != nil {
		message = err.Error()
	}
	d.mu.Lock()
	if owned, ok := d.children[id]; ok && owned.PID == cmd.Process.Pid {
		delete(d.children, id)
	}
	if current, ok := d.procs[id]; !ok || current.PID == cmd.Process.Pid {
		d.exits[id] = time.Now().Format("01-02 15:04:05") + " " + message
	}
	d.supReq = true
	d.mu.Unlock()
	d.kick()
	d.saveState()
}

func (d *Daemon) waitReady(s Service) {
	if s.Port > 0 || s.Kind == "app" {
		aliveSince := -1
		deadTicks := 0
		for i := 0; i < 20; i++ {
			time.Sleep(readyWaitTick)
			alive := len(d.pidsOf(s)) > 0
			if s.Kind != "app" && !alive {
				return
			}
			if alive && (s.Port == 0 || portUp(s.Port)) {
				return
			}
			// app 服务：连续两拍（约 1 秒）都检测不到进程、且直系子进程
			// 也已退出，说明启动失败，不必等满 10 秒才报错；启动脚本
			// 还在跑（直系子进程活着）时不提前走，免得把慢启动误判为失败。
			if s.Kind == "app" && !alive {
				d.mu.Lock()
				child, hasChild := d.children[s.ID]
				d.mu.Unlock()
				if !hasChild || !procAlive(child.PID, child.Start) {
					deadTicks++
					if deadTicks >= 2 {
						return
					}
				} else {
					deadTicks = 0
				}
			}
			// 进程已活但端口未就绪：只再等 3 拍（约 1.5 秒）就返回，
			// startSvc 会报“端口暂未就绪”，不等满 10 秒拖慢 startall。
			// 进程还没起来时不提前走，仍给足 10 秒让它出现。
			if alive && s.Port > 0 {
				if aliveSince < 0 {
					aliveSince = i
				} else if i-aliveSince >= 3 {
					return
				}
			}
		}
		return
	}
	// No port to probe: wait up to 2s for the process to settle, but return
	// as soon as it is gone so startSvc can report the exit immediately.
	for i := 0; i < 4; i++ {
		time.Sleep(readyWaitTick)
		if len(d.pidsOf(s)) == 0 {
			return
		}
	}
}

func (d *Daemon) startSvc(id string, byUser bool) (string, error) {
	// 退出已开始时直接拒绝：不再往可能已归零的 WaitGroup 上 Add。
	if !d.opsAdd() {
		return "", fmt.Errorf("守护进程正在退出")
	}
	defer d.opsWG.Done()
	defer d.saveState()
	s, found := d.svcByID(id)
	if !found {
		return "", fmt.Errorf("没有这个服务: %s", id)
	}
	// 临界区只包“查进程 + 构建命令 + 启动 + 登记”这几行：改 desired/
	// procs/children 状态的操作受 opMu 保护；waitReady 的等待不在锁里，
	// 不阻塞其他变更 IPC。
	d.opMu.Lock()
	if p := d.pidsOf(s); len(p) > 0 {
		d.opMu.Unlock()
		// 已在运行只返回、不写 desired：监督器触发的 startSvc
		//（byUser==false）不能在并发 stop 的窗口里把刚停掉的
		// 服务复活；用户手动 start 时 desired 本来就是 true。
		if byUser {
			d.markDesired(id, true)
		}
		return fmt.Sprintf("%s 已在运行  PID %v", s.Name, p), nil
	}
	if !byUser {
		// 监督器触发的重启：再确认一次运行意图，免得和并发的手动停止
		// 抢——刚被停掉的服务不应被排队的重启又拉起来。
		d.mu.Lock()
		want := d.desired[id]
		d.mu.Unlock()
		if !want {
			d.opMu.Unlock()
			return "", fmt.Errorf("%s 已停止", s.Name)
		}
	}
	cmd, logf, err := d.buildCmd(s)
	if err != nil {
		d.opMu.Unlock()
		if byUser {
			d.markDesired(id, false)
		}
		return "", err
	}
	if err := cmd.Start(); err != nil {
		d.opMu.Unlock()
		if logf != nil {
			logf.Close()
		}
		if byUser {
			d.markDesired(id, false)
		}
		return "", fmt.Errorf("启动失败: %w", err)
	}
	if logf != nil {
		logf.Close()
	}
	pid := cmd.Process.Pid
	start := procStartTime(pid)
	if start == "" {
		// 再读一次仍为空：进程已退出、/proc 瞬间消失，按启动失败处理，
		// 不能把 Start="" 登记进去（procAlive 会把它判活、监督失明）。
		// reap  goroutine 可能还没把退出码写进 exits，先等一小会儿。
		time.Sleep(100 * time.Millisecond)
		start = procStartTime(pid)
	}
	if start == "" {
		_ = cmd.Process.Kill()
		// Kill 了就必须有人 Wait：不补 reap 的话这个子进程永远是
		// 僵尸（daemon 不退出就一直挂着），退出码也没人收。
		go d.reap(id, cmd)
		d.mu.Lock()
		delete(d.children, id)
		delete(d.procs, id)
		d.mu.Unlock()
		d.opMu.Unlock()
		if byUser {
			d.markDesired(id, false)
		}
		return "", fmt.Errorf("%s 启动后退出了%s", s.Name, d.lastExit(id))
	}
	identity := procInfo{PID: pid, Start: start, At: time.Now().Unix()}
	d.mu.Lock()
	d.children[id] = identity
	delete(d.discovered, id)
	// app 服务也记 procs：守护进程重启后 loadState 才能按 PID+启动时间
	// 恢复它，无 Match 的 app 服务不再被重复拉起。
	d.procs[id] = identity
	d.desired[id] = true
	d.mu.Unlock()
	d.opMu.Unlock()
	go d.reap(id, cmd)
	d.requestSupervision()
	d.waitReady(s)
	d.saveState()
	pids := d.pidsOf(s)
	if len(pids) == 0 {
		if byUser {
			d.markDesired(id, false)
		}
		// 子进程退出了，但同组里还有活着的进程：多半是双 fork 守护化
		//（自己脱离了监督），不是普通的“启动后退出”，说清楚。
		if left := pidsInGroup(pid); len(left) > 0 {
			return "", fmt.Errorf("%s 启动后退出了，但同组仍有进程在跑（疑似已守护化） PID %v", s.Name, left)
		}
		return "", fmt.Errorf("%s 启动后退出了%s", s.Name, d.lastExit(id))
	}
	if s.Port > 0 && !portUp(s.Port) {
		d.clearGaveUp(id)
		return fmt.Sprintf("%s 进程已启动，端口 %d 暂未就绪（可能还在加载）  PID %v", s.Name, s.Port, pids), nil
	}
	d.clearGaveUp(id)
	return fmt.Sprintf("已启动 %s  PID %v", s.Name, pids), nil
}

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
	// 退出已开始时直接拒绝：不再往可能已归零的 WaitGroup 上 Add。
	if !d.opsAdd() {
		return "", fmt.Errorf("守护进程正在退出")
	}
	defer d.opsWG.Done()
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
	d.mu.Unlock()
	d.markDesired(id, false)
	d.resetBackoff(id)
	pids := d.pidsOf(s)
	d.opMu.Unlock()
	if len(pids) == 0 {
		// 服务没在跑：直接返回，不跑自定义停止命令。
		d.dropProc(id)
		return fmt.Sprintf("%s 未在运行", s.Name), nil
	}
	if s.StopCmd != "" {
		d.runStopCmd(s)
		// 停止命令自己可能已经把进程停了，再查一次，免得对已停的
		// 进程再发信号。
		pids = d.pidsOf(s)
		if len(pids) == 0 {
			d.dropProc(id)
			return fmt.Sprintf("已停止 %s", s.Name), nil
		}
	}
	// 记下这次要停的进程集合并记日志：直系子进程存活时 killSvc 杀的是
	// 整个进程组，同组内等待期间新起的进程也会被带走；只有认领来的
	// 进程（无直系子进程）才按单个 PID 杀，SIGKILL 也只补最初这批。
	targets := pids
	d.svcLog(s, "停止 %s：待杀 PID %v", s.Name, targets)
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
		return "", fmt.Errorf("%s 仍在运行 PID %v", s.Name, left)
	}
	d.dropProc(id)
	d.saveState()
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
	if err := cmd.Run(); err != nil {
		// CommandContext 超时只杀直接子进程：组里残留的自己清。
		if ctx.Err() == context.DeadlineExceeded && cmd.Process != nil {
			killGroup(cmd.Process.Pid, syscall.SIGKILL)
		}
		d.svcLog(s, "停止命令退出异常 %s: %v", s.Name, err)
		if trimmed := strings.TrimSpace(out.String()); trimmed != "" {
			lines := strings.Split(trimmed, "\n")
			if len(lines) > 5 {
				lines = lines[:5]
			}
			d.svcLog(s, "停止命令输出 %s:\n%s", s.Name, strings.Join(lines, "\n"))
		}
	}
}

func (d *Daemon) superviseOnce() time.Time {
	cfg := d.snapshot()
	for _, s := range cfg.Services {
		if s.Kind == "app" && !s.Restart {
			continue
		}
		d.mu.Lock()
		want := d.desired[s.ID]
		// 冷启动期间只跳过“接管旧进程”的恢复：bootSequence 已处理过的
		// 服务（成功拉起或 3 次失败均算）立即进入正常监督，不必等整条
		// 开机序列跑完；还没轮到的自启服务仍由 bootSequence 负责拉起，
		// 这里不提前恢复，以免绕过它的 StartDelay 门。
		booted := d.bootDone[s.ID]
		cold := d.coldStart
		d.mu.Unlock()
		if cold && s.Auto && !booted {
			continue
		}
		if !want {
			continue
		}
		if len(d.pidsOf(s)) > 0 {
			if d.noteStable(s) {
				d.saveState()
			}
			continue
		}
		d.tryRestart(s)
	}
	return d.nextRetry()
}

// adoptApps 把外部启动的 app 进程认领为 desired。只在非冷启动时由
// newDaemon 调用：冷启动下 desired 为空，停机期间用户手动起的同名
// 应用会被误认领；管理器重启时 desired 已从 state 恢复，已停的服务
// 因 desired 已知而不会被认领。
// 1.0.110（A6-P2-11，audit #4 G-P2-16 从未修）：只认领 Auto=true
// 的服务——没有 desired 记录的 Auto=false 服务（停机期间手改配置
// 加进去的、或 state.json 里恰好没有它那条）之前会被误认领并纳入
// 崩溃重启，用户从没让守护进程管它。
func (d *Daemon) adoptApps() {
	cfg := d.snapshot()
	for _, s := range cfg.Services {
		if (s.Kind == "app") && s.Auto && s.Restart && len(d.pidsOf(s)) > 0 {
			d.mu.Lock()
			if _, known := d.desired[s.ID]; !known {
				d.desired[s.ID] = true
			}
			d.mu.Unlock()
		}
	}
}

func (d *Daemon) nextRetry() time.Time {
	d.mu.Lock()
	defer d.mu.Unlock()
	var next time.Time
	for id, ri := range d.rst {
		service := d.cfg.service(id)
		if service == nil || !service.Restart || service.Hidden || ri.GaveUp || !d.desired[id] {
			continue
		}
		// Pending（等退避到期再拉）与 Starting（退避等待中/正在拉起）
		// 的项都要算进去，否则 report 显示的 next_retry 与实际脱节。
		if !ri.Pending && !ri.Starting {
			continue
		}
		if ri.NextTry.IsZero() {
			continue
		}
		if next.IsZero() || ri.NextTry.Before(next) {
			next = ri.NextTry
		}
	}
	return next
}

// Original scheduler cadence is retained. Direct child exits are delivered
// by Wait; adopted PIDs use pidfd events; this interval is fallback only.
// checkInterval reads only CheckSec under the lock instead of deep-cloning
// the whole config (services, tasks and every string slice) on each tick.
func (d *Daemon) checkInterval() time.Duration {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.cfg.checkEvery()
}

func (d *Daemon) supervisionInterval() time.Duration { return d.checkInterval() }

func (d *Daemon) nextSupervision(retry time.Time) time.Time {
	now := time.Now()
	next := now.Add(d.supervisionInterval())
	if !retry.IsZero() && retry.Before(next) {
		next = retry
	}
	d.mu.Lock()
	for id, ri := range d.rst {
		service := d.cfg.service(id)
		if service == nil || !service.Restart || !d.desired[id] || ri.Starting {
			continue
		}
		pi, tracked := d.procs[id]
		base := ri.LastLaunch
		if tracked && time.Unix(pi.At, 0).After(base) {
			base = time.Unix(pi.At, 0)
		}
		if !base.IsZero() {
			deadline := base.Add(service.stableAfter())
			if deadline.After(now) && deadline.Before(next) {
				next = deadline
			}
		}
	}
	d.mu.Unlock()
	if next.Before(now.Add(200 * time.Millisecond)) {
		next = now.Add(200 * time.Millisecond)
	}
	return next
}

// Return true only when state changed so the stable-reset budget is persisted
// once rather than rewriting state every monitoring tick.
func (d *Daemon) noteStable(s Service) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	pi, tracked := d.procs[s.ID]
	ri := d.rst[s.ID]
	if ri == nil {
		return false
	}
	base := ri.LastLaunch
	if tracked {
		if t := time.Unix(pi.At, 0); t.After(base) {
			base = t
		}
	}
	if !base.IsZero() && time.Since(base) >= s.stableAfter() {
		delete(d.rst, s.ID)
		return true
	}
	return false
}

func (d *Daemon) tryRestart(s Service) {
	defer d.saveState()
	d.mu.Lock()
	current := d.cfg.service(s.ID)
	if current == nil || !d.desired[s.ID] || current.Hidden || !current.Restart {
		d.mu.Unlock()
		return
	}
	s = *current
	ri := d.rst[s.ID]
	if ri == nil {
		ri = &restartInfo{}
		d.rst[s.ID] = ri
	}
	if ri.GaveUp || ri.Starting {
		d.mu.Unlock()
		return
	}
	if time.Now().Before(ri.NextTry) {
		ri.Pending = true
		d.mu.Unlock()
		return
	}
	if ri.Count >= s.maxRestarts() {
		ri.GaveUp = true
		ri.Pending = false
		d.mu.Unlock()
		d.recordGaveUp(s)
		d.svcLog(s, "%s 已达连续重启上限 %d，等待手动处理", s.Name, s.maxRestarts())
		return
	}
	ri.Pending = false
	ri.Count++
	n := ri.Count
	shift := n - 1
	if shift > 20 {
		shift = 20
	}
	delay := time.Duration(1<<uint(shift)) * time.Second
	if limit := s.backoffMax(); delay > limit {
		delay = limit
	}
	ri.NextTry = time.Now().Add(delay)
	ri.LastLaunch = time.Now()
	ri.Starting = true
	d.mu.Unlock()
	d.svcLog(s, "%s 意外退出，第 %d 次尝试重启（%s 后）", s.Name, n, delay)
	// 每轮崩溃只发一次通知（n==1）：后续重试不再重复发，拉起来或
	// 放弃时用同一个 tag 更新这条通知，不会刷屏。
	if n == 1 {
		d.notifySvcCrash(s)
	}
	// 退出已开始时不拉重启 goroutine：Starting 打回去，别让
	// superviseOnce 以为重启还在进行中。
	if !d.opsAdd() {
		d.mu.Lock()
		if d.rst[s.ID] == ri {
			ri.Starting = false
		}
		d.mu.Unlock()
		return
	}
	go func() {
		defer d.opsWG.Done()
		defer func() {
			// 重启 goroutine 的 panic 只记日志：不能把整个守护进程拖垮。
			// A8-P2-4：这行是守护进程诊断，不走 svcLog 门控。
			if r := recover(); r != nil {
				d.lg.Printf("%s 重启时 panic（已恢复）: %v", s.Name, r)
				d.mu.Lock()
				if d.rst[s.ID] == ri {
					ri.Starting = false
				}
				d.mu.Unlock()
			}
		}()
		defer d.saveState()
		// 先等退避 delay 再拉起：到期前每 200ms 复核一次运行意图，
		// 手动停止或守护进程退出（ctx 取消）都能打断等待，不再
		// 像以前那样算出 delay 却立即拉起、几秒内连拉 8 次。
		timer := time.NewTimer(delay)
		defer timer.Stop()
		ticker := time.NewTicker(200 * time.Millisecond)
		defer ticker.Stop()
		var done <-chan struct{}
		if d.ctx != nil {
			done = d.ctx.Done()
		}
		for {
			select {
			case <-done:
				d.mu.Lock()
				if d.rst[s.ID] == ri {
					ri.Starting = false
				}
				d.mu.Unlock()
				return
			case <-ticker.C:
				d.mu.Lock()
				want := d.desired[s.ID]
				d.mu.Unlock()
				if !want {
					d.mu.Lock()
					if d.rst[s.ID] == ri {
						ri.Starting = false
						ri.Pending = false
					}
					d.mu.Unlock()
					return
				}
			case <-timer.C:
				goto start
			}
		}
	start:
		// 只在复核“是否仍应重启”这一刻持 opMu；真正拉起不在锁里，
		// 免得 waitReady 的等待堵住其他变更 IPC。手动停止可能在排队
		// 期间取消这次重启，复核时必须拦住，绝不复活已停的服务。
		d.opMu.Lock()
		d.mu.Lock()
		latest := d.cfg.service(s.ID)
		allowed := latest != nil && !latest.Hidden && latest.Restart && d.desired[s.ID] && d.rst[s.ID] == ri &&
			(d.ctx == nil || d.ctx.Err() == nil)
		if allowed {
			// procs 登记只在真正要拉起的这一刻才删：退避等待期间
			// 保留登记，pidsOf 才能继续认出同组残留进程（双 fork
			// 守护化），免得退避到期后重复拉起。
			delete(d.procs, s.ID)
		} else if d.rst[s.ID] == ri {
			ri.Starting = false
			ri.Pending = false
		}
		d.mu.Unlock()
		d.opMu.Unlock()
		if !allowed {
			return
		}
		if msg, err := d.startSvc(s.ID, false); err != nil {
			// A8-P2-4：重启失败是守护进程诊断，不走 svcLog 门控。
			d.lg.Printf("%s 重启失败: %v", s.Name, err)
			// 疑似守护化（直系子进程退了、同组还有活进程）：再拉只会
			// 多留副本，直接放弃，不进下一轮退避。
			if strings.Contains(err.Error(), "疑似已守护化") {
				d.mu.Lock()
				if d.rst[s.ID] == ri {
					ri.GaveUp = true
					ri.Starting = false
					ri.Pending = false
				}
				d.mu.Unlock()
				d.recordGaveUp(s)
			}
		} else {
			d.svcLog(s, "%s 重启成功: %s", s.Name, msg)
			d.clearGaveUp(s.ID)
			// 用同一个 tag 更新那条“服务异常”通知，变成“已恢复”。
			d.notifySvcRecovered(s)
		}
		d.mu.Lock()
		if d.rst[s.ID] == ri {
			ri.Starting = false
		}
		d.supReq = true
		d.mu.Unlock()
		d.kick()
	}()
}

func (d *Daemon) orderIDs(onlyAuto bool) []string {
	cfg := d.snapshot()
	var ids []string
	for _, s := range cfg.Services {
		if s.Hidden {
			continue
		}
		if !onlyAuto || s.Auto {
			ids = append(ids, s.ID)
		}
	}
	return ids
}

func (d *Daemon) startAll() string {
	// 并发拉起、再汇总结果：串行等每个 waitReady 会让 App 侧 15 秒
	// 超时先到、守护进程还在继续启动，结果与显示脱节。
	ids := d.orderIDs(false)
	out := make([]string, len(ids))
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Add(1)
		go func(i int, id string) {
			defer wg.Done()
			msg, err := d.startSvc(id, true)
			if err != nil {
				msg = "失败: " + err.Error()
			}
			out[i] = msg
		}(i, id)
	}
	wg.Wait()
	return strings.Join(out, "\n")
}

func (d *Daemon) stopAll() string {
	ids := d.orderIDs(false)
	for i, j := 0, len(ids)-1; i < j; i, j = i+1, j-1 {
		ids[i], ids[j] = ids[j], ids[i]
	}
	out := make([]string, len(ids))
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Add(1)
		go func(i int, id string) {
			defer wg.Done()
			msg, err := d.stopSvc(id)
			if err != nil {
				msg = "失败: " + err.Error()
			}
			out[i] = msg
		}(i, id)
	}
	wg.Wait()
	return strings.Join(out, "\n")
}

func (d *Daemon) bootLog(format string, a ...any) {
	line := fmt.Sprintf(format, a...)
	d.lg.Print(line)
	d.writeBootLog(line)
}

// bootLogSvc：开机流程里带服务名的行（A8-P2-5）。boot.log 照写；
// 往 daemon.log 的镜像按该服务的 Log 开关走，与 svcLog 同规则——
// 没勾选“保存运行日志”的服务，开机启动失败也不往 daemon.log 写。
// 服务查不到时照常镜像（无法判断开关）。
func (d *Daemon) bootLogSvc(id string, format string, a ...any) {
	line := fmt.Sprintf(format, a...)
	d.writeBootLog(line)
	if s, found := d.svcByID(id); found && !s.Log {
		return
	}
	d.lg.Print(line)
}

func (d *Daemon) writeBootLog(line string) {
	path := filepath.Join(managerLogDir(d.paths, d.snapshot()), "boot.log")
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	trimLog(path)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "[%s] %s\n", time.Now().Format("2006-01-02 15:04:05"), line)
}

// bootSequence starts autostart services in list order. Each service's
// start delay counts down from boot CONCURRENTLY (one gate goroutine per
// delayed service), and each service starts in its OWN goroutine once its
// gate opens: a 600s delay on service 0 no longer blocks service 1 (delay
// 0) behind it. Order is only a list-order hint, not a dependency chain.
func (d *Daemon) bootSequence() {
	d.bootLog("按添加顺序启动已启用自启的服务")
	ids := d.orderIDs(true)
	gates := make([]chan struct{}, len(ids))
	for i, id := range ids {
		gate := make(chan struct{})
		gates[i] = gate
		delay := 0
		if sv, found := d.svcByID(id); found {
			delay = sv.StartDelaySec
		}
		// 门 goroutine 听 ctx：守护进程退出时不再傻等满延迟，quit 才能
		// 不等 bootSequence 自己结束。
		var done <-chan struct{}
		if d.ctx != nil {
			done = d.ctx.Done()
		}
		if delay > 0 {
			if sv, found := d.svcByID(id); found {
				d.bootLogSvc(sv.ID, "%s 按设置先等待 %d 秒再启动", sv.Name, delay)
			}
			go func() {
				select {
				case <-time.After(time.Duration(delay) * time.Second):
					close(gate)
				case <-done:
				}
			}()
		} else {
			close(gate)
		}
	}
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Add(1)
		go func(i int, id string) {
			defer wg.Done()
			var done <-chan struct{}
			if d.ctx != nil {
				done = d.ctx.Done()
			}
			select {
			case <-gates[i]:
				d.bootStartWithRetry(id)
			case <-done:
			}
		}(i, id)
	}
	wg.Wait()
	// 自启流程结束后，冷启动标记解除；此后 superviseOnce 才负责崩溃恢复。
	d.mu.Lock()
	d.coldStart = false
	d.mu.Unlock()
	d.bootLog("开机启动流程结束")
}

// bootStartWithRetry 在开机序列里拉起一个自启服务：第 1 次同步做，
// 还失败就把剩下的重试放到后台做，bootSequence 马上拉下一个服务，
// 不让一个服务的 3 次重试（最坏约 66 秒）拖住后面所有服务。
// 无论成功还是 3 次失败，都标记该服务已被开机序列处理过，
// superviseOnce 从此对它恢复正常监督；3 次失败后监督器按
// MaxRestarts/退避继续接管（desired 已记为 true）。
// goBootStartWithRetry 是 bootStartWithRetry 的 goroutine 版，
// 纳入 opsWG：quit 等待在途操作时能等到它。
func (d *Daemon) goBootStartWithRetry(id string) {
	// 退出已开始时不拉自启 goroutine（reload 的 addedAuto 路径也会
	// 走到这里）：守护进程正在退出，不再启动新服务。
	if !d.opsAdd() {
		// 1.0.117：这行也是该服务的生命周期日志，没勾选就不写。
		if s, found := d.svcByID(id); found {
			d.svcLog(s, "守护进程正在退出，跳过自启 %s", id)
		}
		return
	}
	go func() {
		defer d.opsWG.Done()
		d.bootStartWithRetry(id)
	}()
}

func (d *Daemon) bootStartWithRetry(id string) {
	// 退出时不再拉起：quit 的等待要能收敛，门已开但 ctx 已取消的
	// 服务不再启动。
	if d.ctx != nil && d.ctx.Err() != nil {
		d.markBootDone(id)
		return
	}
	// 自启服务本来就该跑：先把运行意图记下来，再以“非用户操作”拉起，
	// 失败时不再把 desired 清掉。
	d.markDesired(id, true)
	msg, err := d.bootStartOnce(id)
	if err == nil {
		d.bootLogSvc(id, "%s", msg)
		d.markBootDone(id)
		return
	}
	d.bootLogSvc(id, "%s 第 1 次启动失败: %v", id, err)
	// 退出已开始时不再排第 2、3 次重试：开机序列已标记该服务处理过，
	// 免得 waitInFlightOps 永远等不到收敛。
	if !d.opsAdd() {
		d.markBootDone(id)
		return
	}
	go func() {
		defer d.opsWG.Done()
		d.bootRetryInBackground(id)
	}()
}

// bootStartOnce 是开机拉起的单次尝试（测试可注入 bootStartFn）。
func (d *Daemon) bootStartOnce(id string) (string, error) {
	if d.bootStartFn != nil {
		return d.bootStartFn(id)
	}
	return d.startSvc(id, false)
}

func (d *Daemon) markBootDone(id string) {
	d.mu.Lock()
	if d.bootDone == nil {
		d.bootDone = map[string]bool{}
	}
	d.bootDone[id] = true
	d.mu.Unlock()
}

// bootRetryInBackground 做第 2、3 次重试。监督器在冷启动结束后也会
// 接管这个服务（desired 已记为 true），两边都经 startSvc 的 opMu
// 串行，不会重复拉起；先跑起来的那一方胜出，另一方看到已在运行就收手。
func (d *Daemon) bootRetryInBackground(id string) {
	defer d.markBootDone(id)
	wait := d.bootRetryWait
	if wait <= 0 {
		wait = 20 * time.Second
	}
	for i := 2; i <= 3; i++ {
		var done <-chan struct{}
		if d.ctx != nil {
			done = d.ctx.Done()
		}
		select {
		case <-time.After(wait):
		case <-done:
			return
		}
		msg, err := d.bootStartOnce(id)
		if err == nil {
			d.bootLogSvc(id, "%s", msg)
			return
		}
		d.bootLogSvc(id, "%s 第 %d 次启动失败: %v", id, i, err)
	}
}
