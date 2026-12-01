//go:build linux

package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"ayu/internal/spec"
)

func newTestDaemon(t *testing.T) *Daemon {
	t.Helper()
	root := t.TempDir()
	d, err := newDaemon(Paths{Root: filepath.Join(root, "Ayu日志")})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func mustJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func lockedStart(d *Daemon, id string) (string, error) {
	// startSvc/stopSvc 自己在临界区内持 opMu，这里不再包一层
	//（opMu 不可重入，外面包了会死锁）。
	d.resetBackoff(id)
	return d.startSvc(id, true)
}

func lockedStop(d *Daemon, id string) (string, error) {
	return d.stopSvc(id)
}

func scriptWith(t *testing.T, body string) string {
	t.Helper()
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("系统里没有 sh")
	}
	return "#!" + sh + "\n" + body
}

func waitFor(t *testing.T, what string, max time.Duration, cond func() bool) {
	t.Helper()
	end := time.Now().Add(max)
	for time.Now().Before(end) {
		if cond() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("等待超时: %s", what)
}

func TestProgramLifecycleAndCrashRestart(t *testing.T) {
	sleepBin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("系统里没有 sleep 命令")
	}
	d := newTestDaemon(t)
	resp := d.cmdAddProgram(Request{Data: mustJSON(t, Service{ID: "zz", Name: "测试程序", Exe: sleepBin, Args: []string{"300"}, Restart: true})})
	if !resp.OK {
		t.Fatalf("添加程序失败: %s", resp.Msg)
	}

	if _, err := lockedStart(d, "zz"); err != nil {
		t.Fatalf("启动失败: %v", err)
	}
	s, _ := d.svcByID("zz")
	pids := d.pidsOf(s)
	if len(pids) != 1 {
		t.Fatalf("应该有 1 个进程，得到 %v", pids)
	}
	first := pids[0]

	if msg, err := lockedStart(d, "zz"); err != nil || msg == "" {
		t.Fatalf("重复启动应该提示已在运行: %q %v", msg, err)
	}
	if len(d.pidsOf(s)) != 1 {
		t.Fatal("重复启动不应该多出进程")
	}

	if err := syscall.Kill(first, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "进程被杀后判定为不在运行", 3*time.Second, func() bool { return len(d.pidsOf(s)) == 0 })

	d.superviseOnce()
	waitFor(t, "崩溃后自动拉起", 8*time.Second, func() bool {
		p := d.pidsOf(s)
		return len(p) == 1 && p[0] != first
	})

	if _, err := lockedStop(d, "zz"); err != nil {
		t.Fatalf("停止失败: %v", err)
	}
	if len(d.pidsOf(s)) != 0 {
		t.Fatal("停止后不应该还有进程")
	}
	d.superviseOnce()
	time.Sleep(300 * time.Millisecond)
	if len(d.pidsOf(s)) != 0 {
		t.Fatal("手动停止后不该被自动拉起")
	}
}

func TestStartFailureReportsAndDoesNotLoop(t *testing.T) {
	falseBin, err := exec.LookPath("false")
	if err != nil {
		t.Skip("系统里没有 false 命令")
	}
	d := newTestDaemon(t)
	resp := d.cmdAddProgram(Request{Data: mustJSON(t, Service{ID: "bad", Exe: falseBin, Restart: true})})
	if !resp.OK {
		t.Fatalf("添加失败: %s", resp.Msg)
	}
	if _, err := lockedStart(d, "bad"); err == nil {
		t.Fatal("立刻退出的程序应该报启动失败")
	}
	d.mu.Lock()
	want := d.desired["bad"]
	d.mu.Unlock()
	if want {
		t.Fatal("用户启动失败后不应该保持期望运行，否则会反复重启")
	}
}

