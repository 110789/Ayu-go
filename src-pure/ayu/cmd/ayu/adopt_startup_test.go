package main

// 启动认领（1.0.157 adoption bug）的回归测试。
//
// 复现场景（用户 2026-12-04 16:26 日志）：守护进程冷启动
// （重装后状态文件不存在，procs/desired 都没恢复）时，已在运行
// 的自启服务没被认领——监督器把它当成死了反复重拉，Ayu 撞上
// 端口守卫（8080 已被 PID 11239 占用）无限报错；AdGuard 的
// run.sh 脚本退后真身已守护化，被当成“启动后退出（退出码 0）”
// 重试 3 次后放弃。
//
// 测试用 sleep/python3/复制的 sleep 二进制模拟真实服务进程，
// 不依赖真机上的 Ayu/AdGuard。

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// freeTestPort 找一个当前空闲的 TCP 端口（监听 :0 再关掉）。
func freeTestPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

// copySleep 把 sleep 二进制复制到 dir/sleep（0755），返回复制后的
// 路径：复制品的 /proc/<pid>/exe 落在 dir 里，可模拟“真身与脚本
// 同目录”的 AdGuard 布局。
func copySleep(t *testing.T, dir string) string {
	t.Helper()
	sleepBin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("系统里没有 sleep 命令")
	}
	b, err := os.ReadFile(sleepBin)
	if err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(dir, "sleep")
	if err := os.WriteFile(dst, b, 0o755); err != nil {
		t.Fatal(err)
	}
	return dst
}

// addTestService 把一个服务登记进测试守护进程。
func addTestService(t *testing.T, d *Daemon, s Service) {
	t.Helper()
	if r := d.cmdAddProgram(Request{Data: mustJSON(t, s)}); !r.OK {
		t.Fatal(r.Msg)
	}
}

// TestStartupAdoptsRunningExeService：Ayu 类场景——program 服务
// （Exe+Args）已在守护进程之外跑着，冷启动时必须被认领，不能
// 再拉一个副本、不能排重启。
func TestStartupAdoptsRunningExeService(t *testing.T) {
	sleepBin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("系统里没有 sleep 命令")
	}
	d := logsTestDaemon(t)
	s := Service{ID: "adopt-exe", Name: "Ayu", Kind: "program", Exe: sleepBin, Args: []string{"300"}, Auto: true, Restart: true}
	addTestService(t, d, s)

	// 在守护进程之外先把服务跑起来（模拟重装后已在运行的进程）。
	ext := exec.Command(sleepBin, "300")
	ext.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := ext.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ext.Process.Kill() })
	extPID := ext.Process.Pid

	d.adoptRunningAtStartup()
	stored, ok := d.svcByID(s.ID)
	if !ok {
		t.Fatal("服务未登记")
	}
	if pids := d.pidsOf(stored); len(pids) != 1 || pids[0] != extPID {
		t.Fatalf("启动认领应找到已在运行的进程 %d，得到 %v", extPID, pids)
	}
	// 再启动一次应报“已在运行”，不能又拉一个副本。
	msg, err := lockedStart(d, s.ID)
	if err != nil {
		t.Fatalf("已认领的服务再次启动应报已在运行，得到错误: %v", err)
	}
	if !strings.Contains(msg, "已在运行") {
		t.Fatalf("再次启动应报已在运行，得到 %q", msg)
	}
	if pids := d.pidsOf(stored); len(pids) != 1 || pids[0] != extPID {
		t.Fatalf("再次启动后仍应只有一个进程 %d，得到 %v", extPID, pids)
	}
	// 监督器不应把它当崩溃、排重启。
	d.superviseOnce()
	d.mu.Lock()
	_, hasRestart := d.rst[s.ID]
	d.mu.Unlock()
	if hasRestart {
		t.Fatal("已认领的服务不应被排重启")
	}
	if pids := d.pidsOf(stored); len(pids) != 1 || pids[0] != extPID {
		t.Fatalf("监督后仍应只有一个进程 %d，得到 %v", extPID, pids)
	}
}

// TestStartupAdoptsRunningPortService：Ayu 端口场景——program 服务
// （Exe+端口 8080 类）已在跑并监听着端口，冷启动时必须按端口
// 认领，再启动应报“已在运行”而不是“端口已被占用”。
func TestStartupAdoptsRunningPortService(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("系统里没有 python3")
	}
	port := freeTestPort(t)
	script := fmt.Sprintf("import socket,time; s=socket.socket(); s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1); s.bind(('127.0.0.1', %d)); s.listen(1); time.sleep(300)", port)
	d := logsTestDaemon(t)
	s := Service{ID: "adopt-port", Name: "Ayu", Kind: "program", Exe: py, Args: []string{"-c", script}, Port: port, Auto: true, Restart: true}
	addTestService(t, d, s)

	ext := exec.Command(py, "-c", script)
	ext.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := ext.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ext.Process.Kill() })
	extPID := ext.Process.Pid
	// 等端口真正监听上，再认领（否则端口扫描还看不到持有人）。
	waitFor(t, "端口监听", 5*time.Second, func() bool {
		conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 200*time.Millisecond)
		if err != nil {
			return false
		}
		conn.Close()
		return true
	})

	d.adoptRunningAtStartup()
	stored, _ := d.svcByID(s.ID)
	if pids := d.pidsOf(stored); len(pids) != 1 || pids[0] != extPID {
		t.Fatalf("启动认领应按端口找到已在运行的进程 %d，得到 %v", extPID, pids)
	}
	msg, err := lockedStart(d, s.ID)
	if err != nil {
		t.Fatalf("已认领的服务再次启动应报已在运行，得到错误: %v", err)
	}
	if !strings.Contains(msg, "已在运行") {
		t.Fatalf("再次启动应报已在运行，得到 %q", msg)
	}
	if holders := portHolders(port); len(holders) != 1 || holders[0] != extPID {
		t.Fatalf("端口 %d 应只有一个持有人 %d，得到 %v", port, extPID, holders)
	}
}

