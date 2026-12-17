//go:build linux

package main

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// WiFi 快速触发：驻留缩到事件确认最小值——候选后 2 秒采样
// 确认、与条件检查间隔无关；采样间隔同为 2 秒。
func TestCondDwellFastConfirm(t *testing.T) {
	for _, every := range []time.Duration{5 * time.Second, 15 * time.Second, 3600 * time.Second} {
		if got := condDwell; got != 2*time.Second {
			t.Fatalf("condDwell(%v)=%v，应恒为 2 秒确认驻留", every, got)
		}
	}
	if condSampleEvery != 2*time.Second {
		t.Fatalf("condSampleEvery=%v，应为 2 秒", condSampleEvery)
	}
}

// 候选确认时点：唤醒落在候选+2 秒，不被 5 分钟兜底/条件
// 间隔拖后；事件串推后 lastCondTick 时仍按驻留终点确认；
// 未知滞留时约 1 秒一评等新鲜读数。
func TestCandidateConfirmTiming(t *testing.T) {
	t0 := time.Unix(1700000000, 0)
	if w := candidateConfirmWait(t0, t0, t0); w != 2*time.Second {
		t.Fatalf("候选刚出现应 2 秒后确认，得到 %v", w)
	}
	// 事件串在 +0.5s 又评估一轮（lastTick 推后）：确认仍在 +2s。
	if w := candidateConfirmWait(t0.Add(500*time.Millisecond), t0.Add(500*time.Millisecond), t0); w != 1500*time.Millisecond {
		t.Fatalf("确认时点应锚定候选+2秒，得到剩余 %v", w)
	}
	if !condSampleDue(t0.Add(2*time.Second), t0.Add(500*time.Millisecond), t0, true) {
		t.Fatal("驻留满且距上次评估>=1秒应到点采样")
	}
	if condSampleDue(t0.Add(1500*time.Millisecond), t0.Add(500*time.Millisecond), t0, true) {
		t.Fatal("驻留未满不应提前确认采样")
	}
	if condSampleDue(t0.Add(10*time.Second), t0, t0, false) {
		t.Fatal("无候选不应采样")
	}
	// 未知读数滞留：确认采样读不到后约 1 秒再评，不等满间隔。
	if w := candidateConfirmWait(t0.Add(2*time.Second), t0.Add(2*time.Second), t0); w != time.Second {
		t.Fatalf("未知滞留应约 1 秒后重评，得到 %v", w)
	}
	// 1.0.221：候选滞留进退避档后驻留终点早已过，等待应按采样
	// 间隔算，不能返回负数让主循环 200ms 空转。
	if w := candidateConfirmWait(t0.Add(20*time.Second), t0.Add(20*time.Second), t0); w != 5*time.Second {
		t.Fatalf("退避档应等满采样间隔，得到 %v", w)
	}
}

// 有候选（服务或 wifi@ 任务）时 nextFeatureWait 提前到确认
// 时点，即使事件驱动兜底是 5 分钟。
func TestNextFeatureWaitCandidateFast(t *testing.T) {
	d := newTestDaemon(t)
	f := d.features()
	d.mu.Lock()
	d.cfg.Services = append(d.cfg.Services, Service{ID: "w", Name: "w", Kind: "app", CondWifiSSID: "x"})
	d.envWifiOn = true
	f.lastCondTick = time.Now()
	f.condCandAt["w"] = f.lastCondTick
	d.mu.Unlock()
	if w := d.nextFeatureWait(); w > 3*time.Second {
		t.Fatalf("服务候选确认等待应约 2 秒，得到 %v", w)
	}
	// 换成任务候选：同样提前（旧版任务候选无采样唤醒）。
	d.mu.Lock()
	delete(f.condCandAt, "w")
	d.cfg.Services = nil
	d.cfg.Tasks = append(d.cfg.Tasks, Task{ID: "job", Name: "job", Trigger: "wifi@x", Enabled: true})
	f.taskEventCandAt["job"] = f.lastCondTick
	d.mu.Unlock()
	if w := d.nextFeatureWait(); w > 3*time.Second {
		t.Fatalf("任务候选确认等待应约 2 秒，得到 %v", w)
	}
}