func TestTaskRunCapturesOutputAndTimeout(t *testing.T) {
	d := newTestDaemon(t)
	added := d.cmdAddTask(Request{Data: mustJSON(t, Task{ID: "t1", Name: "回显", Trigger: "every@1h", Cmd: "echo hello | tr a-z A-Z", Enabled: true, TimeoutSec: 10})})
	if !added.OK {
		t.Fatalf("添加任务失败: %s", added.Msg)
	}
	// task.run 是异步下发：立即返回“已开始执行”，结果看状态/日志。
	res := d.cmdRunTask("t1")
	if !res.OK || !strings.Contains(res.Msg, "已开始执行") {
		t.Fatalf("异步下发应立即返回已开始执行: %+v", res)
	}
	waitFor(t, "任务 t1 执行完", 5*time.Second, func() bool {
		st := d.taskStatus(*d.snapshotTask("t1"))
		return !st.Running && st.LastDay != ""
	})
	st := d.taskStatus(*d.snapshotTask("t1"))
	if st.LastRC != 0 || st.Running {
		t.Errorf("执行完状态不对: %+v", st)
	}
	logBytes, err := os.ReadFile(st.LogPath)
	if err != nil || !strings.Contains(string(logBytes), "HELLO") {
		t.Errorf("任务日志里应该有 HELLO（管道要生效）: %q %v", logBytes, err)
	}

	slow := d.cmdAddTask(Request{Data: mustJSON(t, Task{ID: "t2", Name: "慢", Trigger: "every@1h", Cmd: "sleep 30", Enabled: true, TimeoutSec: 1})})
	if !slow.OK {
		t.Fatalf("添加任务失败: %s", slow.Msg)
	}
	start := time.Now()
	res = d.cmdRunTask("t2")
	if !res.OK {
		t.Fatalf("异步下发应立即返回成功: %+v", res)
	}
	if time.Since(start) > 5*time.Second {
		t.Error("异步下发应该立即返回，不等任务跑完")
	}
	waitFor(t, "超时的任务被杀掉收尾", 10*time.Second, func() bool {
		st := d.taskStatus(*d.snapshotTask("t2"))
		return !st.Running && st.LastDay != ""
	})
	if time.Since(start) > 10*time.Second {
		t.Error("超时没有及时杀掉进程")
	}
	st = d.taskStatus(*d.snapshotTask("t2"))
	if st.LastRC != 124 {
		t.Errorf("超时的退出码应为 124，得到 %d", st.LastRC)
	}
}

func (d *Daemon) snapshotTask(id string) *Task {
	cfg := d.snapshot()
	return cfg.task(id)
}

func TestCheckEverySetting(t *testing.T) {
	d := newTestDaemon(t)
	if got := d.snapshot().checkEvery(); got != 60*time.Second {
		t.Fatalf("默认检查间隔应为 60 秒，得到 %v", got)
	}
	if r := d.cmdCheckEvery(Request{Args: []string{"5"}}); r.OK {
		t.Error("5 秒应该被拒绝")
	}
	if r := d.cmdCheckEvery(Request{Args: []string{"abc"}}); r.OK {
		t.Error("非数字应该被拒绝")
	}
	if r := d.cmdCheckEvery(Request{Args: []string{"120"}}); !r.OK {
		t.Fatalf("设置 120 秒失败: %s", r.Msg)
	}
	if got := d.snapshot().checkEvery(); got != 120*time.Second {
		t.Fatalf("设置后应为 120 秒，得到 %v", got)
	}
	if r := d.cmdCheckEvery(Request{}); !r.OK || r.Msg == "" {
		t.Errorf("不带参数应该返回当前值: %+v", r)
	}
}

