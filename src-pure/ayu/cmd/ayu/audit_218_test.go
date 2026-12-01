//go:build linux

package main

import (
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// P1-1：冷启动期间，只跳过“接管旧进程”的恢复；bootSequence 已处理过
// 的服务（成功或 3 次失败）应立即进入正常监督，还没轮到的自启服务
// 仍由 bootSequence 负责，不提前拉起。
func TestColdStartSupervisesBootedServiceOnly(t *testing.T) {
	d := newTestDaemon(t)
	exe, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("no sleep")
	}
	mustSaveTest(t, d, Service{ID: "early", Name: "Early", Exe: exe, Args: []string{"300"}, Dir: "/tmp", Auto: true, Restart: true})
	mustSaveTest(t, d, Service{ID: "late", Name: "Late", Exe: exe, Args: []string{"300"}, Dir: "/tmp", Auto: true, Restart: true})
	t.Cleanup(func() { _, _ = lockedStop(d, "early"); _, _ = lockedStop(d, "late") })
	d.mu.Lock()
	d.coldStart = true
	d.desired["early"] = true
	d.desired["late"] = true
	d.bootDone["early"] = true
	// "late" 还没轮到开机序列，不标记 bootDone。
	d.mu.Unlock()
	d.superviseOnce()
	waitFor(t, "booted service supervised during cold start", 10*time.Second, func() bool { return runningTest(d, "early") })
	time.Sleep(300 * time.Millisecond)
	if runningTest(d, "late") {
		t.Fatal("service not yet booted should not be started by superviseOnce during cold start")
	}
}

