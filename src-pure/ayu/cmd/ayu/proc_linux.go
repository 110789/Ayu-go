//go:build linux

package main

import (
	"bytes"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

// statFields 从 /proc/<pid>/stat 原文里切出 comm 括号后的字段：
// comm 可能含空格或括号，用最后一个 ')' 定位。procStat、pidsInGroup
// 与 resusage.go 的 parseProcStat 共用，别再各写一遍。
func statFields(data []byte) ([]string, bool) {
	s := string(data)
	i := strings.LastIndexByte(s, ')')
	if i < 0 || i+2 >= len(s) {
		return nil, false
	}
	return strings.Fields(s[i+2:]), true
}

func procStat(pid int) (byte, string, bool) {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0, "", false
	}
	f, ok := statFields(data)
	if !ok || len(f) < 20 {
		return 0, "", false
	}
	return f[0][0], f[19], true
}

func procAlive(pid int, start string) bool {
	// 身份未知（start 为空）按未运行处理：进程可能已退出、/proc 瞬间
	// 消失，空串放行会让刚退出的服务被判“在运行”、监督永久失明。
	if start == "" {
		return false
	}
	st, s, ok := procStat(pid)
	if !ok || st == 'Z' || st == 'X' {
		return false
	}
	return s == start
}

func procStartTime(pid int) string {
	_, s, _ := procStat(pid)
	return s
}

// pidsInGroup lists live (non-zombie) processes whose process group is
// pgid, excluding the group leader itself. Used to tell a "started then
// exited" service apart from one that daemonized itself out of the
// supervised group.
func pidsInGroup(pgid int) []int {
	self := os.Getpid()
	var out []int
	for _, pid := range listPIDs() {
		if pid == self || pid == pgid {
			continue
		}
		data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
		if err != nil {
			continue
		}
		f, ok := statFields(data)
		if !ok || len(f) < 3 || f[0][0] == 'Z' {
			continue
		}
		g, err := strconv.Atoi(f[2])
		if err != nil || g != pgid {
			continue
		}
		out = append(out, pid)
	}
	return out
}

func systemBootID() string {
	b, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		// fall back to /proc/stat btime
		if stat, serr := os.ReadFile("/proc/stat"); serr == nil {
			lines := strings.Split(string(stat), "\n")
			for _, line := range lines {
				if strings.HasPrefix(line, "btime ") {
					return strings.TrimSpace(strings.TrimPrefix(line, "btime "))
				}
			}
		}
		return ""
	}
	return strings.TrimSpace(string(b))
}

// systemBootTime reads the system boot time from /proc/stat (btime).
// It returns the zero time when the information is unavailable.
// uptimeTicks 返回系统启动至今的时钟滴答数（/proc/uptime，单调时钟，
// CLK_TCK=100）。读不到返回 0。
func uptimeTicks() int64 {
	b, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return 0
	}
	f := strings.Fields(string(b))
	if len(f) == 0 {
		return 0
	}
	sec, err := strconv.ParseFloat(f[0], 64)
	if err != nil {
		return 0
	}
	return int64(sec * 100)
}

func systemBootTime() time.Time {
	b, err := os.ReadFile("/proc/stat")
	if err != nil {
		return time.Time{}
	}
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "btime ") {
			sec, err := strconv.ParseInt(strings.TrimSpace(strings.TrimPrefix(line, "btime ")), 10, 64)
			if err != nil {
				return time.Time{}
			}
			return time.Unix(sec, 0)
		}
	}
	return time.Time{}
}

func listPIDs() []int {
	f, err := os.Open("/proc")
	if err != nil {
		return nil
	}
	defer f.Close()
	names, err := f.Readdirnames(-1)
	if err != nil {
		return nil
	}
	out := make([]int, 0, len(names))
	for _, name := range names {
		if n, err := strconv.Atoi(name); err == nil {
			out = append(out, n)
		}
	}
	return out
}

// readArgv0 只读 cmdline 的 argv0（到第一个 NUL 为止，最多
// 1024 字节）：包名判定不需要整条命令行，长 cmdline 进程
// 不再全量读进内存。argv0 超过上限的进程不可能是包名进程
// （包名上限 256），返回空。
func readArgv0(pid int) string {
	f, err := os.Open("/proc/" + strconv.Itoa(pid) + "/cmdline")
	if err != nil {
		return ""
	}
	defer f.Close()
	var buf [1024]byte
	n, _ := f.Read(buf[:])
	if n == 0 {
		return ""
	}
	b := buf[:n]
	if i := bytes.IndexByte(b, 0); i >= 0 {
		return string(b[:i])
	}
	if n == len(buf) {
		return ""
	}
	return string(b)
}

