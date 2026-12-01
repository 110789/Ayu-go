//go:build linux

package main

import (
	"context"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

func TestGuardEventSchedulingRetainsOriginalFallbackInterval(t *testing.T) {
	d := logsTestDaemon(t)
	s := guardSleepService(t, d, "health")
	if err := d.mutate(func(c *Config) error { c.CheckSec = 180; return nil }); err != nil {
		t.Fatal(err)
	}
	d.markDesired(s.ID, true)
	if got := d.supervisionInterval(); got != 180*time.Second {
		t.Fatal(got)
	}
	d.markDesired(s.ID, false)
	if got := d.supervisionInterval(); got != 180*time.Second {
		t.Fatal(got)
	}
}

func TestGuardAdoptedProcessDiesWithoutWaitCallbackAndRecovers(t *testing.T) {
	d := logsTestDaemon(t)
	s := guardSleepService(t, d, "adopted")
	if err := d.mutate(func(c *Config) error { c.CheckSec = 180; return nil }); err != nil {
		t.Fatal(err)
	}
	// This process was NOT started/reaped by d: after a manager replacement it
	// has exactly the same no-Wait-callback relationship as the user's service.
	command := exec.Command(s.Exe, s.Args...)
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	first := command.Process.Pid
	defer func() { _ = command.Process.Kill(); _ = command.Wait() }()
	d.mu.Lock()
	d.procs[s.ID] = procInfo{PID: first, Start: procStartTime(first), At: time.Now().Unix()}
	d.desired[s.ID] = true
	d.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); d.mainLoop(ctx) }()
	defer func() { cancel(); <-done }()
	time.Sleep(200 * time.Millisecond)
	if err := command.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = command.Wait()
	waitFor(t, "adopted PID health poll before 180-second task interval", 4*time.Second, func() bool { p := d.pidsOf(s); return len(p) == 1 && p[0] != first })
}

func TestGuardStableResetPersistsAndKeepsFullRetryBudget(t *testing.T) {
	d := logsTestDaemon(t)
	s := guardSleepService(t, d, "stable")
	if err := d.mutate(func(c *Config) error { c.CheckSec = 180; return nil }); err != nil {
		t.Fatal(err)
	}
	d.mu.Lock()
	d.desired[s.ID] = true
	d.rst[s.ID] = &restartInfo{Count: 2, LastLaunch: time.Now().Add(-31 * time.Second)}
	d.mu.Unlock()
	if !d.noteStable(s) {
		t.Fatal("stable reset did not clear counter")
	}
	d.saveState()
	next, err := newDaemon(d.paths)
	if err != nil {
		t.Fatal(err)
	}
	defer next.closeManagerLog()
	if next.rst[s.ID] != nil {
		t.Fatal("cleared count reappeared after restart")
	}
}

func TestEnablingGuardRepairsStaleIntentOnlyForRunningService(t *testing.T) {
	d := logsTestDaemon(t)
	s := guardSleepService(t, d, "intent")
	if _, err := lockedStart(d, s.ID); err != nil {
		t.Fatal(err)
	}
	d.markDesired(s.ID, false)
	status := d.report().Services[0]
	if r := d.cmdTune(Request{Args: []string{s.ID}, Data: mustJSON(t, tuneOf(status))}); !r.OK {
		t.Fatal(r.Msg)
	}
	d.mu.Lock()
	want := d.desired[s.ID]
	d.mu.Unlock()
	if !want {
		t.Fatal("enabled running service not monitored")
	}
}
