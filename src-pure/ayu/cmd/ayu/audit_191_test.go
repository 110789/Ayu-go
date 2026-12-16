//go:build linux

package main

// 1.0.191 全量审查修复的回归测试：状态标记生命周期、手动门
// 新鲜评估、探活不跨进程、任务禁用/删除清理、配置校验收口。

import (
	"encoding/json"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

// 删除服务后重建同 ID：旧 condSuppress/pendingGate/cycleStarted/
// 探活计数/portOwn 不得继承。
func TestDelServiceClearsFeatureState(t *testing.T) {
	d := newTestDaemon(t)
	addSvc(t, d, Service{ID: "svc1", Name: "一"})
	f := d.features()
	d.mu.Lock()
	f.phase["svc1"] = phaseStarted
	f.healthFails["svc1"] = 2
	f.healthSeen["svc1"] = true
	f.healthOK["svc1"] = true
	if d.portOwn == nil {
		d.portOwn = map[string]portOwnEntry{}
	}
	d.portOwn["svc1"] = portOwnEntry{port: 1234}
	d.mu.Unlock()
	if r := d.cmdDelService("svc1"); !r.OK {
		t.Fatal(r.Msg)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if f.phase["svc1"] != "" || f.healthFails["svc1"] != 0 || f.healthSeen["svc1"] {
		t.Fatal("删除服务后 feature 标记残留")
	}
	if _, ok := d.portOwn["svc1"]; ok {
		t.Fatal("删除服务后 portOwn 残留")
	}
}

// 编辑条件字段后旧抑制/等门标记失效；只改名字不失效。
func TestEditServiceResetsFeatureState(t *testing.T) {
	d := newTestDaemon(t)
	addSvc(t, d, Service{ID: "svc1", Name: "一", CondCharging: true})
	f := d.features()
	d.mu.Lock()
	f.phase["svc1"] = phaseSuppressed
	d.mu.Unlock()
	// 只改名：标记保留。
	r := d.cmdAddProgram(Request{Data: json.RawMessage(`{"id":"svc1","name":"二"}`)})
	if !r.OK {
		t.Fatal(r.Msg)
	}
	d.mu.Lock()
	kept := f.phase["svc1"] == phaseSuppressed
	d.mu.Unlock()
	if !kept {
		t.Fatal("只改名不应清条件标记")
	}
	// 改条件：标记清掉。
	r = d.cmdAddProgram(Request{Data: json.RawMessage(`{"id":"svc1","cond_charging":false,"cond_wifi_ssid":"Home"}`)})
	if !r.OK {
		t.Fatal(r.Msg)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if f.phase["svc1"] != "" {
		t.Fatal("改条件后旧标记未失效")
	}
}

// 手动启动现评条件：condPrev 缓存说满足、实际已不满足时进等待。
func TestManualStartGateFreshEval(t *testing.T) {
	old := wifiSSID
	ssid := ""
	wifiSSID = func() (string, bool) { return ssid, true }
	defer func() { wifiSSID = old }()
	d := newTestDaemon(t)
	addSvc(t, d, Service{ID: "wifiapp", Name: "音乐", CondWifiSSID: "阿佑"})
	sv, _ := d.svcByID("wifiapp")
	f := d.features()
	d.mu.Lock()
	f.condPrev["wifiapp"] = true // 过期缓存：曾经满足
	f.condKnown["wifiapp"] = true
	d.mu.Unlock()
	d.noteManualStart("wifiapp")
	if reason := d.manualStartGate(sv); !strings.Contains(reason, "等待 WiFi") {
		t.Fatalf("手动启动应现评条件进等待，得到 %q", reason)
	}
	if svcRunning(d, "wifiapp") {
		t.Fatal("条件实际未满足时不应启动")
	}
	// 自动路径仍吃缓存（防抖语义）：缓存已被现评更新为不满足，
	// 这里手工改回满足验证 startGate 不现评。
	d.mu.Lock()
	f.condPrev["wifiapp"] = true
	d.mu.Unlock()
	if ok, _ := d.startGate(sv); !ok {
		t.Fatal("自动路径应使用防抖后的缓存判定")
	}
}

// restart 与 start 同款手动门：条件未满足时停后进等待不启动。
func TestRestartWaitsAtGate(t *testing.T) {
	old := wifiSSID
	ssid := "阿佑"
	wifiSSID = func() (string, bool) { return ssid, true }
	defer func() { wifiSSID = old }()
	d := newTestDaemon(t)
	addSvc(t, d, Service{ID: "wifiapp", Name: "音乐", CondWifiSSID: "阿佑"})
	defer lockedStop(d, "wifiapp")
	if r := d.dispatch(Request{Cmd: "start", Args: []string{"wifiapp"}}); !r.OK {
		t.Fatal(r.Msg)
	}
	waitFor(t, "启动", 10*time.Second, func() bool { return svcRunning(d, "wifiapp") })
	ssid = "" // WiFi 断开后 restart：应停下并等待，不靠旧缓存放行
	r := d.dispatch(Request{Cmd: "restart", Args: []string{"wifiapp"}})
	if !r.OK || !strings.Contains(r.Msg, "等待 WiFi") {
		t.Fatalf("restart 应进等待，得到 ok=%v msg=%q", r.OK, r.Msg)
	}
	if svcRunning(d, "wifiapp") {
		t.Fatal("条件未满足时 restart 不应把服务拉起来")
	}
	f := d.features()
	d.mu.Lock()
	pending := f.phase["wifiapp"] == phaseWaiting
	d.mu.Unlock()
	if !pending {
		t.Fatal("restart 等门应记 pendingGate，门开自动拉起")
	}
}

// 探活结论不跨进程：启动新进程清旧 healthOK/healthFails；
// 停止也清。依赖判定不能拿上一轮结论放行。
func TestHealthStateResetOnStartStop(t *testing.T) {
	d := newTestDaemon(t)
	addSvc(t, d, Service{ID: "svc1", Name: "一", HealthKind: "port", HealthTarget: "9"})
	f := d.features()
	d.mu.Lock()
	f.healthSeen["svc1"] = true
	f.healthOK["svc1"] = true
	f.healthFails["svc1"] = 2
	d.mu.Unlock()
	if _, err := d.startSvc("svc1", true); err != nil {
		t.Fatal(err)
	}
	defer lockedStop(d, "svc1")
	d.mu.Lock()
	if f.healthSeen["svc1"] || f.healthOK["svc1"] || f.healthFails["svc1"] != 0 {
		d.mu.Unlock()
		t.Fatal("新进程不应继承旧探活结论/计数")
	}
	f.healthSeen["svc1"] = true
	f.healthOK["svc1"] = true
	d.mu.Unlock()
	if _, err := d.stopSvc("svc1"); err != nil {
		t.Fatal(err)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if f.healthSeen["svc1"] || f.healthOK["svc1"] {
		t.Fatal("停止后探活结论应清掉")
	}
}

// 探活延迟强杀只认原 PID 集合。
func TestHealthKillTargetsIntersection(t *testing.T) {
	got := healthKillTargets([]int{10, 20, 30}, []int{20, 40})
	if len(got) != 1 || got[0] != 20 {
		t.Fatalf("交集应为 [20]，得到 %v", got)
	}
	if got := healthKillTargets([]int{99}, []int{20}); len(got) != 0 {
		t.Fatalf("新进程 PID 不应在强杀名单，得到 %v", got)
	}
}

// 手动 stop 先记抑制：停完 suppress 在、managed 清、pending 清。
func TestManualStopSetsSuppressAndClearsPending(t *testing.T) {
	d := newTestDaemon(t)
	addSvc(t, d, Service{ID: "svc1", Name: "一", CondCharging: true})
	if _, err := d.startSvc("svc1", true); err != nil {
		// 充电条件可能未满足导致等门；直接绕过门验证 stop 语义时
		// 用无条件服务更稳，这里容忍等门结果。
		t.Logf("startSvc: %v", err)
	}
	f := d.features()
	d.mu.Lock()
	f.phase["svc1"] = phaseWaiting
	d.mu.Unlock()
	if r := d.dispatch(Request{Cmd: "stop", Args: []string{"svc1"}}); !r.OK {
		t.Fatal(r.Msg)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if f.phase["svc1"] != phaseSuppressed {
		t.Fatal("手动停后应记 condSuppress")
	}
	if f.phase["svc1"] == phaseWaiting {
		t.Fatal("手动停后 managed/pending 应清掉")
	}
}

// 禁用任务取消待补跑；删除任务清事件基线；改触发清基线与补跑。
func TestTaskDisableDeleteEditCleanup(t *testing.T) {
	d := newTestDaemon(t)
	r := d.cmdAddTask(Request{Data: json.RawMessage(
		`{"id":"t1","name":"任务","trigger":"charging@","cmd":"true","enabled":true}`)})
	if !r.OK {
		t.Fatal(r.Msg)
	}
	f := d.features()
	d.mu.Lock()
	ts := d.tstate["t1"]
	ts.PendingCond = true
	d.tstate["t1"] = ts
	f.taskEventKnown["t1"] = true
	f.taskEventPrev["t1"] = true
	d.mu.Unlock()
	if r := d.cmdTaskEnable("t1", false); !r.OK {
		t.Fatal(r.Msg)
	}
	d.mu.Lock()
	if d.tstate["t1"].PendingCond {
		d.mu.Unlock()
		t.Fatal("禁用任务应取消待补跑")
	}
	if f.taskEventKnown["t1"] {
		d.mu.Unlock()
		t.Fatal("禁用/启用应清事件基线")
	}
	// 重新布置后改触发。
	ts = d.tstate["t1"]
	ts.PendingCond = true
	d.tstate["t1"] = ts
	f.taskEventKnown["t1"] = true
	d.mu.Unlock()
	r = d.cmdAddTask(Request{Data: json.RawMessage(
		`{"id":"t1","trigger":"wifi@Home","cmd":"true","enabled":true}`)})
	if !r.OK {
		t.Fatal(r.Msg)
	}
	d.mu.Lock()
	if d.tstate["t1"].PendingCond || f.taskEventKnown["t1"] {
		d.mu.Unlock()
		t.Fatal("改触发应清待补跑与事件基线")
	}
	f.taskEventKnown["t1"] = true
	d.mu.Unlock()
	if r := d.cmdDelTask("t1"); !r.OK {
		t.Fatal(r.Msg)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if f.taskEventKnown["t1"] {
		t.Fatal("删除任务应清事件基线")
	}
}

// clampConfigRanges 丢弃非法/重复 ID，保留第一条。
func TestClampDropsBadAndDupIDs(t *testing.T) {
	d := newTestDaemon(t)
	c := Config{
		Services: []Service{
			{ID: "ok", Kind: "program"},
			{ID: "../evil", Kind: "program"},
			{ID: "ok", Kind: "program", Name: "重复"},
			{ID: strings.Repeat("a", 65), Kind: "program"},
			{ID: "badkind", Kind: "weird", StopSignal: "KILL"},
		},
		Tasks: []Task{
			{ID: "t1", Trigger: "daily@08:00"},
			{ID: "t1", Trigger: "daily@09:00"},
			{ID: "bad/id", Trigger: "daily@08:00"},
		},
	}
	d.clampConfigRanges(&c)
	if len(c.Services) != 2 || c.Services[0].ID != "ok" || c.Services[1].ID != "badkind" {
		t.Fatalf("服务清理结果不对: %+v", c.Services)
	}
	if c.Services[1].Kind != "program" || c.Services[1].StopSignal != "" {
		t.Fatalf("坏 kind/stop_signal 应归一化: %+v", c.Services[1])
	}
	if len(c.Tasks) != 1 || c.Tasks[0].Trigger != "daily@08:00" {
		t.Fatalf("任务清理结果不对: %+v", c.Tasks)
	}
}

// 导入坏配置（重复 ID/坏触发）在写盘前拒绝，当前配置不动。
func TestImportRejectsBadConfigBeforeWrite(t *testing.T) {
	d := newTestDaemonWithLocator(t)
	t.Cleanup(d.closeManagerLog)
	good := `{"services":[{"id":"s1","name":"一","kind":"program","exe":"/bin/true"}],"tasks":[]}`
	if r := d.dispatch(Request{Cmd: "config.import", Data: json.RawMessage(good)}); !r.OK {
		t.Fatal(r.Msg)
	}
	for _, bad := range []string{
		`{"services":[{"id":"s1","kind":"program","exe":"/bin/true"},{"id":"s1","kind":"program","exe":"/bin/true"}],"tasks":[]}`,
		`{"services":[{"id":"../x","kind":"program","exe":"/bin/true"}],"tasks":[]}`,
		`{"services":[],"tasks":[{"id":"t1","trigger":"charging@junk","cmd":"true"}]}`,
		`{"services":[{"id":"s2","kind":"weird","exe":"/bin/true"}],"tasks":[]}`,
	} {
		if r := d.dispatch(Request{Cmd: "config.import", Data: json.RawMessage(bad)}); r.OK {
			t.Fatalf("坏配置不应导入成功: %s", bad)
		}
		snap := d.snapshot()
		if len(snap.Services) != 1 || snap.Services[0].ID != "s1" {
			t.Fatalf("坏配置导入后当前配置被改: %+v", snap.Services)
		}
	}
}

// auto 非法参数不误关自启；未知命令回显截断。
func TestAutoArgValidation(t *testing.T) {
	d := newTestDaemon(t)
	addSvc(t, d, Service{ID: "svc1", Name: "一", Auto: true})
	if r := d.dispatch(Request{Cmd: "auto", Args: []string{"svc1", "onn"}}); r.OK {
		t.Fatal("auto 非法参数应拒绝")
	}
	if !d.snapshot().Services[0].Auto {
		t.Fatal("auto 拼写错误不应关掉自启")
	}
	r := d.dispatch(Request{Cmd: strings.Repeat("x", 5000)})
	if len([]rune(r.Msg)) > 100 {
		t.Fatalf("未知命令回显应截断，长度 %d", len([]rune(r.Msg)))
	}
}

// portUp 对关闭端口快速返回 false（不等满 350ms）。
func TestPortUpClosedFast(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	start := time.Now()
	if portUp(port) {
		t.Fatal("关闭的端口不应判通")
	}
	if elapsed := time.Since(start); elapsed > 300*time.Millisecond {
		t.Fatalf("portUp 关闭端口应快速返回，耗时 %v", elapsed)
	}
}

// tailBuf 并发读写无竞态（-race 子集覆盖）。
func TestTailBufConcurrent(t *testing.T) {
	tb := &tailBuf{max: 1024}
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				tb.Write([]byte("0123456789abcdef"))
				_ = tb.String()
			}
		}()
	}
	wg.Wait()
	if len(tb.String()) > 1024 {
		t.Fatal("tailBuf 应截断到 max")
	}
}

// svc.add 校验：超长 ID、坏 stop_signal、坏 app_bg_mode 拒绝。
func TestAddProgramValidation191(t *testing.T) {
	d := newTestDaemon(t)
	for _, bad := range []string{
		`{"id":"` + strings.Repeat("a", 65) + `","exe":"/bin/true"}`,
		`{"id":"s1","exe":"/bin/true","stop_signal":"KILL"}`,
		`{"id":"s1","exe":"/bin/true","app_bg_mode":"weird"}`,
		`{"id":"s1","exe":"/bin/true","match":"` + strings.Repeat("m", 600) + `"}`,
	} {
		if r := d.cmdAddProgram(Request{Data: json.RawMessage(bad)}); r.OK {
			t.Fatalf("应拒绝: %s", bad[:60])
		}
	}
}
