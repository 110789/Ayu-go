//go:build linux

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"ayu/internal/store"
)

// audit_129_test.go — audit #9（1.0.129）的回归测试。每一项先写测试、
// 再修实现；测试名里的编号对应报告 §2/§3/§5/§9。

func pidAlive129(t *testing.T, pid int) bool {
	t.Helper()
	// 与守护进程同款判定（procAlive）：kill(pid, 0) 对僵尸也成功，
	// 刚被信号杀死的进程在 init 回收前会短暂以僵尸形态存在，
	// 那时应判已死，否则停成功的断言会抖动。
	st, _, ok := procStat(pid)
	return ok && st != 'Z' && st != 'X'
}

func cmdlineOfPid(t *testing.T, pid int) string {
	t.Helper()
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
	if err != nil {
		t.Fatalf("读 cmdline %d: %v", pid, err)
	}
	return strings.ReplaceAll(string(b), "\x00", " ")
}

func freePort129(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func captureStdout129(t *testing.T, fn func() int) (string, int) {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	code := fn()
	_ = w.Close()
	os.Stdout = old
	out, _ := io.ReadAll(r)
	return string(out), code
}

// detachHelperSrc 是一个会自我守护化的小程序：父进程拉起一个 setsid
// 的自身副本（"child" + tag）后 1.5 秒退出，子进程继续睡 300 秒。
// 它是 program/scanExe 认领测试用的——sleep 这类现成命令不会脱离。
const detachHelperSrc = `package main

import (
	"os"
	"os/exec"
	"syscall"
	"time"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "child" {
		time.Sleep(300 * time.Second)
		return
	}
	tag := ""
	if len(os.Args) > 1 {
		tag = os.Args[1]
	}
	cmd := exec.Command(os.Args[0], append([]string{"child"}, tag)...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		os.Exit(1)
	}
	time.Sleep(1500 * time.Millisecond)
}
`

func buildDetachHelper(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	src := filepath.Join(dir, "main.go")
	if err := os.WriteFile(src, []byte(detachHelperSrc), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "detachhelper")
	goBin, err := exec.LookPath("go")
	if err != nil {
		goBin = filepath.Join(os.Getenv("HOME"), "workspace", ".toolchain", "go", "bin", "go")
	}
	cmd := exec.Command(goBin, "build", "-o", bin, src)
	cmd.Env = append(os.Environ(), "GOTOOLCHAIN=local", "GO111MODULE=off", "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("编译 detach helper 失败: %v\n%s", err, out)
	}
	return bin
}

func pidsByExe(t *testing.T, exe string) []int {
	t.Helper()
	var out []int
	for _, pid := range listPIDs() {
		if actual, err := os.Readlink("/proc/" + strconv.Itoa(pid) + "/exe"); err == nil {
			if strings.TrimSuffix(actual, " (deleted)") == exe {
				out = append(out, pid)
			}
		}
	}
	return out
}

func killPIDs(t *testing.T, pids ...int) {
	t.Helper()
	for _, pid := range pids {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
}

// ---------------------------------------------------------------- G-P1-1

// multiProcService 是 StartCmd 多进程服务：shell 拉起一个活着的子进程
// （sleep）后自己还在跑；守护进程重启后必须还能停掉它。
func multiProcService() Service {
	return Service{ID: "multi", Name: "多进程", Kind: "program", StartCmd: "sleep 300 & wait", Restart: true, Log: false}
}

func startMultiProc(t *testing.T, d *Daemon) (sh, child int) {
	t.Helper()
	s := multiProcService()
	if r := d.cmdAddProgram(Request{Data: mustJSON(t, s)}); !r.OK {
		t.Fatal(r.Msg)
	}
	if _, err := lockedStart(d, s.ID); err != nil {
		t.Fatalf("启动失败: %v", err)
	}
	pids := d.pidsOf(s)
	if len(pids) != 1 {
		t.Fatalf("应有 1 个直系进程，得到 %v", pids)
	}
	sh = pids[0]
	waitFor(t, "子进程出现", 3*time.Second, func() bool { return len(pidsInGroup(sh)) > 0 })
	child = pidsInGroup(sh)[0]
	t.Cleanup(func() { killPIDs(t, sh, child) })
	return sh, child
}

func TestG129P1_1_RestartThenStopMultiProcService(t *testing.T) {
	d1 := logsTestDaemon(t)
	_, child := startMultiProc(t, d1)
	s := multiProcService()
	// 模拟守护进程重启：新实例只从 state.json 恢复 procs。
	d2, err := newDaemon(d1.paths)
	if err != nil {
		t.Fatal(err)
	}
	defer d2.closeManagerLog()
	if got := d2.pidsOf(s); len(got) != 1 {
		t.Fatalf("重启后应认出直系进程: %v", got)
	}
	if _, err := lockedStop(d2, s.ID); err != nil {
		t.Fatalf("重启后停多进程服务失败: %v", err)
	}
	if len(d2.pidsOf(s)) != 0 {
		t.Fatal("停后仍有进程")
	}
	if pidAlive129(t, child) {
		t.Fatalf("子进程 %d 没被组杀掉", child)
	}
}

func TestG129P1_1_RestartThenDeleteMultiProcService(t *testing.T) {
	d1 := logsTestDaemon(t)
	_, child := startMultiProc(t, d1)
	s := multiProcService()
	d2, err := newDaemon(d1.paths)
	if err != nil {
		t.Fatal(err)
	}
	defer d2.closeManagerLog()
	if r := d2.cmdDelService(s.ID); !r.OK {
		t.Fatalf("重启后删多进程服务失败: %s", r.Msg)
	}
	if _, found := d2.svcByID(s.ID); found {
		t.Fatal("服务还在配置里")
	}
	if pidAlive129(t, child) {
		t.Fatalf("子进程 %d 没被组杀掉", child)
	}
}

// ---------------------------------------------------------------- G-P1-2

func TestG129P1_2_PortHolderAttribution(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	holders := portHolders(port)
	if len(holders) == 0 {
		t.Fatal("portHolders 没认出本进程的监听 socket")
	}
	if holders[0] != os.Getpid() {
		t.Fatalf("持有人应是本进程 %d，得到 %d", os.Getpid(), holders[0])
	}
	if procName(holders[0]) == "" {
		t.Fatal("持有人名字为空")
	}
	if len(portHolders(freePort129(t))) != 0 {
		t.Fatal("空闲端口不应有持有人")
	}
}

func TestG129P1_2_StartRefusedWhenPortHeldByOther(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	sleepBin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("系统里没有 sleep 命令")
	}
	d := logsTestDaemon(t)
	s := Service{ID: "porty", Name: "占端口", Kind: "program", Exe: sleepBin, Args: []string{"300"}, Port: port, Restart: true, Log: false}
	if r := d.cmdAddProgram(Request{Data: mustJSON(t, s)}); !r.OK {
		t.Fatal(r.Msg)
	}
	_, err = lockedStart(d, s.ID)
	if err == nil {
		t.Fatal("端口被别的进程占着还报启动成功")
	}
	if !strings.Contains(err.Error(), "已被其他进程占用") {
		t.Fatalf("应报端口被占，得到: %v", err)
	}
	if !strings.Contains(err.Error(), strconv.Itoa(os.Getpid())) {
		t.Fatalf("报错应点名持有人 PID %d，得到: %v", os.Getpid(), err)
	}
	if len(d.pidsOf(s)) != 0 {
		t.Fatal("被拒后不应拉起新进程")
	}
}

func TestG129P1_2_ReportPortUpNotMisreported(t *testing.T) {
	sleepBin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("系统里没有 sleep 命令")
	}
	d := logsTestDaemon(t)
	port := freePort129(t)
	s := Service{ID: "porty", Name: "占端口", Kind: "program", Exe: sleepBin, Args: []string{"300"}, Port: port, Restart: true, Log: false}
	if r := d.cmdAddProgram(Request{Data: mustJSON(t, s)}); !r.OK {
		t.Fatal(r.Msg)
	}
	if _, err := lockedStart(d, s.ID); err != nil {
		t.Fatalf("启动失败: %v", err)
	}
	t.Cleanup(func() { _, _ = lockedStop(d, s.ID) })
	// 别的进程后来占了这个端口：报告里 PortUp 必须是 false，不能只看通不通。
	ln, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	rep := d.report()
	var st *SvcStatus
	for i := range rep.Services {
		if rep.Services[i].ID == s.ID {
			st = &rep.Services[i]
		}
	}
	if st == nil {
		t.Fatal("报告里没有该服务")
	}
	if !st.Running {
		t.Fatal("服务应显示在运行")
	}
	if st.PortUp {
		t.Fatal("端口被别的进程占着，PortUp 不应为 true")
	}
}