// P1-2：开机自启 3 次失败后，desired 不再被清掉，监督器按
// MaxRestarts/退避继续接管，而不是永远跳过。
func TestBootFailureKeepsDesiredForSupervisor(t *testing.T) {
	d := newTestDaemon(t)
	// 二进制在添加后被删掉（绕过添加时的存在校验，模拟该场景）：
	// 开机拉起应在 buildCmd 失败，但 desired 不应被清掉。
	if err := d.mutate(func(c *Config) error {
		c.Services = append(c.Services, Service{ID: "bad", Name: "Bad", Exe: "/nonexistent/ayu-test-binary", Dir: "/tmp", Auto: true, Restart: true})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	d.bootRetryWait = 10 * time.Millisecond
	d.bootStartWithRetry("bad")
	d.mu.Lock()
	want := d.desired["bad"]
	d.mu.Unlock()
	if !want {
		t.Fatal("boot failure should not clear desired; supervisor must keep retrying")
	}
	// 2.1.11：重试 2、3 次在后台做，bootDone 在后台跑完后才标记；
	// 这里等它跑完再断言（原来是同步 3 次，当场就能断言）。
	waitFor(t, "后台重试跑完并标记 bootDone", 5*time.Second, func() bool {
		d.mu.Lock()
		defer d.mu.Unlock()
		return d.bootDone["bad"]
	})
	// 监督器接管：应按退避继续尝试（重启计数增加），而不是永远跳过。
	d.mu.Lock()
	d.coldStart = true
	d.mu.Unlock()
	d.superviseOnce()
	d.mu.Lock()
	ri := d.rst["bad"]
	want = d.desired["bad"]
	d.mu.Unlock()
	if ri == nil || ri.Count < 1 {
		t.Fatal("supervisor should keep retrying a failed autostart service")
	}
	if !want {
		t.Fatal("supervisor retry should not clear desired")
	}
}

// P1-6：服务没在跑时停止，不应执行自定义 StopCmd。
func TestStopCmdSkippedWhenNotRunning(t *testing.T) {
	d := newTestDaemon(t)
	marker := filepath.Join(t.TempDir(), "stop-marker")
	mustSaveTest(t, d, Service{ID: "idle", Name: "Idle", Exe: "/bin/true", Dir: "/tmp", StopCmd: "touch " + marker})
	msg, err := d.stopSvc("idle")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(msg, "未在运行") {
		t.Fatalf("want '未在运行', got %q", msg)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("StopCmd ran for a service that is not running")
	}
}

// P2-1：超过 1MB 单行上限的请求，应先回一个明确错误再断连，
// 而不是静默断开。
func TestHandleConnOversizedRequestGetsError(t *testing.T) {
	d := newTestDaemon(t)
	sock := filepath.Join(t.TempDir(), "test.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		d.handleConn(conn)
	}()
	conn, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.Write([]byte(strings.Repeat("x", 1<<20+10) + "\n")); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	var resp Response
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		t.Fatalf("read response: %v", err)
	}
	if resp.OK || !strings.Contains(resp.Msg, "请求过大") {
		t.Fatalf("want oversized-request error, got %+v", resp)
	}
}

// P2-2：boot@ 任务以系统开机时间为基线。守护进程重启（系统没重启）
// 不应重跑；系统重启后（基线变了）才应再跑一次。
func TestBootTaskUsesSystemBootTime(t *testing.T) {
	d := newTestDaemon(t)
	if r := d.cmdAddTask(Request{Data: mustJSON(t, Task{ID: "b1", Name: "开机", Trigger: "boot@1m", Cmd: "sleep 5", Enabled: true, TimeoutSec: 10})}); !r.OK {
		t.Fatalf("添加任务失败: %s", r.Msg)
	}
	now := time.Now()
	// 系统 2 小时前开机，任务 1 小时前已跑过（在本次开机内）：不应重跑。
	d.mu.Lock()
	d.sysBoot = now.Add(-2 * time.Hour)
	d.tstate["b1"] = TaskState{LastUnix: now.Add(-1 * time.Hour).Unix(), RC: 0}
	d.mu.Unlock()
	d.schedStep(now)
	d.mu.Lock()
	running := d.running["b1"]
	d.mu.Unlock()
	if running {
		t.Fatal("boot task already ran since system boot should not re-run on daemon restart")
	}
	// 模拟系统重启：开机时间变成 2 分钟前（延迟 1 分钟已过），
	// 上次运行在新开机之前：应再跑一次。
	d.mu.Lock()
	d.sysBoot = now.Add(-2 * time.Minute)
	d.mu.Unlock()
	d.schedStep(now)
	d.mu.Lock()
	running = d.running["b1"]
	d.mu.Unlock()
	if !running {
		t.Fatal("boot task should run again after a system reboot")
	}
	// 等任务自己跑完，免得 sleep 进程残留。
	time.Sleep(6 * time.Second)
}

// P2-3：portUp 同时拨 127.0.0.1 与 [::1]，任一通即为就绪。
func TestPortUpBothLoopbacks(t *testing.T) {
	ln4, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln4.Close()
	port4 := ln4.Addr().(*net.TCPAddr).Port
	if !portUp(port4) {
		t.Fatal("portUp should see a 127.0.0.1 listener")
	}
	ln6, err := net.Listen("tcp", "[::1]:0")
	if err != nil {
		t.Skip("no IPv6 loopback available: " + err.Error())
	}
	defer ln6.Close()
	port6 := ln6.Addr().(*net.TCPAddr).Port
	if !portUp(port6) {
		t.Fatal("portUp should see a [::1] listener")
	}
	// 关掉的端口应判未就绪。
	ln4.Close()
	ln6.Close()
	if portUp(port4) || portUp(port6) {
		t.Fatal("portUp should be false for closed ports")
	}
	if portUp(0) || portUp(-1) {
		t.Fatal("portUp should be false for invalid ports")
	}
}

// P2-6：无 Match 的 app 服务，放宽为直系子进程（shell）存活即算运行，
// 启动不再必失败。
func TestAppServiceWithoutMatchStarts(t *testing.T) {
	d := newTestDaemon(t)
	dir := t.TempDir()
	script := filepath.Join(dir, "run.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nsleep 300\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := d.mutate(func(c *Config) error {
		c.Services = append(c.Services, Service{ID: "app0", Name: "App0", Kind: "app", Exe: script, Dir: dir, Restart: true})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = lockedStop(d, "app0") })
	msg, err := lockedStart(d, "app0")
	if err != nil {
		t.Fatalf("app service without Match should start: %s %v", msg, err)
	}
	s, ok := d.svcByID("app0")
	if !ok {
		t.Fatal("service missing")
	}
	if p := d.pidsOf(s); len(p) != 1 {
		t.Fatalf("want 1 pid for app service without Match, got %v", p)
	}
}

