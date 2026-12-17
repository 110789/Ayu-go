//go:build linux

package main

import (
	"os/exec"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestProcessExitEventWakesOnceWithoutPolling(t *testing.T) {
	exe, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip(err)
	}
	command := exec.Command(exe, "300")
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = command.Process.Kill(); _ = command.Wait() }()
	var notices int32
	events, err := newProcessEvents(func() { atomic.AddInt32(&notices, 1) })
	if err != nil {
		t.Skip(err)
	}
	defer events.close()
	identity := procInfo{PID: command.Process.Pid, Start: procStartTime(command.Process.Pid)}
	if err := events.sync(map[string]procInfo{"test": identity}); err != nil {
		t.Skip("kernel pidfd unavailable", err)
	}
	time.Sleep(150 * time.Millisecond)
	if got := atomic.LoadInt32(&notices); got != 0 {
		t.Fatal("idle process event woke scheduler", got)
	}
	_ = command.Process.Kill()
	_ = command.Wait()
	waitFor(t, "pidfd event", time.Second, func() bool { return atomic.LoadInt32(&notices) > 0 })
	time.Sleep(100 * time.Millisecond)
	if got := atomic.LoadInt32(&notices); got != 1 {
		t.Fatal("exit event spun", got)
	}
}

func TestProcessEventUnavailableUsesFallbackWithoutRetrySpin(t *testing.T) {
	command := exec.Command("/bin/sleep", "300")
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = command.Process.Kill(); _ = command.Wait() }()
	events, err := newProcessEvents(func() {})
	if err != nil {
		t.Skip(err)
	}
	defer events.close()
	calls := 0
	events.open = func(int) (int, error) { calls++; return -1, syscall.ENOSYS }
	targets := map[string]procInfo{"test": {PID: command.Process.Pid, Start: procStartTime(command.Process.Pid)}}
	if err := events.sync(targets); err == nil {
		t.Fatal("expected event unsupported error")
	}
	if err := events.sync(targets); err != nil {
		t.Fatal("same unsupported PID retried", err)
	}
	if calls != 1 {
		t.Fatal("pidfd support probed repeatedly", calls)
	}
}

func TestStableResetGetsOneDeadlineInsteadOfOneSecondPoll(t *testing.T) {
	d := logsTestDaemon(t)
	service := Service{ID: "deadline", Kind: "program", Restart: true, StableSec: 30}
	if err := d.mutate(func(c *Config) error { c.CheckSec = 180; c.Services = append(c.Services, service); return nil }); err != nil {
		t.Fatal(err)
	}
	d.mu.Lock()
	d.desired[service.ID] = true
	d.rst[service.ID] = &restartInfo{Count: 2, LastLaunch: time.Now()}
	d.mu.Unlock()
	delay := time.Until(d.nextSupervision(time.Time{}))
	if delay < 28*time.Second || delay > 31*time.Second {
		t.Fatal("stable deadline wrong", delay)
	}
}

func TestOrdinaryProgramIgnoresLegacyMatchAndTracksActualPID(t *testing.T) {
	d := logsTestDaemon(t)
	s := guardSleepService(t, d, "direct")
	if err := d.mutate(func(c *Config) error { c.service(s.ID).Match = "this-matches-nothing"; return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := lockedStart(d, s.ID); err != nil {
		t.Fatal(err)
	}
	saved, _ := d.svcByID(s.ID)
	if pids := d.pidsOf(saved); len(pids) != 1 {
		t.Fatal("ordinary program requires Match", pids)
	}
	d.mu.Lock()
	_, owned := d.children[s.ID]
	d.mu.Unlock()
	if !owned {
		t.Fatal("direct child's Wait tracking missing")
	}
}

func TestLegacyMatchingServiceCachedNotScannedEveryTick(t *testing.T) {
	d := logsTestDaemon(t)
	exe, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip(err)
	}
	command := exec.Command(exe, "31377")
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = command.Process.Kill(); _ = command.Wait() })
	service := Service{ID: "legacy", Kind: "app", Match: "sleep 31377", Restart: true}
	waitFor(t, "legacy discovery", time.Second, func() bool { return len(d.pidsOf(service)) > 0 })
	calls := 0
	injected, err := newProcessEvents(func() {})
	if err != nil {
		t.Skip(err)
	}
	defer injected.close()
	injected.open = func(pid int) (int, error) { calls++; return openProcessEvent(pid) }
	d.markDesired(service.ID, true)
	d.refreshProcessEvents(injected)
	firstCalls := calls
	d.refreshProcessEvents(injected)
	d.refreshProcessEvents(injected)
	if calls != firstCalls {
		t.Fatal("identity rescanned/reopened each tick", calls, firstCalls)
	}
	d.mu.Lock()
	cached := len(d.discovered[service.ID])
	d.mu.Unlock()
	if cached != 1 {
		t.Fatal("legacy PID not cached", cached)
	}
}

// 1.0.221：同一已死登记 PID 反复 sync 只通知一次，别让监督主循环忙转。
func TestProcessEventDeadTargetNotifiesOnce(t *testing.T) {
	var notices int32
	events, err := newProcessEvents(func() { atomic.AddInt32(&notices, 1) })
	if err != nil {
		t.Skip(err)
	}
	defer events.close()
	targets := map[string]procInfo{"dead": {PID: 999999, Start: "1"}}
	for i := 0; i < 5; i++ {
		if err := events.sync(targets); err != nil {
			t.Fatal(err)
		}
	}
	if got := atomic.LoadInt32(&notices); got != 1 {
		t.Fatal("dead target notified repeatedly", got)
	}
}