func TestG129P1_2_ReportPortUpTrueForOwnListener(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("系统里没有 python3")
	}
	_ = python
	d := logsTestDaemon(t)
	port := freePort129(t)
	s := Service{ID: "web", Name: "自带端口", Kind: "program", StartCmd: fmt.Sprintf("python3 -m http.server %d --bind 127.0.0.1", port), Port: port, Restart: true, Log: false}
	if r := d.cmdAddProgram(Request{Data: mustJSON(t, s)}); !r.OK {
		t.Fatal(r.Msg)
	}
	msg, err := lockedStart(d, s.ID)
	if err != nil {
		t.Fatalf("启动失败: %v", err)
	}
	if !strings.Contains(msg, "已启动") && !strings.Contains(msg, "暂未就绪") {
		t.Fatalf("应报已启动/暂未就绪，得到 %q", msg)
	}
	t.Cleanup(func() { _, _ = lockedStop(d, s.ID) })
	waitFor(t, "PortUp 为真", 5*time.Second, func() bool {
		for _, st := range d.report().Services {
			if st.ID == s.ID {
				return st.PortUp
			}
		}
		return false
	})
}

func TestG129P1_2_StartFailsWhenPortStolenDuringWait(t *testing.T) {
	sleepBin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("系统里没有 sleep 命令")
	}
	d := logsTestDaemon(t)
	port := freePort129(t)
	s := Service{ID: "porty", Name: "占端口", Kind: "program", Exe: sleepBin, Args: []string{"300"}, Port: port, Restart: true, Log: false}
	if r := d.cmdAddProgram(Request{Data: mustJSON(t, s)}); !r.OK {
		t.Fatal(r.Msg)
	}
	// 启动进行中（waitReady 约等 2 秒）时别的进程抢走端口：启动必须失败并点名。
	go func() {
		time.Sleep(600 * time.Millisecond)
		ln, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port))
		if err != nil {
			return
		}
		defer ln.Close()
		time.Sleep(5 * time.Second)
	}()
	_, err = lockedStart(d, s.ID)
	if err == nil {
		t.Fatal("端口在启动中被抢走还报成功")
	}
	if !strings.Contains(err.Error(), "已被其他进程占用") {
		t.Fatalf("应报端口被占，得到: %v", err)
	}
	t.Cleanup(func() { _, _ = lockedStop(d, s.ID) })
}