// exeMatches reports whether /proc/<pid>/exe is the given executable
// (a trailing " (deleted)" suffix is ignored).
func exeMatches(pid int, own string) bool {
	exe, err := os.Readlink("/proc/" + strconv.Itoa(pid) + "/exe")
	if err != nil {
		return false
	}
	return strings.TrimSuffix(exe, " (deleted)") == own
}

// isDaemonOrBridge 判断进程的 argv 是不是守护进程自身或 IPC 桥：
// 这两者的 cmdline 里含服务标识，必须跳过，免得被 Match 误认。
// 只认守护进程二进制自身（A7-P2-3）：argv[0] 的 basename 须是
// Ayu-go，且首个非选项参数是 daemon/ipc——旧的“argv 任一参数等于
// daemon/ipc 即跳过”会把 `myapp daemon`、`node server.js ipc` 这类
// 无关进程也跳过，scanCmdline 就认不出正在跑的 app 服务，监督器
// 会重复拉起一个副本。
func isDaemonOrBridge(pid int) bool {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
	if err != nil {
		return false
	}
	argv := strings.Split(strings.TrimRight(string(b), "\x00"), "\x00")
	if len(argv) == 0 || filepath.Base(argv[0]) != "Ayu-go" {
		return false
	}
	for i := 1; i < len(argv); i++ {
		switch {
		case argv[i] == "--dir" || argv[i] == "-d":
			// 带值的选项：跳过它的参数值。
			i++
		case strings.HasPrefix(argv[i], "--dir="):
		case strings.HasPrefix(argv[i], "-"):
		case argv[i] == "daemon" || argv[i] == "ipc":
			return true
		default:
			return false
		}
	}
	return false
}

// scanCmdline 按 Match 找进程，但只认“锚定”的命中：Match 首词的
// basename 须等于 argv0 的 basename、或是它的前缀、或等于
// /proc/<pid>/exe 的 basename（或 Match 是以 / 开头的完整路径且
// 作为命令行里的一个词出现），且整条 cmdline 含 Match 全串。
// 只含在某个参数里的通用词（如 sh -c "node …" 里的 node）不再把无关
// 进程认成服务；纯数字 Match（如 "31399"）没有程序名可锚定，不再认，
// 应写成 "sleep 31399" 这类“程序+参数”的形式。Match 短于 3 字符不扫
// （调用方在添加时已拒绝）；命中多个不同 exe 时由调用方告警。
func scanCmdline(match string) []int {
	if len(match) < 3 {
		return nil
	}
	self := os.Getpid()
	own, _ := os.Executable()
	firstWord := strings.Fields(match)
	var first string
	if len(firstWord) > 0 {
		first = firstWord[0]
	}
	if first == "" {
		// 全空格 Match：Fields 为空、first=""，旧的 Contains(x, "")
		// 恒为真会让锚定形同虚设，直接不扫。
		return nil
	}
	firstBase := filepath.Base(first)
	var out []int
	for _, pid := range listPIDs() {
		if pid == self {
			continue
		}
		// 只跳过守护进程自身与 IPC 桥：它们的 exe 与守护进程相同、
		// cmdline 里又含服务标识，会被误认。其他同 exe 进程（如用户
		// 把 Ayu-go 自身登记为被管服务）不再一律跳过。
		if own != "" && exeMatches(pid, own) && isDaemonOrBridge(pid) {
			continue
		}
		b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
		if err != nil || len(b) == 0 {
			continue
		}
		joined := strings.ReplaceAll(string(b), "\x00", " ")
		if !strings.Contains(joined, match) {
			continue
		}
		argv := strings.Split(strings.TrimRight(string(b), "\x00"), "\x00")
		argv0 := ""
		if len(argv) > 0 {
			argv0 = argv[0]
		}
		exe, _ := os.Readlink("/proc/" + strconv.Itoa(pid) + "/exe")
		anchored := filepath.Base(argv0) == firstBase || hasWordBoundaryPrefix(filepath.Base(argv0), firstBase) ||
			filepath.Base(exe) == firstBase ||
			(strings.HasPrefix(match, "/") && containsToken(joined, match))
		if !anchored {
			continue
		}
		if st, _, ok := procStat(pid); ok && st != 'Z' {
			out = append(out, pid)
		}
	}
	return out
}

