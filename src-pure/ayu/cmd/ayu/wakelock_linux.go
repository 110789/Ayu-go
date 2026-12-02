//go:build linux

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
	"sync"
)

// Kernel wakelocks via /sys/power/wake_lock keep the CPU awake while a
// name is held (this is what SvcHub's wake_lock_sync does from shell).
// The alarm timerfd wakes the SoC at a task deadline, but without a
// wakelock Android drops straight back into suspend before userspace
// finishes — or even starts — the task. So a task run holds a wakelock
// for its whole execution, and the alarm's wakeup window holds one
// briefly so the scheduler step itself gets CPU time.
//
// Reference-counted: nested/overlapping holders share one kernel lock.

// 唤醒锁名按实例区分：不同 --dir 的守护进程实例各拿各的锁，不然一个
// 实例的释放/探测会解掉另一个实例的锁（G-P1-11）。名字从命令行 --dir
// 派生，与 Sock() 同款 uid+目录哈希；拿不到目录时回退 "ayu-go"
// （与旧版同名，单实例不受影响；不带 --dir 启动的多实例仍可能撞名，
// 见交付说明）。
var (
	wakeLockName     = "ayu-go"
	wakeLockNameOnce sync.Once
)

func wakeLockNameForInstance() string {
	wakeLockNameOnce.Do(func() {
		if root := parseDaemonRoot(os.Getpid(), os.Args); root != "" {
			sum := sha256.Sum256([]byte(fmt.Sprintf("%d:%s", os.Geteuid(), root)))
			wakeLockName = "ayu-go-" + hex.EncodeToString(sum[:4])
		}
	})
	return wakeLockName
}

var wakeLockState struct {
	sync.Mutex
	refs    int
	held    bool
	lastErr error
}

func sysPowerWrite(file, name string) error {
	return os.WriteFile("/sys/power/"+file, []byte(name), 0o644)
}

// wakeLockAcquire takes one reference and reports whether the kernel
// lock is actually held afterwards. Callers that run user work (task
// execution) check the result so a failed hold is visible in the log
// instead of silently degrading to "task may be interrupted by suspend".
func wakeLockAcquire() bool {
	wakeLockNameForInstance()
	wakeLockState.Lock()
	defer wakeLockState.Unlock()
	wakeLockState.refs++
	if wakeLockState.held {
		// 只信内存会撒谎：内核锁被外部解掉后，仍以为持有、任务就
		// 在无保护下跑。每次复用前核对一次内核真实状态（G-P2-65）。
		if wakeLockKernelHeld() {
			return true
		}
		wakeLockState.held = false
	}
	if err := sysPowerWrite("wake_lock", wakeLockName); err == nil {
		wakeLockState.held = true
		wakeLockState.lastErr = nil
		return true
	} else {
		wakeLockState.lastErr = err
		return false
	}
}

// wakeLockKernelHeld 读 /sys/power/wake_lock，核对本实例的锁名
// 是不是真的还在内核里。读不到时按“不在”处理（调用方会重拿一次）。
func wakeLockKernelHeld() bool {
	data, err := os.ReadFile("/sys/power/wake_lock")
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == wakeLockName {
			return true
		}
	}
	return false
}

// wakeLockErr returns the most recent acquire failure, if any.
func wakeLockErr() error {
	wakeLockState.Lock()
	defer wakeLockState.Unlock()
	return wakeLockState.lastErr
}

// wakeLockRelease releases the wakelock once the last holder is done.
// It returns an error when the kernel unlock write fails even after one
// retry. 失败时 held 置 false、强制下次重新 acquire：宁可多拿一次，
// 不可假装持有——否则内核锁实际已不在，余生再也拿不到真正的唤醒锁。
func wakeLockRelease() error {
	wakeLockNameForInstance()
	wakeLockState.Lock()
	defer wakeLockState.Unlock()
	if wakeLockState.refs > 0 {
		wakeLockState.refs--
	}
	if wakeLockState.refs > 0 || !wakeLockState.held {
		return nil
	}
	var err error
	for i := 0; i < 2; i++ {
		if err = sysPowerWrite("wake_unlock", wakeLockName); err == nil {
			wakeLockState.held = false
			return nil
		}
	}
	wakeLockState.held = false
	wakeLockState.lastErr = err
	return err
}

// wakeLockSupported probes like SvcHub: really write once and release —
// permission bits on sysfs are unreliable even for root. 探测走引用
// 计数的 acquire/release，不直接写 sysfs：任务执行期间探测、直接写
// wake_unlock 会把任务正持有的同名内核锁解掉。
func wakeLockSupported() bool {
	wakeLockNameForInstance()
	if _, err := os.Stat("/sys/power/wake_lock"); err != nil {
		return false
	}
	// 守护进程上次崩溃时若正持有锁，内核锁会一直挂着、设备无法休眠：
	// 启动时先清一次本实例的残留锁（G-P2-66）。锁名按实例区分，不会
	// 动到别的实例；同目录的旧守护进程在此时已被 retireDuplicateDaemons
	// 清掉（runDaemon 里先于此处调用）。
	_ = sysPowerWrite("wake_unlock", wakeLockName)
	if !wakeLockAcquire() {
		return false
	}
	_ = wakeLockRelease()
	return true
}

// freezerState reports this process's cgroup freezer state, or "" when it
// cannot be determined. A daemon launched from a terminal app can be
// frozen with its parent app (Android cached-app freezer); a frozen
// process cannot run tasks no matter what timers or wakelocks say, so
// startup logs it for diagnosis.
func freezerState() string {
	data, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		parts := strings.SplitN(line, ":", 3)
		if len(parts) != 3 {
			continue
		}
		path := "/sys/fs/cgroup" + parts[2] + "/cgroup.freeze"
		if parts[1] != "" { // v1 hierarchy named by controller list
			// v1 冻结文件是 freezer.state，不是 cgroup.freeze。
			path = "/sys/fs/cgroup/" + strings.Split(parts[1], ",")[0] + parts[2] + "/freezer.state"
		}
		if b, err := os.ReadFile(path); err == nil {
			// v2 的 cgroup.freeze 是 0/1，v1 的 freezer.state 是
			// THAWED/FROZEN。
			v := strings.TrimSpace(string(b))
			if v == "1" || v == "FROZEN" {
				return "frozen（进程组被冻结，定时任务无法执行；请从 root 脚本/Magisk 启动守护进程）"
			}
			return "未冻结"
		}
	}
	// unified v2 path fallback
	if st, err := os.Stat("/sys/fs/cgroup/cgroup.freeze"); err == nil && !st.IsDir() {
		if b, err := os.ReadFile("/sys/fs/cgroup/cgroup.freeze"); err == nil && strings.TrimSpace(string(b)) == "1" {
			return "frozen（进程组被冻结）"
		}
	}
	return ""
}