func TestG129P1_2_GuardDoesNotBlockOwnPort(t *testing.T) {
	sleepBin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("系统里没有 sleep 命令")
	}
	d := logsTestDaemon(t)
	port := freePort129(t)
	s := Service{ID: "porty", Name: "占端口", Kind: "program", Exe: sleepBin, Args: []string{"300"}, Port: port, Restart: true, Log: false}
	if r := d.cmdAddProgram(Request{Data: mustJSON(t, s)}); !r.OK {
		t.Fatal(r.Msg)
	}
	if _, err := lockedStart(d, s.ID); err != nil {
		t.Fatalf("启动失败: %v", err)
	}
	t.Cleanup(func() { _, _ = lockedStop(d, s.ID) })
	// 已在运行：应走“已在运行”早返回，端口守卫绝不能拦自己的端口。
	msg, err := lockedStart(d, s.ID)
	if err != nil || !strings.Contains(msg, "已在运行") {
		t.Fatalf("重复启动应报已在运行: %q %v", msg, err)
	}
	// 停了再起：端口已空闲，守卫同样不能拦。
	if _, err := lockedStop(d, s.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := lockedStart(d, s.ID); err != nil {
		t.Fatalf("停后重起失败: %v", err)
	}
}

// ---------------------------------------------------------------- G-P2-1

func TestG129P2_1_StorageSetOnMinimalHandwrittenConfig(t *testing.T) {
	d := logsTestDaemon(t)
	// 手写极简配置：省略 services/tasks 键，读入后是 nil 切片。
	path := d.paths.ConfigFile()
	if err := store.WriteJSON(path, json.RawMessage(`{"check_sec":60}`)); err != nil {
		t.Fatal(err)
	}
	if r := d.dispatch(Request{Cmd: "reload"}); !r.OK {
		t.Fatalf("reload 失败: %s", r.Msg)
	}
	// snapshot() 经 cloneConfig 归一化（nil 变空切片），直接读 d.cfg 验 nil。
	d.mu.Lock()
	nilServices := d.cfg.Services == nil
	nilTasks := d.cfg.Tasks == nil
	d.mu.Unlock()
	if !nilServices || !nilTasks {
		t.Fatal("极简配置读入后 services/tasks 应为 nil")
	}
	target := filepath.Join(t.TempDir(), "storage")
	r := d.dispatch(Request{Cmd: "storage.set", Args: []string{target}})
	if !r.OK {
		t.Fatalf("storage set 被误拒: %s", r.Msg)
	}
	if strings.Contains(r.Msg, "被改动") {
		t.Fatalf("不应报“被改动”: %s", r.Msg)
	}
	if d.snapshot().StorageDir != target {
		t.Fatalf("存储目录未切过去: %+v", d.snapshot())
	}
}

// ---------------------------------------------------------------- G-P2-2