// scanAppPackage 按包名找安卓应用进程：应用进程的 argv0 就是包名
// （子进程为 包名:后缀）。启动命令（monkey/cmd activity）很快退出，
// 应用存活只能按包名进程判定，不能按启动命令 PID。
func scanAppPackage(pkg string) []int {
	if pkg == "" {
		return nil
	}
	return scanAppPackages([]string{pkg})[pkg]
}

// scanAppPackages 一次 /proc 扫描同时找多个包名的进程：
// featureTick/superviseOnce/report 一轮里多个应用服务共用
// 一份快照，不再每个服务各全扫一遍。pkgs 为空不扫。
// 返回 map 含每个传入包名（无进程时为 nil 切片）。
func scanAppPackages(pkgs []string) map[string][]int {
	out := make(map[string][]int, len(pkgs))
	want := make(map[string]bool, len(pkgs))
	for _, pkg := range pkgs {
		if pkg != "" {
			want[pkg] = true
			if _, ok := out[pkg]; !ok {
				out[pkg] = nil
			}
		}
	}
	if len(want) == 0 {
		return out
	}
	self := os.Getpid()
	for _, pid := range listPIDs() {
		if pid == self {
			continue
		}
		argv0 := readArgv0(pid)
		if argv0 == "" {
			continue
		}
		pkg := argv0
		if !want[pkg] {
			if i := strings.IndexByte(argv0, ':'); i >= 0 {
				pkg = argv0[:i]
			}
		}
		if !want[pkg] {
			continue
		}
		if st, _, ok := procStat(pid); ok && st != 'Z' {
			out[pkg] = append(out[pkg], pid)
		}
	}
	return out
}

// hasWordBoundaryPrefix 判定 base 是否以 first 开头且紧跟词边界：
// 前缀本身相等算命中；前缀后一位是数字/`.`/`-`/`_`也算
// （python → python3.11 是同一程序的不同版本），其余字母算不
// 同程序（node → nodejs 是另一个二进制，不能误认）。
func hasWordBoundaryPrefix(base, first string) bool {
	if base == first {
		return true
	}
	if !strings.HasPrefix(base, first) {
		return false
	}
	next := base[len(first)]
	return next >= '0' && next <= '9' || next == '.' || next == '-' || next == '_'
}

func containsToken(joined, token string) bool {
	for _, f := range strings.Fields(joined) {
		if f == token {
			return true
		}
	}
	return false
}

// scanExes 返回一组 PID 各自的 /proc/<pid>/exe（读不到为空串）。
func scanExes(pids []int) map[int]string {
	exes := make(map[int]string, len(pids))
	for _, pid := range pids {
		if exe, err := os.Readlink("/proc/" + strconv.Itoa(pid) + "/exe"); err == nil {
			exes[pid] = strings.TrimSuffix(exe, " (deleted)")
		}
	}
	return exes
}

// normalizeExePath 解析可执行路径里的符号链接（H2）：/proc/<pid>/exe
// 返回的已是解析后的目标，而配置里可能写着符号链接，两侧必须同样
// 规范化才比得上；解析失败时退回 Clean 后的原路径。
func normalizeExePath(p string) string {
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return resolved
	}
	return filepath.Clean(p)
}

// scanExe 返回 /proc/<pid>/exe 等于给定可执行文件（两侧符号链接
// 规范化，H2）的活进程（非僵尸）。守护进程自身与 IPC 桥豁免（H10，
// 与 scanCmdline 同款规则：exe 是守护进程二进制且 argv[0] 是 Ayu-go）。
func scanExe(exe string) []int {
	own, _ := os.Executable()
	want := normalizeExePath(exe)
	self := os.Getpid()
	var out []int
	for _, pid := range listPIDs() {
		if pid == self {
			continue
		}
		actual, err := os.Readlink("/proc/" + strconv.Itoa(pid) + "/exe")
		if err != nil {
			continue
		}
		if normalizeExePath(strings.TrimSuffix(actual, " (deleted)")) != want {
			continue
		}
		if own != "" && exeMatches(pid, own) && isDaemonOrBridge(pid) {
			continue
		}
		if st, _, ok := procStat(pid); ok && st != 'Z' {
			out = append(out, pid)
		}
	}
	return out
}

