//go:build linux

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"ayu/internal/spec"
)

// P0-1：退避是真的等——superviseOnce 后 300ms 内不拉起，1 秒后才拉。
func TestBackoffDelayActuallyWaits(t *testing.T) {
	d := newTestDaemon(t)
	falseBin, err := exec.LookPath("false")
	if err != nil {
		t.Skip("系统里没有 false 命令")
	}
	if err := d.mutate(func(c *Config) error {
		c.Services = append(c.Services, Service{ID: "flap", Kind: "program", Exe: falseBin, Dir: t.TempDir(), Restart: true})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	d.markDesired("flap", true)
	d.superviseOnce()
	time.Sleep(300 * time.Millisecond)
	d.mu.Lock()
	ri := d.rst["flap"]
	count, starting := 0, false
	if ri != nil {
		count, starting = ri.Count, ri.Starting
	}
	d.mu.Unlock()
	if count != 1 || !starting {
		t.Fatalf("退避等待中应 Count=1/Starting=true，得到 %d/%v", count, starting)
	}
	// 1 秒退避到期后第 1 次尝试跑完（false 立刻退出），Starting 清掉。
	waitFor(t, "第 1 次退避重启跑完", 5*time.Second, func() bool {
		d.mu.Lock()
		defer d.mu.Unlock()
		r := d.rst["flap"]
		return r != nil && r.Count == 1 && !r.Starting
	})
}

// P0-2：start 为空按未运行处理。
func TestProcAliveEmptyStartIsDead(t *testing.T) {
	if procAlive(os.Getpid(), "") {
		t.Fatal("start 为空应判未运行")
	}
	if !procAlive(os.Getpid(), procStartTime(os.Getpid())) {
		t.Fatal("本进程带真实 start 应判运行")
	}
}

// P0-3：Match 只认锚定命中；通用词出现在别进程的参数里不认。
func TestScanCmdlineAnchored(t *testing.T) {
	sleepBin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("系统里没有 sleep 命令")
	}
	// sh -c 里含 "node" 这个词，但 argv0/exe 都是 sh：不应被认成服务。
	// 用每次运行唯一的时长，免得之前失败运行残留的 sleep 干扰扫描。
	num := 31000 + int(time.Now().UnixNano()%1000)
	marker := fmt.Sprintf("sleep %d", num)
	decoy := exec.Command("sh", "-c", "echo node; sleep "+fmt.Sprint(num))
	if err := decoy.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = decoy.Process.Kill()
		_ = decoy.Wait()
		for _, pid := range scanCmdline(marker) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	time.Sleep(200 * time.Millisecond)
	if got := scanCmdline("node"); len(got) != 0 {
		t.Fatalf("参数里的通用词不应被锚定命中: %v", got)
	}
	// 真正的 sleep 进程：argv0 就是 sleep，"sleep <时长>" 应只扫到它，
	// 不应把 sh 父进程也算进来；纯数字没有程序名可锚定，不认。
	got := scanCmdline(marker)
	if len(got) != 1 || got[0] == decoy.Process.Pid {
		t.Fatalf("应只扫到 sleep 子进程: %v (sh=%d)", got, decoy.Process.Pid)
	}
	if got := scanCmdline(fmt.Sprint(num)); len(got) != 0 {
		t.Fatalf("纯数字 Match 没有程序名可锚定，不应命中: %v", got)
	}
	if got := scanCmdline("no"); len(got) != 0 {
		t.Fatalf("短于 3 字符的 Match 不应扫描: %v", got)
	}
	_ = sleepBin
}

// P1-3：kind="app" 保留，编辑 app 服务不再被拒绝。
func TestKindAppPreservedAndEditable(t *testing.T) {
	d := newTestDaemon(t)
	dir := t.TempDir()
	script := filepath.Join(dir, "run.sh")
	writeFile(t, script, "#!/bin/sh\nexec sleep 300\n")
	add := func() Response {
		return d.cmdAddProgram(Request{Data: mustJSON(t, Service{ID: "legacy", Name: "旧应用", Kind: "app", Exe: script, Dir: dir, Restart: true})})
	}
	if r := add(); !r.OK {
		t.Fatal(r.Msg)
	}
	s, _ := d.svcByID("legacy")
	if s.Kind != "app" {
		t.Fatalf("kind=app 应保留，得到 %q", s.Kind)
	}
	if r := add(); !r.OK {
		t.Fatalf("编辑 app 服务不应被拒绝: %s", r.Msg)
	}
}

// P2-7：填了 StartCmd 时 exe 不校验存在性，可为空。
func TestStartCmdSkipsExeExistence(t *testing.T) {
	d := newTestDaemon(t)
	if r := d.cmdAddProgram(Request{Data: mustJSON(t, Service{ID: "cmdonly", Name: "纯命令", Exe: "", StartCmd: "echo hi", Restart: false})}); !r.OK {
		t.Fatalf("纯命令服务应能建: %s", r.Msg)
	}
	if r := d.cmdAddProgram(Request{Data: mustJSON(t, Service{ID: "cmdonly2", Name: "纯命令2", Exe: "/nonexistent/nope", StartCmd: "echo hi", Restart: false})}); !r.OK {
		t.Fatalf("StartCmd 服务不应校验 exe 存在: %s", r.Msg)
	}
	if r := d.cmdAddProgram(Request{Data: mustJSON(t, Service{ID: "bad", Name: "坏", Exe: "relative/path", Restart: false})}); r.OK {
		t.Fatal("没填 StartCmd 时相对路径仍应拒绝")
	}
}

// P1-10：svc.tune 局部更新不重置其余项。
func TestTunePartialUpdateKeepsOthers(t *testing.T) {
	d := newTestDaemon(t)
	sleepBin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("系统里没有 sleep 命令")
	}
	if r := d.cmdAddProgram(Request{Data: mustJSON(t, Service{ID: "zz", Name: "zz", Exe: sleepBin, Args: []string{"300"}})}); !r.OK {
		t.Fatal(r.Msg)
	}
	full := Tune{Restart: boolPtr(true), MaxRestarts: intPtr(5), BackoffMaxSec: intPtr(10), StableSec: intPtr(20), StopTimeoutSec: intPtr(8), StopSignal: strPtr("HUP"), StartDelaySec: intPtr(15), Env: &[]string{"X=1"}}
	if r := d.cmdTune(Request{Args: []string{"zz"}, Data: mustJSON(t, full)}); !r.OK {
		t.Fatal(r.Msg)
	}
	partial := Tune{MaxRestarts: intPtr(3)}
	if r := d.cmdTune(Request{Args: []string{"zz"}, Data: mustJSON(t, partial)}); !r.OK {
		t.Fatal(r.Msg)
	}
	s, _ := d.svcByID("zz")
	if s.MaxRestarts != 3 || s.BackoffMaxSec != 10 || s.StableSec != 20 || s.StopTimeoutSec != 8 || s.StopSignal != "HUP" || s.StartDelaySec != 15 || len(s.Env) != 1 || !s.Restart {
		t.Fatalf("局部更新不应重置其余项: %+v", s)
	}
}