func TestG129P2_2_MutationRefusedWhenLocatorDeleted(t *testing.T) {
	d := logsTestDaemon(t)
	target := filepath.Join(t.TempDir(), "storage")
	logsRPC(t, d, "storage.set", target)
	locPath := d.paths.StorageLocatorFile()
	if _, err := os.Stat(locPath); err != nil {
		t.Fatalf("定位文件应在 %s: %v", locPath, err)
	}
	// 运行中删掉定位文件：此后任何改动都必须被拒绝，绝不能悄悄分叉到默认路径。
	if err := os.Remove(locPath); err != nil {
		t.Fatal(err)
	}
	defaultCfg := filepath.Join(d.paths.ConfDir(), "ayu.json")
	beforeCfg, _ := os.ReadFile(defaultCfg)
	beforeCustom, err := os.ReadFile(filepath.Join(target, "配置", "ayu.json"))
	if err != nil {
		t.Fatal(err)
	}
	err = d.mutate(func(c *Config) error { c.CheckSec = 99; return nil })
	if err == nil {
		t.Fatal("定位丢失后改动应被拒绝")
	}
	if d.snapshot().CheckSec == 99 {
		t.Fatal("被拒的改动进了内存")
	}
	afterCfg, _ := os.ReadFile(defaultCfg)
	if string(afterCfg) != string(beforeCfg) {
		t.Fatal("默认路径的配置被改动了（分叉）")
	}
	afterCustom, _ := os.ReadFile(filepath.Join(target, "配置", "ayu.json"))
	if string(afterCustom) != string(beforeCustom) {
		t.Fatal("自定义目录的配置被改动了")
	}
	// saveState 同样拒绝：默认路径不应出现状态文件，已有的也不应被改。
	defaultState := filepath.Join(d.paths.RunDir(), "state.json")
	beforeState, _ := os.ReadFile(defaultState)
	customState := filepath.Join(target, "运行状态", "state.json")
	beforeCustomState, _ := os.ReadFile(customState)
	d.saveState()
	afterState, _ := os.ReadFile(defaultState)
	if string(afterState) != string(beforeState) {
		t.Fatal("默认路径的状态被写了（分叉）")
	}
	afterCustomState, _ := os.ReadFile(customState)
	if string(afterCustomState) != string(beforeCustomState) {
		t.Fatal("自定义目录的状态被改了")
	}
}

// ---------------------------------------------------------------- G-P2-3/4

func exitService(id, kind, exe string, args []string) Service {
	return Service{ID: id, Name: id, Kind: kind, Exe: exe, Args: args, Restart: false, Log: false}
}

func TestG129P2_34_ExitsPersistAcrossRestartAndAppHasLastExit(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("系统里没有 sh")
	}
	d := logsTestDaemon(t)
	// program 服务：直接退出，退出原因记进 exits。
	prog := exitService("quitter", "program", sh, []string{"-c", "exit 3"})
	if r := d.cmdAddProgram(Request{Data: mustJSON(t, prog)}); !r.OK {
		t.Fatal(r.Msg)
	}
	// app 服务：脚本退出，LastExit 也要显示（G-P2-3 的 kind 守卫去掉后）。
	script := filepath.Join(t.TempDir(), "app-exit.sh")
	if err := os.WriteFile(script, []byte("#!"+sh+"\nexit 3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	app := exitService("appquitter", "app", script, nil)
	if r := d.cmdAddProgram(Request{Data: mustJSON(t, app)}); !r.OK {
		t.Fatal(r.Msg)
	}
	_, _ = lockedStart(d, prog.ID) // 启动后退出是预期的，只记 exits
	_, _ = lockedStart(d, app.ID)
	waitFor(t, "退出原因记下来", 5*time.Second, func() bool {
		d.mu.Lock()
		defer d.mu.Unlock()
		return d.exits[prog.ID] != "" && d.exits[app.ID] != ""
	})
	lastExitOf := func(rep Report, id string) string {
		for _, st := range rep.Services {
			if st.ID == id {
				return st.LastExit
			}
		}
		return ""
	}
	if got := lastExitOf(d.report(), app.ID); got == "" {
		t.Fatal("app 服务没有 LastExit")
	}
	if got := lastExitOf(d.report(), prog.ID); got == "" {
		t.Fatal("program 服务没有 LastExit")
	}
	d.saveState()
	// 模拟守护进程重启：exits 必须从 state.json 恢复回来。
	d2, err := newDaemon(d.paths)
	if err != nil {
		t.Fatal(err)
	}
	defer d2.closeManagerLog()
	if got := lastExitOf(d2.report(), prog.ID); got == "" {
		t.Fatal("重启后 program 服务的 LastExit 丢了")
	}
	if got := lastExitOf(d2.report(), app.ID); got == "" {
		t.Fatal("重启后 app 服务的 LastExit 丢了")
	}
}

func TestG129P2_5_DeleteReaddAutoServiceStillHonorsStartDelay(t *testing.T) {
	sleepBin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("系统里没有 sleep 命令")
	}
	d := logsTestDaemon(t)
	d.mu.Lock()
	d.coldStart = true // 开机序列还在跑
	d.mu.Unlock()
	s := Service{ID: "delayed", Name: "延迟", Kind: "program", Exe: sleepBin, Args: []string{"300"}, Auto: true, Restart: true, StartDelaySec: 600, Log: false}
	if r := d.cmdAddProgram(Request{Data: mustJSON(t, s)}); !r.OK {
		t.Fatal(r.Msg)
	}
	t.Cleanup(func() { _, _ = lockedStop(d, s.ID) })
	// 模拟“开机序列已处理过它”：bootDone 已记、运行意图已记。
	d.markBootDone(s.ID)
	d.markDesired(s.ID, true)
	// 开机序列进行中删了重加同 ID 服务。
	if r := d.cmdDelService(s.ID); !r.OK {
		t.Fatalf("删除失败: %s", r.Msg)
	}
	if r := d.cmdAddProgram(Request{Data: mustJSON(t, s)}); !r.OK {
		t.Fatal(r.Msg)
	}
	// 重加的 Auto 服务仍有开机意图（reload 的 addedAuto 路径会这样记），
	// 但必须等开机序列结束 + 延迟门，不能被监督器立即拉起。
	d.markDesired(s.ID, true)
	d.superviseOnce()
	// tryRestart 的首次退避是 1 秒：等 2.5 秒，服务仍不应被拉起。
	time.Sleep(2500 * time.Millisecond)
	if p := d.pidsOf(s); len(p) != 0 {
		t.Fatalf("开机延迟被绕过，服务已被拉起: %v", p)
	}
}

