//go:build linux

package main

import (
	"os"
	"testing"
	"time"
)

// 1.0.192 真机：进程管理杀死音乐后打开 Ayu-go 前台，音乐被马上
// 拉起。根因是条件标记只在内存，打开 App 触发守护进程重启后
// 首轮条件评估 condPrev 为空被当成翻转。标记持久化后，守护
// 进程重启不复活外杀无守护服务；开机自启冷启动照常拉起。
func TestDaemonRestartNoReviveExternalKill(t *testing.T) {
	old := wifiSSID
	ssid := "阿佑"
	wifiSSID = func() (string, bool) { return ssid, true }
	defer func() { wifiSSID = old }()

	d := newTestDaemon(t)
	addSvc(t, d, Service{ID: "wifiapp", Name: "音乐", Auto: true, Exe: copyExe(t, sleepExe(t), "wifiapp192-bin"), Args: []string{"300"},
		CondWifiSSID: "阿佑", CondTimeStart: "00:00", CondTimeEnd: "23:59"})
	if _, err := d.startSvc("wifiapp", true); err != nil || !svcRunning(d, "wifiapp") {
		t.Fatalf("连 WiFi 时应能启动: err=%v", err)
	}
	tickCond(d) // 建立 condPrev 基线并落盘
	// 外面杀死（进程管理划卡），没开崩溃守护。
	s, _ := d.svcByID("wifiapp")
	for _, pid := range d.pidsOf(s) {
		if p, err := os.FindProcess(pid); err == nil {
			_ = p.Kill()
		}
	}
	waitFor(t, "外杀后进程消失", 10*time.Second, func() bool { return !svcRunning(d, "wifiapp") })
	d.saveState()

	// 守护进程重启（同一次开机，打开 App 升级触发）。
	d2, err := newDaemon(d.paths)
	if err != nil {
		t.Fatal(err)
	}
	defer lockedStop(d2, "wifiapp")
	if d2.coldStart {
		t.Skip("测试环境读不到 boot id，按冷启动处理")
	}
	d2.adoptRunningAtStartup()
	d2.bootSequence()
	tickCond(d2)
	d2.superviseOnce()
	time.Sleep(500 * time.Millisecond)
	if svcRunning(d2, "wifiapp") {
		t.Fatal("守护进程重启后外杀无守护服务不应复活")
	}

	// 冷启动（手机重启）开机自启照常拉起。
	d2.mu.Lock()
	d2.coldStart = true
	d2.mu.Unlock()
	d2.bootStartWithRetry("wifiapp")
	waitFor(t, "冷启动自启拉起", 10*time.Second, func() bool { return svcRunning(d2, "wifiapp") })
}

// 1.0.192 真机开/关 WiFi 没反应、1.0.196 真机条件翻转反复
// 启停：驻留防抖后新状态持续满 min(2*间隔,30s) 才确认，
// 抖动不动作，真实翻转驻留满后启停。
func TestWifiFlipWithinOneInterval(t *testing.T) {
	old := wifiSSID
	ssid := ""
	wifiSSID = func() (string, bool) { return ssid, true }
	defer func() { wifiSSID = old }()

	d := newTestDaemon(t)
	addSvc(t, d, Service{ID: "wifiapp", Name: "音乐", Exe: copyExe(t, sleepExe(t), "wifiapp192b-bin"), Args: []string{"300"},
		CondWifiSSID: "阿佑", CondTimeStart: "00:00", CondTimeEnd: "23:59"})
	defer lockedStop(d, "wifiapp")
	d.markDesired("wifiapp", true)
	f := d.features()
	d.mu.Lock()
	f.phase["wifiapp"] = phaseWaiting
	d.mu.Unlock()

	t0 := time.Now().Add(-40 * time.Second)
	tickCond(d) // 基线：未连 WiFi
	ssid = "阿佑"
	d.mu.Lock()
	f.lastCondTick = t0
	f.wifiCacheAt = time.Time{}
	d.mu.Unlock()
	d.featureTick(t0.Add(15 * time.Second)) // 一轮检查看到翻转，记候选
	if svcRunning(d, "wifiapp") {
		t.Fatal("防抖候选未确认不应启动")
	}
	if w := d.nextFeatureWait(); w > 6*time.Second {
		t.Fatalf("驻留采样等待应约 5 秒，得到 %v", w)
	}
	d.featureTick(t0.Add(20 * time.Second)) // 驻留未满不确认
	d.featureTick(t0.Add(25 * time.Second))
	if svcRunning(d, "wifiapp") {
		t.Fatal("驻留未满不应启动")
	}
	d.featureTick(t0.Add(46 * time.Second)) // 持续满 30 秒驻留确认
	waitFor(t, "WiFi 连上驻留满后启动", 10*time.Second, func() bool { return svcRunning(d, "wifiapp") })

	ssid = ""
	d.mu.Lock()
	f.wifiCacheAt = time.Time{}
	d.mu.Unlock()
	d.featureTick(t0.Add(61 * time.Second))
	d.featureTick(t0.Add(66 * time.Second))
	if !svcRunning(d, "wifiapp") {
		t.Fatal("断开驻留未满不应停止")
	}
	d.featureTick(t0.Add(92 * time.Second))
	waitFor(t, "WiFi 断开驻留满后停止", 10*time.Second, func() bool { return !svcRunning(d, "wifiapp") })
}