// listenPortInodes 返回在给定端口上有 LISTEN socket 的 socket inode：
// 读 /proc/net/tcp 与 /proc/net/tcp6，状态 0A，任何本地地址都算——
// 只绑 LAN 地址的监听者对 loopback 拨号不可见（H7），但它照样占着端口。
// 字段按数据行计：local_address 是第 2 列、state 第 4 列、inode 第 10 列。
func listenPortInodes(port int) map[uint64]bool {
	inodes := map[uint64]bool{}
	for _, path := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n") {
			f := strings.Fields(line)
			if len(f) < 10 || f[3] != "0A" {
				continue
			}
			addr := f[1]
			i := strings.LastIndexByte(addr, ':')
			if i < 0 {
				continue
			}
			p, err := strconv.ParseUint(addr[i+1:], 16, 32)
			if err != nil || int(p) != port {
				continue
			}
			ino, err := strconv.ParseUint(f[9], 10, 64)
			if err != nil {
				continue
			}
			inodes[ino] = true
		}
	}
	return inodes
}

// portHoldersResult 是一次 fd 扫描里某个端口的结果。
type portHoldersResult struct {
	holders   []int // 持有该端口 LISTEN socket 的 PID
	anyListen bool  // /proc/net 是否显示该端口有 LISTEN socket
}

// portHasListener 只读 /proc/net/tcp{,6}，判断给定端口上有没有 LISTEN
// socket。便宜（两次文件读 + 解析），不扫 fd；只绑 LAN 地址的监听者
// 也能看见（H7），是拨号之前更可靠的“有人在监听”检查。
func portHasListener(port int) bool {
	return len(listenPortInodes(port)) > 0
}

// scanPortHolders 一次 fd 扫描同时返回多个端口的持有者：只读一次
// /proc/net/tcp{,6}、只扫一次全系统 fd，结果按端口分发。报告里多个
// 服务要（重）认领时共用这一次扫描，不再一个端口扫一次（2.1.33）。
func scanPortHolders(ports []int) map[int]portHoldersResult {
	want := make(map[int]bool, len(ports))
	for _, p := range ports {
		want[p] = true
	}
	// inode → 端口（只针对请求的端口）。
	ino2port := map[uint64]int{}
	anyListen := map[int]bool{}
	for _, path := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n") {
			f := strings.Fields(line)
			if len(f) < 10 || f[3] != "0A" {
				continue
			}
			addr := f[1]
			i := strings.LastIndexByte(addr, ':')
			if i < 0 {
				continue
			}
			p, err := strconv.ParseUint(addr[i+1:], 16, 32)
			if err != nil || !want[int(p)] {
				continue
			}
			ino, err := strconv.ParseUint(f[9], 10, 64)
			if err != nil {
				continue
			}
			ino2port[ino] = int(p)
			anyListen[int(p)] = true
		}
	}
	out := make(map[int]portHoldersResult, len(ports))
	for _, p := range ports {
		out[p] = portHoldersResult{anyListen: anyListen[p]}
	}
	if len(ino2port) == 0 {
		return out
	}
	// 一次 fd 扫描：每个 fd 只 readlink 一次，命中的 inode 按端口分发。
	// 同一进程可能持有多个请求端口的 socket，不能像单端口版那样见一
	// 个就 break；seen 只做同一端口内的去重。
	seen := map[int]map[int]bool{}
	for _, pid := range listPIDs() {
		fds, err := os.ReadDir("/proc/" + strconv.Itoa(pid) + "/fd")
		if err != nil {
			continue
		}
		for _, fd := range fds {
			target, err := os.Readlink("/proc/" + strconv.Itoa(pid) + "/fd/" + fd.Name())
			if err != nil || !strings.HasPrefix(target, "socket:[") {
				continue
			}
			ino, err := strconv.ParseUint(strings.TrimSuffix(strings.TrimPrefix(target, "socket:["), "]"), 10, 64)
			if err != nil {
				continue
			}
			port, ok := ino2port[ino]
			if !ok {
				continue
			}
			if seen[port] == nil {
				seen[port] = map[int]bool{}
			}
			if !seen[port][pid] {
				seen[port][pid] = true
				r := out[port]
				r.holders = append(r.holders, pid)
				out[port] = r
			}
		}
	}
	return out
}

// listenPortHolders 返回持有给定端口 LISTEN socket 的 PID，以及
// /proc/net 是否显示该端口上有任何 LISTEN socket（即使没有一个持有
// 人的 PID 能归属，例如 /proc/<pid>/fd 读不到）。一次 fd 扫描覆盖
// 全部 inode，免得每端口扫多遍。
func listenPortHolders(port int) (holders []int, anyListen bool) {
	r := scanPortHolders([]int{port})[port]
	return r.holders, r.anyListen
}