// ---------------------------------------------------------------- G-P2-7

func TestG129P2_7_QuitAgainstRootDaemonHintsAtRoot(t *testing.T) {
	p := Paths{Root: t.TempDir()}
	ln, err := net.Listen("unix", p.Sock())
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_ = json.NewDecoder(c).Decode(&Request{})
				_ = json.NewEncoder(c).Encode(Response{Msg: peerRefusedMsg})
			}(conn)
		}
	}()
	out, code := captureStdout129(t, func() int { return runCLI(p, []string{"quit"}) })
	if code != 0 {
		t.Fatalf("quit 应返回 0，得到 %d: %q", code, out)
	}
	if strings.Contains(out, "守护进程没在运行") {
		t.Fatalf("应报 root 提示而非“没在运行”: %q", out)
	}
	if !strings.Contains(out, "AYU_AUTO_ELEVATE=1") || !strings.Contains(out, "root") {
		t.Fatalf("缺少 root 提示: %q", out)
	}
}

func TestG129P2_7_QuitWithoutDaemonStillSaysNotRunning(t *testing.T) {
	p := Paths{Root: t.TempDir()}
	out, code := captureStdout129(t, func() int { return runCLI(p, []string{"quit"}) })
	if code != 0 || !strings.Contains(out, "守护进程没在运行") {
		t.Fatalf("code=%d out=%q", code, out)
	}
}

// ---------------------------------------------------------------- 认领

func TestG129Adopt_ProgramDetachedChild(t *testing.T) {
	helper := buildDetachHelper(t)
	d := logsTestDaemon(t)
	s := Service{ID: "det", Name: "脱离", Kind: "program", Exe: helper, Args: []string{"A"}, Restart: true, Log: false}
	if r := d.cmdAddProgram(Request{Data: mustJSON(t, s)}); !r.OK {
		t.Fatal(r.Msg)
	}
	msg, err := lockedStart(d, s.ID)
	if err != nil {
		t.Fatalf("启动失败: %v", err)
	}
	if !strings.Contains(msg, "已启动") {
		t.Fatalf("应报已启动，得到 %q", msg)
	}
	var child int
	waitFor(t, "脱离子进程被认领", 5*time.Second, func() bool {
		p := d.pidsOf(s)
		if len(p) == 1 {
			child = p[0]
			return true
		}
		return false
	})
	t.Cleanup(func() { killPIDs(t, child) })
	if !strings.Contains(cmdlineOfPid(t, child), "child A") {
		t.Fatalf("认领到的进程 cmdline 不对: %q", cmdlineOfPid(t, child))
	}
	if _, err := lockedStop(d, s.ID); err != nil {
		t.Fatalf("停止失败: %v", err)
	}
	if pidAlive129(t, child) {
		t.Fatalf("认领到的子进程 %d 没停掉", child)
	}
}