// P1-9：svc.add/task.add 的 UPSERT 只改显式给出的字段。
func TestUpsertOnlyAppliesPresentFields(t *testing.T) {
	d := newTestDaemon(t)
	sleepBin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("系统里没有 sleep 命令")
	}
	if r := d.cmdAddProgram(Request{Data: mustJSON(t, Service{ID: "zz", Name: "zz", Exe: sleepBin, Args: []string{"300"}, Auto: true, Restart: true, Log: true})}); !r.OK {
		t.Fatal(r.Msg)
	}
	if r := d.cmdTune(Request{Args: []string{"zz"}, Data: mustJSON(t, Tune{Restart: boolPtr(true), MaxRestarts: intPtr(5)})}); !r.OK {
		t.Fatal(r.Msg)
	}
	// 只发 id+exe 的部分请求：Auto/调参都不应被重置。
	raw, _ := json.Marshal(map[string]any{"id": "zz", "exe": sleepBin, "args": []string{"300"}})
	if r := d.cmdAddProgram(Request{Data: raw}); !r.OK {
		t.Fatal(r.Msg)
	}
	s, _ := d.svcByID("zz")
	if !s.Auto || !s.Restart || s.MaxRestarts != 5 {
		t.Fatalf("部分更新不应重置未给字段: %+v", s)
	}
	// 任务同理：只发 id+cmd，不应把 timeout 重置为默认、把停用改启用。
	if r := d.cmdAddTask(Request{Data: mustJSON(t, Task{ID: "job", Name: "job", Trigger: "every@1h", Cmd: "echo hi", TimeoutSec: 60, Enabled: false})}); !r.OK {
		t.Fatal(r.Msg)
	}
	raw, _ = json.Marshal(map[string]any{"id": "job", "cmd": "echo yo"})
	if r := d.cmdAddTask(Request{Data: raw}); !r.OK {
		t.Fatal(r.Msg)
	}
	tk := d.snapshotTask("job")
	if tk.TimeoutSec != 60 || tk.Enabled || tk.Cmd != "echo yo" {
		t.Fatalf("任务部分更新不应重置未给字段: %+v", tk)
	}
}