// 环境事件失效 WiFi 缓存：envKick 后 featureTick 现读，不吃
// 事件前 1 秒内的旧 SSID；普通 kick 不失效（保留单飞缓存）。
func TestEnvKickInvalidatesWifiCache(t *testing.T) {
	old := wifiSSID
	reads := 0
	wifiSSID = func() (string, bool) { reads++; return "阿佑", true }
	defer func() { wifiSSID = old }()

	d := newTestDaemon(t)
	f := d.features()
	d.mu.Lock()
	d.cfg.Services = append(d.cfg.Services, Service{ID: "w", Name: "w", Kind: "app", CondWifiSSID: "阿佑"})
	f.wifiCacheList, f.wifiKnown, f.wifiCacheAt = nil, true, time.Now() // 事件前的旧读数
	d.mu.Unlock()

	d.kick()
	d.featureTick(time.Now())
	if reads != 0 {
		t.Fatalf("普通 kick 应吃 1 秒缓存，读了 %d 次", reads)
	}
	d.envKick()
	d.featureTick(time.Now())
	if reads != 1 {
		t.Fatalf("envKick 应失效缓存现读 1 次，读了 %d 次", reads)
	}
}

// 服务条件快速翻转全流程：候选出现不立即动作、未知不翻转、
// 抖回取消、真实翻转在确认采样（候选+2 秒）动作。tickCond
// 一轮代表一个完整确认周期（推进候选计时）。
func TestWifiFastFlipUnknownAndJitterCancel(t *testing.T) {
	old := wifiSSID
	ssid, known := "阿佑", true
	wifiSSID = func() (string, bool) { return ssid, known }
	defer func() { wifiSSID = old }()

	d := newTestDaemon(t)
	logs := captureLog(d)
	addSvc(t, d, Service{ID: "wifiapp", Name: "音乐", Exe: copyExe(t, sleepExe(t), "wifiapp-fast-bin"), Args: []string{"300"},
		CondWifiSSID: "阿佑", CondTimeStart: "00:00", CondTimeEnd: "23:59", Log: true})
	defer lockedStop(d, "wifiapp")
	if _, err := d.startSvc("wifiapp", true); err != nil || !svcRunning(d, "wifiapp") {
		t.Fatalf("连 WiFi 应能启动: %v", err)
	}
	tickCond(d) // 基线满足

	// 断开候选：第一票不动作，也不记候选细节日志。
	ssid = ""
	d.envKick()               // 事件到达唤醒评估（打断等待+失效缓存）
	d.featureTick(time.Now()) // 非 tickCond：不推进候选计时，模拟候选刚出现
	if !svcRunning(d, "wifiapp") {
		t.Fatal("候选第一票不应立即停止")
	}
	if strings.Contains(logs.String(), "候选") || strings.Contains(logs.String(), "环境事件") || strings.Contains(logs.String(), "评估延迟") {
		t.Fatalf("日志只留结果行，不应记候选/事件细节:\\n%s", logs.String())
	}
	// 未知读数：不翻转、不取消候选。
	known = false
	tickCond(d)
	if !svcRunning(d, "wifiapp") {
		t.Fatal("未知读数不应停止")
	}
	// 抖回满足：取消候选，不停止。
	ssid, known = "阿佑", true
	tickCond(d)
	if !svcRunning(d, "wifiapp") {
		t.Fatal("抖回后不应停止")
	}
	if strings.Contains(logs.String(), "候选") {
		t.Fatalf("日志只留结果行，不应记候选取消:\\n%s", logs.String())
	}
	// 真实持续断开：候选 + 确认采样后停止。
	ssid = ""
	tickCond(d)
	tickCond(d)
	waitFor(t, "真实断开确认后停止", 10*time.Second, func() bool { return !svcRunning(d, "wifiapp") })
}