func TestG129Adopt_TwoServicesSharingExeDoNotCross(t *testing.T) {
	helper := buildDetachHelper(t)
	d := logsTestDaemon(t)
	mk := func(id, tag string) Service {
		return Service{ID: id, Name: id, Kind: "program", Exe: helper, Args: []string{tag}, Restart: true, Log: false}
	}
	sa, sb := mk("svc-a", "tag-alpha"), mk("svc-b", "tag-beta")
	for _, s := range []Service{sa, sb} {
		if r := d.cmdAddProgram(Request{Data: mustJSON(t, s)}); !r.OK {
			t.Fatal(r.Msg)
		}
	}
	if _, err := lockedStart(d, sa.ID); err != nil {
		t.Fatalf("启动 A 失败: %v", err)
	}
	if _, err := lockedStart(d, sb.ID); err != nil {
		t.Fatalf("启动 B 失败: %v", err)
	}
	var childA, childB int
	waitFor(t, "A、B 各自认领", 5*time.Second, func() bool {
		pa, pb := d.pidsOf(sa), d.pidsOf(sb)
		if len(pa) == 1 && len(pb) == 1 {
			childA, childB = pa[0], pb[0]
			return true
		}
		return false
	})
	if childA == childB {
		t.Fatalf("A、B 认领到同一个进程 %d", childA)
	}
	t.Cleanup(func() { killPIDs(t, childA, childB) })
	if !strings.Contains(cmdlineOfPid(t, childA), "child tag-alpha") || !strings.Contains(cmdlineOfPid(t, childB), "child tag-beta") {
		t.Fatal("认领串台：A/B 的 cmdline 对不上各自的 tag")
	}
	// 停 A 绝不能杀 B。
	if _, err := lockedStop(d, sa.ID); err != nil {
		t.Fatalf("停 A 失败: %v", err)
	}
	if pidAlive129(t, childA) {
		t.Fatalf("A 的进程 %d 没停掉", childA)
	}
	if !pidAlive129(t, childB) {
		t.Fatalf("停 A 杀掉了 B 的进程 %d（串台）", childB)
	}
	if p := d.pidsOf(sb); len(p) != 1 || p[0] != childB {
		t.Fatalf("停 A 后 B 应仍在运行: %v", p)
	}
}

func TestG129Adopt_SharedExeWithoutArgsNotAdopted(t *testing.T) {
	helper := buildDetachHelper(t)
	d := logsTestDaemon(t)
	mk := func(id string) Service {
		return Service{ID: id, Name: id, Kind: "program", Exe: helper, Restart: true, Log: false}
	}
	sa, sb := mk("svc-a"), mk("svc-b")
	for _, s := range []Service{sa, sb} {
		if r := d.cmdAddProgram(Request{Data: mustJSON(t, s)}); !r.OK {
			t.Fatal(r.Msg)
		}
	}
	// 两个服务共用一个 Exe 且都没有区分参数：谁都不许认领。
	_, _ = lockedStart(d, sa.ID)
	_, _ = lockedStart(d, sb.ID)
	time.Sleep(2500 * time.Millisecond)
	alive := pidsByExe(t, helper)
	t.Cleanup(func() { killPIDs(t, alive...) })
	if len(alive) != 2 {
		t.Fatalf("两个脱离子进程都应活着，得到 %v", alive)
	}
	if p := d.pidsOf(sa); len(p) != 0 {
		t.Fatalf("A 不应认领: %v", p)
	}
	if p := d.pidsOf(sb); len(p) != 0 {
		t.Fatalf("B 不应认领: %v", p)
	}
}

func TestG129Adopt_ScriptDetachedChild(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("系统里没有 sh")
	}
	script := filepath.Join(t.TempDir(), "launcher.sh")
	body := "#!" + sh + "\nif [ \"$1\" = child ]; then sleep 300; exit 0; fi\nsetsid sh \"$0\" child &\nsleep 1\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	d := logsTestDaemon(t)
	s := Service{ID: "scr", Name: "脚本", Kind: "script", Exe: script, Restart: true, Log: false}
	if r := d.cmdAddProgram(Request{Data: mustJSON(t, s)}); !r.OK {
		t.Fatal(r.Msg)
	}
	if _, err := lockedStart(d, s.ID); err != nil {
		t.Fatalf("启动失败: %v", err)
	}
	var child int
	waitFor(t, "脚本脱离子进程被认领", 5*time.Second, func() bool {
		p := d.pidsOf(s)
		if len(p) == 1 {
			child = p[0]
			return true
		}
		return false
	})
	t.Cleanup(func() { killPIDs(t, child) })
	if !strings.Contains(cmdlineOfPid(t, child), script) {
		t.Fatalf("认领到的进程 cmdline 里没有脚本路径: %q", cmdlineOfPid(t, child))
	}
	if _, err := lockedStop(d, s.ID); err != nil {
		t.Fatalf("停止失败: %v", err)
	}
	if pidAlive129(t, child) {
		t.Fatalf("脚本子进程 %d 没停掉", child)
	}
}

