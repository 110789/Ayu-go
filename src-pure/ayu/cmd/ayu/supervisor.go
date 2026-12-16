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
	if strings.Contains(msg, "等待") {
		return // 等待一句已由 gateBlocked 记过
	}
	if s, found := d.svcByID(id); found {
		d.svcLog(s, "%s", msg)
	}
}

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

// clearGaveUp 同步清持久告警与重启预算的 GaveUp 标志：只清
// 告警的话 startSvc 成功后 report 仍显示已放弃、tryRestart
// 仍被 ri.GaveUp 挡住。Count 预算不清，稳定后由 noteStable
// 或手动 resetBackoff 清。
func (d *Daemon) clearGaveUp(id string) {
	d.mu.Lock()
	delete(d.alerts, id)
	if ri := d.rst[id]; ri != nil {
		ri.GaveUp = false
	}
	d.mu.Unlock()
}

// svcOpEntry 同一服务的启停串行锁（引用计数，表不无限涨）。
type svcOpEntry struct {
	mu   sync.Mutex
	refs int
}

// acquireSvcOp 同服务 start/stop 串行化：start 见 stop 在途
// （或反之）等它收敛再继续，不再出现 stop 等待期间 start
// 报已在运行、随后被 stop 杀掉的窗口。不同服务互不阻塞。
// 锁顺序：svcOp → opMu → mu，持 svcOp 时不拿 svcOpsMu 以外
// 的表锁；任何路径不得在持 opMu/mu 时 acquireSvcOp。
func (d *Daemon) acquireSvcOp(id string) func() {
	d.svcOpsMu.Lock()
	if d.svcOps == nil {
		d.svcOps = map[string]*svcOpEntry{}
	}
	e := d.svcOps[id]
	if e == nil {
		e = &svcOpEntry{}
		d.svcOps[id] = e
	}
	e.refs++
	d.svcOpsMu.Unlock()
	e.mu.Lock()
	return func() {
		e.mu.Unlock()
		d.svcOpsMu.Lock()
		e.refs--
		if e.refs == 0 && d.svcOps[id] == e {
			delete(d.svcOps, id)
		}
		d.svcOpsMu.Unlock()
	}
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
	if len(found) == 0 {
		return found
	}
	// 扫描与返回之间进程可能已死：每个 PID 只读一次 stat，
	// 状态+启动时间一起验（旧版同一 PID 读三次 stat），
	// 免得把已死的 PID 当成在跑（后续 stop 会对它发信号）。
	var alive []int
	identities := make([]procInfo, 0, len(found))
	for _, pid := range found {
		if st, start, ok := procStat(pid); ok && st != 'Z' && st != 'X' && start != "" {
			alive = append(alive, pid)
			identities = append(identities, procInfo{PID: pid, Start: start})
		}
	}
	found = alive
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
		d.mu.Lock()
		d.discovered[s.ID] = identities
		d.mu.Unlock()
	}
	return found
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

// appPkgOf 返回应用服务的包名身份：优先 AppPackage，旧配置没填时
// Match 本身像包名（无空格、含点）也按包名认活。
func appPkgOf(s Service) string {
	if s.AppPackage != "" {
		return s.AppPackage
	}
	if s.Match != "" && !strings.Contains(s.Match, " ") && strings.Contains(s.Match, ".") {
		return s.Match
	}
	return ""
}

func (d *Daemon) pidsOf(s Service, cache ...groupCache) []int {
	var gc groupCache
	if len(cache) > 0 {
		gc = cache[0]
	}
	return d.pidsOfWithApp(s, gc, nil)
}

// pidsNegTTL pidsOf 负结果缓存时长：waitGone 200ms 一轮、
// report/featureTick 反复查不在跑的服务时，不每轮全扫
// /proc（包名/Match/认领扫描）。只缓存空结果且很短，进程
// 外部起来最多晚这么久被认出；登记变化（procs/children/
// discovered 身份变了）键就变、立即失效。
const pidsNegTTL = 300 * time.Millisecond

type pidsNegEntry struct {
	at  time.Time
	key string
}

