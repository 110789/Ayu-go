package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// 1.0.203：手动关禁用规则后，条件翻转不再自动启停、条件不作
// 启动门；只改无关字段的部分更新不重新启用；重新保存条件才
// 重新启用。
func TestCondDisabledRuleOffUntilResave(t *testing.T) {
	old := wifiSSID
	ssid := "阿佑"
	wifiSSID = func() (string, bool) { return ssid, true }
	defer func() { wifiSSID = old }()

	d := newTestDaemon(t)
	addSvc(t, d, Service{ID: "music", Name: "Music", CondWifiSSID: "阿佑", Log: true})
	defer lockedStop(d, "music")
	if r := d.dispatch(Request{Cmd: "start", Args: []string{"music"}}); !r.OK || !svcRunning(d, "music") {
		t.Fatalf("连 WiFi 应能启动: %s", r.Msg)
	}
	tickCond(d)
	// 手动关：禁用规则持久化。
	if r := d.dispatch(Request{Cmd: "stop", Args: []string{"music"}}); !r.OK {
		t.Fatal(r.Msg)
	}
	sv, _ := d.svcByID("music")
	if !sv.CondDisabled {
		t.Fatal("手动关应置 CondDisabled")
	}
	// 条件断开再连回：规则已禁用，不自动启动。
	ssid = ""
	tickCond(d)
	tickCond(d)
	ssid = "阿佑"
	tickCond(d)
	tickCond(d)
	time.Sleep(300 * time.Millisecond)
	if svcRunning(d, "music") {
		t.Fatal("规则禁用后条件翻转不应自动启动")
	}
	// 只改名字的部分更新：不重新启用。
	resp := d.cmdAddProgram(Request{Data: json.RawMessage(`{"id":"music","name":"Music2"}`)})
	if !resp.OK {
		t.Fatal(resp.Msg)
	}
	sv, _ = d.svcByID("music")
	if !sv.CondDisabled {
		t.Fatal("无关字段编辑不应重新启用规则")
	}
	// 同值全量重存仍不启用（值变才清禁用）。
	resp = d.cmdAddProgram(Request{Data: json.RawMessage(`{"id":"music","name":"Music2","cond_wifi_ssid":"阿佑"}`)})
	if !resp.OK {
		t.Fatal(resp.Msg)
	}
	sv, _ = d.svcByID("music")
	if !sv.CondDisabled {
		t.Fatal("同值条件重存不应解除禁用")
	}
	// 改条件值重新保存：重新启用，条件满足自动启动。
	resp = d.cmdAddProgram(Request{Data: json.RawMessage(`{"id":"music","cond_wifi_ssid":"阿佑","cond_charging":false,"cond_time_start":"00:00","cond_time_end":"23:59"}`)})
	if !resp.OK {
		t.Fatal(resp.Msg)
	}
	sv, _ = d.svcByID("music")
	if sv.CondDisabled {
		t.Fatal("重新保存条件应解除禁用")
	}
	tickCond(d)
	waitFor(t, "重存规则后自动启动", 10*time.Second, func() bool { return svcRunning(d, "music") })
	// 规则禁用时条件不作启动门（Auto/手动 desired 只看自身）：
	// 手动关后直接 startSvc 自动路径应被抑制挡住，但 startGate
	// 本身不因 WiFi 不满足而拦。
	d.dispatch(Request{Cmd: "stop", Args: []string{"music"}})
	ssid = ""
	sv, _ = d.svcByID("music")
	if ok, reason := d.startGate(sv); !ok {
		t.Fatalf("规则禁用时条件不应作门: %s", reason)
	}
}

// 1.0.203：事件源活着时，普通主循环唤醒不重评条件（不 fork
// WiFi 读数）；环境事件/规则变更才立即评估。
func TestFeatureTickNoPollWhenEventDriven(t *testing.T) {
	old := wifiSSID
	reads := 0
	wifiSSID = func() (string, bool) { reads++; return "阿佑", true }
	defer func() { wifiSSID = old }()

	d := newTestDaemon(t)
	d.mu.Lock()
	d.cfg.Services = append(d.cfg.Services, Service{ID: "w", Name: "w", Kind: "app", CondWifiSSID: "阿佑"})
	d.envWifiOn = true
	d.mu.Unlock()
	d.featureTick(time.Now()) // 首轮基线
	if reads != 1 {
		t.Fatalf("首轮应读一次 WiFi，读了 %d 次", reads)
	}
	// 普通唤醒（监督/任务）多次：不重评。
	for i := 0; i < 3; i++ {
		d.kick()
		d.featureTick(time.Now())
	}
	if reads != 1 {
		t.Fatalf("普通唤醒不应重评条件，读了 %d 次", reads)
	}
	// 环境事件：立即评估现读。
	d.envKick()
	d.featureTick(time.Now())
	if reads != 2 {
		t.Fatalf("环境事件应立即评估，读了 %d 次", reads)
	}
}