// procName 返回进程的短名：argv[0] 的 basename，取不到时退回
// /proc/<pid>/stat 里的 comm。
func procName(pid int) string {
	if b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline"); err == nil && len(b) > 0 {
		argv := strings.Split(strings.TrimRight(string(b), "\x00"), "\x00")
		if len(argv) > 0 && argv[0] != "" {
			return filepath.Base(argv[0])
		}
	}
	if data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat"); err == nil {
		s := string(data)
		if i := strings.IndexByte(s, '('); i >= 0 {
			if j := strings.LastIndexByte(s, ')'); j > i {
				return s[i+1 : j]
			}
		}
	}
	return ""
}

// portHolders 返回所有持有给定端口 LISTEN socket 的 PID（任何本地地址）。
func portHolders(port int) []int {
	holders, _ := listenPortHolders(port)
	return holders
}

// portHeldByOwn 判定给定端口的 LISTEN socket 是否由 own 里的某个 PID
// 持有，并报告 /proc/net 是否显示该端口上有任何 LISTEN socket。
// 端口只在“自己人持有”时才算“为我们而通”（G-P1-2）：别的进程在
// 监听同一端口时，本服务不能被报成已就绪。
func portHeldByOwn(port int, own []int) (heldByOwn, anyListen bool) {
	holders, anyListen := listenPortHolders(port)
	if !anyListen {
		return false, false
	}
	set := map[int]bool{}
	for _, p := range own {
		set[p] = true
	}
	for _, h := range holders {
		if set[h] {
			return true, true
		}
	}
	return false, true
}

// portForeignHolder 返回一个持有给定端口 LISTEN socket、且不在 own
// 里的进程及其名字；没有这种进程时 ok 为 false。
func portForeignHolder(port int, own []int) (pid int, name string, ok bool) {
	holders := portHolders(port)
	set := map[int]bool{}
	for _, p := range own {
		set[p] = true
	}
	for _, h := range holders {
		if !set[h] {
			return h, procName(h), true
		}
	}
	return 0, "", false
}

func procUptime(pid int) time.Duration {
	_, s, ok := procStat(pid)
	if !ok {
		return 0
	}
	ticks, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0
	}
	b, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return 0
	}
	f := strings.Fields(string(b))
	if len(f) == 0 {
		return 0
	}
	up, err := strconv.ParseFloat(f[0], 64)
	if err != nil {
		return 0
	}
	d := up - float64(ticks)/100.0
	if d < 0 {
		d = 0
	}
	return time.Duration(d * float64(time.Second))
}

func killGroup(pid int, sig syscall.Signal) {
	if err := syscall.Kill(-pid, sig); err != nil {
		_ = syscall.Kill(pid, sig)
	}
}

// unixPeerCred is the single SO_PEERCRED lookup shared by the daemon's
// per-connection check and the client's socket-owner check.
func unixPeerCred(c net.Conn) (*syscall.Ucred, error) {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return nil, fmt.Errorf("不是本地管理连接")
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return nil, err
	}
	var cred *syscall.Ucred
	var cerr error
	if err := raw.Control(func(fd uintptr) {
		cred, cerr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil {
		return nil, err
	}
	if cerr != nil {
		return nil, cerr
	}
	if cred == nil {
		return nil, fmt.Errorf("无法读取连接方身份")
	}
	return cred, nil
}

func peerAllowed(c net.Conn) bool {
	cred, err := unixPeerCred(c)
	return err == nil && cred.Uid == uint32(os.Geteuid())
}

// peerRefusedMsg 是守护进程拒绝非所属用户连接时回的文案；ensureDaemon
// 靠它区分“被拒”（应明确报错、不要静默起影子实例）与“连不上”
// （没有守护进程在跑，正常拉起）。
const peerRefusedMsg = "拒绝访问：只允许守护进程所属用户连接"

type winsize struct {
	Row, Col, X, Y uint16
}

func termWidth() int {
	var ws winsize
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, os.Stdout.Fd(), uintptr(syscall.TIOCGWINSZ), uintptr(unsafe.Pointer(&ws)))
	w := int(ws.Col)
	if errno != 0 || w == 0 {
		if n, e := strconv.Atoi(os.Getenv("COLUMNS")); e == nil && n >= 20 {
			w = n
		} else {
			w = 56
		}
	}
	if w < 20 {
		w = 20
	}
	if w > 100 {
		w = 100
	}
	return w
}
