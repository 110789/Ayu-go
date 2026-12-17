//go:build linux

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// 卸载清理（1.0.147 移植到 1.0.150）：App 数据目录消失 = App 已卸载，守护进程
// （以 root 跑在 App 之外）自清理，只删 Ayu-go 自己的文件，绝不动
// 用户各服务自己的配置和数据。
//
// 1.0.153：配置根与二进制都在 App 设备加密区（DE 存储），卸载时系统
// 自动删整个 DE 目录，守护进程只剩“停服务 + 杀任务 + 重扫 + 删开机
// 脚本”；开机脚本在 /data/adb/service.d/，不在 DE 区，必须显式删。
//
// 顺序：停全部服务 → 直接杀在途任务 → 重扫确认无进程残留 → 删开机脚本
// → 守护进程退出。正常退出路径不适用：守护进程正常退出时受管服务
// 继续运行（daemon.go 原话），所以这里必须显式停、显式杀、显式扫。
//
// saveState 时序坑：runDaemon 尾部在 serveListener 返回后会
// saveState()，会把状态文件重写进配置根。所以清理一旦开始就立
// uninstalling 标志，saveState() 见到它直接返回（见 daemon.go）；
// 尾部同样见标志跳过 saveState。删完的文件不会再长出来。

// procExists 判定 PID 是否还有活进程（非僵尸）。
func procExists(pid int) bool {
	st, _, ok := procStat(pid)
	return ok && st != 'Z'
}

// clearTaskProcIf 只清与本轮登记一致的 PID（1.0.221：上一轮
// 返回不能删下一轮刚登记的新 PID）。pid=0 表示本轮没登记过。
func (d *Daemon) clearTaskProcIf(id string, pid int, start string) {
	if pid == 0 {
		return
	}
	d.mu.Lock()
	if d.taskProcs[id] == pid && d.taskProcStarts[id] == start {
		delete(d.taskProcs, id)
		delete(d.taskProcStarts, id)
	}
	d.mu.Unlock()
}

// killRunningTasks 直接终止正在跑的定时任务子进程：不走
// waitRunningTasks 的 10 秒优雅等待。任务 shell 是 Setsid 的组首，
// 按组杀才干净；TERM 2 秒后还活着的补 SIGKILL。失败只记日志，
// 不 panic、不死循环。
func (d *Daemon) killRunningTasks() {
	d.mu.Lock()
	procs := make(map[string]int, len(d.taskProcs))
	for id, pid := range d.taskProcs {
		// 登记 PID 验 starttime：PID 已被复用给无关进程时
		// 不杀（starttime 对不上说明登记的任务早已退出）。
		if start := d.taskProcStarts[id]; start != "" && !procAlive(pid, start) {
			continue
		}
		procs[id] = pid
	}
	d.mu.Unlock()
	if len(procs) == 0 {
		return
	}
	for id, pid := range procs {
		if d.lg != nil {
			d.lg.Printf("卸载清理：终止在途任务 %s（PID %d）", id, pid)
		}
		killGroup(pid, syscall.SIGTERM)
	}
	waitGonePIDs(mapPIDs(procs), 2*time.Second)
	var left []int
	for _, pid := range procs {
		if procExists(pid) {
			left = append(left, pid)
		}
	}
	for _, pid := range left {
		killGroup(pid, syscall.SIGKILL)
	}
	waitGonePIDs(left, 2*time.Second)
	for _, pid := range left {
		if procExists(pid) && d.lg != nil {
			d.lg.Printf("卸载清理：任务进程 PID %d SIGKILL 后仍在（可能卡在不可中断等待），不再等待", pid)
		}
	}
}

func mapPIDs(m map[string]int) []int {
	out := make([]int, 0, len(m))
	for _, pid := range m {
		out = append(out, pid)
	}
	return out
}