func TestMainLoopRestartsAfterCrashWithoutPolling(t *testing.T) {
	sleepBin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("系统里没有 sleep 命令")
	}
	d := newTestDaemon(t)
	if err := d.mutate(func(c *Config) error {
		c.CheckSec = 3600
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	resp := d.cmdAddProgram(Request{Data: mustJSON(t, Service{ID: "zz", Name: "测试程序", Exe: sleepBin, Args: []string{"300"}, Restart: true})})
	if !resp.OK {
		t.Fatalf("添加程序失败: %s", resp.Msg)
	}
	if _, err := lockedStart(d, "zz"); err != nil {
		t.Fatalf("启动失败: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		_, _ = lockedStop(d, "zz")
	})
	go d.mainLoop(ctx)

	s, _ := d.svcByID("zz")
	first := d.pidsOf(s)[0]
	if err := syscall.Kill(first, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "检查间隔 3600 秒时仍然靠事件立刻拉起", 10*time.Second, func() bool {
		p := d.pidsOf(s)
		return len(p) == 1 && p[0] != first
	})
}

func TestServiceTuneHelpers(t *testing.T) {
	s := Service{}
	if s.maxRestarts() != defaultMaxRestarts || s.backoffMax() != defaultBackoffMax || s.stableAfter() != defaultStable || s.stopTimeout() != defaultStopWait || s.stopSig() != syscall.SIGTERM {
		t.Fatalf("没设置时应该全部用默认值: %+v", s)
	}
	s = Service{MaxRestarts: 3, BackoffMaxSec: 5, StableSec: 7, StopTimeoutSec: 2, StopSignal: "int"}
	if s.maxRestarts() != 3 || s.backoffMax() != 5*time.Second || s.stableAfter() != 7*time.Second || s.stopTimeout() != 2*time.Second || s.stopSig() != syscall.SIGINT {
		t.Fatalf("自定义值没生效: %+v", s)
	}
	s = Service{MaxRestarts: -1, StopSignal: "HUP"}
	if s.maxRestarts() < 1000000 || s.stopSig() != syscall.SIGHUP {
		t.Fatalf("-1 应该表示不限次数: %+v", s)
	}
	if (Service{StopSignal: "QUIT"}).stopSig() != syscall.SIGQUIT {
		t.Fatal("QUIT 信号不对")
	}
	if (Service{StopSignal: "KILL"}).stopSig() != syscall.SIGTERM {
		t.Fatal("不认识的信号应该回退到 TERM")
	}
}

func TestCmdTuneValidationAndPersist(t *testing.T) {
	d := newTestDaemon(t)
	sleepBin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("系统里没有 sleep 命令")
	}
	if r := d.cmdAddProgram(Request{Data: mustJSON(t, Service{ID: "tuneapp", Name: "tuneapp", Exe: sleepBin, Args: []string{"300"}})}); !r.OK {
		t.Fatalf("添加程序失败: %s", r.Msg)
	}
	bad := []Tune{
		{MaxRestarts: intPtr(-2)},
		{MaxRestarts: intPtr(1001)},
		{BackoffMaxSec: intPtr(-1)},
		{BackoffMaxSec: intPtr(3601)},
		{StableSec: intPtr(3601)},
		{StopTimeoutSec: intPtr(301)},
		{StartDelaySec: intPtr(601)},
		{StopSignal: strPtr("KILL")},
		{Env: &[]string{"NOEQUALS"}},
		{Env: &[]string{"=novalue"}},
		{Env: &[]string{"A B=1"}},
	}
	for i, tu := range bad {
		if r := d.cmdTune(Request{Args: []string{"tuneapp"}, Data: mustJSON(t, tu)}); r.OK {
			t.Errorf("第 %d 组非法参数应该被拒绝: %+v", i, tu)
		}
	}
	if r := d.cmdTune(Request{Args: []string{"nope"}, Data: mustJSON(t, Tune{})}); r.OK {
		t.Error("不存在的服务应该报错")
	}
	good := Tune{Restart: boolPtr(true), MaxRestarts: intPtr(-1), BackoffMaxSec: intPtr(10), StableSec: intPtr(20), StopTimeoutSec: intPtr(8), StopSignal: strPtr("int"), StartDelaySec: intPtr(15), Env: &[]string{"A=b", "TZ=Asia/Shanghai"}}
	if r := d.cmdTune(Request{Args: []string{"tuneapp"}, Data: mustJSON(t, good)}); !r.OK {
		t.Fatalf("合法参数被拒绝: %s", r.Msg)
	}
	s, _ := d.svcByID("tuneapp")
	if s.MaxRestarts != -1 || s.BackoffMaxSec != 10 || s.StableSec != 20 || s.StopTimeoutSec != 8 || s.StopSignal != "INT" || s.StartDelaySec != 15 || len(s.Env) != 2 || !s.Restart {
		t.Fatalf("保存的值不对: %+v", s)
	}
	if err := d.reloadConfigFromDisk(); err != nil {
		t.Fatal(err)
	}
	onDisk := d.snapshot()
	if got := onDisk.service("tuneapp"); got == nil || got.StopSignal != "INT" || got.Env[1] != "TZ=Asia/Shanghai" {
		t.Fatalf("重新读取配置文件后设置丢了: %+v", got)
	}
	rep := d.report()
	st, _ := rep.service("tuneapp")
	if st.MaxRestarts != -1 || st.StopSignal != "INT" || len(st.Env) != 2 {
		t.Fatalf("状态里应该带上守护设置: %+v", st)
	}
}