// pidsNegKey 负缓存键：服务身份特征 + 登记身份，任一变化
// 都不吃旧负结果。
func (d *Daemon) pidsNegKey(s Service) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return fmt.Sprintf("%s|%s|%s|%s|%s|%s|%q|%v|%v|%v",
		s.Kind, s.Exe, s.Match, appPkgOf(s), s.StartCmd, s.Dir, s.Args,
		d.procs[s.ID], d.children[s.ID], d.discovered[s.ID])
}

// invalidatePidsNeg 清掉一个服务的负缓存（启动登记/停止后）。
func (d *Daemon) invalidatePidsNeg(id string) {
	d.mu.Lock()
	delete(d.pidsNeg, id)
	d.mu.Unlock()
}

// pidsOfWithApp 同 pidsOf，appFound 是本轮包名扫描快照
// （scanAppPackages 结果）：包名在快照里就用快照结果
// （含空结果），不在才单独扫。nil 快照等于每次现扫。
// 空结果走短 TTL 负缓存（快照命中是新鲜扫描，不吃缓存）。
func (d *Daemon) pidsOfWithApp(s Service, gc groupCache, appFound map[string][]int) []int {
	if _, inSnap := appFound[appPkgOf(s)]; !(s.Kind == "app" && inSnap) {
		{
			key := d.pidsNegKey(s)
			d.mu.Lock()
			if e, ok := d.pidsNeg[s.ID]; ok && e.key == key && time.Since(e.at) < pidsNegTTL {
				d.mu.Unlock()
				return nil
			}
			d.mu.Unlock()
			found := d.pidsOfWithAppUncached(s, gc, appFound)
			d.mu.Lock()
			if len(found) == 0 {
				if d.pidsNeg == nil {
					d.pidsNeg = map[string]pidsNegEntry{}
				}
				d.pidsNeg[s.ID] = pidsNegEntry{at: time.Now(), key: key}
			} else {
				delete(d.pidsNeg, s.ID)
			}
			d.mu.Unlock()
			return found
		}
	}
	return d.pidsOfWithAppUncached(s, gc, appFound)
}

