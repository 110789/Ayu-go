//go:build linux

package main

import (
	"errors"
	"sync"
	"testing"
	"time"
)

// 2.1.3 regression: boot delays count down concurrently. Two services
// with a 2s delay each must both be started after ~2s total, not ~4s
// (the old serial loop summed the delays).
func TestBootDelaysRunConcurrently(t *testing.T) {
	d := newTestDaemon(t)
	mustSaveTest(t, d, Service{ID: "a", Name: "A", Exe: "/bin/true", Auto: true, StartDelaySec: 2})
	mustSaveTest(t, d, Service{ID: "b", Name: "B", Exe: "/bin/true", Auto: true, StartDelaySec: 2})
	var mu sync.Mutex
	started := map[string]time.Time{}
	d.bootStartFn = func(id string) (string, error) {
		mu.Lock()
		started[id] = time.Now()
		mu.Unlock()
		return "ok", nil
	}
	begin := time.Now()
	d.bootSequence()
	elapsed := time.Since(begin)
	mu.Lock()
	defer mu.Unlock()
	if len(started) != 2 {
		t.Fatalf("started %d services, want 2", len(started))
	}
	if elapsed > 3500*time.Millisecond {
		t.Fatalf("boot took %v; delays appear to run serially (want ~2s)", elapsed)
	}
	// 2.1.12 起各服务独立 goroutine 启动，不再保证列表顺序
	// （P1-7：启动顺序仅用于依赖时才串行）；只要求两个都起来、总耗时 ~2s。
}

// 2.1.3 regression: a delayed first service no longer postpones a later
// zero-delay service beyond the first service's own start (order), and
// the total stays at the max delay, not the sum.
func TestBootDelayedFirstService(t *testing.T) {
	d := newTestDaemon(t)
	mustSaveTest(t, d, Service{ID: "a", Name: "A", Exe: "/bin/true", Auto: true, StartDelaySec: 1})
	mustSaveTest(t, d, Service{ID: "b", Name: "B", Exe: "/bin/true", Auto: true})
	d.bootStartFn = func(id string) (string, error) { return "ok", nil }
	begin := time.Now()
	d.bootSequence()
	if elapsed := time.Since(begin); elapsed > 1800*time.Millisecond {
		t.Fatalf("boot took %v, want ~1s (single delay, counted once)", elapsed)
	}
}

// 2.1.3 regression: boot starts retry — the old code's retry wait was
// dead code behind tries=1. A service failing twice must be attempted
// three times and succeed.
// 2.1.11: retries 2-3 run in a background goroutine so bootSequence no
// longer blocks later services; the test waits for the background attempts.
func TestBootStartRetries(t *testing.T) {
	d := newTestDaemon(t)
	mustSaveTest(t, d, Service{ID: "a", Name: "A", Exe: "/bin/true", Auto: true})
	d.bootRetryWait = 10 * time.Millisecond
	var mu sync.Mutex
	calls := 0
	d.bootStartFn = func(id string) (string, error) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		if n < 3 {
			return "", errors.New("not ready")
		}
		return "ok", nil
	}
	d.bootSequence()
	// 等后台重试跑完：3 次尝试 + bootDone 标记（标记在 goroutine
	// 的 defer 里，是它做的最后一件事，不会和 calls 计数抢）。
	waitFor(t, "后台重试补足 3 次尝试并标记 bootDone", 5*time.Second, func() bool {
		mu.Lock()
		n := calls
		mu.Unlock()
		d.mu.Lock()
		done := d.bootDone["a"]
		d.mu.Unlock()
		return n == 3 && done
	})
}