// 1.0.73：report() 要带上守护进程自身的 PID 与常驻内存（顶栏副标题显示它）。
func TestReportIncludesDaemonPidAndMem(t *testing.T) {
	d := newTestDaemon(t)
	rep := d.report()
	if rep.DaemonPid != os.Getpid() {
		t.Fatalf("守护进程 PID 不对：got %d want %d", rep.DaemonPid, os.Getpid())
	}
	if rep.DaemonMemKB <= 0 {
		t.Fatalf("守护进程常驻内存应该是正数：got %d KB", rep.DaemonMemKB)
	}
	if rep.Version != version {
		t.Fatalf("版本号不对：got %q want %q", rep.Version, version)
	}
}

// 1.0.74：服务图标名要能存进配置、出现在 report 里；UPSERT 不带 icon 时不丢旧值；非法图标名被拒绝。
func TestServiceIconRoundTrip(t *testing.T) {
	sleepBin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("系统里没有 sleep 命令")
	}
	d := newTestDaemon(t)
	if r := d.cmdAddProgram(Request{Data: mustJSON(t, Service{ID: "iconapp", Name: "iconapp", Exe: sleepBin, Args: []string{"300"}, Icon: "globe"})}); !r.OK {
		t.Fatalf("带图标的新增被拒绝: %s", r.Msg)
	}
	st, ok := d.report().service("iconapp")
	if !ok || st.Icon != "globe" {
		t.Fatalf("report 里图标不对: %+v", st)
	}
	// UPSERT 不带 icon：旧图标要留住。
	if r := d.cmdAddProgram(Request{Data: mustJSON(t, Service{ID: "iconapp", Exe: sleepBin, Args: []string{"300"}})}); !r.OK {
		t.Fatalf("不带图标的更新被拒绝: %s", r.Msg)
	}
	st, _ = d.report().service("iconapp")
	if st.Icon != "globe" {
		t.Fatalf("UPSERT 不带 icon 时旧图标丢了: %+v", st)
	}
	// 改成另一个图标（1.0.76 的新图标名也要能存）。
	if r := d.cmdAddProgram(Request{Data: mustJSON(t, Service{ID: "iconapp", Exe: sleepBin, Args: []string{"300"}, Icon: "wifi"})}); !r.OK {
		t.Fatalf("改图标被拒绝: %s", r.Msg)
	}
	st, _ = d.report().service("iconapp")
	if st.Icon != "wifi" {
		t.Fatalf("图标没改过来: %+v", st)
	}
	// 非法图标名要被拒绝。
	if r := d.cmdAddProgram(Request{Data: mustJSON(t, Service{ID: "iconapp", Exe: sleepBin, Args: []string{"300"}, Icon: "nope"})}); r.OK {
		t.Error("非法图标名应该被拒绝")
	}
}

