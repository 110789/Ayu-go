package main

import (
	"fmt"
	"net"
	"testing"
	"time"
)

// 1.0.221 全量审查回归：Go 第二轮审查修复项。

func TestSplitShellWordsOperators(t *testing.T) {
	if got := startCmdScriptPath("/opt/x/run.sh; sleep 1"); got != "/opt/x/run.sh" {
		t.Fatalf("分号后脚本路径抠错: %q", got)
	}
	if got := startCmdScriptPath("cd /opt/x && ./run.sh"); got != "./run.sh" {
		t.Fatalf("&& 后脚本路径抠错: %q", got)
	}
	if got := startCmdScriptPath("nohup /opt/x/run.sh | tee log"); got != "/opt/x/run.sh" {
		t.Fatalf("管道前脚本路径抠错: %q", got)
	}
}

func TestClearTaskProcIfIdentity(t *testing.T) {
	d := newTestDaemon(t)
	d.mu.Lock()
	d.taskProcs = map[string]int{"j": 222}
	d.taskProcStarts = map[string]string{"j": "new"}
	d.mu.Unlock()
	d.clearTaskProcIf("j", 111, "old") // 上一轮不能删下一轮登记
	d.mu.Lock()
	if d.taskProcs["j"] != 222 {
		t.Fatal("上一轮误删了下一轮的 PID 登记")
	}
	d.mu.Unlock()
	d.clearTaskProcIf("j", 222, "new")
	d.mu.Lock()
	_, ok := d.taskProcs["j"]
	d.mu.Unlock()
	if ok {
		t.Fatal("本轮登记应被清掉")
	}
}

func TestSchedStepBusyAndSkipStillArmAlarm(t *testing.T) {
	d := newTestDaemon(t)
	now := time.Now()
	if r := d.cmdAddTask(Request{Data: mustJSON(t, Task{ID: "busy", Name: "忙", Trigger: "every@1h", Cmd: "true", Enabled: true, TimeoutSec: 10})}); !r.OK {
		t.Fatalf("add busy: %s", r.Msg)
	}
	d.mu.Lock()
	d.running["busy"] = true
	d.tstate["busy"] = TaskState{LastUnix: now.Add(-2 * time.Hour).Unix()}
	d.mu.Unlock()
	_, taskNext := d.schedStep(now)
	if taskNext.IsZero() || !taskNext.After(now) {
		t.Fatalf("busy 任务也应布下一次闹钟，得到 %v", taskNext)
	}

	d2 := newTestDaemon(t)
	day := time.Date(now.Year(), now.Month(), now.Day(), 10, 0, 0, 0, now.Location())
	if r := d2.cmdAddTask(Request{Data: mustJSON(t, Task{ID: "skip", Name: "新", Trigger: "daily@09:00", Cmd: "true", Enabled: true, TimeoutSec: 10})}); !r.OK {
		t.Fatalf("add skip: %s", r.Msg)
	}
	d2.mu.Lock()
	for i := range d2.cfg.Tasks {
		if d2.cfg.Tasks[i].ID == "skip" {
			d2.cfg.Tasks[i].CreatedUnix = day.Add(-30 * time.Minute).Unix() // 09:30 建，目标 09:00 已过
		}
	}
	d2.mu.Unlock()
	_, taskNext = d2.schedStep(day)
	want := day.Add(23 * time.Hour) // 次日 09:00
	if !taskNext.Equal(want) {
		t.Fatalf("新建跳过补跑的任务应布次日闹钟，得到 %v want %v", taskNext, want)
	}
}

func TestExecTaskBackgroundPipeDoesNotHang(t *testing.T) {
	d := newTestDaemon(t)
	task := Task{ID: "bg", Name: "bg", Trigger: "every@1h", Cmd: "sleep 5 & echo ok", Enabled: true, TimeoutSec: 30}
	d.mu.Lock()
	d.running["bg"] = true
	d.mu.Unlock()
	start := time.Now()
	rc, _ := d.execTask(task, false)
	if rc != 0 {
		t.Fatalf("rc=%d", rc)
	}
	if time.Since(start) > 4*time.Second {
		t.Fatalf("后台孙进程持有 pipe 时任务挂了 %v", time.Since(start))
	}
}

func TestRunStopCmdBackgroundPipeDoesNotHang(t *testing.T) {
	d := newTestDaemon(t)
	s := Service{ID: "x", Name: "x", Kind: "program", StopCmd: "sleep 5 & echo ok", StopTimeoutSec: 10}
	start := time.Now()
	d.runStopCmd(s)
	if time.Since(start) > 4*time.Second {
		t.Fatalf("StopCmd 后台孙进程持有 pipe 时挂了 %v", time.Since(start))
	}
}

func TestPortOwnCacheTTL(t *testing.T) {
	d := newTestDaemon(t)
	s := Service{ID: "p", Name: "p", Port: 18080}
	d.mu.Lock()
	d.portOwn = map[string]portOwnEntry{"p": {at: time.Now().Add(-time.Minute), port: 18080, pids: []int{1}, held: true, anyListen: true}}
	d.mu.Unlock()
	if _, hit := d.cachedPortUp(s, []int{1}); hit {
		t.Fatal("过期端口归属缓存不应命中")
	}
	d.mu.Lock()
	d.portOwn["p"] = portOwnEntry{at: time.Now(), port: 18080, pids: []int{1}, held: true, anyListen: true}
	d.mu.Unlock()
	if up, hit := d.cachedPortUp(s, []int{1}); !hit || !up {
		t.Fatal("新鲜缓存应命中")
	}
}

func TestProbeHealthIPv6Only(t *testing.T) {
	ln, err := net.Listen("tcp", "[::1]:0")
	if err != nil {
		t.Skipf("无 IPv6 回环: %v", err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	s := Service{HealthKind: "port", HealthTarget: fmt.Sprint(port)}
	if !probeHealth(s) {
		t.Fatal("只绑 [::1] 的服务探活应通过")
	}
}