// 1.0.203：闲置探活不唤醒主循环；定时窗口边界唤醒；等门
// 复核被限频跳过时有一次性补唤醒。
func TestNextFeatureWaitIdleHealthTimeBoundaryWaiting(t *testing.T) {
	d := newTestDaemon(t)
	now := time.Now()
	// 闲置探活（desired=false）：不缩短等待。
	d.mu.Lock()
	d.cfg.Services = append(d.cfg.Services, Service{ID: "h", Name: "h", HealthKind: "port", HealthTarget: "9"})
	d.mu.Unlock()
	if w := d.nextFeatureWait(); w != 0 {
		t.Fatalf("闲置探活不应唤醒主循环，得到 %v", w)
	}
	// 期望运行后探活唤醒。
	d.mu.Lock()
	d.desired["h"] = true
	d.mu.Unlock()
	if w := d.nextFeatureWait(); w == 0 || w > 2*time.Second {
		t.Fatalf("期望运行的探活应唤醒，得到 %v", w)
	}
	// 定时窗口边界：窗口在 2 分钟后开始，等待应落在边界附近
	// 而不是 5 分钟兜底。
	start := now.Add(2 * time.Minute)
	end := now.Add(3 * time.Minute)
	f := d.features()
	d.mu.Lock()
	d.cfg.Services = []Service{{ID: "t", Name: "t", CondTimeStart: start.Format("15:04"), CondTimeEnd: end.Format("15:04")}}
	d.envWifiOn, d.envChargeOn, d.envUnlockOn = true, true, true
	f.lastCondTick = now
	d.mu.Unlock()
	if w := d.nextFeatureWait(); w > 3*time.Minute {
		t.Fatalf("定时窗口边界应提前唤醒，得到 %v", w)
	}
	// 等门补复核：waitingRecheckAt 在 1 秒后，等待不超过它。
	d.mu.Lock()
	d.cfg.Services = nil
	f.waitingRecheckAt = now.Add(time.Second)
	d.mu.Unlock()
	if w := d.nextFeatureWait(); w > 2*time.Second {
		t.Fatalf("等门补复核应唤醒，得到 %v", w)
	}
}

// 1.0.203：日志只留结果行——等待一句、启动/停止/失败结果，
// 无候选/环境事件/评估延迟细节。
func TestLogOnlyResultLines(t *testing.T) {
	old := wifiSSID
	ssid := ""
	wifiSSID = func() (string, bool) { return ssid, true }
	defer func() { wifiSSID = old }()

	d := newTestDaemon(t)
	logs := captureLog(d)
	addSvc(t, d, Service{ID: "music", Name: "Music", CondWifiSSID: "阿佑", Log: true})
	defer lockedStop(d, "music")
	// 条件未满足手动开：只记一句等待。
	r := d.dispatch(Request{Cmd: "start", Args: []string{"music"}})
	if !r.OK || !strings.Contains(r.Msg, "等待 WiFi") {
		t.Fatalf("应进入等待: %s", r.Msg)
	}
	// 连上后自动启动：只记已启动。
	ssid = "阿佑"
	tickCond(d)
	tickCond(d)
	waitFor(t, "条件满足自动启动", 10*time.Second, func() bool { return svcRunning(d, "music") })
	waitFor(t, "已启动结果行", 5*time.Second, func() bool {
		return strings.Contains(logs.String(), "已启动 Music")
	})
	// 手动停：只记已停止。
	d.dispatch(Request{Cmd: "stop", Args: []string{"music"}})
	out := logs.String()
	if !strings.Contains(out, "Music 等待 WiFi 阿佑") || !strings.Contains(out, "Music 已停止") {
		t.Fatalf("应有等待/已停止结果行:\n%s", out)
	}
	for _, bad := range []string{"候选", "环境事件", "评估延迟", "运行条件已", "进程出现", "来源外部", "待杀"} {
		if strings.Contains(out, bad) {
			t.Fatalf("日志不应含细节 %q:\n%s", bad, out)
		}
	}
}
