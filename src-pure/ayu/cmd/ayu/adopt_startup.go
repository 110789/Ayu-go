package main

// 启动认领（1.0.157，adoption bug）与 StartCmd 认领。
//
// 背景：守护进程冷启动（重装/换机后首次启动，状态文件不存在）时
// procs/desired 都没恢复，pidsOf 对没有 procs 记录的 program/
// script 服务直接返回 nil（supervisor.go 的 fallthrough 只扫
// kind=="app"），adoptDetached 又只在有 procs 记录时才跑、且对
// 无 Match 的 StartCmd 服务明确不认领（H4）。于是监督器把已在
// 运行的自启服务当成死了：反复重拉，撞上端口守卫（Ayu 8080）
// 就无限报错；脚本拉起的真身（AdGuard/run.sh，脚本退后真身已
// 守护化）则被当成“启动后退出（退出码 0）”，重试 3 次后放弃。
//
// 修复分两处（都只进 discovered 缓存，不登记 procs/children——
// 认领的进程不是守护进程拉起的子进程，不能按直系子进程杀组/等
// 待 reap）：
//  1. adoptRunningAtStartup：runDaemon 在 mainLoop/bootSequence
//     启动之前跑一次，对每个自启服务按 Match→端口→Exe→脚本→
//     StartCmd 的优先级扫已在运行的实例，找到就认领并记
//     desired=true；bootSequence 的 startSvc 随后会看到
//     “已在运行”而不重复拉起。
//  2. adoptDetached 的 StartCmd 分支：从启动命令里抠出脚本路径，
//     按脚本路径 + 脚本同目录认领脚本拉起的真身（仍受 H1 的
//     started-after 过滤，免得认进别人的进程）。

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// splitShellWords 按 shell 词法切分命令：单引号内原样、双引号内
// 只认 \" 与 \\ 转义、引号外 \x 转义。StartCmd 是交给 sh -c 的
// 字符串，路径里可能含空格/中文，不能直接用 strings.Fields。
func splitShellWords(s string) []string {
	var words []string
	var cur strings.Builder
	inSingle, inDouble, escaped := false, false, false
	flush := func() {
		if cur.Len() > 0 {
			words = append(words, cur.String())
			cur.Reset()
		}
	}
	for _, r := range s {
		switch {
		case escaped:
			cur.WriteRune(r)
			escaped = false
		case r == '\\' && !inSingle:
			escaped = true
		case r == '\'' && !inDouble:
			inSingle = !inSingle
		case r == '"' && !inSingle:
			inDouble = !inDouble
		case (r == ' ' || r == '\t' || r == '\n' || r == ';' || r == '|' || r == '&') && !inSingle && !inDouble:
			flush()
		default:
			cur.WriteRune(r)
		}
	}
	flush()
	return words
}

// startCmdScriptPath 从 StartCmd 里抠出脚本路径：跳过解释器
// （sh/bash/dash 及其路径）与选项（-c 等），返回首个以 .sh
// 结尾的词。抠不出时返回 ""（例如直接调二进制的启动命令）。
func startCmdScriptPath(cmd string) string {
	for _, w := range splitShellWords(cmd) {
		base := filepath.Base(w)
		if base == "sh" || base == "bash" || base == "dash" || base == "zsh" {
			continue
		}
		if strings.HasPrefix(w, "-") {
			continue
		}
		if strings.EqualFold(filepath.Ext(w), ".sh") {
			return w
		}
	}
	return ""
}

// scanExeInDir 返回 /proc/<pid>/exe 落在 dir 里的活进程：脚本拉起
// 的真身常与脚本同目录。跳过守护进程自身/IPC 桥与僵尸进程。
func scanExeInDir(dir string) []int {
	if dir == "" {
		return nil
	}
	dir = filepath.Clean(dir)
	self := os.Getpid()
	own, _ := os.Executable()
	var out []int
	for _, pid := range listPIDs() {
		if pid == self {
			continue
		}
		exe, err := os.Readlink("/proc/" + strconv.Itoa(pid) + "/exe")
		if err != nil {
			continue
		}
		exe = strings.TrimSuffix(exe, " (deleted)")
		if filepath.Dir(exe) != dir {
			continue
		}
		if own != "" && exe == own && isDaemonOrBridge(pid) {
			continue
		}
		if st, _, ok := procStat(pid); !ok || st == 'Z' {
			continue
		}
		out = append(out, pid)
	}
	return out
}

// scanPortInstance 返回持有服务端口的活进程。Exe 已知时只认跑该
// Exe 的持有人——端口被别人占了不认领，留给端口守卫报错；没有
// Exe 可比对的 StartCmd/脚本服务，声明的端口本身就是身份。
func (d *Daemon) scanPortInstance(s Service) []int {
	holders := portHolders(s.Port)
	if len(holders) == 0 {
		return nil
	}
	self := os.Getpid()
	own, _ := os.Executable()
	var alive []int
	for _, pid := range holders {
		if pid == self {
			continue
		}
		if st, _, ok := procStat(pid); !ok || st == 'Z' {
			continue
		}
		if own != "" && exeMatches(pid, own) && isDaemonOrBridge(pid) {
			continue
		}
		alive = append(alive, pid)
	}
	if len(alive) == 0 {
		return nil
	}
	if s.Kind == "program" && s.Exe != "" && !strings.EqualFold(filepath.Ext(s.Exe), ".sh") {
		want := normalizeExePath(s.Exe)
		var matched []int
		for _, pid := range alive {
			if exe, err := os.Readlink("/proc/" + strconv.Itoa(pid) + "/exe"); err == nil {
				if normalizeExePath(strings.TrimSuffix(exe, " (deleted)")) == want {
					matched = append(matched, pid)
				}
			}
		}
		return matched
	}
	return alive
}