// P1-11：手动 task.run 不吃掉当天定时触发。
func TestManualRunDoesNotEatScheduled(t *testing.T) {
	tr := mustParseSpec(t, "daily@08:30")
	boot := time.Date(2026, 11, 18, 0, 0, 0, 0, time.UTC)
	now := time.Date(2026, 11, 18, 9, 0, 0, 0, time.UTC)
	// 手动跑过（Day=今天，SchedDay 仍是昨天）：定时仍应触发。
	if !tr.Due(now, spec.Last{At: now.Add(-time.Hour), Day: "2026-11-18", SchedDay: "2026-11-17"}, boot) {
		t.Fatal("手动跑过后当天定时仍应触发")
	}
	// 定时跑过（SchedDay=今天）：不再触发。
	if tr.Due(now, spec.Last{At: now.Add(-time.Hour), Day: "2026-11-18", SchedDay: "2026-11-18"}, boot) {
		t.Fatal("定时跑过后当天不应再触发")
	}
	d := newTestDaemon(t)
	task := Task{ID: "daily", Name: "每日", Trigger: "daily@08:30", Cmd: "true", Enabled: true}
	if r := d.cmdAddTask(Request{Data: mustJSON(t, task)}); !r.OK {
		t.Fatal(r.Msg)
	}
	if !d.beginTask(task, true) {
		t.Fatal("手动 beginTask")
	}
	d.finishTask("daily", 0)
	d.mu.Lock()
	schedDay := d.tstate["daily"].SchedDay
	day := d.tstate["daily"].Day
	d.mu.Unlock()
	if schedDay != "" {
		t.Fatalf("手动执行不应写 SchedDay，得到 %q", schedDay)
	}
	if day == "" {
		t.Fatal("手动执行应更新展示用的 Day")
	}
}

func mustParseSpec(t *testing.T, s string) spec.Trigger {
	t.Helper()
	tr, err := spec.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return tr
}

// P1-13：month@31 在没有 31 号的月份兜底到月末；Next 覆盖闰年。
func TestMonth31FallsBackToMonthEnd(t *testing.T) {
	tr := mustParseSpec(t, "month@31@08:00")
	boot := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	// 2026-02-28（2 月只有 28 天）08:30 应触发。
	if !tr.Due(time.Date(2026, 2, 28, 8, 30, 0, 0, time.UTC), spec.Last{}, boot) {
		t.Fatal("month@31 在 2 月应兜底到 28 日执行")
	}
	if tr.Due(time.Date(2026, 2, 27, 8, 30, 0, 0, time.UTC), spec.Last{}, boot) {
		t.Fatal("2 月 27 日不应触发 month@31")
	}
	// month@29 的下一次：2028-03-01 之后是 2028-03-29（29 号在 3 月
	// 本来就有）；2 月没有 29 号时兜底到月末，不会静默跳过。
	tr29 := mustParseSpec(t, "month@29@09:00")
	got, ok := tr29.Next(time.Date(2028, 3, 1, 0, 0, 0, 0, time.UTC), spec.Last{}, boot)
	if !ok || !got.Equal(time.Date(2028, 3, 29, 9, 0, 0, 0, time.UTC)) {
		t.Fatalf("month@29 下次应是 2028-03-29，得到 %v %v", got, ok)
	}
	if !tr29.Due(time.Date(2029, 2, 28, 9, 30, 0, 0, time.UTC), spec.Last{}, boot) {
		t.Fatal("month@29 在平年 2 月应兜底到 28 日执行")
	}
}