// wifi@ 任务同驻留：候选第一票不触发，确认采样才触发一次。
func TestWifiTaskEventFastConfirm(t *testing.T) {
	old := wifiSSID
	ssid := ""
	wifiSSID = func() (string, bool) { return ssid, true }
	defer func() { wifiSSID = old }()

	d := newTestDaemon(t)
	out := filepath.Join(t.TempDir(), "ran.txt")
	resp := d.cmdAddTask(Request{Data: mustJSON(t, Task{
		ID: "evt", Name: "连WiFi任务", Trigger: "wifi@阿佑",
		Cmd: "echo x >> " + out, TimeoutSec: 10, Enabled: true,
	})})
	if !resp.OK {
		t.Fatal(resp.Msg)
	}
	// 直接看候选/基线状态推进，不依赖任务真执行时序。
	tickCond(d) // 基线：未连
	ssid = "阿佑"
	d.envKick()
	d.featureTick(time.Now()) // 候选第一票（不推进计时）
	f := d.features()
	d.mu.Lock()
	_, hasCand := f.taskEventCandAt["evt"]
	prev := f.taskEventPrev["evt"]
	d.mu.Unlock()
	if !hasCand || prev {
		t.Fatalf("第一票应只建候选不确认: hasCand=%v prev=%v", hasCand, prev)
	}
	tickCond(d) // 确认采样（推进候选计时）
	d.mu.Lock()
	_, hasCand = f.taskEventCandAt["evt"]
	prev = f.taskEventPrev["evt"]
	d.mu.Unlock()
	if hasCand || !prev {
		t.Fatalf("确认采样后应确认翻转并清候选: hasCand=%v prev=%v", hasCand, prev)
	}
	// 确认翻转应真触发任务一次，等它跑完再结束（免 TempDir
	// 清理时任务日志还在写）。
	waitFor(t, "wifi@ 任务触发执行", 5*time.Second, func() bool {
		b, err := os.ReadFile(out)
		return err == nil && strings.Count(string(b), "x") == 1
	})
	waitFor(t, "任务执行收敛", 5*time.Second, func() bool {
		d.mu.Lock()
		defer d.mu.Unlock()
		return !d.running["evt"]
	})
}

// uevent 分类：只认电源/rfkill/net/wlan，其余不唤醒。
func TestClassifyUevent(t *testing.T) {
	cases := []struct {
		msg string
		ok  bool
	}{
		{"change@/devices/platform/soc/power_supply/battery\x00ACTION=change\x00SUBSYSTEM=power_supply\x00POWER_SUPPLY_NAME=battery\x00", true},
		{"change@/devices/platform/rfkill0\x00ACTION=change\x00SUBSYSTEM=rfkill\x00RFKILL_NAME=wlan\x00", true},
		{"change@/devices/virtual/net/wlan0\x00ACTION=change\x00SUBSYSTEM=net\x00INTERFACE=wlan0\x00", true},
		{"add@/devices/platform/soc/wlan\x00ACTION=add\x00SUBSYSTEM=platform\x00DEVPATH=/devices/platform/soc/wlan\x00", true},
		{"change@/devices/platform/soc/thermal\x00ACTION=change\x00SUBSYSTEM=thermal\x00", false},
		{"", false},
	}
	for _, c := range cases {
		if ok := classifyUevent(c.msg); ok != c.ok {
			t.Fatalf("classifyUevent(%q)=%v want %v", c.msg, ok, c.ok)
		}
	}
}

// 构造一条 RTNETLINK 报文（本机字节序）。
func buildRtnetlinkMsg(msgType uint16, body []byte) []byte {
	msg := make([]byte, 16+len(body))
	nativeEndian.PutUint32(msg[0:4], uint32(len(msg)))
	nativeEndian.PutUint16(msg[4:6], msgType)
	copy(msg[16:], body)
	return msg
}

