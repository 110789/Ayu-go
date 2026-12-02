//go:build linux

package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"ayu/internal/store"
)

// ---------------------------------------------------------------- P1-1

// TestScanCmdlineHelperSleep 只供 TestScanCmdlineSkipsOwnExeBridge 作子进程：
// 以测试二进制自身扮 IPC 桥进程（与守护进程同一可执行文件）。
func TestScanCmdlineHelperSleep(t *testing.T) {
	if os.Getenv("AYU_SCAN_HELPER") != "1" {
		t.Skip("只供扫描测试作子进程")
	}
	time.Sleep(60 * time.Second)
}

func TestScanCmdlineSkipsOwnExeBridge(t *testing.T) {
	own, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if !exeMatches(os.Getpid(), own) {
		t.Fatal("自身进程应匹配自身可执行文件")
	}
	sleepBin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("系统里没有 sleep 命令")
	}
	// 对照组：普通 sleep 进程应被扫到。
	sleepCmd := exec.Command(sleepBin, "31399")
	if err := sleepCmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sleepCmd.Process.Kill(); _ = sleepCmd.Wait() })
	if exeMatches(sleepCmd.Process.Pid, own) {
		t.Fatal("sleep 不应匹配守护进程可执行文件")
	}
	// IPC 桥进程：同一可执行文件，argv 是 `Ayu-go --dir <root> ipc '<JSON>'`，
	// JSON 里含服务标识；旧逻辑会被 Match 子串匹配误认成服务进程。
	match := "ayu-scan-bridge-31399"
	bridge := exec.Command(own, "-test.run", "TestScanCmdlineHelperSleep", "ipc",
		`{"cmd":"start","args":["`+match+`"]}`)
	bridge.Env = append(os.Environ(), "AYU_SCAN_HELPER=1")
	if err := bridge.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = bridge.Process.Kill(); _ = bridge.Wait() })
	waitFor(t, "桥进程就位", 5*time.Second, func() bool {
		b, err := os.ReadFile("/proc/" + strconv.Itoa(bridge.Process.Pid) + "/cmdline")
		return err == nil && strings.Contains(string(b), match)
	})
	found := scanCmdline("sleep 31399")
	if len(found) != 1 || found[0] != sleepCmd.Process.Pid {
		t.Fatalf("扫描应只认出 sleep 对照组，不认桥进程: %v", found)
	}
}

// ---------------------------------------------------------------- P1-2

