package main

import (
	"fmt"
	"os"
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
			if !filepath.IsAbs(script) && s.Dir != "" {
				script = filepath.Join(s.Dir, script)
			}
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
