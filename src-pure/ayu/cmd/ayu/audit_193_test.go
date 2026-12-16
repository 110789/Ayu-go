//go:build linux

package main

import (
	"encoding/json"
	"os"
	"testing"
	"time"
)

// 1.0.193 最小状态机状态转移表（启用/条件/进程八种组合）：
// 开关=启用(desired)，条件=运行许可，phase 只有一个阶段。
func TestPhaseStateMachineTable(t *testing.T) {
	old := wifiSSID
	ssid := ""
	wifiSSID = func() (string, bool) { return ssid, true }
	defer func() { wifiSSID = old }()

	d := newTestDaemon(t)
	addSvc(t, d, Service{ID: "wifiapp", Name: "音乐", Exe: copyExe(t, sleepExe(t), "wifiapp193-bin"), Args: []string{"300"},
		CondWifiSSID: "阿佑"})
	defer lockedStop(d, "wifiapp")
	phase := func() svcPhase {
		f := d.features()
		d.mu.Lock()
		defer d.mu.Unlock()
		return f.phase["wifiapp"]
	}
	clearCache := func(d *Daemon) {
		f := d.features()
		d.mu.Lock()
		f.wifiCacheAt = time.Time{}
		d.mu.Unlock()
	}
	flip := func(to string) {
		ssid = to
		clearCache(d)
		tickCond(d)
		clearCache(d)
		tickCond(d)
	}

	// 未启用 + 条件不满足 + 未运行 → 无动作。
	flip("")
	if svcRunning(d, "wifiapp") {
		t.Fatal("未启用不应启动")
	}
	// 条件规则即启用（1.0.200）：条件满足自动启动。
	flip("阿佑")
	time.Sleep(1100 * time.Millisecond)
	flip("阿佑")
	waitFor(t, "条件规则自动启动", 10*time.Second, func() bool { return svcRunning(d, "wifiapp") })
	// 手动关开关禁用规则后条件翻转不再启动。
	if r := d.dispatch(Request{Cmd: "stop", Args: []string{"wifiapp"}}); !r.OK {
		t.Fatal(r.Msg)
	}
	flip("")
	flip("阿佑")
	time.Sleep(300 * time.Millisecond)
	if svcRunning(d, "wifiapp") {
		t.Fatal("手动禁用规则后不应自动启动")
	}
	// 启用 + 条件不满足 + 未运行 → waiting，不运行。
	flip("")
	if r := d.dispatch(Request{Cmd: "start", Args: []string{"wifiapp"}}); !r.OK {
		t.Fatal(r.Msg)
	}
	if svcRunning(d, "wifiapp") || phase() != phaseWaiting {
		t.Fatalf("启用+条件不满足应 waiting 且不运行，phase=%q running=%v", phase(), svcRunning(d, "wifiapp"))
	}
	// 启用 + 条件满足 + 未运行 → 启动，phase=started。
	flip("阿佑")
	waitFor(t, "条件满足自动启动", 10*time.Second, func() bool { return svcRunning(d, "wifiapp") })
	if phase() != phaseStarted {
		t.Fatalf("启动后 phase 应为 started，得到 %q", phase())
	}
	// 启用 + 条件满足 + 运行中 → 保持运行。
	flip("阿佑")
	if !svcRunning(d, "wifiapp") {
		t.Fatal("条件持续满足应保持运行")
	}
	// 启用 + 条件不满足 + 运行中 → 自动停止，phase 回 idle。
	flip("")
	waitFor(t, "条件不满足自动停止", 10*time.Second, func() bool { return !svcRunning(d, "wifiapp") })
	// 1.0.198：条件停止成功后 phase 才回 idle（停止失败保留
	// started 重试），等停止收敛完成再断言。
	waitFor(t, "条件周期结束 phase 回 idle", 10*time.Second, func() bool { return phase() == "" })
	// 手动停（未启用 + 条件满足）：suppressed 不复活，翻转一轮拉起。
	flip("阿佑")
	waitFor(t, "翻转拉起", 10*time.Second, func() bool { tickCond(d); return svcRunning(d, "wifiapp") })
	if r := d.dispatch(Request{Cmd: "stop", Args: []string{"wifiapp"}}); !r.OK {
		t.Fatal(r.Msg)
	}
	if phase() != phaseSuppressed {
		t.Fatalf("手动停 phase 应为 suppressed，得到 %q", phase())
	}
	flip("阿佑")
	time.Sleep(300 * time.Millisecond)
	if svcRunning(d, "wifiapp") {
		t.Fatal("手动停后条件持续满足不应复活")
	}
	flip("")
	flip("阿佑")
	time.Sleep(300 * time.Millisecond)
	if svcRunning(d, "wifiapp") {
		t.Fatal("手动关开关禁用规则后翻转不应拉起（1.0.200）")
	}
	if r := d.dispatch(Request{Cmd: "start", Args: []string{"wifiapp"}}); !r.OK {
		t.Fatal(r.Msg)
	}
	waitFor(t, "手动开开关重新启用规则", 10*time.Second, func() bool { tickCond(d); return svcRunning(d, "wifiapp") })
	// 未启用 + 条件不满足 + 运行中（外部拉起认领为 started）→ 停。
	d.markDesired("wifiapp", false)
	flip("")
	waitFor(t, "条件不满足停外部进程", 10*time.Second, func() bool { return !svcRunning(d, "wifiapp") })
}

// 旧版四标记 state 迁移到单 phase：抑制优先于已启动优先于等待。
func TestLegacyPhaseMigration(t *testing.T) {
	d := newTestDaemon(t)
	addSvc(t, d, Service{ID: "a", Name: "甲"})
	addSvc(t, d, Service{ID: "b", Name: "乙"})
	addSvc(t, d, Service{ID: "c", Name: "丙"})
	bootID := systemBootID()
	if bootID == "" {
		t.Skip("测试环境读不到 boot id")
	}
	st := stateFile{
		BootID:       bootID,
		CondSuppress: map[string]bool{"a": true},
		CycleStarted: map[string]bool{"a": true, "b": true},
		PendingGate:  map[string]bool{"b": true, "c": true},
		CondManaged:  map[string]bool{"c": true},
	}
	data, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(d.paths.StateFile(), data, 0o600); err != nil {
		t.Fatal(err)
	}
	d.loadState()
	f := d.features()
	d.mu.Lock()
	defer d.mu.Unlock()
	if f.phase["a"] != phaseSuppressed || f.phase["b"] != phaseStarted || f.phase["c"] != phaseWaiting {
		t.Fatalf("旧标记迁移错误: %v", f.phase)
	}
}