func TestNoMatchAppServiceSurvivesManagerRestart(t *testing.T) {
	d := newTestDaemon(t)
	dir := t.TempDir()
	script := filepath.Join(dir, "run.sh")
	writeFile(t, script, "#!/bin/sh\nexec sleep 300\n")
	svc := Service{ID: "noapp", Name: "NoMatch", Kind: "app", Exe: script, Dir: dir, Restart: true}
	if err := d.mutate(func(c *Config) error {
		c.Services = append(c.Services, svc)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := lockedStart(d, "noapp"); err != nil {
		t.Fatal(err)
	}
	before := d.pidsOf(svc)
	if len(before) != 1 {
		t.Fatal(before)
	}
	t.Cleanup(func() { _ = syscall.Kill(before[0], syscall.SIGKILL) })
	d.saveState()

	// 模拟守护进程重启：新实例应按 PID+启动时间认出同一进程，不重复拉起。
	next, err := newDaemon(d.paths)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(next.closeManagerLog)
	after := next.pidsOf(svc)
	if len(after) != 1 || after[0] != before[0] {
		t.Fatalf("重启后应认出同一进程: %v -> %v", before, after)
	}
	msg, err := next.startSvc("noapp", true)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(msg, "已在运行") {
		t.Fatalf("应提示已在运行: %q", msg)
	}
	if p := next.pidsOf(svc); len(p) != 1 || p[0] != before[0] {
		t.Fatalf("重复启动多出进程: %v", p)
	}
	if _, err := lockedStop(next, "noapp"); err != nil {
		t.Fatal(err)
	}
}

// ---------------------------------------------------------------- P1-3

func TestUnlimitedTaskHardCapAndRunningSec(t *testing.T) {
	oldCap := taskHardCap
	taskHardCap = 3 * time.Second
	defer func() { taskHardCap = oldCap }()

	d := newTestDaemon(t)
	added := d.cmdAddTask(Request{Data: mustJSON(t, Task{ID: "hung", Name: "挂住", Trigger: "every@1h", Cmd: "sleep 30", Enabled: true, TimeoutSec: 0})})
	if !added.OK {
		t.Fatalf("添加任务失败: %s", added.Msg)
	}
	res := d.cmdRunTask("hung")
	if !res.OK {
		t.Fatalf("下发失败: %+v", res)
	}
	// 运行中能看到已运行秒数，卡住的任务一眼能看出来。
	waitFor(t, "任务状态显示已运行秒数", 5*time.Second, func() bool {
		st := d.taskStatus(*d.snapshotTask("hung"))
		return st.Running && st.RunningSec >= 1
	})
	// 硬上限到时杀掉旧进程、清 Running，下次触发能再跑。
	waitFor(t, "不限时任务撞上硬上限后收尾", 10*time.Second, func() bool {
		st := d.taskStatus(*d.snapshotTask("hung"))
		return !st.Running && st.LastRC == 124
	})
	st := d.taskStatus(*d.snapshotTask("hung"))
	if st.RunningSec != 0 {
		t.Errorf("跑完后已运行秒数应清零: %+v", st)
	}
	logBytes, err := os.ReadFile(st.LogPath)
	if err != nil || !strings.Contains(string(logBytes), "硬上限") {
		t.Errorf("日志里应写明撞上硬上限: %q %v", logBytes, err)
	}
	if !d.beginTask(*d.snapshotTask("hung"), false) {
		t.Fatal("硬上限收尾后调度仍锁死，下次触发跑不起来")
	}
	d.finishTask("hung", 0)
}

// ---------------------------------------------------------------- P2-2

func TestReloadAppliesNewAutoServiceAndCleansRemoved(t *testing.T) {
	d := newTestDaemon(t)
	sleepBin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("系统里没有 sleep 命令")
	}
	mustSaveTest(t, d, Service{ID: "old", Name: "Old", Exe: sleepBin, Args: []string{"300"}, Dir: "/tmp", Restart: true})
	if _, err := lockedStart(d, "old"); err != nil {
		t.Fatal(err)
	}
	oldSvc, _ := d.svcByID("old")
	oldPIDs := d.pidsOf(oldSvc)
	if len(oldPIDs) != 1 {
		t.Fatal(oldPIDs)
	}
	t.Cleanup(func() { _ = syscall.Kill(oldPIDs[0], syscall.SIGKILL) })

	// 磁盘上的新配置：删 old，加 new（Auto=true）。
	cfg := d.snapshot()
	cfg.Services = []Service{{ID: "new", Name: "New", Exe: sleepBin, Args: []string{"300"}, Dir: "/tmp", Auto: true, Restart: true}}
	if err := store.WriteJSON(d.paths.ConfigFile(), cfg); err != nil {
		t.Fatal(err)
	}
	if err := d.reloadConfigFromDisk(); err != nil {
		t.Fatal(err)
	}
	// 新增的自启服务应被拉起来。
	waitFor(t, "reload 后新自启服务拉起", 5*time.Second, func() bool {
		return len(d.pidsOf(cfg.Services[0])) > 0
	})
	// 已删服务进程仍在跑时登记应保留（G-P2-21）：清掉登记会让 program
	// 类服务变不可见，重建同 ID 再启动会重复拉起。进程本身不停。
	// （rst 只在崩溃重启后才有，刚启动的服务本来就没有，不断言它。）
	d.mu.Lock()
	_, wantOld := d.desired["old"]
	_, procOld := d.procs["old"]
	d.mu.Unlock()
	if !wantOld || !procOld {
		t.Fatal("运行中的已删服务登记应保留（重建同 ID 才不会重复拉起）")
	}
	if _, err := lockedStop(d, "new"); err != nil {
		t.Fatal(err)
	}
}

// ---------------------------------------------------------------- P2-3

func TestSetStorageRecomputesTaskLogPath(t *testing.T) {
	d := logsTestDaemon(t)
	task := Task{ID: "job", Trigger: "every@1h", Cmd: "echo hi", Enabled: true}
	if r := d.cmdAddTask(Request{Data: mustJSON(t, task)}); !r.OK {
		t.Fatal(r)
	}
	if !d.beginTask(task, false) {
		t.Fatal("beginTask")
	}
	oldPath := d.taskStatus(task).LogPath
	root := filepath.Join(t.TempDir(), "new-root")
	logsRPC(t, d, "storage.set", root)
	st := d.taskStatus(task)
	want := taskLogPath(d.paths, d.snapshot(), "job")
	if st.LogPath != want {
		t.Fatalf("切换后任务日志路径应按新布局重算: got %s want %s (old %s)", st.LogPath, want, oldPath)
	}
	d.finishTask("job", 0)
}

// ---------------------------------------------------------------- P2-6

func TestProcessEventsFailureLoggedOnce(t *testing.T) {
	d := logsTestDaemon(t)
	m, err := newProcessEvents(func() {})
	if err != nil {
		t.Skip(err)
	}
	m.close() // 模拟 pidfd/epoll 失效后监听已关闭：此后每次 sync 都报错。
	d.refreshProcessEvents(m)
	d.refreshProcessEvents(m)
	d.refreshProcessEvents(m)
	logPath := filepath.Join(managerLogDir(d.paths, d.snapshot()), "daemon.log")
	b, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(b), "进程退出监听已关闭"); n != 1 {
		t.Fatalf("监听失效应只记一次，记了 %d 次", n)
	}
}

