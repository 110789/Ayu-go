//go:build linux

package main

import (
	"errors"
	"fmt"
	"log"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

// A wake alarm is a timerfd on an ALARM clock. Unlike the Go runtime's
// timers (CLOCK_MONOTONIC, which pauses while the device is suspended),
// an ALARM timerfd is backed by the kernel alarmtimer and the RTC: it
// counts through suspend and wakes the device at the deadline. That is
// what scheduled tasks need under Android Doze — without it a task whose
// deadline passes while the screen is off only runs at the next wakeup.
//
// Creating one needs CAP_WAKE_ALARM, which the root user Ayu normally
// runs as has; unprivileged app UIDs get EPERM and keep the old behavior.
// Only task deadlines are armed — never the supervision fallback — so the
// device is not woken every check interval.

const (
	clockRealtimeAlarm = 8
	clockBoottimeAlarm = 9

	tfdCloexec  = 0o2000000 // O_CLOEXEC (generic Linux ABI, incl. arm64)
	tfdNonblock = 0o0004000 // O_NONBLOCK

	tfdTimerAbstime     = 1 // TFD_TIMER_ABSTIME
	tfdTimerCancelOnSet = 2 // TFD_TIMER_CANCEL_ON_SET

	clockRealtime = 0
)

type itimerspec struct {
	Interval syscall.Timespec
	Value    syscall.Timespec
}

type wakeAlarm struct {
	mu                  sync.Mutex
	fd                  int
	clock               int
	notify              func()
	done                chan struct{}
	closed              bool
	epfd                int
	stopRead, stopWrite int
	watchFd             int // CLOCK_REALTIME cancel-on-set watcher, -1 when unavailable
}

func timerfdCreate(clock int) (int, error) {
	fd, _, errno := syscall.Syscall(syscall.SYS_TIMERFD_CREATE, uintptr(clock), uintptr(tfdCloexec|tfdNonblock), 0)
	if errno != 0 {
		return -1, errno
	}
	return int(fd), nil
}

func timerfdSettimeFlags(fd, flags int, spec *itimerspec) error {
	_, _, errno := syscall.Syscall(syscall.SYS_TIMERFD_SETTIME, uintptr(fd), uintptr(flags), uintptr(unsafe.Pointer(spec)))
	if errno != 0 {
		return errno
	}
	return nil
}

// armClockWatcher (re)arms the clock-set watcher: a CLOCK_REALTIME
// timerfd set to a far-future absolute time with TFD_TIMER_CANCEL_ON_SET.
// It never fires on schedule; instead the kernel cancels it (read returns
// ECANCELED) whenever the system wall clock is set — NTP stepping, manual
// time change, carrier time update. The main alarm is armed with a
// relative duration derived from the wall-clock deadline, so after a
// clock jump the armed deadline would be stale; the watcher's cancel
// event kicks the main loop, which recomputes the deadline and re-arms.
func armClockWatcher(fd int) {
	spec := itimerspec{Value: syscall.Timespec{Sec: time.Now().AddDate(10, 0, 0).Unix()}}
	_ = timerfdSettimeFlags(fd, tfdTimerAbstime|tfdTimerCancelOnSet, &spec)
}

// onWakeAlarm is the shared alarm callback: grab a wakelock first so the
// main loop stays awake long enough to notice due tasks (which then hold
// the lock for their own duration), then kick the loop.
func (d *Daemon) onWakeAlarm() {
	if !wakeLockAcquire() {
		// 桥接锁是“闹钟唤醒 → 调度步拿到 CPU”的关键窗口：拿不到时
		// 任务启动可能被挂起拖到下次唤醒，失败要记一笔（节流，同
		// execTask 的 wakeErrLast 做法；G-P2-64）。refs 即使失败也已
		// 计数，下面的释放 goroutine 仍与之配对，不用另行处理。
		d.mu.Lock()
		due := time.Since(d.wakeErrLast) > 10*time.Minute
		if due {
			d.wakeErrLast = time.Now()
		}
		d.mu.Unlock()
		if due {
			d.lg.Printf("唤醒闹钟触发时唤醒锁获取失败: %v（任务启动可能被挂起拖到下次唤醒）", wakeLockErr())
		}
	}
	go func() {
		time.Sleep(15 * time.Second)
		if err := wakeLockRelease(); err != nil {
			d.lg.Printf("唤醒锁释放失败（已重试一次），锁仍被持有: %v", err)
		}
	}()
	d.kick()
}

func newWakeAlarm(notify func()) (*wakeAlarm, error) {
	switch runtime.GOARCH {
	case "arm64", "amd64", "386", "arm", "riscv64":
	default:
		return nil, syscall.ENOSYS
	}
	var lastErr error
	for _, clock := range []int{clockBoottimeAlarm, clockRealtimeAlarm} {
		fd, err := timerfdCreate(clock)
		if err != nil {
			lastErr = err
			continue
		}
		w, err := startWakeAlarm(fd, clock, notify)
		if err != nil {
			lastErr = err
			_ = syscall.Close(fd)
			continue
		}
		return w, nil
	}
	return nil, fmt.Errorf("唤醒闹钟不可用（需要 CAP_WAKE_ALARM，root 运行才有）: %w", lastErr)
}

// startWakeAlarm starts the waiter goroutine for an already-created
// timerfd. It is separate from newWakeAlarm so tests can drive it with a
// plain CLOCK_MONOTONIC timerfd, which needs no CAP_WAKE_ALARM.
func startWakeAlarm(fd, clock int, notify func()) (*wakeAlarm, error) {
	ep, err := syscall.EpollCreate1(syscall.EPOLL_CLOEXEC)
	if err != nil {
		return nil, err
	}
	pipe := make([]int, 2)
	if err := syscall.Pipe2(pipe, syscall.O_CLOEXEC|syscall.O_NONBLOCK); err != nil {
		_ = syscall.Close(ep)
		return nil, err
	}
	w := &wakeAlarm{fd: fd, clock: clock, notify: notify, done: make(chan struct{}), epfd: ep, stopRead: pipe[0], stopWrite: pipe[1], watchFd: -1}
	// The clock watcher needs no privilege (plain CLOCK_REALTIME), so it
	// is available wherever the alarm itself is. Best-effort: without it
	// the alarm still works, just without clock-jump correction.
	if wfd, err := timerfdCreate(clockRealtime); err == nil {
		armClockWatcher(wfd)
		w.watchFd = wfd
	}
	targets := []int{fd, w.stopRead}
	if w.watchFd >= 0 {
		targets = append(targets, w.watchFd)
	}
	for _, target := range targets {
		event := &syscall.EpollEvent{Events: syscall.EPOLLIN, Fd: int32(target)}
		if err := syscall.EpollCtl(ep, syscall.EPOLL_CTL_ADD, target, event); err != nil {
			_ = syscall.Close(pipe[0])
			_ = syscall.Close(pipe[1])
			_ = syscall.Close(ep)
			return nil, err
		}
	}
	go w.loop()
	return w, nil
}

// loop waits with epoll, NOT with a bare Read. The timerfd is created
// O_NONBLOCK (so arm/close never block), and a bare Read on a nonblocking
// timerfd returns EAGAIN immediately when no expiration is pending — the
// 2.1.0/2.1.1 waiter did exactly that, exited within microseconds of
// startup, and never delivered a single expiry: the alarm still woke the
// SoC, but nobody grabbed a wakelock or kicked the scheduler, so Android
// re-suspended and the task only ran at the next screen-on. EpollWait is
// the level-triggered wait this fd needs; Read is only for draining the
// expiration count once epoll reports the fd readable.
func (w *wakeAlarm) loop() {
	defer close(w.done)
	events := make([]syscall.EpollEvent, 4)
	var buf [8]byte
	fails := 0
	for {
		n, err := syscall.EpollWait(w.epfd, events, -1)
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			// EpollWait 出错不能静默退出：闹钟一死，息屏后任务到点
			// 不再唤醒。瞬时错误退避重试，连续 5 次失败才放弃；
			// 闹钟重建与 report 暴露要改 daemon.go（不在本次范围），
			// 这里至少记日志、让问题可见（G-P2-62）。
			fails++
			log.Printf("唤醒闹钟等待失败（第 %d 次）: %v", fails, err)
			if fails >= 5 {
				return
			}
			time.Sleep(time.Second)
			continue
		}
		fails = 0
		for i := 0; i < n; i++ {
			fd := int(events[i].Fd)
			if fd == w.stopRead {
				return
			}
			if fd == w.fd {
				// Drain the expiration count; EAGAIN here is harmless
				// because epoll already told us an expiry happened.
				_, _ = syscall.Read(w.fd, buf[:])
				w.notify()
			}
			if fd == w.watchFd && w.watchFd >= 0 {
				// The wall clock was set: the watcher auto-disarmed.
				// Re-arm it and kick the loop so the task deadline —
				// and with it the alarm — is recomputed against the
				// new wall time.
				_, _ = syscall.Read(w.watchFd, buf[:])
				armClockWatcher(w.watchFd)
				w.notify()
			}
		}
	}
}