func TestG129Adopt_ProgramShNotMissed(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("系统里没有 sh")
	}
	script := filepath.Join(t.TempDir(), "launcher.sh")
	body := "#!" + sh + "\nif [ \"$1\" = child ]; then sleep 300; exit 0; fi\nsetsid sh \"$0\" child &\nsleep 1\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	d := logsTestDaemon(t)
	// 手写配置保留 kind=program + .sh Exe：/proc/exe 是 shell，
	// scanExe 会漏，必须走脚本路径的 scanCmdline。
	s := Service{ID: "shprog", Name: "sh程序", Kind: "program", Exe: script, Restart: true, Log: false}
	if err := d.mutate(func(c *Config) error { c.Services = append(c.Services, s); return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := lockedStart(d, s.ID); err != nil {
		t.Fatalf("启动失败: %v", err)
	}
	var child int
	waitFor(t, ".sh program 脱离子进程被认领", 5*time.Second, func() bool {
		p := d.pidsOf(s)
		if len(p) == 1 {
			child = p[0]
			return true
		}
		return false
	})
	t.Cleanup(func() { killPIDs(t, child) })
	if !strings.Contains(cmdlineOfPid(t, child), script) {
		t.Fatalf("认领到的进程 cmdline 里没有脚本路径: %q", cmdlineOfPid(t, child))
	}
	if _, err := lockedStop(d, s.ID); err != nil {
		t.Fatalf("停止失败: %v", err)
	}
}

func TestG129Adopt_MatchAnyKind(t *testing.T) {
	helper := buildDetachHelper(t)
	d := logsTestDaemon(t)
	s := Service{ID: "matchy", Name: "匹配", Kind: "program", Exe: helper, Args: []string{"M"}, Match: "detachhelper child M", Restart: true, Log: false}
	if r := d.cmdAddProgram(Request{Data: mustJSON(t, s)}); !r.OK {
		t.Fatal(r.Msg)
	}
	if _, err := lockedStart(d, s.ID); err != nil {
		t.Fatalf("启动失败: %v", err)
	}
	var child int
	waitFor(t, "Match 认领脱离子进程", 5*time.Second, func() bool {
		p := d.pidsOf(s)
		if len(p) == 1 {
			child = p[0]
			return true
		}
		return false
	})
	t.Cleanup(func() { killPIDs(t, child) })
	if !strings.Contains(cmdlineOfPid(t, child), "child M") {
		t.Fatalf("Match 认领到的进程不对: %q", cmdlineOfPid(t, child))
	}
	if _, err := lockedStop(d, s.ID); err != nil {
		t.Fatalf("停止失败: %v", err)
	}
}

func TestG129Adopt_NeverStartedServiceNotAdopted(t *testing.T) {
	helper := buildDetachHelper(t)
	d := logsTestDaemon(t)
	s := Service{ID: "never", Name: "从没启动", Kind: "program", Exe: helper, Args: []string{"N"}, Restart: true, Log: false}
	if r := d.cmdAddProgram(Request{Data: mustJSON(t, s)}); !r.OK {
		t.Fatal(r.Msg)
	}
	// 手动起一个同 exe 的进程：从没启动过的服务绝不能把它认成自己的。
	decoy := exec.Command(helper, "child", "N")
	decoy.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := decoy.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = decoy.Process.Kill(); _ = decoy.Wait() }()
	time.Sleep(300 * time.Millisecond)
	if p := d.pidsOf(s); len(p) != 0 {
		t.Fatalf("从没启动的服务不应认领: %v", p)
	}
	rep := d.report()
	for _, st := range rep.Services {
		if st.ID == s.ID && st.Running {
			t.Fatal("从没启动的服务在报告里显示运行中")
		}
	}
}