func TestEditProgramKeepsTune(t *testing.T) {
	sleepBin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("系统里没有 sleep 命令")
	}
	d := newTestDaemon(t)
	add := func(name string) Response {
		return d.cmdAddProgram(Request{Data: mustJSON(t, Service{ID: "zz", Name: name, Exe: sleepBin, Args: []string{"300"}, Restart: true})})
	}
	if r := add("第一版"); !r.OK {
		t.Fatal(r.Msg)
	}
	if r := d.cmdTune(Request{Args: []string{"zz"}, Data: mustJSON(t, Tune{Restart: boolPtr(true), MaxRestarts: intPtr(5), StopSignal: strPtr("HUP"), Env: &[]string{"X=1"}})}); !r.OK {
		t.Fatal(r.Msg)
	}
	if r := add("改名后"); !r.OK {
		t.Fatal(r.Msg)
	}
	s, _ := d.svcByID("zz")
	if s.Name != "改名后" || s.MaxRestarts != 5 || s.StopSignal != "HUP" || len(s.Env) != 1 {
		t.Fatalf("编辑程序后守护设置不应该丢: %+v", s)
	}
}

func TestEnvReachesProcess(t *testing.T) {
	shBin, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("系统里没有 sh")
	}
	d := newTestDaemon(t)
	out := filepath.Join(t.TempDir(), "env.txt")
	r := d.cmdAddProgram(Request{Data: mustJSON(t, Service{ID: "envp", Exe: shBin, Args: []string{"-c", "echo \"$AYU_TEST_VALUE\" > " + out + "; sleep 30"}, Env: []string{"AYU_TEST_VALUE=hello-env"}})})
	if !r.OK {
		t.Fatal(r.Msg)
	}
	if _, err := lockedStart(d, "envp"); err != nil {
		t.Fatalf("启动失败: %v", err)
	}
	t.Cleanup(func() { _, _ = lockedStop(d, "envp") })
	waitFor(t, "子进程拿到环境变量", 5*time.Second, func() bool {
		b, err := os.ReadFile(out)
		return err == nil && strings.TrimSpace(string(b)) == "hello-env"
	})
}

func TestSockIsAbstractAndPerRoot(t *testing.T) {
	a := (Paths{Root: "/x/one"}).Sock()
	b := (Paths{Root: "/x/two"}).Sock()
	if !strings.HasPrefix(a, "@ayu-") || a == b {
		t.Fatalf("socket 应该是抽象 socket（不在磁盘上留文件），且不同目录互不冲突: %q %q", a, b)
	}
	if (Paths{Root: "/x/one"}).Sock() != a {
		t.Fatal("同一个目录算出来的 socket 名字应该稳定")
	}
}

func TestQuitWithoutCancelDoesNotPanic(t *testing.T) {
	d := newTestDaemon(t)
	if r := d.dispatch(Request{Cmd: "quit"}); !r.OK {
		t.Fatalf("quit 应该返回成功: %+v", r)
	}
	called := make(chan struct{}, 1)
	d.quit = func() { called <- struct{}{} }
	if r := d.dispatch(Request{Cmd: "quit"}); !r.OK {
		t.Fatalf("quit 应该返回成功: %+v", r)
	}
	select {
	case <-called:
	case <-time.After(3 * time.Second):
		t.Fatal("quit 之后应该触发退出")
	}
}