// P2-7：程序文件不可执行时，启动应明确报错“请先 chmod +x”，
// 而不是静默 chmod 后拉起。
func TestProgramNotExecutableFailsWithChmodHint(t *testing.T) {
	d := newTestDaemon(t)
	bin := filepath.Join(t.TempDir(), "notexec")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nsleep 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustSaveTest(t, d, Service{ID: "nx", Name: "NX", Exe: bin, Dir: "/tmp"})
	_, err := d.startSvc("nx", true)
	if err == nil || !strings.Contains(err.Error(), "chmod +x") {
		t.Fatalf("want chmod +x error, got %v", err)
	}
	if fi, err := os.Stat(bin); err != nil || fi.Mode().Perm()&0o111 != 0 {
		t.Fatal("start must not silently chmod the file")
	}
}

// P2-8（2.1.12 改，P1-20）：双 fork / 守护化的服务不再报“启动后退出”，
// 组内有活进程即认运行（startSvc 成功返回，pidsOf 登记组内 PID），
// 监督器不再反复重拉、每轮多留一个副本。
func TestDaemonizedServiceHint(t *testing.T) {
	d := newTestDaemon(t)
	dir := t.TempDir()
	script := filepath.Join(dir, "daemonize.sh")
	// 后台拉起一个 sleep 299（独特时长，清理时好认），脚本自己立即退出。
	if err := os.WriteFile(script, []byte("#!/bin/sh\nsleep 299 &\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, pid := range scanCmdline("sleep 299") {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	mustSaveTest(t, d, Service{ID: "dz", Name: "DZ", Kind: "script", Exe: script, Dir: dir})
	msg, err := d.startSvc("dz", true)
	if err != nil {
		t.Fatalf("守护化的服务组内有活进程，应认运行而不是报启动失败: %v", err)
	}
	if !strings.Contains(msg, "已启动") {
		t.Fatalf("应提示已启动: %q", msg)
	}
	s, _ := d.svcByID("dz")
	pids := d.pidsOf(s)
	if len(pids) == 0 {
		t.Fatal("组内活进程应被登记为运行中")
	}
	// 监督器看到在运行，不应再拉起。
	d.superviseOnce()
	if got := d.pidsOf(s); len(got) != len(pids) {
		t.Fatalf("监督后不应多出进程: %v -> %v", pids, got)
	}
	if _, err := lockedStop(d, "dz"); err != nil {
		t.Fatalf("停止守护化的服务失败: %v", err)
	}
}

// P2-10：带端口的服务，进程已活但端口未就绪时不等满 10 秒，
// 应在几秒内返回“端口暂未就绪”。
func TestWaitReadyReturnsEarlyWhenPortNotUp(t *testing.T) {
	d := newTestDaemon(t)
	exe, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("no sleep")
	}
	mustSaveTest(t, d, Service{ID: "porty", Name: "Porty", Exe: exe, Args: []string{"300"}, Dir: "/tmp", Port: 59999})
	t.Cleanup(func() { _, _ = lockedStop(d, "porty") })
	start := time.Now()
	msg, err := lockedStart(d, "porty")
	if err != nil {
		t.Fatalf("start failed: %v", err)
	}
	elapsed := time.Since(start)
	if elapsed > 6*time.Second {
		t.Fatalf("waitReady waited %v for a port that never comes up, want < 6s", elapsed)
	}
	if !strings.Contains(msg, "暂未就绪") {
		t.Fatalf("want '端口暂未就绪', got %q", msg)
	}
}

// S-1：IPC 桥的 stdin 读取有 1MB 上限与超时，超大输入应报错，
// 卡住的管道应在超时后放弃，而不是无限等。
func TestReadIpcRequestLimits(t *testing.T) {
	// 超过 1MB 的输入。
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		_, _ = w.Write(make([]byte, 1<<20+10))
		_ = w.Close()
	}()
	_, err = readIpcRequest(r, 5*time.Second)
	if err == nil || !strings.Contains(err.Error(), "请求过大") {
		t.Fatalf("want oversized error, got %v", err)
	}
	// 卡住的管道（写端一直开着但不写数据）。
	r2, w2, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer w2.Close()
	defer r2.Close()
	_, err = readIpcRequest(r2, 100*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "超时") {
		t.Fatalf("want timeout error, got %v", err)
	}
}