func buildRtattr(typ uint16, val string) []byte {
	b := []byte(val + "\x00")
	attr := make([]byte, (4+len(b)+3)&^3)
	nativeEndian.PutUint16(attr[0:2], uint16(4+len(b)))
	nativeEndian.PutUint16(attr[2:4], typ)
	copy(attr[4:], b)
	return attr
}

// RTNETLINK 解析：link carrier、IPv4/IPv6 地址增删、未知
// 类型与截断报文不 panic 不误报。
func TestParseRtnetlink(t *testing.T) {
	// RTM_NEWLINK wlan0 carrier on
	linkBody := make([]byte, 16)
	nativeEndian.PutUint32(linkBody[8:12], syscall.IFF_UP|syscall.IFF_RUNNING)
	linkBody = append(linkBody, buildRtattr(3, "wlan0")...)
	// RTM_NEWADDR IPv4 wlan0
	addrBody := make([]byte, 8)
	addrBody[0] = syscall.AF_INET
	addrBody = append(addrBody, buildRtattr(3, "wlan0")...)
	// RTM_DELADDR IPv6 wlan0
	addr6Body := make([]byte, 8)
	addr6Body[0] = syscall.AF_INET6
	addr6Body = append(addr6Body, buildRtattr(3, "wlan0")...)

	pkt := append(append(buildRtnetlinkMsg(rtmNewLink, linkBody),
		buildRtnetlinkMsg(rtmNewAddr, addrBody)...),
		buildRtnetlinkMsg(rtmDelAddr, addr6Body)...)
	if n := parseRtnetlink(pkt); n != 3 {
		t.Fatalf("应解析 3 条事件，得到 %d", n)
	}
	// carrier off
	linkBody2 := make([]byte, 16)
	nativeEndian.PutUint32(linkBody2[8:12], syscall.IFF_UP)
	linkBody2 = append(linkBody2, buildRtattr(3, "wlan0")...)
	if n := parseRtnetlink(buildRtnetlinkMsg(rtmNewLink, linkBody2)); n != 1 {
		t.Fatalf("carrier off 链路事件应计数，得到 %d", n)
	}
	// 未知类型/截断/空包：无事件不 panic。
	if n := parseRtnetlink(buildRtnetlinkMsg(24, make([]byte, 16))); n != 0 {
		t.Fatalf("路由消息不应生成事件: %d", n)
	}
	if n := parseRtnetlink([]byte{1, 2, 3}); n != 0 {
		t.Fatalf("截断包不应生成事件: %d", n)
	}
	trunc := buildRtnetlinkMsg(rtmNewLink, linkBody)
	if n := parseRtnetlink(trunc[:len(trunc)-3]); n != 0 {
		t.Fatalf("长度字段超出包长应丢弃: %d", n)
	}
}

// inotify 解析：按目录分类解锁/充电。
func TestParseInotify(t *testing.T) {
	mk := func(wd int32, name string) []byte {
		b := make([]byte, 16+len(name)+1)
		nativeEndian.PutUint32(b[0:4], uint32(wd))
		nativeEndian.PutUint32(b[12:16], uint32(len(name)+1))
		copy(b[16:], name)
		return b
	}
	if n := parseInotify(append(mk(1, "com.example"), mk(2, "battery")...)); n != 2 {
		t.Fatalf("inotify 应解析 2 条，得到 %d", n)
	}
	if n := parseInotify([]byte{1, 2}); n != 0 {
		t.Fatalf("截断 inotify 不应生成事件: %d", n)
	}
}

// 唤醒合并：第一发立即、窗口内合并、窗口末尾补发一次不丢。
func TestEnvNotifyCoalescer(t *testing.T) {
	var mu sync.Mutex
	count := 0
	c := newEnvNotifyCoalescer(80*time.Millisecond, func() {
		mu.Lock()
		count++
		mu.Unlock()
	})
	defer c.stop()
	now := time.Now()
	c.fire(now)
	c.fire(now.Add(10 * time.Millisecond))
	c.fire(now.Add(20 * time.Millisecond))
	mu.Lock()
	if count != 1 {
		mu.Unlock()
		t.Fatalf("窗口内应只立即唤醒一次，得到 %d", count)
	}
	mu.Unlock()
	waitFor(t, "尾随补发", 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return count == 2
	})
	// 窗口外再发：立即唤醒。
	c.fire(time.Now().Add(time.Second))
	mu.Lock()
	defer mu.Unlock()
	if count != 3 {
		t.Fatalf("窗口外应立即唤醒，得到 %d", count)
	}
}