// P1-12：every@ 从未跑过时以任务创建时间锚定，不以守护进程启动时间算。
func TestEveryUsesCreatedAnchorNotBoot(t *testing.T) {
	d := newTestDaemon(t)
	// 任务 7 小时前创建、每 6 小时跑一次：守护进程刚启动也应立即触发。
	task := Task{ID: "ev", Name: "每隔", Trigger: "every@6h", Cmd: "true", Enabled: true, CreatedUnix: time.Now().Add(-7 * time.Hour).Unix()}
	if err := d.mutate(func(c *Config) error {
		c.Tasks = append(c.Tasks, task)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	d.schedStep(time.Now())
	waitFor(t, "every 任务按创建时间锚定触发", 3*time.Second, func() bool {
		return d.taskStatus(task).LastUnix > 0
	})
	// 等任务跑完再结束：execTask  goroutine 还拿着任务日志文件时
	// TempDir 清理会报目录非空（-race 下更慢，更容易撞上）。
	waitFor(t, "every 任务跑完", 3*time.Second, func() bool {
		return !d.taskStatus(task).Running
	})
}

// P2-8：TimeoutSec 上限 86400。
func TestTaskTimeoutCap(t *testing.T) {
	d := newTestDaemon(t)
	if r := d.cmdAddTask(Request{Data: mustJSON(t, Task{ID: "big", Trigger: "every@1h", Cmd: "true", TimeoutSec: 86401, Enabled: true})}); r.OK {
		t.Fatal("超时 86401 应被拒绝")
	}
	if r := d.cmdAddTask(Request{Data: mustJSON(t, Task{ID: "ok", Trigger: "every@1h", Cmd: "true", TimeoutSec: 86400, Enabled: true})}); !r.OK {
		t.Fatalf("超时 86400 应通过: %s", r.Msg)
	}
}

// P1-7：长 StartDelay 不堵后面的自启服务。
func TestBootSequenceParallel(t *testing.T) {
	d := newTestDaemon(t)
	if err := d.mutate(func(c *Config) error {
		c.Services = append(c.Services,
			Service{ID: "slow", Name: "慢", Exe: "/bin/true", Auto: true, StartDelaySec: 2},
			Service{ID: "fast", Name: "快", Exe: "/bin/true", Auto: true},
		)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	type call struct {
		id string
		at time.Time
	}
	var calls []call
	var mu sync.Mutex
	d.bootStartFn = func(id string) (string, error) {
		mu.Lock()
		calls = append(calls, call{id, time.Now()})
		mu.Unlock()
		return "ok", nil
	}
	begin := time.Now()
	d.bootSequence()
	if elapsed := time.Since(begin); elapsed > 5*time.Second {
		t.Fatalf("并行开机序列不应超过 5 秒: %v", elapsed)
	}
	mu.Lock()
	defer mu.Unlock()
	var fastAt, slowAt time.Time
	for _, c := range calls {
		if c.id == "fast" {
			fastAt = c.at
		}
		if c.id == "slow" {
			slowAt = c.at
		}
	}
	if fastAt.IsZero() || slowAt.IsZero() {
		t.Fatal("两个服务都应被拉起", calls)
	}
	if fastAt.Sub(begin) > time.Second {
		t.Fatalf("后面的快服务不应等慢服务的 2 秒延迟: 等了 %v", fastAt.Sub(begin))
	}
	if slowAt.Sub(begin) < 1500*time.Millisecond {
		t.Fatalf("慢服务应等自己的延迟: 只等了 %v", slowAt.Sub(begin))
	}
}

// P1-8：GaveUp 写持久告警，report 里能看到。
func TestGaveUpAlertPersisted(t *testing.T) {
	d := logsTestDaemon(t)
	falseBin, err := exec.LookPath("false")
	if err != nil {
		t.Skip("系统里没有 false 命令")
	}
	if err := d.mutate(func(c *Config) error {
		c.Services = append(c.Services, Service{ID: "fail", Kind: "program", Exe: falseBin, Dir: t.TempDir(), Restart: true, MaxRestarts: 1})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	d.markDesired("fail", true)
	d.superviseOnce()
	waitFor(t, "第 1 次重启尝试跑完", 5*time.Second, func() bool {
		d.mu.Lock()
		defer d.mu.Unlock()
		r := d.rst["fail"]
		return r != nil && r.Count == 1 && !r.Starting
	})
	d.mu.Lock()
	if ri := d.rst["fail"]; ri != nil {
		ri.NextTry = time.Time{}
	}
	d.mu.Unlock()
	d.superviseOnce()
	rep := d.report()
	if len(rep.Alerts) == 0 {
		t.Fatal("放弃重启后 report 里应有持久告警")
	}
	if !strings.Contains(rep.Alerts[0], "fail") && !strings.Contains(rep.Alerts[0], "已达连续重启上限") {
		t.Fatalf("告警内容不对: %v", rep.Alerts)
	}
	// 重启守护进程后告警还在（state 文件里留着）。
	next, err := newDaemon(d.paths)
	if err != nil {
		t.Fatal(err)
	}
	defer next.closeManagerLog()
	if len(next.report().Alerts) == 0 {
		t.Fatal("重启后持久告警应还在")
	}
}

// P2-11：state.json 损坏记日志并改名备份，不静默丢弃。
func TestCorruptStateBackedUp(t *testing.T) {
	root := t.TempDir()
	p := Paths{Root: filepath.Join(root, "Ayu日志")}
	d, err := newDaemon(p)
	if err != nil {
		t.Fatal(err)
	}
	d.closeManagerLog()
	writeFile(t, p.StateFile(), "{坏掉的 state")
	next, err := newDaemon(p)
	if err != nil {
		t.Fatalf("损坏的 state 不应让守护进程起不来: %v", err)
	}
	defer next.closeManagerLog()
	backups, _ := filepath.Glob(p.StateFile() + ".corrupt-*")
	if len(backups) == 0 {
		t.Fatal("损坏的 state.json 应改名备份")
	}
}

// P2-12：无 state 文件时按冷启动。
func TestNoStateFileIsColdStart(t *testing.T) {
	d := newTestDaemon(t)
	if !d.coldStart {
		t.Fatal("首次启动（无 state 文件）应按冷启动")
	}
}

// P0-4：readConfigAtPaths 不改写用户配置。
func TestReadConfigDoesNotRewrite(t *testing.T) {
	p := Paths{Root: t.TempDir()}
	if err := p.ensure(); err != nil {
		t.Fatal(err)
	}
	path := p.ConfigFile()
	// 配置里残留存储绑定、定位文件不存在：读操作不应把它清掉写回。
	raw := `{"version":1,"check_sec":60,"storage_dir":"/tmp/nowhere","storage_layout":"categorized-v1","services":[],"tasks":[]}`
	writeFile(t, path, raw)
	before, _ := os.ReadFile(path)
	if _, _, err := readConfigAtPaths(p); err == nil {
		t.Fatal("绑定与定位不一致应报错")
	}
	after, _ := os.ReadFile(path)
	if string(before) != string(after) {
		t.Fatalf("读配置不应改写文件:\nbefore %s\nafter %s", before, after)
	}
}

// P1-15：被打断的任务下次启动标“上次未完成”，不是 RC 255。
func TestInterruptedTaskNotMarkedFailed(t *testing.T) {
	d := newTestDaemon(t)
	task := Task{ID: "job", Name: "job", Trigger: "every@1h", Cmd: "sleep 30", Enabled: true}
	if r := d.cmdAddTask(Request{Data: mustJSON(t, task)}); !r.OK {
		t.Fatal(r.Msg)
	}
	if !d.beginTask(task, false) {
		t.Fatal("beginTask")
	}
	d.waitRunningTasks(0)
	st := d.taskStatus(task)
	if !st.Interrupted || st.LastRC != -1 {
		t.Fatalf("被打断的任务应标未完成 RC=-1，得到 %+v", st)
	}
	d.saveState()
	next, err := newDaemon(d.paths)
	if err != nil {
		t.Fatal(err)
	}
	defer next.closeManagerLog()
	st = next.taskStatus(task)
	if !st.Interrupted || st.LastRC != -1 {
		t.Fatalf("重启后仍应标未完成而不是 255，得到 %+v", st)
	}
}
