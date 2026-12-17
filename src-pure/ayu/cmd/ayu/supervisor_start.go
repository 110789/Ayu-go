package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func (d *Daemon) buildCmd(s Service) (*exec.Cmd, *os.File, error) {
	var cmd *exec.Cmd
	var logf *os.File
	switch {
	case s.StartCmd != "":
		// 自定义启动命令优先于程序路径/参数：整条命令交给 shell 跑。
		// 旧 monkey 模板运行时替换为确定性启动（1.0.196）：
		// monkey 带伪随机事件可能误触界面产生副作用，已保存
		// 的旧配置不用手改也生效；用户手改过的命令不匹配
		// 模板、原样执行。
		cmd = exec.Command(taskShell(), "-c", normalizeAppStartCmd(s))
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

// appPackageAliveGrace 启动命令退出后宽限核查包名进程：应用进程
// 可能比启动命令晚一拍出现，宽限内出现即算应用在跑。
func appPackageAliveGrace(pkg string) bool {
	for i := 0; i < 15; i++ {
		if len(scanAppPackage(pkg)) > 0 {
			return true
		}
		time.Sleep(200 * time.Millisecond)
	}
	return false
}

func (d *Daemon) reap(id string, cmd *exec.Cmd) {
	err := cmd.Wait()
	message := "退出码 0"
	if err != nil {
		message = err.Error()
	}
	// 应用启动命令退出而包名进程还在跑：不是服务退出，不记退出
	// 原因、不触发监督重启（1.0.194）。
	if s, found := d.svcByID(id); found && s.Kind == "app" && appPkgOf(s) != "" && appPackageAliveGrace(appPkgOf(s)) {
		d.mu.Lock()
		if owned, ok := d.children[id]; ok && owned.PID == cmd.Process.Pid {
			delete(d.children, id)
		}
		d.mu.Unlock()
		return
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
			// 端口只在“自己人持有”时才算就绪（G-P1-2）：别的进程在
			// 监听同一端口时，alive 不能算 ready；归属按组展开后
			// 的进程集合（脚本拉起的监听子进程也在组里）判定。
			pids := d.pidsOf(s)
			alive := len(pids) > 0
			if s.Kind != "app" && !alive {
				return
			}
			// 便宜的检查先行（2.1.33）：拨号或 /proc/net 任一显示有人在
			// 监听，才扫一次确认归属；没人监听时不扫。只拨号会漏掉只绑
			// LAN 地址的监听者（H7），所以拨号不通时再读一次 /proc/net 兜底。
			held := false
			if s.Port > 0 && (portUp(s.Port) || portHasListener(s.Port)) {
				held, _ = portHeldByOwn(s.Port, d.servicePIDsFrom(s, pids))
			}
			if alive && (s.Port == 0 || held) {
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
	// No port to probe: wait up to 2s for the process to settle. Only
	// return early once the process has been seen and then disappears
	// (it exited, so startSvc can report it). If it never appears, wait
	// the full budget — a script that daemonizes (shell exits, real
	// process appears a moment later) must not be reported dead on the
	// first empty check (1.0.159). Do NOT return early on "process
	// present": that hands back the transient shell/helper before it
	// exits and the real child is adopted (the old loop waited for the
	// direct child to settle for exactly this reason).
	seen := false
	for i := 0; i < 4; i++ {
		time.Sleep(readyWaitTick)
		if len(d.pidsOf(s)) > 0 {
			seen = true
			continue
		}
		if seen {
			return
		}
	}
}

// daemonStartCutoff 返回“本守护进程（Daemon 结构体）创建时刻”
// 对应的 procInfo：F3 只认这个时刻之后才出现的进程。不能用
// os.Getpid() 的启动时刻——测试里 Daemon 只是测试二进制里的一个
// 结构体，测试二进制比被测进程启动得早得多；生产上守护进程重启后
// 老进程也可能比新守护进程的进程启动得早。createdTicks 是 newDaemon
// 里记的创建时刻滴答（/proc/uptime，单调时钟），可与
// /proc/<pid>/stat 的 starttime 直接比对（filterStartedAfter 的
// 规矩）。/proc/uptime 读不到时回退到墙钟换算（可能受时钟调整影响，
// 仅作兜底）。
func (d *Daemon) daemonStartCutoff() procInfo {
	ticks := d.createdTicks
	if ticks <= 0 {
		ticks = int64(d.boot.Sub(d.sysBoot).Seconds() * 100)
		if ticks < 0 {
			ticks = 0
		}
	}
	return procInfo{PID: 0, Start: strconv.FormatInt(ticks, 10)}
}

// scanOwnInstance 找一个服务已在运行的实例（startSvc 的“已在运行”
// 兜底，1.0.159）。只用强身份特征：Match（用户显式给的）、端口
// （持有人，program 按 Exe 过滤）、StartCmd 脚本（脚本本身 + 同
// 目录可执行文件）、脚本路径。刻意不用裸 Exe+参数扫描
// （scanExeAdopt）：sleep 这类通用二进制只凭 Exe+参数无法区分，
// 会把别的测试/上次运行漏下的同名进程也认成自己的（H1，
// OlderSameExe）。只认 daemon 创建时刻之后出现的进程
// （daemonStartCutoff），更早的绝不认领。
func (d *Daemon) scanOwnInstance(s Service) []int {
	since := d.daemonStartCutoff()
	if s.Kind == "app" && appPkgOf(s) != "" {
		if found := scanAppPackage(appPkgOf(s)); len(found) > 0 {
			return filterStartedAfter(found, since)
		}
	}
	if s.Match != "" {
		if found := scanCmdline(s.Match); len(found) > 0 {
			return filterStartedAfter(found, since)
		}
	}
	if s.Port > 0 {
		if found := d.scanPortInstance(s); len(found) > 0 {
			return filterStartedAfter(found, since)
		}
	}
	if s.Kind == "script" || (s.Kind == "program" && strings.EqualFold(filepath.Ext(s.Exe), ".sh")) {
		script := s.Exe
		if s.Kind == "script" && !filepath.IsAbs(script) {
			script = filepath.Join(s.Dir, script)
		}
		if found := scanCmdline(script); len(found) > 0 {
			return filterStartedAfter(found, since)
		}
	}
	if s.StartCmd != "" {
		if found := d.scanStartCmdInstance(s); len(found) > 0 {
			return filterStartedAfter(found, since)
		}
	}
	return nil
}

func (d *Daemon) startSvc(id string, byUser bool) (string, error) {
	// 卸载清理期间不再拉起任何服务：在途的停/重扫之后起来的服务
	// 会成为漏网的残留。
	if d.isUninstalling() {
		return "", fmt.Errorf("正在卸载清理，不再启动服务")
	}
	// 退出已开始时直接拒绝：不再往可能已归零的 WaitGroup 上 Add。
	if !d.opsAdd() {
		return "", fmt.Errorf("守护进程正在退出")
	}
	defer d.opsWG.Done()
	// 同服务启停串行化：stop 在途时等它收敛再判存活/门控，
	// 不报假的已在运行后又被 stop 杀掉。
	releaseSvcOp := d.acquireSvcOp(id)
	defer releaseSvcOp()
	defer d.saveState()
	s, found := d.svcByID(id)
	if !found {
		return "", fmt.Errorf("没有这个服务: %s", id)
	}
	// 门控单一收口（1.0.189）：条件是服务的运行许可（Tasker/
	// Automate 的 profile 语义），所有启动路径——手动 start/
	// restart/startall、开机、监督重启、探活重启、条件/依赖
	// 拉起——统一在这里过 startGate，未满足不启动、记等待
	// 状态与具体原因，返回等待消息而不是错误，门开后由
	// featureTick 自动拉起。已在运行的服务不在这里停，条件
	// 变不满足时由 featureTick 自动停。
	if ok, reason := d.startGate(s); !ok {
		if len(d.pidsOf(s)) == 0 {
			d.mu.Lock()
			want := d.desired[id]
			suppressed := d.feat != nil && d.feat.phase[id] == phaseSuppressed
			d.mu.Unlock()
			// 手动停抑制中不复活 desired：Auto/等门重试路径
			// 不能把刚手动停掉的服务又记成期望运行。
			if !suppressed && (byUser || want || s.Auto) {
				d.markDesired(id, true)
			}
			d.gateBlocked(s, reason)
			return s.Name + " " + reason + "，就绪后自动启动", nil
		}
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
		// 阶段记 started（手动停抑制除外）：不记的话阶段停在
		// idle/waiting，之后划卡杀掉进程，开机/等门路径会把
		// 它当新周期误拉起（1.0.195）。进程来源由观察器判定：
		// 上次观察不在跑、这次出现且非 Ayu-go 拉起的记外部。
		d.observeAppProcess(s, p)
		d.mu.Lock()
		d.ensureFeatLocked()
		if d.feat.phase[id] != phaseSuppressed {
			d.feat.phase[id] = phaseStarted
			delete(d.feat.gateLogged, id)
		}
		d.mu.Unlock()
		if byUser {
			d.markDesired(id, true)
		}
		d.clearGaveUp(id)
		return fmt.Sprintf("%s 已在运行  PID %v", s.Name, p), nil
	}
	if !byUser {
		// 自动路径再确认一次运行意图，免得和并发的手动停止
		// 抢——刚被停掉的服务不应被排队的重启/等门又拉起来。
		d.mu.Lock()
		want := d.desired[id] && !(d.feat != nil && d.feat.phase[id] == phaseSuppressed)
		d.mu.Unlock()
		if !want {
			d.opMu.Unlock()
			return "", fmt.Errorf("%s 已停止", s.Name)
		}
	}
	// pidsOf 没认出、但进程其实已在跑（别的路径刚拉起来、还没登记
	// procs，或外部起的）：按启动特征再扫一次，认出是自家进程就
	// 直接报“已在运行”，别走到端口守卫把它当外来进程拦下
	// （1.0.159）。只在 pidsOf 为空时扫一次，开销与一次启动相当。
	// scanOwnInstance 与 scanStartupInstance 同优先级，但端口分支
	// 只在 program+非 .sh Exe 时才用（scanPortInstance 会按 Exe
	// 过滤持有人）：StartCmd/脚本服务没有可比对的 Exe，裸端口持有
	// 人不能当成自家进程——那是端口守卫要拦的外来进程。
	if found := d.scanOwnInstance(s); len(found) > 0 {
		if adopted := d.verifyAndCacheFound(s, found, d.startupScanDesc(s)); len(adopted) > 0 {
			d.opMu.Unlock()
			d.observeAppProcess(s, adopted)
			d.mu.Lock()
			d.ensureFeatLocked()
			if d.feat.phase[id] != phaseSuppressed {
				d.feat.phase[id] = phaseStarted
				delete(d.feat.gateLogged, id)
			}
			d.mu.Unlock()
			if byUser {
				d.markDesired(id, true)
			}
			d.clearGaveUp(id)
			return fmt.Sprintf("%s 已在运行  PID %v", s.Name, adopted), nil
		}
	}
	// 端口守卫（G-P1-2/H6/H7）：端口已被别的进程占着时绝不拉新进程，
	// 否则新进程顶着 EADDRINUSE 空转、监督器反复崩溃重启。归属按
	// /proc/net 查 LISTEN socket 的持有人（任何本地地址都算）；
	// 查不到归属但 loopback 能拨通时按“未知持有人”拒绝。
	// 守卫在“已在运行”早返回之后：运行中服务的自有端口不会拦自己。
	// 便宜的检查先行（2.1.33）：/proc/net 里没有该端口的 LISTEN
	// socket 且 loopback 拨不通时，端口就是空的，不扫 fd。只拨号会
	// 漏掉只绑 LAN 地址的监听者（H7），所以以 /proc/net 为主、拨号为辅；
	// 任一显示有人监听，才扫一次点名持有人。
	if s.Port > 0 {
		if portHasListener(s.Port) || portUp(s.Port) {
			if pid, name, ok := portForeignHolder(s.Port, nil); ok {
				d.opMu.Unlock()
				return "", fmt.Errorf("端口 %d 已被其他进程占用：%s (PID %d)，未启动 %s", s.Port, name, pid, s.Name)
			}
			d.opMu.Unlock()
			return "", fmt.Errorf("端口 %d 已被未知进程占用（无法确认归属），未启动 %s", s.Port, s.Name)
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
	delete(d.pidsNeg, id)
	d.desired[id] = true
	{
		d.ensureFeatLocked()
		// 启动成功即消费等门并记本轮已启动：之后进程被外杀
		// 且没开崩溃守护时，等门残留不能把它又拉起来
		// （1.0.190）。手动停抑制不覆盖：启动在途时用户按了
		// 停止，抑制须留到手动启动/改条件值重存才解除，与已在
		// 运行早返回分支同口径。
		if d.feat.phase[id] != phaseSuppressed {
			d.feat.phase[id] = phaseStarted
		}
		delete(d.feat.gateLogged, id)
		// 新进程的探活结论从零开始：上一轮的 healthOK 留着会
		// 让 dependencyReady 在还没探过新进程时就放行下级，
		// healthFails 留着会让新进程少一次失败就被判假死。
		delete(d.feat.healthSeen, id)
		delete(d.feat.healthOK, id)
		delete(d.feat.healthFails, id)
		delete(d.feat.healthNext, id)
	}
	d.mu.Unlock()
	d.opMu.Unlock()
	d.noteAppLaunched(s)
	go d.reap(id, cmd)
	d.requestSupervision()
	d.waitReady(s)
	d.saveState()
	pids := d.pidsOf(s)
	d.noteAppLaunchedPIDs(s, pids)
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
	if s.Port > 0 {
		// 进程活着但端口被别人占着：判失败、点名持有人（G-P1-2/H6），
		// 绝不能报“已启动”；端口还没人监听时仍报“暂未就绪”。
		own := d.servicePIDsFrom(s, pids)
		if pid, name, ok := portForeignHolder(s.Port, own); ok {
			return "", fmt.Errorf("%s 进程已启动，但端口 %d 已被其他进程占用：%s (PID %d)  PID %v", s.Name, s.Port, name, pid, pids)
		}
		if held, _ := portHeldByOwn(s.Port, own); !held {
			d.clearGaveUp(id)
			return fmt.Sprintf("%s 进程已启动，端口 %d 暂未就绪（可能还在加载）  PID %v", s.Name, s.Port, pids), nil
		}
	}
	d.clearGaveUp(id)
	return fmt.Sprintf("已启动 %s  PID %v", s.Name, pids), nil
}