func (d *Daemon) pidsOfWithAppUncached(s Service, gc groupCache, appFound map[string][]int) []int {
	// 应用服务存活按包名进程判定：启动命令退出不等于应用退出，
	// 应用进程在跑就不重复启动（1.0.194）。
	if s.Kind == "app" && appPkgOf(s) != "" {
		pkg := appPkgOf(s)
		found, inSnap := appFound[pkg]
		if !inSnap {
			found = scanAppPackage(pkg)
		}
		if len(found) > 0 {
			return d.verifyAndCacheFound(s, found, "包名 "+pkg)
		}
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
				if st, start, ok := procStat(pid); ok && st != 'Z' && st != 'X' && start != "" {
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
			return d.verifyAndCacheFound(s, d.adoptDetached(s, pi), d.adoptScanDesc(s))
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

// normalizeAppStartCmd 把应用模板的旧 monkey 启动命令替换为
// 确定性 cmd activity start；其余命令原样返回。
func normalizeAppStartCmd(s Service) string {
	if s.Kind != "app" {
		return s.StartCmd
	}
	pkg := appPkgOf(s)
	if pkg == "" {
		return s.StartCmd
	}
	launch := "cmd activity start -a android.intent.action.MAIN -c android.intent.category.LAUNCHER -p " + pkg
	switch strings.TrimSpace(s.StartCmd) {
	case "monkey -p " + pkg + " -c android.intent.category.LAUNCHER 1":
		return launch
	case "monkey -p " + pkg + " -c android.intent.category.LAUNCHER 1; sleep 1; input keyevent 3",
		"monkey -p " + pkg + " -c android.intent.category.LAUNCHER 1; sleep 2; input keyevent 3":
		return launch + "; sleep 1; input keyevent 3"
	}
	return s.StartCmd
}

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
			return found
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
	// 退出已开始时直接拒绝：不再往可能已归零的 WaitGroup 上 Add。
	if !d.opsAdd() {
		return "", fmt.Errorf("守护进程正在退出")
	}
	defer d.opsWG.Done()
	releaseSvcOp := d.acquireSvcOp(id)
	defer releaseSvcOp()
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
	if err := cmd.Run(); err != nil {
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

// cleanupRemovedRunning 清掉 reload 已删除、进程现已退出的
// 服务残留登记：删除时进程还在跑而保留的 procs/desired/
// phase 等，进程死后不清的话重建同 ID 会继承旧登记、state
// 里也一直留着。进程还在跑的继续保留（重建同 ID 不重复
// 拉起）；同 ID 已重建进配置的只删待清理记录、不动登记。
func (d *Daemon) cleanupRemovedRunning() {
	d.mu.Lock()
	if len(d.removedSvc) == 0 {
		d.mu.Unlock()
		return
	}
	removed := make(map[string]Service, len(d.removedSvc))
	for id, svc := range d.removedSvc {
		removed[id] = svc
	}
	d.mu.Unlock()
	changed := false
	for id, svc := range removed {
		if _, found := d.svcByID(id); found {
			d.mu.Lock()
			delete(d.removedSvc, id)
			d.mu.Unlock()
			continue
		}
		d.invalidatePidsNeg(id)
		if len(d.pidsOf(svc)) > 0 {
			continue
		}
		d.mu.Lock()
		delete(d.removedSvc, id)
		delete(d.desired, id)
		delete(d.rst, id)
		delete(d.procs, id)
		delete(d.discovered, id)
		delete(d.exits, id)
		delete(d.alerts, id)
		delete(d.portOwn, id)
		delete(d.children, id)
		delete(d.bootDone, id)
		delete(d.booting, id)
		delete(d.pidsNeg, id)
		d.forgetServiceFeatureStateLocked(id)
		d.mu.Unlock()
		changed = true
	}
	if changed {
		d.saveState()
	}
}

func (d *Daemon) superviseOnce() time.Time {
	d.cleanupRemovedRunning()
	cfg := d.snapshot()
	// 组展开一轮只算一次（2.1.33）：各服务的 pidsOf 共用这份缓存，
	// 与 report() 的 O-1 同款；死子进程服务每轮省一次全组扫描。
	groups := groupCache{}
	// 包名扫描一轮只扫一次：只收集本轮真要观察/守护的应用
	// 服务（及它们依赖的应用服务），闲置应用服务不扫 /proc。
	var appPkgs []string
	d.mu.Lock()
	for _, s := range cfg.Services {
		if s.Hidden || d.booting[s.ID] || (d.coldStart && s.Auto && !d.bootDone[s.ID]) {
			continue
		}
		want := d.desired[s.ID]
		phase := svcPhase("")
		if d.feat != nil {
			phase = d.feat.phase[s.ID]
		}
		observe := want || phase == phaseStarted || phase == phaseWaiting || phase == phaseSuppressed || s.hasConditions()
		if s.Kind == "app" && (observe || (s.Restart && want)) {
			if pkg := appPkgOf(s); pkg != "" {
				appPkgs = append(appPkgs, pkg)
			}
		}
		if want && s.Restart && s.DependsOn != "" {
			if dep := cfg.service(s.DependsOn); dep != nil && dep.Kind == "app" {
				if pkg := appPkgOf(*dep); pkg != "" {
					appPkgs = append(appPkgs, pkg)
				}
			}
		}
	}
	d.mu.Unlock()
	appFound := scanAppPackages(appPkgs)
	topFn := lazyTopLookup()
	for _, s := range cfg.Services {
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
		phase := svcPhase("")
		if d.feat != nil {
			phase = d.feat.phase[s.ID]
		}
		d.mu.Unlock()
		if cold && s.Auto && !booted {
			continue
		}
		if booting {
			continue
		}
		if s.Hidden {
			// 隐藏服务不监督（与 featureTick/boot/startAll
			// 同口径）：desired 保留，恢复显示后继续监督。
			continue
		}
		if s.Kind == "app" {
			observe := want || phase == phaseStarted || phase == phaseWaiting || phase == phaseSuppressed || s.hasConditions()
			if !observe && !(s.Restart && want) {
				continue // 闲置应用服务不扫进程
			}
			// 应用服务没开崩溃守护也要观察进程存活变化记来源
			// 日志（1.0.195），但绝不拉起：观察完直接下一项，
			// 不进 gateBlocked/tryRestart，划卡杀掉不复活。
			pids := d.pidsOfWithApp(s, groups, appFound)
			if observe {
				d.observeAppProcess(s, pids)
				d.maybeSuppressAppTop(s, pids, topFn)
			}
			if !s.Restart {
				continue
			}
			if !want {
				continue
			}
			if len(pids) > 0 {
				if d.noteStable(s) {
					d.saveState()
				}
				continue
			}
			if ok, reason := d.startGateWithApp(s, appFound); !ok {
				d.gateBlocked(s, reason)
				continue
			}
			d.tryRestart(s)
			continue
		}
		if !want {
			continue
		}
		if len(d.pidsOfWithApp(s, groups, appFound)) > 0 {
			if d.noteStable(s) {
				d.saveState()
			}
			continue
		}
		if ok, reason := d.startGateWithApp(s, appFound); !ok {
			d.gateBlocked(s, reason)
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
			if ok, _ := d.startGate(s); !ok {
				// 条件未满足不接管为期望运行：记本轮已启动，
				// 交 featureTick 自动停，不被监督复活。手动停
				// 抑制不覆盖（与 adoptRunningAtStartup 同口径）。
				f := d.features()
				d.mu.Lock()
				if f.phase[s.ID] != phaseSuppressed {
					f.phase[s.ID] = phaseStarted
				}
				d.mu.Unlock()
				continue
			}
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

func (d *Daemon) nextSupervision(retry time.Time) time.Time {
	now := time.Now()
	next := now.Add(d.checkInterval())
	if !retry.IsZero() && retry.Before(next) {
		next = retry
	}
	d.mu.Lock()
	for id, ri := range d.rst {
		service := d.cfg.service(id)
		if service == nil || service.Hidden || !service.Restart || !d.desired[id] || ri.Starting {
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
	if current == nil || !d.desired[s.ID] || current.Hidden || !current.Restart ||
		d.feat != nil && d.feat.phase[s.ID] == phaseSuppressed {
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
		d.svcLog(s, "%s 重启失败：已达上限 %d 次", s.Name, s.maxRestarts())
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
	// 重启尝试不记日志，成功/失败才记结果行。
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
			!(d.feat != nil && d.feat.phase[s.ID] == phaseSuppressed) &&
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
		// 退避期间门控可能关上（依赖死了/条件不满足）：不拉起，
		// 记等门，门开后由 featureTick 拉。重启预算已计这一次。
		if ok, reason := d.startGate(*latest); !ok {
			d.gateBlocked(*latest, reason)
			d.mu.Lock()
			if d.rst[s.ID] == ri {
				ri.Starting = false
				ri.Pending = false
			}
			d.mu.Unlock()
			return
		}
		if msg, err := d.startSvc(s.ID, false); err != nil {
			// A8-P2-4：重启失败是守护进程诊断，不走 svcLog 门控。
			d.lg.Printf("%s 启动失败: %v", s.Name, err)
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
			d.svcLog(s, "%s", msg)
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

// topoOrderIDs 按依赖拓扑排序：被依赖的排前面（A 依赖 B、B 依赖 C
// 时顺序 C、B、A）。依赖不在集合里（非自启/已删）不影响排序，
// 门控仍会等它就绪。环已被保存校验与 sanitize 拦掉，这里再兜底
// 防死循环：排不完的按原序补在后面。
func (d *Daemon) topoOrderIDs(ids []string) []string {
	cfg := d.snapshot()
	inSet := map[string]bool{}
	for _, id := range ids {
		inSet[id] = true
	}
	var out []string
	done := map[string]bool{}
	for len(out) < len(ids) {
		progressed := false
		for _, id := range ids {
			if done[id] {
				continue
			}
			dep := ""
			if s := cfg.service(id); s != nil {
				dep = s.DependsOn
			}
			if dep == "" || !inSet[dep] || done[dep] {
				out = append(out, id)
				done[id] = true
				progressed = true
			}
		}
		if !progressed {
			for _, id := range ids {
				if !done[id] {
					out = append(out, id)
					done[id] = true
				}
			}
		}
	}
	return out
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
			if sv, found := d.svcByID(id); found {
				d.noteManualStart(id)
				if reason := d.manualStartGate(sv); reason != "" && reason != manualAlreadyRunning {
					out[i] = sv.Name + " " + reason + "，就绪后自动启动"
					return
				}
			}
			msg, err := d.startSvc(id, true)
			if err != nil {
				msg = "失败: " + err.Error()
			}
			// 成功后不再补 noteManualStart：它会清掉 startSvc
			// 刚记的 phase=started，防外杀复活的标记就没了。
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
			// 先记手动停再停：stopSvc 等待期间条件翻转的
			// featureTick 不看 desired、看 phase，
			// 停完才记抑制会留一个把刚停的服务又拉起的窗口。
			d.noteManualStop(id)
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
	ids := d.topoOrderIDs(d.orderIDs(true))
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
	// 排队期间服务已被删：不记 desired/booting 残留，也不重试。
	if _, found := d.svcByID(id); !found {
		d.markBootDone(id)
		return
	}
	// 自启服务本来就该跑：先把运行意图记下来，再以“非用户操作”拉起，
	// 失败时不再把 desired 清掉。正在拉起的标记（booting）与
	// markBootDone 对称：监督器在拉起/后台重试期间跳过这个服务，
	// 免得 desired 已记、进程还没登记的窗口里把它当崩溃排重启
	// （1.0.159：配置导入后 addedAuto 拉起时 coldStart 早已解除，
	// 冷启动门拦不住，监督与拉起会抢跑、撞端口守卫）。
	// 守护进程重启（非冷启动）重跑开机序列时，被外杀且没开
	// 崩溃守护、或手动停抑制中的自启服务不复活：打开 App
	// 触发守护进程升级重启绝不拉起它们（1.0.191 真机）。
	// 冷启动是新一轮开机周期，照常自启。
	if sv, found := d.svcByID(id); found && len(d.pidsOf(sv)) == 0 {
		d.mu.Lock()
		cold := d.coldStart
		suppressed := d.feat != nil && d.feat.phase[id] == phaseSuppressed
		started := d.feat != nil && d.feat.phase[id] == phaseStarted
		d.mu.Unlock()
		// suppressed 无条件挡：冷启动不恢复 phase，抑制只可能
		// 是本次开机内用户手动停的（开机延迟期间按了停止），
		// 不能被开机序列又拉起来。
		if suppressed || !cold && started && !sv.Restart {
			d.markBootDone(id)
			return
		}
	}
	d.mu.Lock()
	if d.booting == nil {
		d.booting = map[string]bool{}
	}
	d.booting[id] = true
	d.mu.Unlock()
	d.markDesired(id, true)
	if sv, found := d.svcByID(id); found {
		if ok, reason := d.startGate(sv); !ok {
			d.gateBlocked(sv, reason)
			d.bootLogSvc(id, "%s %s", sv.Name, reason)
			d.markBootDone(id)
			return
		}
	}
	msg, err := d.bootStartOnce(id)
	if err == nil {
		if !strings.Contains(msg, "等待") {
			d.bootLogSvc(id, "%s", msg)
		}
		d.markBootDone(id)
		return
	}
	d.bootLogSvc(id, "%s 启动失败: %v", id, err)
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
		d.mu.Lock()
		suppressed := d.feat != nil && d.feat.phase[id] == phaseSuppressed
		want := d.desired[id]
		d.mu.Unlock()
		if suppressed || !want {
			return
		}
		msg, err := d.bootStartOnce(id)
		if err == nil {
			if !strings.Contains(msg, "等待") {
				d.bootLogSvc(id, "%s", msg)
			}
			return
		}
		d.bootLogSvc(id, "%s 启动失败: %v", id, err)
	}
}
