//go:build linux

package main

import (
	"strings"
	"testing"
	"time"
)

// The CI/sandbox kernel denies CAP_WAKE_ALARM, so creation may fail here;
// that path must produce an error, never a half-open alarm. On the user's
// rooted phone creation succeeds and the timer must actually fire.
func TestWakeAlarmCreateArmFire(t *testing.T) {
	fired := make(chan struct{}, 4)
	w, err := newWakeAlarm(func() {
		select {
		case fired <- struct{}{}:
		default:
		}
	})
	if err != nil {
		t.Logf("wake alarm unavailable in this environment (expected without CAP_WAKE_ALARM): %v", err)
		return
	}
	defer w.close()
	if w.describe() == "" {
		t.Fatal("describe is empty")
	}
	w.arm(150 * time.Millisecond)
	select {
	case <-fired:
	case <-time.After(3 * time.Second):
		t.Fatal("wake alarm did not fire")
	}
	w.arm(0)  // disarm must not fire or crash
	w.close() // double close is safe (deferred close above runs again)
}

// schedStep must report the real task deadline separately from the
// fallback-capped wake time: the alarm is armed with the task deadline,
// the supervision fallback with the capped one.
func TestSchedStepReportsTaskDeadline(t *testing.T) {
	d := newTestDaemon(t)
	now := time.Now()
	added := d.cmdAddTask(Request{Data: mustJSON(t, Task{ID: "t1", Name: "整点", Trigger: "every@1h", Cmd: "true", Enabled: true, TimeoutSec: 10})})
	if !added.OK {
		t.Fatalf("add task: %s", added.Msg)
	}
	next, taskNext := d.schedStep(now)
	if taskNext.IsZero() {
		t.Fatal("taskNext is zero with an enabled task")
	}
	if !taskNext.After(next) {
		t.Fatalf("task deadline %v should be after the fallback-capped next %v", taskNext, next)
	}
	if taskNext.After(now.Add(time.Hour + time.Minute)) {
		t.Fatalf("task deadline %v is beyond the next hour", taskNext)
	}
	if next.After(now.Add(2 * time.Minute)) {
		t.Fatalf("capped next %v should stay near the check interval", next)
	}
}

func TestSchedStepNoTasksNoDeadline(t *testing.T) {
	d := newTestDaemon(t)
	_, taskNext := d.schedStep(time.Now())
	if !taskNext.IsZero() {
		t.Fatalf("taskNext = %v, want zero with no tasks", taskNext)
	}
}

func TestWakeLockRefcount(t *testing.T) {
	// /sys/power is not writable in the sandbox: acquire/release must be
	// safe no-ops and the refcount must return to zero.
	wakeLockAcquire()
	wakeLockAcquire()
	_ = wakeLockRelease()
	_ = wakeLockRelease()
	_ = wakeLockRelease() // over-release must not go negative or panic
	wakeLockState.Lock()
	refs, held := wakeLockState.refs, wakeLockState.held
	wakeLockState.Unlock()
	if refs != 0 || held {
		t.Fatalf("refs=%d held=%v, want 0/false in this environment", refs, held)
	}
	if fs := freezerState(); fs == "frozen（进程组被冻结，定时任务无法执行；请从 root 脚本/Magisk 启动守护进程）" {
		t.Fatal("test process unexpectedly frozen")
	}
}

// Regression for the 2.1.0/2.1.1 failure on the real device: the waiter
// used a bare Read on the O_NONBLOCK timerfd, got EAGAIN instantly, and
// exited before any expiry — the alarm was armed and logged as enabled,
// yet notify never fired and tasks still waited for screen-on. A plain
// CLOCK_MONOTONIC timerfd needs no CAP_WAKE_ALARM, so this path can be
// exercised anywhere, including CI.
func TestWakeAlarmWaiterActuallyFires(t *testing.T) {
	fd, err := timerfdCreate(1) // CLOCK_MONOTONIC
	if err != nil {
		t.Fatalf("monotonic timerfd: %v", err)
	}
	fired := make(chan struct{}, 4)
	w, err := startWakeAlarm(fd, 1, func() {
		select {
		case fired <- struct{}{}:
		default:
		}
	})
	if err != nil {
		t.Fatalf("start waiter: %v", err)
	}
	defer w.close()
	// The waiter must still be alive just before the deadline: an
	// EAGAIN-killed waiter would have closed done already.
	w.arm(250 * time.Millisecond)
	select {
	case <-w.done:
		t.Fatal("waiter exited before the deadline (EAGAIN regression)")
	case <-time.After(100 * time.Millisecond):
	}
	select {
	case <-fired:
	case <-time.After(3 * time.Second):
		t.Fatal("waiter did not deliver the expiry")
	}
}

// 2.1.3: the clock-set watcher rides along with the alarm. Creating a
// CLOCK_REALTIME timerfd needs no privilege, so the watcher must be
// present even in this sandbox (where the ALARM clock itself is denied).
func TestWakeAlarmHasClockWatcher(t *testing.T) {
	fd, err := timerfdCreate(1) // CLOCK_MONOTONIC: no caps needed
	if err != nil {
		t.Skipf("timerfd unavailable: %v", err)
	}
	w, err := startWakeAlarm(fd, 1, func() {})
	if err != nil {
		t.Fatalf("startWakeAlarm: %v", err)
	}
	defer w.close()
	if w.watchFd < 0 {
		t.Fatal("clock watcher fd missing; clock jumps would leave the alarm stale")
	}
	if got := w.describe(); !strings.Contains(got, "系统时间变更时自动重算") {
		t.Fatalf("describe should mention clock-jump correction, got %q", got)
	}
}