func TestAdoptAppsOnlyWhenRestartEnabled(t *testing.T) {
	sleepBin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("系统里没有 sleep 命令")
	}
	d := newTestDaemon(t)
	proc := exec.Command(sleepBin, "30173")
	if err := proc.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = proc.Process.Kill()
		_ = proc.Wait()
	})
	if err := d.mutate(func(c *Config) error {
		c.Services = append(c.Services,
			Service{ID: "appon", Name: "开", Kind: "app", Exe: "start.sh", Match: "sleep 30173", Auto: true, Restart: true},
			Service{ID: "appoff", Name: "关", Kind: "app", Exe: "start.sh", Match: "sleep 30173", Restart: false},
			// 1.0.110（A6-P2-11，audit #4 G-P2-16）：开了崩溃重启但没开
			// 自启的应用也不认领——用户从没让守护进程管它。
			Service{ID: "appnoauto", Name: "没自启", Kind: "app", Exe: "start.sh", Match: "sleep 30173", Restart: true},
		)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "能按命令行找到进程", 3*time.Second, func() bool {
		s, _ := d.svcByID("appon")
		return len(d.pidsOf(s)) > 0
	})
	d.adoptApps()
	d.mu.Lock()
	on, off := d.desired["appon"], d.desired["appoff"]
	noauto := d.desired["appnoauto"]
	d.mu.Unlock()
	if !on {
		t.Error("开启了崩溃重启的应用，守护进程接管时应该标记为期望运行")
	}
	if off {
		t.Error("没开崩溃重启的应用不应该被标记")
	}
	if noauto {
		t.Error("没开自启的应用不应该被标记（A6-P2-11）")
	}
}

func TestLegacyTaskStateImportedSoTaskIsNotRerun(t *testing.T) {
	root := t.TempDir()
	p := Paths{Root: filepath.Join(root, "日志")}
	writeFile(t, filepath.Join(p.RunDir(), "tasks", "checkin.state"), "1763600000 2026-11-20 08:41 0\n")
	writeFile(t, filepath.Join(p.ConfDir(), "tasks.conf"), "checkin|签到|daily@08:30|/tmp|60|1|echo hi\n")
	d, err := newDaemon(p)
	if err != nil {
		t.Fatal(err)
	}
	if cfg := d.snapshot(); len(cfg.Services) != 0 || len(cfg.Tasks) != 0 {
		t.Fatalf("首次运行应为空，旧配置应由用户显式导入: %+v", cfg)
	}
	if response := d.dispatch(Request{Cmd: "legacy.import"}); !response.OK {
		t.Fatalf("显式导入失败: %s", response.Msg)
	}
	last := d.lastOf("checkin")
	if last.Day != "2026-11-20" || last.At.Unix() != 1763600000 {
		t.Fatalf("旧版的执行记录没有导入: %+v", last)
	}
	tr, perr := spec.Parse("daily@08:30")
	if perr != nil {
		t.Fatal(perr)
	}
	now := time.Date(2026, 11, 20, 12, 4, 0, 0, time.Local)
	if tr.Due(now, last, d.boot) {
		t.Error("旧版今天已经跑过，迁移后不应该在补跑窗口里再跑一次")
	}
	st := d.taskStatus(*d.snapshotTask("checkin"))
	if st.LastHM != "08:41" || st.LastRC != 0 {
		t.Errorf("状态里的上次执行不对: %+v", st)
	}
}

func TestLegacyTaskStateRejectsGarbage(t *testing.T) {
	p := Paths{Root: filepath.Join(t.TempDir(), "x")}
	for _, content := range []string{"", "abc", "0 2026-11-20 08:41 0", "1763600000 2026-11-20"} {
		writeFile(t, filepath.Join(p.RunDir(), "tasks", "bad.state"), content)
		if _, ok := legacyTaskState(p, "bad"); ok {
			t.Errorf("%q 不应该被当成有效记录", content)
		}
	}
	writeFile(t, filepath.Join(p.RunDir(), "tasks", "run.state"), "1763600000 2026-11-20 08:41 -\n")
	ts, ok := legacyTaskState(p, "run")
	if !ok || ts.RC != 255 {
		t.Errorf("没执行完的记录应该按失败处理: %+v %v", ts, ok)
	}
}