// ---------------------------------------------------------------- P2-10

func TestExitCodeSignals(t *testing.T) {
	for _, tc := range []struct {
		sig  string
		want int
	}{
		{"TERM", 143},
		{"INT", 130},
		{"HUP", 129},
		{"KILL", 137},
	} {
		cmd := exec.Command("sh", "-c", "kill -"+tc.sig+" $$")
		err := cmd.Run()
		if err == nil {
			t.Fatalf("kill -%s 应让进程被信号杀死", tc.sig)
		}
		if got := exitCode(err); got != tc.want {
			t.Errorf("SIG%s 应折算成 %d，得到 %d", tc.sig, tc.want, got)
		}
	}
	if got := exitCode(exec.Command("false").Run()); got != 1 {
		t.Errorf("false 应为 1，得到 %d", got)
	}
	if got := exitCode(nil); got != 0 {
		t.Errorf("nil 应为 0，得到 %d", got)
	}
}

// ---------------------------------------------------------------- P2-11

func TestWaitReadyAppEarlyExit(t *testing.T) {
	d := newTestDaemon(t)
	dir := t.TempDir()
	script := filepath.Join(dir, "fail.sh")
	writeFile(t, script, "#!/bin/sh\nexit 3\n")
	svc := Service{ID: "failapp", Name: "FailApp", Kind: "app", Exe: script, Dir: dir}
	if err := d.mutate(func(c *Config) error {
		c.Services = append(c.Services, svc)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	_, err := lockedStart(d, "failapp")
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("立刻退出的 app 服务应报启动失败")
	}
	if elapsed > 5*time.Second {
		t.Fatalf("失败的 app 服务等太久才报错: %v（旧逻辑要等满 10 秒）", elapsed)
	}
}

// ---------------------------------------------------------------- P2-12

func TestCorruptSelectionQuarantinedNotFatal(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	path := selectionFile(exe, os.Geteuid())
	// 保存测试前已有的记录，测完恢复，免得影响别的测试。
	var prior []byte
	var hadPrior bool
	if b, err := os.ReadFile(path); err == nil {
		prior, hadPrior = b, true
	}
	t.Cleanup(func() {
		_ = os.Remove(path)
		if ents, err := os.ReadDir(filepath.Dir(path)); err == nil {
			for _, e := range ents {
				if strings.HasPrefix(e.Name(), filepath.Base(path)+".corrupt-") {
					_ = os.Remove(filepath.Join(filepath.Dir(path), e.Name()))
				}
			}
		}
		if hadPrior {
			_ = os.WriteFile(path, prior, 0o600)
		}
	})
	if err := os.WriteFile(path, []byte("{不是 json"), 0o600); err != nil {
		t.Skipf("无法在测试二进制旁写目录记录: %v", err)
	}
	// rememberDirectory：损坏记录应被隔离，不报错。
	root := t.TempDir()
	if err := rememberDirectory(Paths{Root: root}); err != nil {
		t.Fatalf("损坏的目录记录应隔离后忽略: %v", err)
	}
	if got, err := readSelection(path); err != nil || got != canonicalRoot(root) {
		t.Fatalf("隔离后应重新记录新目录: got %q err %v", got, err)
	}
	// discoverSelectedRoot：再写一条损坏记录，解析启动目录不应被粘住。
	if err := os.WriteFile(path, []byte(`{"root":123}`), 0o600); err != nil {
		t.Fatal(err)
	}
	saved, err := discoverSelectedRoot()
	if err != nil {
		t.Fatalf("损坏的目录记录不应粘住启动目录解析: %v", err)
	}
	if saved != "" {
		t.Fatalf("损坏记录应按无记录处理，得到 %q", saved)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("损坏记录应已被移走")
	}
}

// ---------------------------------------------------------------- P2-13

func TestBootBackgroundRetryDoesNotBlockLaterServices(t *testing.T) {
	d := newTestDaemon(t)
	mustSaveTest(t, d, Service{ID: "slow", Name: "Slow", Exe: "/bin/true", Auto: true})
	mustSaveTest(t, d, Service{ID: "fast", Name: "Fast", Exe: "/bin/true", Auto: true})
	d.bootRetryWait = 100 * time.Millisecond
	var mu sync.Mutex
	type call struct {
		id string
		at time.Time
	}
	var calls []call
	d.bootStartFn = func(id string) (string, error) {
		mu.Lock()
		calls = append(calls, call{id, time.Now()})
		n := 0
		for _, c := range calls {
			if c.id == id {
				n++
			}
		}
		mu.Unlock()
		if id == "slow" && n < 3 {
			return "", errors.New("not ready")
		}
		return "ok", nil
	}
	begin := time.Now()
	d.bootSequence()
	if elapsed := time.Since(begin); elapsed > 2*time.Second {
		t.Fatalf("后台重试不应拖住开机序列: %v", elapsed)
	}
	// 等后台重试跑完（slow 共 3 次尝试），再核对时序。
	waitFor(t, "后台重试跑完", 5*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		n := 0
		for _, c := range calls {
			if c.id == "slow" {
				n++
			}
		}
		return n == 3
	})
	mu.Lock()
	defer mu.Unlock()
	var fastAt, slowSecond time.Time
	slowCount := 0
	for _, c := range calls {
		if c.id == "fast" && fastAt.IsZero() {
			fastAt = c.at
		}
		if c.id == "slow" {
			slowCount++
			if slowCount == 2 {
				slowSecond = c.at
			}
		}
	}
	if fastAt.IsZero() {
		t.Fatal("后面的服务没被拉起")
	}
	if slowSecond.IsZero() {
		t.Fatal("slow 的后台重试没发生")
	}
	if !fastAt.Before(slowSecond) {
		t.Fatalf("fast 应在 slow 第 2 次尝试前启动: fast %v, slow#2 %v", fastAt, slowSecond)
	}
}