// arm schedules the alarm d from now; d <= 0 disarms. Re-arming replaces
// the previous deadline. The duration is derived from the wall-clock task
// deadline, and ALARM clocks advance in real time through suspend, so the
// wake lands on the deadline even if the device sleeps in between.
// 布防错误返回给调用方记日志，不再悄悄吞掉。
func (w *wakeAlarm) arm(d time.Duration) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return errors.New("唤醒闹钟已关闭")
	}
	var spec itimerspec
	if d > 0 {
		spec.Value = syscall.NsecToTimespec(d.Nanoseconds())
	}
	return timerfdSettimeFlags(w.fd, 0, &spec)
}

func (w *wakeAlarm) describe() string {
	msg := "唤醒闹钟已启用（CLOCK_REALTIME_ALARM）：息屏/Doze 下任务到点会唤醒设备执行"
	if w.clock == clockBoottimeAlarm {
		msg = "唤醒闹钟已启用（CLOCK_BOOTTIME_ALARM）：息屏/Doze 下任务到点会唤醒设备执行"
	}
	if w.watchFd >= 0 {
		msg += "；系统时间变更时自动重算"
	}
	return msg
}

func (w *wakeAlarm) close() {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return
	}
	w.closed = true
	stopWrite, epfd, fd, watchFd := w.stopWrite, w.epfd, w.fd, w.watchFd
	w.mu.Unlock()
	// Wake the waiter through its stop pipe, then release the fds. Do not
	// wait for the goroutine unconditionally: process exit cleans up even
	// in the worst case, and shutdown must never hang on the alarm.
	_, _ = syscall.Write(stopWrite, []byte{1})
	select {
	case <-w.done:
	case <-time.After(time.Second):
	}
	_ = syscall.Close(fd)
	if watchFd >= 0 {
		_ = syscall.Close(watchFd)
	}
	_ = syscall.Close(epfd)
	_ = syscall.Close(w.stopRead)
	_ = syscall.Close(stopWrite)
}
