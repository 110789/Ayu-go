//go:build linux

package main

import (
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestHomeOnlyShowsRunningButListRetainsStopped(t *testing.T) {
	t.Setenv("COLUMNS", "72")
	rep := Report{Root: t.TempDir(), Services: []SvcStatus{{ID: "up", Name: "ActiveSvc", Running: true}, {ID: "down", Name: "StoppedSvc", Running: false}, {ID: "hidden", Name: "HiddenSvc", Running: true, Hidden: true}}}
	u := &UI{rep: rep}
	out := captureUniversalOutput(t, u.drawMain)
	if !strings.Contains(out, "ActiveSvc") || strings.Contains(out, "StoppedSvc") || strings.Contains(out, "HiddenSvc") {
		t.Fatal(out)
	}
	if len(visibleServices(rep)) != 2 {
		t.Fatal("stopped registration lost")
	}
	rep.Services[0].Running = false
	u.rep = rep
	out = captureUniversalOutput(t, u.drawMain)
	if !strings.Contains(out, "暂无运行中的服务") || strings.Contains(out, "ActiveSvc") {
		t.Fatal(out)
	}
}

func guardSleepService(t *testing.T, d *Daemon, id string) Service {
	t.Helper()
	exe, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("sleep missing")
	}
	s := Service{ID: id, Name: id, Kind: "program", Exe: exe, Args: []string{"300"}, Dir: t.TempDir(), Restart: true}
	if r := d.cmdAddProgram(Request{Data: mustJSON(t, s)}); !r.OK {
		t.Fatal(r.Msg)
	}
	t.Cleanup(func() { _, _ = lockedStop(d, id) })
	return s
}

func TestGuardQueuedRestartCancelledByManualStop(t *testing.T) {
	d := logsTestDaemon(t)
	s := guardSleepService(t, d, "queued")
	d.markDesired(s.ID, true)
	d.opMu.Lock()
	d.superviseOnce() // queues restart behind the operation lock
	d.markDesired(s.ID, false)
	d.resetBackoff(s.ID)
	d.opMu.Unlock()
	time.Sleep(250 * time.Millisecond)
	if p := d.pidsOf(s); len(p) != 0 {
		t.Fatal("cancelled restart resurrected service", p)
	}
}

func TestGuardDisabledStopsRetriesAndKeepsProcess(t *testing.T) {
	d := logsTestDaemon(t)
	s := guardSleepService(t, d, "guarded")
	if _, err := lockedStart(d, s.ID); err != nil {
		t.Fatal(err)
	}
	before := d.pidsOf(s)
	tune := tuneOf(d.report().Services[0])
	tune.Restart = boolPtr(false)
	if r := d.cmdTune(Request{Args: []string{s.ID}, Data: mustJSON(t, tune)}); !r.OK {
		t.Fatal(r.Msg)
	}
	after := d.pidsOf(s)
	if len(after) != 1 || before[0] != after[0] {
		t.Fatal("guard toggle stopped running service", before, after)
	}
	if _, err := lockedStop(d, s.ID); err != nil {
		t.Fatal(err)
	}
	// Turning it on is not an implicit start for a manually stopped service.
	tune.Restart = boolPtr(true)
	if r := d.cmdTune(Request{Args: []string{s.ID}, Data: mustJSON(t, tune)}); !r.OK {
		t.Fatal(r.Msg)
	}
	d.superviseOnce()
	time.Sleep(150 * time.Millisecond)
	if len(d.pidsOf(s)) != 0 {
		t.Fatal("enabling guard started manually stopped service")
	}
}

func TestGuardRunIntentAndBudgetPersistAcrossManagerRestart(t *testing.T) {
	d := logsTestDaemon(t)
	s := guardSleepService(t, d, "recover")
	d.mu.Lock()
	d.desired[s.ID] = true
	d.rst[s.ID] = &restartInfo{Count: 2, NextTry: time.Now().Add(time.Second), Pending: true, Starting: true}
	d.mu.Unlock()
	d.saveState()
	next, err := newDaemon(d.paths)
	if err != nil {
		t.Fatal(err)
	}
	defer next.closeManagerLog()
	if !next.desired[s.ID] || next.rst[s.ID].Count != 2 || next.rst[s.ID].Starting {
		t.Fatal(next.desired, next.rst)
	}
	next.markDesired(s.ID, false)
	next.saveState()
	third, err := newDaemon(d.paths)
	if err != nil {
		t.Fatal(err)
	}
	defer third.closeManagerLog()
	if third.desired[s.ID] {
		t.Fatal("manual stop intent lost")
	}
}

func TestGuardMaximumRetriesExactAndNotResetByUnrelatedSetting(t *testing.T) {
	d := logsTestDaemon(t)
	exe, err := exec.LookPath("false")
	if err != nil {
		t.Skip("false missing")
	}
	s := Service{ID: "fail", Kind: "program", Exe: exe, Dir: t.TempDir(), Restart: true, MaxRestarts: 2}
	if err := d.mutate(func(c *Config) error { c.Services = append(c.Services, s); return nil }); err != nil {
		t.Fatal(err)
	}
	d.markDesired(s.ID, true)
	for i := 0; i < 2; i++ {
		d.mu.Lock()
		if ri := d.rst[s.ID]; ri != nil {
			ri.NextTry = time.Time{}
		}
		d.mu.Unlock()
		d.superviseOnce()
		want := i + 1
		// 1.0.159：waitReady 对无端口服务等满 2 秒才判死（给守护化真身
		// 出现留时间），一次重启尝试 = 退避 + 最长 2 秒启动，第 2 次
		// 退避 2 秒 + 启动 2 秒 = 4 秒，4 秒上限正好卡线，放宽到 8 秒。
		waitFor(t, "restart attempt", 8*time.Second, func() bool {
			d.mu.Lock()
			defer d.mu.Unlock()
			r := d.rst[s.ID]
			return r != nil && r.Count == want && !r.Starting
		})
	}
	d.mu.Lock()
	d.rst[s.ID].NextTry = time.Time{}
	d.mu.Unlock()
	d.superviseOnce()
	d.mu.Lock()
	count, gaveup := d.rst[s.ID].Count, d.rst[s.ID].GaveUp
	d.mu.Unlock()
	if count != 2 || !gaveup {
		t.Fatal(count, gaveup)
	}
	st := d.report().Services[0]
	tune := tuneOf(st)
	tune.Env = &[]string{"EXAMPLE=1"}
	if r := d.cmdTune(Request{Args: []string{s.ID}, Data: mustJSON(t, tune)}); !r.OK {
		t.Fatal(r.Msg)
	}
	d.mu.Lock()
	kept := d.rst[s.ID] != nil && d.rst[s.ID].Count == 2 && d.rst[s.ID].GaveUp
	d.mu.Unlock()
	if !kept {
		t.Fatal("environment edit silently reset retry budget")
	}
}
