//go:build linux

package main

import (
	"testing"
	"time"
)

// 冷启动 desired 语义（1.0.199）：开机自启关的服务重启手机后
// desired 重置为关，WiFi 条件满足也不自动启动，直到手动打开；
// 开机自启开的服务冷启动按条件门启动；守护进程同一次开机内
// 重启保留 desired。
func TestColdStartDesiredResetNonAuto(t *testing.T) {
	old := wifiSSID
	wifiSSID = func() (string, bool) { return "阿佑", true }
	defer func() { wifiSSID = old }()

	d := newTestDaemon(t)
	exe := sleepExe(t)
	addSvc(t, d, Service{ID: "music", Name: "Music", Exe: copyExe(t, exe, "sleep-music"),
		Args: []string{"300"}, CondWifiSSID: "阿佑"})
	addSvc(t, d, Service{ID: "autosvc", Name: "AutoSvc", Exe: copyExe(t, exe, "sleep-auto"),
		Args: []string{"300"}, Auto: true, CondWifiSSID: "阿佑"})
	// 模拟重启前两个开关都开着。
	d.mu.Lock()
	d.desired["music"] = true
	d.desired["autosvc"] = true
	d.mu.Unlock()
	d.saveState()
	d.closeManagerLog()

	// 模拟手机重启：state 里的 BootID 与当前系统不同。
	var st stateFile
	if err := readJSONFile(d.paths.StateFile(), &st); err != nil {
		t.Fatal(err)
	}
	st.BootID = "previous-boot-id"
	if err := writeJSONFile(d.paths.StateFile(), st); err != nil {
		t.Fatal(err)
	}

	next, err := newDaemon(d.paths)
	if err != nil {
		t.Fatal(err)
	}
	defer next.closeManagerLog()
	defer lockedStop(next, "music")
	defer lockedStop(next, "autosvc")
	next.mu.Lock()
	cold := next.coldStart
	musicDesired := next.desired["music"]
	next.mu.Unlock()
	if !cold {
		t.Fatal("BootID 变化应判冷启动")
	}
	if !musicDesired {
		t.Fatal("冷启动后条件服务按规则启用 desired 应为开（1.0.200）")
	}
	// 重置已落盘：state 里 desired[music]=false、BootID 已换新，
	// 同一次开机内守护进程再重启不会把旧 desired 带回来。
	var st2 stateFile
	if err := readJSONFile(next.paths.StateFile(), &st2); err != nil {
		t.Fatal(err)
	}
	if !st2.Desired["music"] {
		t.Fatal("冷启动条件规则启用应落盘 desired[music]=true")
	}
	if st2.BootID == "previous-boot-id" || st2.BootID == "" {
		t.Fatalf("冷启动落盘应换本次 BootID，得到 %q", st2.BootID)
	}

	// 开机序列 + 条件检查：自启服务条件满足启动，
	// 非自启服务条件满足也不启动。
	next.bootSequence()
	tickCond(next)
	tickCond(next)
	waitFor(t, "自启条件服务冷启动启动", 10*time.Second, func() bool {
		return svcRunning(next, "autosvc")
	})
	waitFor(t, "条件服务冷启动按规则启动", 10*time.Second, func() bool {
		return svcRunning(next, "music")
	})

	// 手动打开开关后正常启动；守护进程同一次开机内重启
	// desired 保留，不被冷启动重置误伤。
	resp := next.dispatch(Request{Cmd: "start", Args: []string{"music"}})
	if !resp.OK {
		t.Fatalf("手动启动失败: %s", resp.Msg)
	}
	waitFor(t, "手动启动音乐", 10*time.Second, func() bool {
		return svcRunning(next, "music")
	})
	next.saveState()
	next.closeManagerLog()
	again, err := newDaemon(next.paths)
	if err != nil {
		t.Fatal(err)
	}
	defer again.closeManagerLog()
	defer lockedStop(again, "music")
	defer lockedStop(again, "autosvc")
	again.mu.Lock()
	coldAgain := again.coldStart
	musicDesiredAgain := again.desired["music"]
	again.mu.Unlock()
	if coldAgain {
		t.Fatal("同一次开机内守护进程重启不应判冷启动")
	}
	if !musicDesiredAgain {
		t.Fatal("守护进程重启应保留 desired")
	}
}