// scanStartCmdInstance 按 StartCmd 找已在运行的实例：先扫脚本本身
// 是否还在跑，再扫脚本同目录下的可执行文件（脚本退后真身常与脚本
// 同目录、已守护化）。
func (d *Daemon) scanStartCmdInstance(s Service) []int {
	script := startCmdScriptPath(s.StartCmd)
	if script == "" {
		return nil
	}
	if !filepath.IsAbs(script) && s.Dir != "" {
		script = filepath.Join(s.Dir, script)
	}
	found := scanCmdline(script)
	found = append(found, scanExeInDir(filepath.Dir(script))...)
	return dedupPIDs(found)
}

func dedupPIDs(pids []int) []int {
	seen := map[int]bool{}
	out := make([]int, 0, len(pids))
	for _, pid := range pids {
		if !seen[pid] {
			seen[pid] = true
			out = append(out, pid)
		}
	}
	return out
}

// scanStartupInstance 按特征优先级找一个服务已在运行的实例（启动
// 认领用，不带 started-after 过滤——冷启动时没有可比的 procs
// 记录，认领的就是启动前已在跑的进程）：
//  1. Match → scanCmdline；
//  2. Port → 端口持有人（Exe 已知时只认该 Exe）；
//  3. program 非 .sh Exe → scanExeAdopt；
//  4. script / program+.sh → scanCmdline（脚本路径）；
//  5. StartCmd → 脚本本身 + 脚本同目录可执行文件。
//
// 返回首个非空结果。
func (d *Daemon) scanStartupInstance(s Service) []int {
	if s.Match != "" {
		if found := scanCmdline(s.Match); len(found) > 0 {
			return found
		}
	}
	if s.Port > 0 {
		if found := d.scanPortInstance(s); len(found) > 0 {
			return found
		}
	}
	if s.Kind == "program" && s.Exe != "" && !strings.EqualFold(filepath.Ext(s.Exe), ".sh") {
		if found := d.scanExeAdopt(s); len(found) > 0 {
			return found
		}
	}
	if s.Kind == "script" || (s.Kind == "program" && strings.EqualFold(filepath.Ext(s.Exe), ".sh")) {
		script := s.Exe
		if s.Kind == "script" && !filepath.IsAbs(script) {
			script = filepath.Join(s.Dir, script)
		}
		if found := scanCmdline(script); len(found) > 0 {
			return found
		}
	}
	if s.StartCmd != "" {
		if found := d.scanStartCmdInstance(s); len(found) > 0 {
			return found
		}
	}
	return nil
}

// startupScanDesc 返回启动认领这次扫描的特征描述，供告警/日志点名。
func (d *Daemon) startupScanDesc(s Service) string {
	if s.Match != "" {
		return "Match " + strconv.Quote(s.Match)
	}
	if s.Port > 0 {
		return "端口 " + strconv.Itoa(s.Port)
	}
	if s.StartCmd != "" {
		if script := startCmdScriptPath(s.StartCmd); script != "" {
			return "启动命令脚本 " + script
		}
		return "启动命令"
	}
	return d.adoptScanDesc(s)
}

// adoptRunningAtStartup 是守护进程启动时的认领步骤（1.0.157）：
// 冷启动时 procs/desired 都没恢复，监督器认不出已在运行的自启
// 服务，会把它当死掉、反复重拉，撞上端口守卫后无限报错。必须在
// mainLoop/bootSequence 启动之前跑：对每个自启服务，先扫已在
// 运行的实例，找到就认领（只进 discovered 缓存）并记
// desired=true；bootSequence 的 startSvc 随后会看到“已在运行”
// 而不重复拉起，监督器也不再把它当崩溃。已被 pidsOf 认出的服务
// （热启动恢复了 procs 记录）直接跳过。
func (d *Daemon) adoptRunningAtStartup() {
	for _, id := range d.orderIDs(true) {
		s, found := d.svcByID(id)
		if !found {
			continue
		}
		if len(d.pidsOf(s)) > 0 {
			continue
		}
		foundPIDs := d.scanStartupInstance(s)
		if len(foundPIDs) == 0 {
			continue
		}
		adopted := d.verifyAndCacheFound(s, foundPIDs, d.startupScanDesc(s))
		if len(adopted) == 0 {
			continue
		}
		if ok, _ := d.startGate(s); !ok {
			// 条件未满足不接管为期望运行：记条件托管交
			// featureTick 自动停，不 markDesired 被监督复活。
			f := d.features()
			d.mu.Lock()
			if f.phase[s.ID] != phaseSuppressed {
				f.phase[s.ID] = phaseStarted
			}
			d.mu.Unlock()
			continue
		}
		d.mu.Lock()
		suppressed := d.feat != nil && d.feat.phase[s.ID] == phaseSuppressed
		d.mu.Unlock()
		if suppressed {
			continue
		}
		d.markDesired(s.ID, true)
	}
}