func TestG129Adopt_NoMatchStartCmdNoAdoption(t *testing.T) {
	d := logsTestDaemon(t)
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	s := Service{ID: "startcmd", Name: "启动命令", Kind: "program", StartCmd: "setsid sh -c 'echo $$ > " + pidFile + "; exec sleep 300' & sleep 1", Restart: true, Log: false}
	if r := d.cmdAddProgram(Request{Data: mustJSON(t, s)}); !r.OK {
		t.Fatal(r.Msg)
	}
	_, _ = lockedStart(d, s.ID) // 直系 shell 退出、报启动失败是预期的
	var child int
	waitFor(t, "脱离的 sleep 出现", 5*time.Second, func() bool {
		b, err := os.ReadFile(pidFile)
		if err != nil {
			return false
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
		if err != nil {
			return false
		}
		child = pid
		return true
	})
	t.Cleanup(func() { killPIDs(t, child) })
	if !pidAlive129(t, child) {
		t.Fatalf("脱离的 sleep %d 应活着", child)
	}
	// 无 Match 的 StartCmd 明确不认领：不崩、不误报运行中。
	if p := d.pidsOf(s); len(p) != 0 {
		t.Fatalf("无 Match 的 StartCmd 不应认领: %v", p)
	}
	for _, st := range d.report().Services {
		if st.ID == s.ID && st.Running {
			t.Fatal("无 Match 的 StartCmd 服务在报告里显示运行中")
		}
	}
}

func TestG129Adopt_OlderSameExeProcessNotAdopted(t *testing.T) {
	sleepBin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("系统里没有 sleep 命令")
	}
	// 先起一个同 exe 同参数的无关 sleep（早于服务启动）：它绝不能
	// 被认领，更不能让停服务报“仍在运行”。
	older := exec.Command(sleepBin, "300")
	older.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := older.Start(); err != nil {
		t.Fatal(err)
	}
	olderPid := older.Process.Pid
	defer func() { _ = older.Process.Kill(); _ = older.Wait() }()
	t.Logf("older sleep pid=%d start=%s", olderPid, procStartTime(olderPid))
	d := logsTestDaemon(t)
	s := Service{ID: "sleeper", Name: "睡觉", Kind: "program", Exe: sleepBin, Args: []string{"300"}, Restart: true, Log: false}
	if r := d.cmdAddProgram(Request{Data: mustJSON(t, s)}); !r.OK {
		t.Fatal(r.Msg)
	}
	if _, err := lockedStart(d, s.ID); err != nil {
		t.Fatalf("启动失败: %v", err)
	}
	own := d.pidsOf(s)
	t.Logf("own pids=%v procs=%+v", own, d.procs[s.ID])
	if len(own) != 1 || own[0] == olderPid {
		t.Fatalf("应只认自己的 sleep，得到 %v（无关 %d）", own, olderPid)
	}
	t.Cleanup(func() { _, _ = lockedStop(d, s.ID) })
	if _, err := lockedStop(d, s.ID); err != nil {
		t.Fatalf("停服务失败（无关进程被认领会报仍在运行）: %v", err)
	}
	if !pidAlive129(t, olderPid) {
		t.Fatalf("停服务杀掉了无关的 sleep %d", olderPid)
	}
}

func TestG129Adopt_ScansOnceViaDiscoveredCache(t *testing.T) {
	helper := buildDetachHelper(t)
	d := logsTestDaemon(t)
	s := Service{ID: "cached", Name: "缓存", Kind: "program", Exe: helper, Restart: true, Log: false}
	if r := d.cmdAddProgram(Request{Data: mustJSON(t, s)}); !r.OK {
		t.Fatal(r.Msg)
	}
	if _, err := lockedStart(d, s.ID); err != nil {
		t.Fatalf("启动失败: %v", err)
	}
	var first int
	waitFor(t, "脱离子进程被认领", 5*time.Second, func() bool {
		p := d.pidsOf(s)
		if len(p) == 1 {
			first = p[0]
			return true
		}
		return false
	})
	t.Cleanup(func() { killPIDs(t, first) })
	d.mu.Lock()
	if len(d.discovered[s.ID]) == 0 {
		d.mu.Unlock()
		t.Fatal("认领结果没有缓存进 discovered（应只扫一次）")
	}
	d.mu.Unlock()
	// 再起一个同 exe 的进程：缓存命中时 pidsOf 不应把它也认进来。
	decoy := exec.Command(helper, "child")
	decoy.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := decoy.Start(); err != nil {
		t.Fatal(err)
	}
	second := decoy.Process.Pid
	defer func() { _ = decoy.Process.Kill(); _ = decoy.Wait() }()
	time.Sleep(300 * time.Millisecond)
	if p := d.pidsOf(s); len(p) != 1 || p[0] != first {
		t.Fatalf("缓存命中时应只返回已认领的 %d，得到 %v", first, p)
	}
	// 认领到的进程死了：缓存过期，重新扫描应认领后来那个。
	killPIDs(t, first)
	waitFor(t, "缓存过期后重新认领", 5*time.Second, func() bool {
		p := d.pidsOf(s)
		return len(p) == 1 && p[0] == second
	})
}

// ---------------------------------------------------------------- G-P2-6

func TestG129P2_6_ReportMemIncludesGrandchild(t *testing.T) {
	d1 := logsTestDaemon(t)
	sh, child := startMultiProc(t, d1)
	_ = sh
	rss, ok := readProcRSS(child)
	if !ok || rss <= 0 {
		t.Fatalf("读不到子进程内存: %d %v", rss, ok)
	}
	rep := d1.report()
	var st *SvcStatus
	for i := range rep.Services {
		if rep.Services[i].ID == "multi" {
			st = &rep.Services[i]
		}
	}
	if st == nil {
		t.Fatal("报告里没有该服务")
	}
	if st.MemKB < rss {
		t.Fatalf("内存应含组内子进程（子进程 %d KB），报告只有 %d KB", rss, st.MemKB)
	}
}