// emit 只唤醒不记日志：合并窗口内多条只唤醒，尾随不丢。
func TestEnvEmitNoLogMergedCount(t *testing.T) {
	var mu sync.Mutex
	notifies := 0
	e := &envEvents{}
	e.coalesce = newEnvNotifyCoalescer(0, func() {
		mu.Lock()
		notifies++
		mu.Unlock()
	})
	defer e.coalesce.stop()
	now := time.Date(2026, 12, 16, 19, 30, 5, 123000000, time.Local)
	for i := 0; i < 5; i++ {
		e.emit(now.Add(time.Duration(i) * 100 * time.Millisecond))
	}
	mu.Lock()
	defer mu.Unlock()
	if notifies != 5 {
		t.Fatalf("窗口为 0 时每条都应唤醒，notifies=%d", notifies)
	}
}

// 无关接口事件直接过滤不唤醒，wlan 相关。
func TestIrrelevantIfaceQuiet(t *testing.T) {
	for _, name := range []string{"rmnet_data3", "rmnet0", "ccmni1", "lo", "tun0"} {
		if !irrelevantIface(name) {
			t.Fatalf("%s 应为无关接口", name)
		}
	}
	for _, name := range []string{"wlan0", "wlan1", "p2p0", "ap0", ""} {
		if irrelevantIface(name) {
			t.Fatalf("%s 不应为无关接口", name)
		}
	}
	if classifyUevent("change@/devices/virtual/net/rmnet_data3\x00ACTION=change\x00SUBSYSTEM=net\x00INTERFACE=rmnet_data3\x00") {
		t.Fatal("rmnet uevent 应过滤不唤醒")
	}
}

// 环境事件不记日志：无条件变化与候选出现都不留痕，日志
// 只在启停成功/失败时记结果行。
func TestEnvEventNoLogOnlyResult(t *testing.T) {
	old := wifiSSID
	ssid := "阿佑"
	wifiSSID = func() (string, bool) { return ssid, true }
	defer func() { wifiSSID = old }()

	d := newTestDaemon(t)
	logs := captureLog(d)
	addSvc(t, d, Service{ID: "wifiapp", Name: "音乐", Exe: copyExe(t, sleepExe(t), "wifiapp-note-bin"), Args: []string{"300"},
		CondWifiSSID: "阿佑", Log: true})
	defer lockedStop(d, "wifiapp")
	if _, err := d.startSvc("wifiapp", true); err != nil {
		t.Fatalf("启动: %v", err)
	}
	tickCond(d) // 基线满足
	before := logs.String()

	now := time.Now()
	d.envKick()
	d.featureTick(now)
	if logs.String() != before {
		t.Fatalf("无条件变化不应记日志:\n%s", logs.String())
	}

	// WiFi 断开候选第一票：不动作、不记候选/事件细节。
	ssid = ""
	d.envKick()
	d.featureTick(time.Now())
	if !svcRunning(d, "wifiapp") {
		t.Fatal("候选第一票不应立即停止")
	}
	out := logs.String()
	for _, bad := range []string{"候选", "环境事件", "评估延迟", "合并"} {
		if strings.Contains(out, bad) {
			t.Fatalf("日志不应含细节 %q:\n%s", bad, out)
		}
	}
	// 确认断开后只记已停止结果行。
	tickCond(d)
	tickCond(d)
	waitFor(t, "断开确认后停止", 10*time.Second, func() bool { return !svcRunning(d, "wifiapp") })
	waitFor(t, "已停止结果行", 5*time.Second, func() bool {
		return strings.Contains(logs.String(), "音乐 已停止")
	})
}