// TestStartupAdoptsStartCmdDaemonizedService：AdGuard 类场景——
// StartCmd 服务的脚本已退、真身（与脚本同目录的可执行文件）
// 还在跑，冷启动时必须按启动命令脚本认领真身。
func TestStartupAdoptsStartCmdDaemonizedService(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("系统里没有 sh")
	}
	d := logsTestDaemon(t)
	dir := t.TempDir()
	sleepCopy := copySleep(t, dir)
	scriptPath := filepath.Join(dir, "run.sh")
	if err := os.WriteFile(scriptPath, []byte("#!"+sh+"\n"+sleepCopy+" 300 &\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	s := Service{ID: "adopt-cmd", Name: "AdGuard", Kind: "program", Exe: "", StartCmd: sh + " " + scriptPath, Auto: true, Restart: true}
	addTestService(t, d, s)

	// 在守护进程之外跑脚本：脚本退后真身（sleep 副本）还在跑。
	ext := exec.Command(sh, scriptPath)
	ext.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := ext.Start(); err != nil {
		t.Fatal(err)
	}
	_ = ext.Wait()
	var realPID int
	waitFor(t, "脚本拉起真身", 5*time.Second, func() bool {
		found := scanExeInDir(dir)
		if len(found) > 0 {
			realPID = found[0]
			return true
		}
		return false
	})
	t.Cleanup(func() {
		if realPID != 0 {
			_ = syscall.Kill(realPID, syscall.SIGKILL)
		}
	})

	d.adoptRunningAtStartup()
	stored, _ := d.svcByID(s.ID)
	if pids := d.pidsOf(stored); len(pids) != 1 || pids[0] != realPID {
		t.Fatalf("启动认领应按启动命令脚本找到真身 %d，得到 %v", realPID, pids)
	}
	msg, err := lockedStart(d, s.ID)
	if err != nil {
		t.Fatalf("已认领的服务再次启动应报已在运行，得到错误: %v", err)
	}
	if !strings.Contains(msg, "已在运行") {
		t.Fatalf("再次启动应报已在运行，得到 %q", msg)
	}
}

// TestStartCmdDaemonizedChildRecognized：守护进程自己拉起 StartCmd
// 服务，脚本用 setsid 把真身推到新会话（不在原进程组）后退出
// （退出码 0）。守护进程必须认出真身、报“已启动”，不能把脚本
// 的干净退出当成崩溃、排重启、再拉副本。
func TestStartCmdDaemonizedChildRecognized(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("系统里没有 sh")
	}
	if _, err := exec.LookPath("setsid"); err != nil {
		t.Skip("系统里没有 setsid")
	}
	d := logsTestDaemon(t)
	dir := t.TempDir()
	sleepCopy := copySleep(t, dir)
	scriptPath := filepath.Join(dir, "run.sh")
	if err := os.WriteFile(scriptPath, []byte("#!"+sh+"\nsetsid "+sleepCopy+" 300 < /dev/null > /dev/null 2>&1 &\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	s := Service{ID: "adopt-daemonized", Name: "AdGuard", Kind: "program", Exe: "", StartCmd: sh + " " + scriptPath, Auto: true, Restart: true}
	addTestService(t, d, s)
	t.Cleanup(func() {
		for _, pid := range scanExeInDir(dir) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})

	msg, err := lockedStart(d, s.ID)
	if err != nil {
		t.Fatalf("脚本守护化的服务启动应成功，得到错误: %v", err)
	}
	if !strings.Contains(msg, "已启动") {
		t.Fatalf("启动应报已启动，得到 %q", msg)
	}
	stored, _ := d.svcByID(s.ID)
	if pids := d.pidsOf(stored); len(pids) == 0 {
		t.Fatal("启动后应认出守护化的真身进程")
	}
	// 监督器不应把它当崩溃、排重启、再拉一个副本。
	before := len(scanExeInDir(dir))
	d.superviseOnce()
	if after := len(scanExeInDir(dir)); after != before {
		t.Fatalf("监督后真身进程数应仍为 %d，得到 %d（重复拉起）", before, after)
	}
	d.mu.Lock()
	_, hasRestart := d.rst[s.ID]
	d.mu.Unlock()
	if hasRestart {
		t.Fatal("守护化的服务不应被排重启")
	}
}

// TestStartCmdScriptPath：从启动命令里抠脚本路径（含用户真实的
// AdGuard 启动命令形式）。
func TestStartCmdScriptPath(t *testing.T) {
	cases := []struct {
		cmd  string
		want string
	}{
		{"/system/bin/sh /data/local/tmp/adg/run.sh", "/data/local/tmp/adg/run.sh"},
		{"sh /data/local/tmp/adg/run.sh", "/data/local/tmp/adg/run.sh"},
		{"/data/local/tmp/adg/run.sh", "/data/local/tmp/adg/run.sh"},
		{`sh "/data/local/tmp/adg dir/run.sh"`, "/data/local/tmp/adg dir/run.sh"},
		{"AdGuardHome -c /data/local/tmp/adg/config.yaml", ""},
		{"", ""},
	}
	for _, c := range cases {
		if got := startCmdScriptPath(c.cmd); got != c.want {
			t.Fatalf("startCmdScriptPath(%q) = %q，想要 %q", c.cmd, got, c.want)
		}
	}
}
