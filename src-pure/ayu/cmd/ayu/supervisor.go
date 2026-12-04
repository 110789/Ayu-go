package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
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

// logStartMsg：手动 start/restart 成功后，把 startSvc 返回的那句结果
// （"已启动 … PID …" 或端口暂未就绪那句）经 svcLog 写进 daemon.log，
// 与停那行一致（只在 s.Log 时写）。开机流程不走这里（走 bootLogSvc），
// 不会重复记两行；启动失败返回错误时不记。
func (d *Daemon) logStartMsg(id, msg string) {
	if s, found := d.svcByID(id); found {
		d.svcLog(s, "%s", msg)
	}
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

// groupCache 把 pidsInGroup 的结果按组首 PID 记忆化，供单次 report()
// 调用内共享（G-P2-6/O-1）：pidsOf 与 servicePIDsFrom 本会对同一
// 个进程组各扫一遍 /proc；没传缓存的调用方走直接扫描。
type groupCache map[int][]int

func (d *Daemon) pidsInGroupCached(cache groupCache, pgid int) []int {
	if cache == nil {
		return pidsInGroup(pgid)
	}
	if v, ok := cache[pgid]; ok {
		return v
	}
	v := pidsInGroup(pgid)
	cache[pgid] = v
	return v
}

// cachedDiscovered 返回 discovered 缓存里还活着的 PID；缓存存在但
// 全死了时删掉过期缓存、返回 nil，让调用方重新扫描（服务可能在
// 外部被重启过）。
func (d *Daemon) cachedDiscovered(s Service) []int {
	d.mu.Lock()
	cached, discovered := d.discovered[s.ID]
	d.mu.Unlock()
	if !discovered {
		return nil
	}
	var alive []int
	for _, entry := range cached {
		if procAlive(entry.PID, entry.Start) {
			alive = append(alive, entry.PID)
		}
	}
	if len(alive) > 0 {
		return alive
	}
	d.mu.Lock()
	delete(d.discovered, s.ID)
	d.mu.Unlock()
	return nil
}

// verifyAndCacheFound 把扫描到的 PID 按 PID+启动时间再验一次活，
// 命中多个不同可执行文件时告警，把身份缓存进 d.discovered 后返回
// 活着的 PID。scanDesc 在告警里点名这次扫描的特征（如 Match 串、
// Exe 或脚本路径）。
func (d *Daemon) verifyAndCacheFound(s Service, found []int, scanDesc string) []int {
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
		// 命中多个不同可执行文件：匹配特征很可能太通用，告警一次，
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
			d.lg.Printf("服务 %s 的 %s 命中多个不同可执行文件 %v，请收紧匹配特征", s.ID, scanDesc, distinct)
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

// logAdopted 记下一次兜底认领的 PID + cmdline（H5）：认领悄无声息
// 是同 exe 碰撞（H1）的根源，日志里必须留痕。
func (d *Daemon) logAdopted(s Service, pids []int) {
	for _, pid := range pids {
		cmdline := ""
		if b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline"); err == nil {
			cmdline = strings.ReplaceAll(strings.TrimRight(string(b), "\x00"), "\x00", " ")
		}
		d.lg.Printf("服务 %s 认领脱离进程 %d：%s", s.ID, pid, cmdline)
	}
}

// adoptScanDesc 返回兜底认领这次扫描的特征描述，供告警/日志点名。
func (d *Daemon) adoptScanDesc(s Service) string {
	if s.Match != "" {
		return fmt.Sprintf("Match %q", s.Match)
	}
	switch {
	case s.Kind == "program" && !strings.EqualFold(filepath.Ext(s.Exe), ".sh"):
		return fmt.Sprintf("Exe %s", s.Exe)
	case s.Kind == "script":
		script := s.Exe
		if !filepath.IsAbs(script) {
			script = filepath.Join(s.Dir, script)
		}
		return fmt.Sprintf("脚本 %s", script)
	case s.Kind == "program":
		// 只有 .sh 的 program 能走到这里（非 .sh 的上面已处理）。
		return fmt.Sprintf("脚本 %s", s.Exe)
	default:
		return "脱离进程"
	}
}

// adoptDetached 是 pidsOf 的脱离进程兜底（audit #9 §5 返工版，旧
// 1.0.128 设计已否决）：被追踪子进程已死且进程组已空时，才按下面
// 顺序认领一个已脱离监督的进程。调用方须已确认存在 procs 记录
// （门，H9）；认领结果由调用方走 verifyAndCacheFound（再验活、
// 缓存进 discovered，只扫一次，O-5）。
// since 是被追踪子进程的身份（PID + /proc starttime ticks）：脱离
// 进程是它拉起的，启动一定不早于它；早于它启动的同名进程一定是
// 别人的（H1），绝不能认领——否则停服务时 waitGone 会把别的
// 测试/用户起的同名进程认进来，stop 永远等不到“已停”。
// 比较按 (ticks, pid) 字典序：starttime 只有 10ms 粒度，同一 tick
// 内出生的进程用 PID 顺序区分——子进程的 PID 一定大于拉起它的父进程。
// 顺序：
//  1. s.Match != ""（任何 kind）→ scanCmdline(Match)；
//  2. s.StartCmd != "" → 从启动命令里抠出脚本路径，扫脚本本身 +
//     脚本同目录（1.0.157：脚本退后真身已守护化，不在原进程组，
//     原 H4 直接不认领会把干净退出当成崩溃）；抠不出脚本路径时
//     退回下面的 Exe 扫描；
//  3. kind=program 且 Exe 不是 .sh → scanExeAdopt（两侧符号链接
//     规范化 H2 + 区分性参数，H1）；
//  4. kind=script，或 kind=program 配 .sh Exe（H3：/proc/exe 是
//     shell 不是脚本）→ scanCmdline（buildCmd 同款解析后的脚本路径）；
//  5. 无 Match 的 app → 不认领（H4，明确行为，不崩）。
func (d *Daemon) adoptDetached(s Service, since procInfo) []int {
	var found []int
	if s.Match != "" {
		found = scanCmdline(s.Match)
	} else if s.StartCmd != "" {
		if script := startCmdScriptPath(s.StartCmd); script != "" {
			found = scanCmdline(script)
			found = append(found, scanExeInDir(filepath.Dir(script))...)
		}
		if len(found) == 0 {
			found = d.adoptDetachedByIdentity(s)
		}
	} else {
		found = d.adoptDetachedByIdentity(s)
	}
	return filterStartedAfter(found, since)
}

// adoptDetachedByIdentity 是 adoptDetached 的 Exe/脚本身份扫描
// （不含 Match/StartCmd 分支）：
//  1. kind=program 且 Exe 不是 .sh → scanExeAdopt；
//  2. kind=script，或 kind=program 配 .sh Exe → scanCmdline（脚本路径）；
//  3. 无 Match 的 app → 不认领（H4）。
func (d *Daemon) adoptDetachedByIdentity(s Service) []int {
	switch {
	case s.Kind == "program" && !strings.EqualFold(filepath.Ext(s.Exe), ".sh"):
		return d.scanExeAdopt(s)
	case s.Kind == "script":
		// 与 buildCmd 的 script 分支同款解析。
		script := s.Exe
		if !filepath.IsAbs(script) {
			script = filepath.Join(s.Dir, script)
		}
		return scanCmdline(script)
	case s.Kind == "program":
		// 只有 .sh 的 program 能走到这里：buildCmd 把它跑成
		// `sh <Exe>`，按脚本路径扫 cmdline。
		return scanCmdline(s.Exe)
	default:
		// 无 Match 的 StartCmd/app：没有可扫描的特征，不认领。
		return nil
	}
}

// filterStartedAfter 只留启动不早于 since 的进程：(ticks, pid) 按
// 字典序晚于 (since.Start, since.PID)。since.Start 为空或解析失败
// 时不过滤。
func filterStartedAfter(pids []int, since procInfo) []int {
	sinceTicks, err := strconv.ParseInt(since.Start, 10, 64)
	if err != nil {
		return pids
	}
	var kept []int
	for _, pid := range pids {
		start := procStartTime(pid)
		ticks, err := strconv.ParseInt(start, 10, 64)
		if err != nil {
			continue
		}
		// (ticks, pid) 字典序：ticks 只有 10ms 粒度，同一 tick 内
		// 出生的进程用 PID 顺序区分——子进程的 PID 一定大于拉起
		// 它的父进程；早于父进程启动的同名进程 PID 一定更小。
		if ticks > sinceTicks || (ticks == sinceTicks && pid > since.PID) {
			kept = append(kept, pid)
		}
	}
	return kept
}

// scanExeAdopt 按 Exe 认领脱离进程（H1/H2/H10）：两侧符号链接规范化；
// Args 非空时候选的 cmdline 必须含 joined Args；Args 为空且别的已配
// 服务共用同一规范化 Exe 时不认领（只记日志），免得停 A 杀 B；
// 同 exe 多命中时记一笔警告（H1），仍返回全部命中。
func (d *Daemon) scanExeAdopt(s Service) []int {
	exe := normalizeExePath(s.Exe)
	found := scanExe(s.Exe)
	if len(found) == 0 {
		return nil
	}
	var kept []int
	if len(s.Args) > 0 {
		// 只比 argv[1:]（真正的启动参数）：argv[0] 是程序路径，
		// 单字符参数会在路径里到处撞上（H1 的一种）；joined Args
		// 必须作为子串出现在参数部分里。
		joined := strings.Join(s.Args, " ")
		for _, pid := range found {
			b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
			if err != nil {
				continue
			}
			fields := strings.Split(strings.TrimRight(string(b), "\x00"), "\x00")
			argsPart := ""
			if len(fields) > 1 {
				argsPart = strings.Join(fields[1:], " ")
			}
			if strings.Contains(argsPart, joined) {
				kept = append(kept, pid)
			}
		}
	} else {
		// Args 为空：exe 是唯一特征。别的已配服务共用同一 Exe 时
		// 无法区分，绝不认领，只记一笔为什么。
		d.mu.Lock()
		var sharers []string
		for _, other := range d.cfg.Services {
			if other.ID != s.ID && other.Exe != "" && normalizeExePath(other.Exe) == exe {
				sharers = append(sharers, other.ID)
			}
		}
		d.mu.Unlock()
		if len(sharers) > 0 {
			d.lg.Printf("服务 %s 未认领：Exe %s 与服务 %v 共用且无启动参数/Match 可区分", s.ID, s.Exe, sharers)
			return nil
		}
		kept = found
	}
	if len(kept) > 1 {
		d.lg.Printf("服务 %s 的 Exe %s 命中多个进程 %v，请加启动参数或 Match 区分", s.ID, s.Exe, kept)
	}
	return kept
}

func (d *Daemon) pidsOf(s Service, cache ...groupCache) []int {
	var gc groupCache
	if len(cache) > 0 {
		gc = cache[0]
	}
	d.mu.Lock()
	pi, tracked := d.procs[s.ID]
	d.mu.Unlock()
	if tracked {
		if procAlive(pi.PID, pi.Start) {
			return []int{pi.PID}
		}
		// 直系子进程死了，但同进程组里还有活进程：多半是双 fork
		// 守护化（StartCmd 或程序自己后台化），组内活进程即认运行，
		// 免得监督器反复重拉、每轮多留一个副本。
		if left := d.pidsInGroupCached(gc, pi.PID); len(left) > 0 {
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
		// 被追踪子进程已死且组已空：脱离进程认领（G-P1-2 返工版）。
		// 门（H9）：只有存在 procs 记录的服务才走这里，从没启动/
		// 已停止的服务（无 procs 记录）永远不认领；认领到的身份
		// 先查 discovered 缓存，只扫一次（O-5）。
		if found := d.cachedDiscovered(s); len(found) > 0 {
			return found
		}
		if s.Kind != "app" {
			found := d.verifyAndCacheFound(s, d.adoptDetached(s, pi), d.adoptScanDesc(s))
			if len(found) > 0 {
				d.logAdopted(s, found)
			}
			return found
		}
		// app 的直系子进程死了：落到下面的发现逻辑再扫一次，
		// 免得 app 还在跑却被判停。
	}
	if found := d.cachedDiscovered(s); len(found) > 0 {
		return found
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
	return d.verifyAndCacheFound(s, found, fmt.Sprintf("Match %q", s.Match))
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
			d.logAdopted(s, adopted)
			d.opMu.Unlock()
			if byUser {
				d.markDesired(id, true)
			}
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
	// 组展开一轮只算一次（2.1.33）：各服务的 pidsOf 共用这份缓存，
	// 与 report() 的 O-1 同款；死子进程服务每轮省一次全组扫描。
	groups := groupCache{}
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
		// 正在由开机/重载路径拉起的服务也跳过：desired 已记、进程
		// 还没登记的窗口里它看着像“死了”，监督一碰就排重启、撞
		// 上刚拉起来的进程（1.0.159）。booting 由 bootStartWithRetry
		// 置位、markBootDone 清掉，覆盖 bootSequence 延迟门、
		// addedAuto（配置导入后拉起，coldStart 早已解除）与后台重试。
		booting := d.booting[s.ID]
		d.mu.Unlock()
		if cold && s.Auto && !booted {
			continue
		}
		if booting {
			continue
		}
		if !want {
			continue
		}
		if len(d.pidsOf(s, groups)) > 0 {
			if d.noteStable(s) {
				d.saveState()
			}
			continue
		}
		d.tryRestart(s)
	}
	// 1.0.144：日志自动清理搭在监督循环里顺带做，每天最多一次，
	// 不到点时只是一次时间比较，零开销。
	d.maybeCleanupLogs(cfg)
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
		if !allowed {
			if d.rst[s.ID] == ri {
				ri.Starting = false
				ri.Pending = false
			}
			d.mu.Unlock()
			d.opMu.Unlock()
			return
		}
		d.mu.Unlock()
		// 退避等待期间服务可能已被开机/重载路径拉起来：先复核存活，
		// 再决定删不删 procs 登记。登记一删，pidsOf 就认不出刚拉
		// 起来的活进程，端口守卫会把它当外来进程拦下、再排一轮
		// 重启，无限循环（1.0.159：18:07 日志里 Ayu 8080 就是这么
		// 撞上的）。复核时只持 opMu（pidsOf 自己取 d.mu），不与
		// 别的 start/stop 抢跑。
		if p := d.pidsOf(*latest); len(p) > 0 {
			// 服务已在运行（别的路径在退避期间拉起来的）：不删登记、
			// 不拉副本，按“已恢复”收尾；重启预算留给 noteStable
			// 在稳定后清掉。
			d.mu.Lock()
			if d.rst[s.ID] == ri {
				ri.Starting = false
				ri.Pending = false
			}
			d.mu.Unlock()
			d.opMu.Unlock()
			d.clearGaveUp(s.ID)
			d.notifySvcRecovered(*latest)
			d.mu.Lock()
			d.supReq = true
			d.mu.Unlock()
			d.kick()
			return
		}
		// 确认死了才删登记：startSvc 随后会重建它。失败时留一条
		// 旧登记也无害（pidsOf 按 PID+启动时间验活，死了就走认领）。
		d.mu.Lock()
		delete(d.procs, s.ID)
		d.mu.Unlock()
		d.opMu.Unlock()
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
	// 卸载清理期间不开机自启：清理要的是全停，不是边停边拉。
	if d.isUninstalling() {
		d.markBootDone(id)
		return
	}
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
	// 卸载清理期间不开机自启（与 goBootStartWithRetry 同款门）。
	if d.isUninstalling() {
		d.markBootDone(id)
		return
	}
	// 退出时不再拉起：quit 的等待要能收敛，门已开但 ctx 已取消的
	// 服务不再启动。
	if d.ctx != nil && d.ctx.Err() != nil {
		d.markBootDone(id)
		return
	}
	// 自启服务本来就该跑：先把运行意图记下来，再以“非用户操作”拉起，
	// 失败时不再把 desired 清掉。正在拉起的标记（booting）与
	// markBootDone 对称：监督器在拉起/后台重试期间跳过这个服务，
	// 免得 desired 已记、进程还没登记的窗口里把它当崩溃排重启
	// （1.0.159：配置导入后 addedAuto 拉起时 coldStart 早已解除，
	// 冷启动门拦不住，监督与拉起会抢跑、撞端口守卫）。
	d.mu.Lock()
	if d.booting == nil {
		d.booting = map[string]bool{}
	}
	d.booting[id] = true
	d.mu.Unlock()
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
	// 开机/重载拉起结束，监督器从此接管：正在拉起的标记与 bootDone
	// 对称清掉，否则监督器永远跳过这个服务、崩了也不重启。
	delete(d.booting, id)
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