// ---------------------------------------------------------------- P2-14

func TestRunStopCmdLogsOutput(t *testing.T) {
	d := logsTestDaemon(t)
	// 1.0.117：停止命令的日志只在服务勾选“保存运行日志”时写。
	s := Service{ID: "x", Name: "X", StopCmd: "echo stop-output-marker; exit 3", StopTimeoutSec: 5, Log: true}
	d.runStopCmd(s)
	logPath := filepath.Join(managerLogDir(d.paths, d.snapshot()), "daemon.log")
	b, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "停止命令退出异常") {
		t.Fatalf("停止命令失败时应记退出异常: %q", string(b))
	}
	if !strings.Contains(string(b), "stop-output-marker") {
		t.Fatalf("停止命令失败时日志里应有它的输出: %q", string(b))
	}
	// 没勾选就不写：同样失败的停止命令在 daemon.log 里留不下痕迹。
	s2 := Service{ID: "y", Name: "Y", StopCmd: "echo stop-output-marker-off; exit 3", StopTimeoutSec: 5}
	d.runStopCmd(s2)
	b, err = os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "stop-output-marker-off") {
		t.Fatalf("没勾选保存运行日志时不应记停止命令输出: %q", string(b))
	}
	if strings.Contains(string(b), "停止命令退出异常 Y") {
		t.Fatalf("没勾选保存运行日志时不应记停止命令退出异常: %q", string(b))
	}
}
