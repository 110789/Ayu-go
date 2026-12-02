//go:build linux

package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 1.0.116（A7-P2-1）：task.add 与 svc.add 同款字段校验——Name 拒
// NUL/控制字符、限 128 字符；Cmd 限 65536 字符；Dir 要求绝对路径。
func TestCmdAddTaskValidation(t *testing.T) {
	d := newTestDaemon(t)
	base := func() Task {
		return Task{ID: "job", Name: "job", Trigger: "every@1h", Cmd: "echo hi", Dir: t.TempDir(), TimeoutSec: 60, Enabled: true}
	}
	add := func(task Task) Response {
		return d.cmdAddTask(Request{Data: mustJSON(t, task)})
	}
	bad := base()
	bad.ID = "bad-name"
	bad.Name = "a\x00b"
	if r := add(bad); r.OK {
		t.Fatalf("Name 含 NUL 应被拒绝，得到 %v", r)
	}
	bad = base()
	bad.ID = "bad-name"
	bad.Name = "a\nb"
	if r := add(bad); r.OK {
		t.Fatalf("Name 含控制字符应被拒绝，得到 %v", r)
	}
	bad = base()
	bad.ID = "bad-name"
	bad.Name = strings.Repeat("a", 129)
	if r := add(bad); r.OK {
		t.Fatalf("Name 超 128 字符应被拒绝，得到 %v", r)
	}
	bad = base()
	bad.ID = "bad-cmd"
	bad.Cmd = strings.Repeat("x", 65537)
	if r := add(bad); r.OK {
		t.Fatalf("Cmd 超 65536 字符应被拒绝，得到 %v", r)
	}
	bad = base()
	bad.ID = "bad-dir"
	bad.Dir = "relative/path"
	if r := add(bad); r.OK {
		t.Fatalf("相对工作目录应被拒绝，得到 %v", r)
	}
	ok := base()
	ok.ID = "ok-128"
	ok.Name = strings.Repeat("a", 128)
	ok.Cmd = strings.Repeat("x", 65536)
	if r := add(ok); !r.OK {
		t.Fatalf("边界值（Name 128 字符、Cmd 65536 字符、绝对目录）应通过，得到 %v", r)
	}
}