func waitGonePIDs(pids []int, max time.Duration) {
	end := time.Now().Add(max)
	for time.Now().Before(end) {
		alive := false
		for _, pid := range pids {
			if procExists(pid) {
				alive = true
				break
			}
		}
		if !alive {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// scanExeForUninstall 按 Exe 认领脱离进程（与 scanExeAdopt 同款
// Args 过滤，但不设“共用 Exe 不认领”门：卸载杀的是全部服务，
// 同一个 Exe 不论属于哪个服务都是要清的残留）。
func (d *Daemon) scanExeForUninstall(s Service) []int {
	found := scanExe(s.Exe)
	if len(s.Args) == 0 {
		return found
	}
	joined := strings.Join(s.Args, " ")
	var kept []int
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
	return kept
}

// freshServicePIDs 重新认领扫描一个服务的所有残留进程：不只按记录的
// PID——刚启动的守护进程还没认领过，state 里也没有，记录是空的。
// 按 exe/match/port 三种特征扫，外加登记的 PID 及其进程组成员。
// StartCmd 服务没有可扫描的特征（H4），只能靠登记的 PID。
func (d *Daemon) freshServicePIDs(s Service) []int {
	set := map[int]bool{}
	self := os.Getpid()
	add := func(pids ...int) {
		for _, p := range pids {
			if p > 0 && p != self {
				set[p] = true
			}
		}
	}
	d.mu.Lock()
	var recorded []procInfo
	if pi, ok := d.procs[s.ID]; ok {
		recorded = append(recorded, pi)
	}
	if pi, ok := d.children[s.ID]; ok {
		recorded = append(recorded, pi)
	}
	recorded = append(recorded, d.discovered[s.ID]...)
	d.mu.Unlock()
	// 登记 PID 验 starttime：PID 复用给无关进程时不算残留、
	// 不按组扩（组首已是别人的）。验活通过的直系子进程是
	// Setsid 组首，双 fork 守护化后组里活进程一并算残留。
	for _, pi := range recorded {
		if procAlive(pi.PID, pi.Start) {
			add(pi.PID)
			add(pidsInGroup(pi.PID)...)
		}
	}
	// 应用服务按包名扫：启动命令早已退出、登记 PID 对不上
	// 应用进程时，包名进程才是残留本体。
	if s.Kind == "app" {
		if pkg := appPkgOf(s); pkg != "" {
			add(scanAppPackage(pkg)...)
		}
	}
	if s.Match != "" {
		add(scanCmdline(s.Match)...)
	}
	switch {
	case s.Kind == "script":
		script := s.Exe
		if !filepath.IsAbs(script) {
			script = filepath.Join(s.Dir, script)
		}
		add(scanCmdline(script)...)
	case s.Kind == "program" && strings.EqualFold(filepath.Ext(s.Exe), ".sh"):
		add(scanCmdline(s.Exe)...)
	case s.Kind == "program" && s.Exe != "":
		add(d.scanExeForUninstall(s)...)
	case s.Kind == "app" && s.Exe != "":
		// app 的 Exe 是启动脚本（sh <脚本>），cmdline 里含脚本路径。
		script := s.Exe
		if !filepath.IsAbs(script) {
			script = filepath.Join(s.Dir, script)
		}
		add(scanCmdline(script)...)
	}
	if s.Port > 0 && s.Match == "" && s.Exe == "" {
		// 端口只在没有其他可扫描特征时才独立认领：端口可能被无关
		// 进程占用（G-P1-2 的 own/foreign 区分：只有自己进程持有
		// 才算“为它而通”），仅凭端口就杀会误伤——服务停了、别的
		// 进程随后占了这个口时尤其如此。有 Exe/Match 的服务靠
		// 前面的 exe/match/登记认领，端口不再单独加人
		// （G-147-P1-2）。无特征的纯 StartCmd 服务仍以端口为
		// 唯一抓手（残留风险见审计报告）。
		add(portHolders(s.Port)...)
	}
	var out []int
	for pid := range set {
		if procExists(pid) {
			out = append(out, pid)
		}
	}
	sort.Ints(out)
	return out
}

// residualServicePIDs 是全部服务的 freshServicePIDs 的并集。
func (d *Daemon) residualServicePIDs() []int {
	cfg := d.snapshot()
	set := map[int]bool{}
	for _, s := range cfg.Services {
		for _, pid := range d.freshServicePIDs(s) {
			set[pid] = true
		}
	}
	var out []int
	for pid := range set {
		out = append(out, pid)
	}
	sort.Ints(out)
	return out
}

// killResidualServicePIDs 杀掉重扫到的全部服务残留进程，返回杀完后
// 仍在的 PID（重新扫一遍确认）。组首（登记的直系子进程）按组杀，
// 其余按单个 PID 杀：认领来的进程可能与无关进程同组，按组杀会误伤。
func (d *Daemon) killResidualServicePIDs() []int {
	targets := d.residualServicePIDs()
	if len(targets) == 0 {
		return nil
	}
	d.mu.Lock()
	leaders := map[int]bool{}
	for _, pi := range d.children {
		// 组杀只认 starttime 验活通过的登记组首，PID 复用
		// 的无关组不整组误杀（单个 PID 若在 targets 里仍杀）。
		if procAlive(pi.PID, pi.Start) {
			leaders[pi.PID] = true
		}
	}
	d.mu.Unlock()
	for _, pid := range targets {
		if leaders[pid] {
			killGroup(pid, syscall.SIGTERM)
		} else {
			_ = syscall.Kill(pid, syscall.SIGTERM)
		}
	}
	waitGonePIDs(targets, 3*time.Second)
	var left []int
	for _, pid := range targets {
		if procExists(pid) {
			left = append(left, pid)
		}
	}
	for _, pid := range left {
		if leaders[pid] {
			killGroup(pid, syscall.SIGKILL)
		} else {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
	waitGonePIDs(left, 2*time.Second)
	return d.residualServicePIDs()
}

// stopAllServicesForUninstall 停全部服务（含 Hidden 的：stopAll 只走
// orderIDs，会跳过面板隐藏的服务，卸载清理不能漏）。与 stopAll 同款
// 并发停、汇总结果；失败只记日志，残留由后面的重扫补杀。
func (d *Daemon) stopAllServicesForUninstall() {
	cfg := d.snapshot()
	ids := make([]string, 0, len(cfg.Services))
	for _, s := range cfg.Services {
		ids = append(ids, s.ID)
	}
	for i, j := 0, len(ids)-1; i < j; i, j = i+1, j-1 {
		ids[i], ids[j] = ids[j], ids[i]
	}
	var wg sync.WaitGroup
	for _, id := range ids {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			if msg, err := d.stopSvc(id); err != nil {
				if d.lg != nil {
					d.lg.Printf("卸载清理：停服务 %s 失败（后面重扫补杀）: %v", id, err)
				}
			} else if d.lg != nil {
				d.lg.Printf("卸载清理：%s", msg)
			}
		}(id)
	}
	wg.Wait()
}

// uninstallTargets 是卸载清理要删的文件清单。1.0.153 起只剩开机脚本：
// 配置根与二进制都在 App 设备加密区（DE 存储），卸载时系统自动删
// 整个 DE 目录，守护进程不用、也不能再删它们（daemon.log 也在配置
// 根里，删了就没法留底——所以清理日志先写 logcat，见下）。
type uninstallTargets struct {
	BootScript string
}

// uninstallTargetsFor 按当前状态算出要删的清单（只剩开机脚本）。
func (d *Daemon) uninstallTargetsFor() uninstallTargets {
	return uninstallTargets{BootScript: uninstallBootScriptPath}
}

// removeUninstallFiles 删清单里的文件：只剩开机脚本。删不掉的返回
// 失败清单（调用方记一笔，不 panic、不死循环）。
func removeUninstallFiles(t uninstallTargets, logf func(string, ...any)) []string {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	var failed []string
	if t.BootScript != "" {
		if err := os.Remove(t.BootScript); err != nil && !os.IsNotExist(err) {
			logf("卸载清理：删开机脚本 %s 失败: %v", t.BootScript, err)
			failed = append(failed, t.BootScript)
		}
	}
	return failed
}

// performUninstallCleanup 执行卸载清理全流程（同步调用方：主循环的
// 看门分支，或启动自检路径）。可重入保护：已在清理中时直接返回。
// 清理期间 startSvc/bootSequence/beginTask 一律拒绝新启动，
// saveState 被压住（见 daemon.go），删完的文件不会再长出来。
func (d *Daemon) performUninstallCleanup(reason string) {
	d.mu.Lock()
	if d.uninstalling {
		d.mu.Unlock()
		return
	}
	d.uninstalling = true
	d.mu.Unlock()

	logf := d.lg.Printf
	if d.lg == nil {
		logf = func(string, ...any) {}
	}
	// 清理前先写 logcat 留底：daemon.log 在配置根里，卸载时系统会
	// 连配置根一起删，留底只能写 logcat。
	logcatUninstall("Ayu-go 已卸载（" + reason + "），守护进程开始自清理：停止托管服务与任务，删除开机脚本（配置与二进制在设备加密区，卸载时系统自动删）")
	logf("App 已卸载（%s），开始自清理", reason)

	// 断掉一切“再拉起来”的意图：superviseOnce/tryRestart 只看
	// desired，清掉它，在途的重启等待也会在复核时自己停下。
	d.mu.Lock()
	for id := range d.desired {
		d.desired[id] = false
	}
	d.rst = map[string]*restartInfo{}
	d.mu.Unlock()

	// 1. 停全部服务（停止命令 → 信号 → 超时 SIGKILL，stopSvc 自带）。
	// 注意不能先立退出标志：stopSvc 靠 opsAdd，立了它会直接拒绝。
	d.stopAllServicesForUninstall()
	// 2. 在途任务直接终止，不走 10 秒优雅等待。
	d.killRunningTasks()
	// 3. 重扫确认无残留：两遍，第一遍杀完等 500ms 再扫，盖住清理
	// 期间刚起来的进程（清理开始后新启动已被上面两道门拦住，
	// 这里防的是清理开始前已在途的启动）。
	for pass := 0; pass < 2; pass++ {
		if left := d.killResidualServicePIDs(); len(left) == 0 {
			break
		} else if pass == 0 {
			time.Sleep(500 * time.Millisecond)
		} else if d.lg != nil {
			d.lg.Printf("卸载清理：两遍重扫后仍有服务进程残留 PID %v（已尽力，不再重试）", left)
		}
	}
	// 4. 删文件：1.0.153 起只删开机脚本（配置根与二进制在设备加密区，
	// 卸载时系统自动删，不用守护进程再删）。
	if failed := removeUninstallFiles(d.uninstallTargetsFor(), logf); len(failed) > 0 {
		logf("卸载清理：以下文件没删掉 %v（守护进程仍退出）", failed)
	}
	logcatUninstall("Ayu-go 卸载清理完成")
	logf("卸载清理完成")
}

// runStartupUninstall 是 runDaemon 启动自检命中后的清理路径：App
// 数据目录已经没了，不建监听、不跑 mainLoop/bootSequence、不拉服务；
// 只建一个 Daemon 读配置（为停服务与重扫残留），清完直接 return。
func runStartupUninstall(p Paths) error {
	logcatUninstall("Ayu-go 已卸载（启动时 App 数据目录已不存在），守护进程开始自清理")
	d, err := newDaemon(p)
	if err != nil {
		// 配置都读不到（定位丢了/损坏）：按配置认领服务已不可能，
		// 仍把开机脚本删掉（配置根与二进制在设备加密区，卸载时
		// 系统自动删），不让启动失败本身挡住脚本清理。
		fmt.Fprintf(os.Stderr, "卸载清理：读配置失败，只删开机脚本: %v\n", err)
		removeUninstallFiles(uninstallTargets{BootScript: uninstallBootScriptPath},
			func(format string, a ...any) { fmt.Fprintf(os.Stderr, format+"\n", a...) })
		logcatUninstall("Ayu-go 卸载清理完成（配置不可读，只删了开机脚本）")
		return nil
	}
	defer d.closeManagerLog()
	d.performUninstallCleanup("startup")
	return nil
}