// 1.0.116（A7-P2-2）：taskShebang 首行分段读、1MB 封顶——无换行的
// 超大单行脚本不再被完整读进内存，超长首行回退默认解释器。
func TestTaskShebangOverlongFirstLine(t *testing.T) {
	huge := filepath.Join(t.TempDir(), "huge.sh")
	if err := os.WriteFile(huge, []byte("#!/bin/sh "+strings.Repeat("x", 1<<20)), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := taskShebang(huge, nil); got != nil {
		t.Fatalf("超 1MB 的首行应回退默认解释器（nil），得到 %v", got)
	}
	normal := filepath.Join(t.TempDir(), "normal.sh")
	if err := os.WriteFile(normal, []byte("#!/bin/sh -e\necho hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := taskShebang(normal, nil); len(got) == 0 || got[0] != "/bin/sh" {
		t.Fatalf("正常 shebang 应照常解析，得到 %v", got)
	}
}

// waitChildExec 等子进程完成 exec：fork 后、exec 前 /proc 里还是父进程
// 的 cmdline/environ，立即读会拿到旧值。
func waitChildExec(t *testing.T, pid int) {
	t.Helper()
	self, _ := os.Executable()
	for i := 0; i < 100; i++ {
		b, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
		if err == nil && len(b) > 0 {
			if argv0 := strings.Split(string(b), "\x00")[0]; argv0 != "" && argv0 != self {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("子进程 %d 在 1 秒内没有完成 exec", pid)
}

// 1.0.116（A7-P2-3）：isDaemonOrBridge 只认守护进程二进制自身——
// argv 里任一参数等于 daemon 不再算数，argv[0] 的 basename 须是
// Ayu-go，且首个非选项参数是 daemon/ipc。
func TestIsDaemonOrBridgeRequiresDaemonBinary(t *testing.T) {
	dir := t.TempDir()
	// sh 按名跑脚本：argv[0] 由调用方改写，脚本内容只是睡 30 秒。
	script := filepath.Join(dir, "daemon")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nsleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	start := func(argv0 string) *exec.Cmd {
		cmd := exec.Command("sh")
		cmd.Args = []string{argv0, "daemon"}
		cmd.Dir = dir
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		return cmd
	}
	daemon := start("Ayu-go")
	defer func() {
		_ = daemon.Process.Kill()
		_ = daemon.Wait()
	}()
	waitChildExec(t, daemon.Process.Pid)
	if !isDaemonOrBridge(daemon.Process.Pid) {
		t.Fatal("argv[0] 是 Ayu-go、首个非选项参数是 daemon 时应判为守护进程")
	}
	other := start("myapp")
	defer func() {
		_ = other.Process.Kill()
		_ = other.Wait()
	}()
	waitChildExec(t, other.Process.Pid)
	if isDaemonOrBridge(other.Process.Pid) {
		t.Fatal("argv[0] 不是 Ayu-go 时不应判为守护进程（`myapp daemon` 是无关进程）")
	}
}

// 1.0.116（A7-P2-4）：token 路径是目录时删掉重建，不再让通知永久跳过。
func TestNotifyTokenDirectorySelfHeal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "Ayu-go.notify-token")
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	tok, err := loadOrCreateNotifyTokenAt(path)
	if err != nil {
		t.Fatalf("token 路径是目录时应删掉重建，得到 %v", err)
	}
	if !validNotifyToken(tok) {
		t.Fatalf("重建的 token 应合法，得到 %q", tok)
	}
	fi, err := os.Stat(path)
	if err != nil || fi.IsDir() {
		t.Fatalf("重建后应是普通 token 文件，得到 %+v %v", fi, err)
	}
}

// 1.0.116（A7-P2-5）：cmdSetStorage 提交段内只做改名——定位备份与
// 自定义标记由持锁前预写的临时文件改名落盘。
func TestCmdSetStoragePrewritesBackupAndMarker(t *testing.T) {
	d := newTestDaemon(t)
	t.Cleanup(func() {
		_ = removeCustomStorageMarker(d.paths)
		_ = removeStorageLocatorBackup(d.paths)
	})
	custom := t.TempDir()
	resp := d.cmdSetStorage(Request{Cmd: "storage.set", Args: []string{custom}})
	if !resp.OK {
		t.Fatalf("storage set 应成功，得到 %v", resp)
	}
	bak, err := readStorageLocatorBackup(d.paths)
	if err != nil {
		t.Fatal(err)
	}
	if bak.StorageDir != custom {
		t.Fatalf("定位备份应在提交段内由预写临时文件改名落盘，得到 %+v", bak)
	}
	m, ok := hasCustomStorageMarker(d.paths)
	if !ok || m.StorageDir != custom {
		t.Fatalf("自定义标记应在提交段内由预写临时文件改名落盘，得到 %+v %v", m, ok)
	}
}

// 1.0.116（A7-P2-6）：reload 经备份恢复定位后补写自定义目录标记。
func TestRecoverStorageLocatorRestoresMarker(t *testing.T) {
	p := Paths{Root: t.TempDir()}
	custom := t.TempDir()
	t.Cleanup(func() {
		_ = removeCustomStorageMarker(p)
		_ = removeStorageLocatorBackup(p)
	})
	// 定位文件缺失、备份在、标记缺失：模拟 reload 走备份恢复。
	if err := writeStorageLocatorBackup(p, storageLocator{StorageDir: custom, Layout: categorizedLayout}); err != nil {
		t.Fatal(err)
	}
	if err := recoverStorageLocator(p); err != nil {
		t.Fatalf("备份恢复定位应成功，得到 %v", err)
	}
	m, ok := hasCustomStorageMarker(p)
	if !ok || m.StorageDir != custom {
		t.Fatalf("备份恢复定位后应补写自定义目录标记，得到 %+v %v", m, ok)
	}
}

// 1.0.116（A7-P2-8）：一次失败的 restart 不应清掉重启预算与告警。
func TestRestartFailureRestoresBackoffBudget(t *testing.T) {
	sleepBin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("系统里没有 sleep 命令")
	}
	d := newTestDaemon(t)
	resp := d.cmdAddProgram(Request{Data: mustJSON(t, Service{
		ID: "flaky", Name: "flaky", Exe: sleepBin, Args: []string{"30"}, Restart: true,
	})})
	if !resp.OK {
		t.Fatalf("svc.add 应成功，得到 %v", resp)
	}
	// 模拟长期崩溃：已有 5 次重启计数 + 告警。
	d.mu.Lock()
	d.rst["flaky"] = &restartInfo{Count: 5, GaveUp: true, LastLaunch: time.Now()}
	d.alerts["flaky"] = "已放弃：测试告警"
	d.mu.Unlock()
	// 把 Exe 改坏：restart 停成功、启动失败。
	if err := d.mutate(func(c *Config) error {
		if s := c.service("flaky"); s != nil {
			s.Exe = "/nonexistent-ayu-test"
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	resp = d.dispatch(Request{Cmd: "restart", Args: []string{"flaky"}})
	if resp.OK {
		t.Fatal("启动失败时 restart 应返回错误")
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	ri := d.rst["flaky"]
	if ri == nil || ri.Count != 5 || !ri.GaveUp {
		t.Fatalf("失败的 restart 不应清掉重启预算，得到 %+v", ri)
	}
	if d.alerts["flaky"] == "" {
		t.Fatal("失败的 restart 不应清掉告警")
	}
}

// 1.0.116（A7-P2-9）：script/app 服务 Dir 为空时默认配置根目录，
// 与 StartCmd 分支一致。
func TestBuildCmdScriptAndAppDefaultDirToConfigRoot(t *testing.T) {
	d := newTestDaemon(t)
	script := filepath.Join(t.TempDir(), "job.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho hi\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"script", "app"} {
		s := Service{ID: "x-" + kind, Kind: kind, Exe: script, Dir: "", Log: false}
		cmd, f, err := d.buildCmd(s)
		if err != nil {
			t.Fatal(kind, err)
		}
		if f != nil {
			_ = f.Close()
		}
		if cmd.Dir != d.paths.Root {
			t.Fatalf("%s 服务 Dir 为空时应默认配置根目录，得到 %q", kind, cmd.Dir)
		}
	}
}

// 1.0.116（A7-P2-10）：ping 被拒（而非连不上）时明确报错提示用
// root 或 AYU_AUTO_ELEVATE=1，而不是静默起影子实例。
func TestEnsureDaemonRefusedPingExplainsElevation(t *testing.T) {
	p := Paths{Root: t.TempDir()}
	ln, err := net.Listen("unix", p.Sock())
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				br := bufio.NewReader(c)
				if _, err := br.ReadString('\n'); err != nil {
					return
				}
				_ = json.NewEncoder(c).Encode(Response{Msg: peerRefusedMsg})
			}(c)
		}
	}()
	err = ensureDaemon(p)
	if err == nil {
		t.Fatal("ping 被拒时应明确报错，而不是静默起影子实例")
	}
	if !strings.Contains(err.Error(), "AYU_AUTO_ELEVATE") {
		t.Fatalf("报错应提示用 root 或 AYU_AUTO_ELEVATE=1，得到 %v", err)
	}
}

// 1.0.116（A7-P2-29）：闹钟已死时 report() 暴露 alarm_dead；
// 重建成功后清掉。
func TestReportExposesDeadWakeAlarm(t *testing.T) {
	d := newTestDaemon(t)
	if rep := d.report(); rep.AlarmDead {
		t.Fatal("新守护进程的闹钟不应是已死状态")
	}
	d.setAlarmDead(true)
	if rep := d.report(); !rep.AlarmDead {
		t.Fatal("闹钟已死时 report 应暴露 alarm_dead")
	}
	d.setAlarmDead(false)
	if rep := d.report(); rep.AlarmDead {
		t.Fatal("闹钟重建后 report 不应再报已死")
	}
}
