//go:build linux

package main

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"ayu/internal/spec"
	"testing"
	"time"
)

func sleepExe(t *testing.T) string {
	t.Helper()
	p, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("系统里没有 sleep 命令")
	}
	return p
}

func addSvc(t *testing.T, d *Daemon, s Service) {
	t.Helper()
	if s.Exe == "" {
		s.Exe = sleepExe(t)
		s.Args = []string{"300"}
	}
	resp := d.cmdAddProgram(Request{Data: mustJSON(t, s)})
	if !resp.OK {
		t.Fatalf("添加服务 %s 失败: %s", s.ID, resp.Msg)
	}
}

func copyExe(t *testing.T, src, name string) string {
	t.Helper()
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(dst, b, 0o755); err != nil {
		t.Fatal(err)
	}
	return dst
}

// tickCond 模拟一个条件检查周期：清限频标记后跑一轮 featureTick。
func tickCond(d *Daemon) {
	f := d.features()
	d.mu.Lock()
	f.lastCondTick = time.Time{}
	f.wifiCacheAt = time.Time{}
	// 1.0.196 驻留防抖：一轮 tickCond 代表一个完整条件周期，
	// 候选驻留计时同步推进，连续两轮同读数即驻留确认。
	for k := range f.condCandAt {
		f.condCandAt[k] = f.condCandAt[k].Add(-31 * time.Second)
	}
	for k := range f.taskEventCandAt {
		f.taskEventCandAt[k] = f.taskEventCandAt[k].Add(-31 * time.Second)
	}
	// 1.0.198 消失确认要求两次观察时间隔开：一轮 tickCond
	// 代表一个完整周期，消失计时同步推进。
	for k := range f.appGoneAt {
		f.appGoneAt[k] = f.appGoneAt[k].Add(-31 * time.Second)
	}
	d.mu.Unlock()
	d.featureTick(time.Now())
}

func svcRunning(d *Daemon, id string) bool {
	s, ok := d.svcByID(id)
	return ok && len(d.pidsOf(s)) > 0
}

// 旧配置兼容：没有新字段的 JSON 读进来行为不变，新字段往返不丢。
func TestFeatureFieldsCompatAndRoundTrip(t *testing.T) {
	old := []byte(`{"id":"a","name":"旧服务","kind":"program","exe":"/bin/sleep","auto":true,"restart":true,"log":true}`)
	var s Service
	if err := json.Unmarshal(old, &s); err != nil {
		t.Fatal(err)
	}
	if s.HealthKind != "" || s.DependsOn != "" || s.StartAfterUnlock || s.hasConditions() {
		t.Fatalf("旧配置不应带出新功能: %+v", s)
	}
	if err := validateServiceFeatures(s); err != nil {
		t.Fatal(err)
	}
	full := Service{
		ID: "b", Name: "新服务", Kind: "app", AppPackage: "com.example.app", AppBackground: true,
		HealthKind: "port", HealthTarget: "7890", HealthIntervalSec: 45, HealthFailLimit: 5,
		StartAfterUnlock: true, DependsOn: "a",
		CondCharging: true, CondWifiSSID: "HomeWiFi", CondTimeStart: "22:00", CondTimeEnd: "06:00",
	}
	b, err := json.Marshal(full)
	if err != nil {
		t.Fatal(err)
	}
	var back Service
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if back.AppPackage != full.AppPackage || !back.AppBackground ||
		back.HealthKind != full.HealthKind || back.HealthTarget != full.HealthTarget ||
		back.HealthIntervalSec != full.HealthIntervalSec || back.HealthFailLimit != full.HealthFailLimit ||
		!back.StartAfterUnlock || back.DependsOn != full.DependsOn ||
		!back.CondCharging || back.CondWifiSSID != full.CondWifiSSID ||
		back.CondTimeStart != full.CondTimeStart || back.CondTimeEnd != full.CondTimeEnd {
		t.Fatalf("新字段往返丢失:\n%+v\n%+v", full, back)
	}
	// 导出配置带新字段（导出是整份 Config 快照）。
	d := newTestDaemon(t)
	addSvc(t, d, Service{ID: "exp", Name: "导出", HealthKind: "url", HealthTarget: "http://127.0.0.1:9090/", HealthIntervalSec: 30})
	resp := d.cmdConfigExport(Request{})
	data, _ := json.Marshal(resp.Data)
	if !strings.Contains(string(data), `"health_kind":"url"`) {
		t.Fatalf("导出配置丢了探活字段: %s", data)
	}
}

func TestValidateServiceFeatures(t *testing.T) {
	bad := []Service{
		{ID: "x", HealthKind: "ping"},
		{ID: "x", HealthKind: "port", HealthTarget: "abc"},
		{ID: "x", HealthKind: "port", HealthTarget: "70000"},
		{ID: "x", HealthKind: "url", HealthTarget: "127.0.0.1:9090"},
		{ID: "x", HealthIntervalSec: 9999},
		{ID: "x", CondTimeStart: "08:00"},
		{ID: "x", CondTimeStart: "8:00", CondTimeEnd: "09:00"},
		{ID: "x", CondTimeStart: "08:00", CondTimeEnd: "08:00"},
		{ID: "x", DependsOn: "x"},
	}
	for i, s := range bad {
		if err := validateServiceFeatures(s); err == nil {
			t.Fatalf("第 %d 个坏配置没被拦: %+v", i, s)
		}
	}
	good := Service{ID: "x", HealthKind: "port", HealthTarget: "7890", HealthIntervalSec: 60, HealthFailLimit: 3,
		CondTimeStart: "22:00", CondTimeEnd: "06:00"}
	if err := validateServiceFeatures(good); err != nil {
		t.Fatal(err)
	}
}

// 循环依赖与不存在的依赖在保存时拒绝；手改配置的环被清理。
func TestDependsOnCycleRejected(t *testing.T) {
	d := newTestDaemon(t)
	// 依赖不存在的服务：拒绝。
	resp := d.cmdAddProgram(Request{Data: mustJSON(t, Service{ID: "a", Name: "A", Exe: sleepExe(t), Args: []string{"300"}, DependsOn: "ghost"})})
	if resp.OK {
		t.Fatal("依赖不存在的服务应被拒绝")
	}
	addSvc(t, d, Service{ID: "b", Name: "B"})
	addSvc(t, d, Service{ID: "a", Name: "A", DependsOn: "b"})
	// 把 b 改成依赖 a：成环，拒绝且 b 原配置不变。
	resp = d.cmdAddProgram(Request{Data: mustJSON(t, Service{ID: "b", Name: "B", Exe: sleepExe(t), Args: []string{"300"}, DependsOn: "a"})})
	if resp.OK {
		t.Fatal("循环依赖应被拒绝")
	}
	if s, _ := d.svcByID("b"); s.DependsOn != "" {
		t.Fatalf("被拒绝的编辑不应落盘，b.DependsOn=%q", s.DependsOn)
	}
	// 手改配置成环：sanitize 清掉，不死锁。
	cfg := Config{Services: []Service{{ID: "x", DependsOn: "y"}, {ID: "y", DependsOn: "x"}, {ID: "z", DependsOn: "z"}}}
	d.sanitizeDependsOn(&cfg)
	for _, s := range cfg.Services {
		if s.DependsOn != "" {
			t.Fatalf("环/自依赖应被清理: %+v", s)
		}
	}
}

func TestInTimeWindow(t *testing.T) {
	at := func(h, m int) time.Time { return time.Date(2026, 12, 16, h, m, 0, 0, time.Local) }
	cases := []struct {
		now        time.Time
		start, end string
		want       bool
	}{
		{at(9, 0), "08:00", "23:00", true},
		{at(7, 59), "08:00", "23:00", false},
		{at(23, 0), "08:00", "23:00", false},
		{at(8, 0), "08:00", "23:00", true},
		{at(23, 30), "22:00", "06:00", true}, // 跨天
		{at(3, 0), "22:00", "06:00", true},   // 跨天后半段
		{at(12, 0), "22:00", "06:00", false}, // 跨天窗口外
		{at(6, 0), "22:00", "06:00", false},  // 结束时刻不含
	}
	for i, c := range cases {
		if got := inTimeWindow(c.now, c.start, c.end); got != c.want {
			t.Fatalf("第 %d 例: %v 在 %s-%s 内=%v，期望 %v", i, c.now.Format("15:04"), c.start, c.end, got, c.want)
		}
	}
}

func TestEvalConditions(t *testing.T) {
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.Local)
	charging := func(v, known bool) func() (bool, bool) { return func() (bool, bool) { return v, known } }
	ssid := func(v string, known bool) func() (string, bool) { return func() (string, bool) { return v, known } }

	s := Service{CondCharging: true, CondWifiSSID: "Home", CondTimeStart: "08:00", CondTimeEnd: "23:00"}
	if sat, known, _, _ := evalCondSetKind(serviceCondSet(s), now, charging(true, true), ssid("Home", true), deviceUnlocked); !sat || !known {
		t.Fatal("全部满足应为 sat")
	}
	if sat, known, _, _ := evalCondSetKind(serviceCondSet(s), now, charging(false, true), ssid("Home", true), deviceUnlocked); sat || !known {
		t.Fatal("没充电应为不满足")
	}
	if sat, known, _, _ := evalCondSetKind(serviceCondSet(s), now, charging(true, true), ssid("Other", true), deviceUnlocked); sat || !known {
		t.Fatal("WiFi 不对应当不满足")
	}
	// 读不到状态：未知，调用方保持现状。
	if _, known, _, _ := evalCondSetKind(serviceCondSet(s), now, charging(false, false), ssid("Home", true), deviceUnlocked); known {
		t.Fatal("充电状态读不到应为未知")
	}
	if _, known, _, _ := evalCondSetKind(serviceCondSet(s), now, charging(true, true), ssid("", false), deviceUnlocked); known {
		t.Fatal("WiFi 读不到应为未知")
	}
}

func TestParseWifiStatus(t *testing.T) {
	if ssid, known := parseWifiStatus("Wifi is enabled\nWifi is connected to \"HomeWiFi\"\n"); ssid != "HomeWiFi" || !known {
		t.Fatalf("解析已连接失败: %q %v", ssid, known)
	}
	if ssid, known := parseWifiStatus("Wifi is not connected\n"); ssid != "" || !known {
		t.Fatalf("解析未连接失败: %q %v", ssid, known)
	}
	// 真机证据（2026-12-16）：Wifi is disabled 必须判为已知不满足，
	// 不能当未知保持现状。
	if ssid, known := parseWifiStatus("Wifi is disabled\nWifi scanning is always available\n"); ssid != "" || !known {
		t.Fatalf("解析 WiFi 关闭失败: %q %v", ssid, known)
	}
	if _, known := parseWifiStatus("乱七八糟的输出"); known {
		t.Fatal("解析不出来应为未知")
	}
}

// 探活网址：2xx/4xx 算通，5xx 与连接失败算不通。
func TestProbeHealthURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok":
			w.WriteHeader(200)
		case "/notfound":
			w.WriteHeader(404)
		default:
			w.WriteHeader(503)
		}
	}))
	defer srv.Close()
	if !probeHealth(Service{HealthKind: "url", HealthTarget: srv.URL + "/ok"}) {
		t.Fatal("200 应算通")
	}
	if !probeHealth(Service{HealthKind: "url", HealthTarget: srv.URL + "/notfound"}) {
		t.Fatal("404 说明服务在应答，应算通")
	}
	if probeHealth(Service{HealthKind: "url", HealthTarget: srv.URL + "/err"}) {
		t.Fatal("503 应算不通")
	}
	srv.Close()
	if probeHealth(Service{HealthKind: "url", HealthTarget: srv.URL + "/ok"}) {
		t.Fatal("连接失败应算不通")
	}
}

// 探活端口集成：真进程 + 真监听，监听关掉后连续失败达阈值杀进程，
// 监督器按退避把服务重新拉起；手动停止后不再探活拉起。
func TestHealthProbeKillsAndSupervisorRestarts(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	d := newTestDaemon(t)
	addSvc(t, d, Service{ID: "hp", Name: "探活", Restart: true,
		HealthKind: "port", HealthTarget: strconv.Itoa(port), HealthIntervalSec: 1, HealthFailLimit: 2})
	if _, err := lockedStart(d, "hp"); err != nil {
		t.Fatal(err)
	}
	defer lockedStop(d, "hp")
	s, _ := d.svcByID("hp")
	// 等启动宽限过去（宽限=间隔 1 秒）。
	time.Sleep(1200 * time.Millisecond)
	d.runHealthProbePIDs(s, time.Now(), d.pidsOf(s))
	if !svcRunning(d, "hp") {
		t.Fatal("探活通过时不应杀进程")
	}
	// 关掉监听模拟假死：连续两次失败达阈值。
	ln.Close()
	d.runHealthProbePIDs(s, time.Now(), d.pidsOf(s))
	if !svcRunning(d, "hp") {
		t.Fatal("只失败 1 次不应杀进程")
	}
	d.runHealthProbePIDs(s, time.Now(), d.pidsOf(s))
	waitFor(t, "假死进程被杀", 5*time.Second, func() bool { return !svcRunning(d, "hp") })
	// 监督器按退避重启（desired 保持 true）。
	waitFor(t, "监督器重启服务", 10*time.Second, func() bool {
		d.superviseOnce()
		return svcRunning(d, "hp")
	})
	// 手动停止后探活不拉起。
	if _, err := lockedStop(d, "hp"); err != nil {
		t.Fatal(err)
	}
	d.featureTick(time.Now().Add(time.Hour))
	time.Sleep(300 * time.Millisecond)
	if svcRunning(d, "hp") {
		t.Fatal("手动停止后不应被探活拉起")
	}
}

// 依赖集成：依赖未就绪时自启被挡，依赖起来后自动启动自己。
func TestDependencyGateIntegration(t *testing.T) {
	d := newTestDaemon(t)
	// 两个服务用各自的 sleep 副本：同 exe 时 pidsOf 按 exe 扫描会
	// 把对方的进程也认成自己的，停不干净。
	depExe := copyExe(t, sleepExe(t), "dep-bin")
	mainExe := copyExe(t, sleepExe(t), "main-bin")
	addSvc(t, d, Service{ID: "dep", Name: "依赖", Auto: true, Restart: true, Exe: depExe, Args: []string{"300"}})
	addSvc(t, d, Service{ID: "main", Name: "主服务", Auto: true, Restart: true, DependsOn: "dep", Exe: mainExe, Args: []string{"300"}})
	d.bootStartWithRetry("main")
	if svcRunning(d, "main") {
		t.Fatal("依赖未就绪时不应启动")
	}
	if _, err := lockedStart(d, "dep"); err != nil {
		t.Fatal(err)
	}
	defer lockedStop(d, "dep")
	defer lockedStop(d, "main")
	d.featureTick(time.Now())
	waitFor(t, "依赖就绪后主服务自动启动", 10*time.Second, func() bool { return svcRunning(d, "main") })
	// 依赖停止不连带停自己。
	if _, err := lockedStop(d, "dep"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if !svcRunning(d, "main") {
		t.Fatal("依赖停止不应连带停自己")
	}
}

// 解锁后启动：未解锁时自启被挡，解锁后自动拉起。
func TestStartAfterUnlockIntegration(t *testing.T) {
	oldDir, oldProp := ceAppDataDir, ceAvailableProp
	ceAppDataDir = filepath.Join(t.TempDir(), "ce-data")
	ceAvailableProp = func() (string, bool) { return "false", true }
	defer func() { ceAppDataDir, ceAvailableProp = oldDir, oldProp }()

	d := newTestDaemon(t)
	addSvc(t, d, Service{ID: "unl", Name: "解锁后", Auto: true, Restart: true, StartAfterUnlock: true})
	d.bootStartWithRetry("unl")
	if svcRunning(d, "unl") {
		t.Fatal("未解锁时不应启动")
	}
	// 模拟解锁：CE 目录出现。
	if err := os.MkdirAll(ceAppDataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	defer lockedStop(d, "unl")
	d.featureTick(time.Now())
	waitFor(t, "解锁后自动启动", 10*time.Second, func() bool { return svcRunning(d, "unl") })
}

// 条件运行集成：充电满足拉起、拔电停、手动停禁用规则、
// 手动开重新启用。
func TestConditionChargingIntegration(t *testing.T) {
	old := chargingState
	charging := false
	chargingState = func() (bool, bool) { return charging, true }
	defer func() { chargingState = old }()

	d := newTestDaemon(t)
	addSvc(t, d, Service{ID: "cond", Name: "条件", Auto: true, Restart: true, CondCharging: true})
	defer lockedStop(d, "cond")

	d.featureTick(time.Now())
	time.Sleep(300 * time.Millisecond)
	if svcRunning(d, "cond") {
		t.Fatal("没充电时不应启动")
	}
	charging = true
	tickCond(d)
	tickCond(d)
	waitFor(t, "充电后自动启动", 10*time.Second, func() bool { return svcRunning(d, "cond") })

	charging = false
	tickCond(d)
	tickCond(d)
	waitFor(t, "拔电后自动停止", 10*time.Second, func() bool { return !svcRunning(d, "cond") })

	// 再次充电拉起后手动停：本轮周期内条件仍满足也不自动拉。
	charging = true
	tickCond(d)
	tickCond(d)
	// 1.0.198：上一次启动还在途时翻转记 waiting，主循环后续
	// featureTick 重试；这里用 tickCond 模拟主循环轮次。
	waitFor(t, "再次充电自动启动", 10*time.Second, func() bool { tickCond(d); return svcRunning(d, "cond") })
	if _, err := lockedStop(d, "cond"); err != nil {
		t.Fatal(err)
	}
	d.noteManualStop("cond")
	d.featureTick(time.Now())
	time.Sleep(300 * time.Millisecond)
	if svcRunning(d, "cond") {
		t.Fatal("手动停后本轮条件周期内不应自动拉起")
	}
	// 手动关已禁用规则（1.0.200）：条件翻转一轮也不拉起，
	// 手动开重新启用才启动。Auto 不能绕过禁用。
	charging = false
	tickCond(d)
	tickCond(d)
	charging = true
	tickCond(d)
	tickCond(d)
	time.Sleep(300 * time.Millisecond)
	if svcRunning(d, "cond") {
		t.Fatal("手动关禁用规则后条件翻转不应拉起")
	}
	if r := d.dispatch(Request{Cmd: "start", Args: []string{"cond"}}); !r.OK {
		t.Fatal(r.Msg)
	}
	waitFor(t, "手动开重新启用规则启动", 10*time.Second, func() bool { return svcRunning(d, "cond") })
}

// 条件读不到状态时保持现状，不误停。
func TestConditionUnknownKeepsRunning(t *testing.T) {
	old := chargingState
	known := true
	chargingState = func() (bool, bool) { return true, known }
	defer func() { chargingState = old }()

	d := newTestDaemon(t)
	addSvc(t, d, Service{ID: "cond2", Name: "条件2", Auto: true, Restart: true, CondCharging: true})
	defer lockedStop(d, "cond2")
	d.featureTick(time.Now())
	waitFor(t, "条件满足启动", 10*time.Second, func() bool { return svcRunning(d, "cond2") })
	known = false
	d.featureTick(time.Now())
	time.Sleep(300 * time.Millisecond)
	if !svcRunning(d, "cond2") {
		t.Fatal("条件状态读不到时不应误停")
	}
}

// 事件触发解析与文案；旧触发格式不变。
func parseTriggerForTest(s string) (string, error) {
	tr, err := spec.Parse(s)
	if err != nil {
		return "", err
	}
	return tr.Spec(), nil
}

func TestEventTriggerParse(t *testing.T) {
	for _, specStr := range []string{"charging@", "unlock@", "wifi@HomeWiFi", "daily@08:30", "week@1,3@09:00", "month@1@09:00", "every@6h", "boot@2m"} {
		tr, err := parseTriggerForTest(specStr)
		if err != nil {
			t.Fatalf("%s 解析失败: %v", specStr, err)
		}
		if tr != specStr {
			t.Fatalf("%s 往返变成 %s", specStr, tr)
		}
	}
	if _, err := parseTriggerForTest("wifi@"); err == nil {
		t.Fatal("wifi@ 没写名称应报错")
	}
}

// 事件触发防重复：基线不触发、翻转触发一次、持续满足不重复、
// 状态翻回去再翻回来才再触发。
func TestEventTriggerNoRepeat(t *testing.T) {
	old := chargingState
	charging := true
	chargingState = func() (bool, bool) { return charging, true }
	defer func() { chargingState = old }()

	d := newTestDaemon(t)
	out := filepath.Join(t.TempDir(), "ran.txt")
	resp := d.cmdAddTask(Request{Data: mustJSON(t, Task{
		ID: "evt", Name: "插电任务", Trigger: "charging@",
		Cmd: "echo x >> " + out, TimeoutSec: 10, Enabled: true,
	})})
	if !resp.OK {
		t.Fatal(resp.Msg)
	}
	count := func() int {
		b, err := os.ReadFile(out)
		if err != nil {
			return 0
		}
		return strings.Count(string(b), "x")
	}
	// 启动时已插电：只建基线，不触发。
	d.featureTick(time.Now())
	time.Sleep(300 * time.Millisecond)
	if count() != 0 {
		t.Fatal("基线状态不应触发")
	}
	charging = false
	tickCond(d)
	tickCond(d)
	charging = true
	tickCond(d)
	tickCond(d)
	waitFor(t, "插电翻转触发", 5*time.Second, func() bool { return count() == 1 })
	// 持续插电不重复。
	d.featureTick(time.Now())
	time.Sleep(300 * time.Millisecond)
	if count() != 1 {
		t.Fatalf("同一事件周期不应重复，跑了 %d 次", count())
	}
	// 拔电再插电：新周期再触发。
	charging = false
	tickCond(d)
	tickCond(d)
	charging = true
	tickCond(d)
	tickCond(d)
	waitFor(t, "新周期再触发", 5*time.Second, func() bool { return count() == 2 })
}

// 执行条件：到点不满足等补跑，条件满足后补跑一次；
// skip 模式到点不满足直接跳过、不补跑。
func TestTaskConditionWaitAndSkip(t *testing.T) {
	old := chargingState
	charging := false
	chargingState = func() (bool, bool) { return charging, true }
	defer func() { chargingState = old }()

	d := newTestDaemon(t)
	dir := t.TempDir()
	outWait := filepath.Join(dir, "wait.txt")
	outSkip := filepath.Join(dir, "skip.txt")
	for _, tk := range []Task{
		{ID: "waitt", Name: "等补跑", Trigger: "daily@00:00", Cmd: "echo x >> " + outWait, TimeoutSec: 10, Enabled: true, CondCharging: true, CondMiss: "wait"},
		{ID: "skipt", Name: "跳过", Trigger: "daily@00:00", Cmd: "echo x >> " + outSkip, TimeoutSec: 10, Enabled: true, CondCharging: true, CondMiss: "skip"},
	} {
		if resp := d.cmdAddTask(Request{Data: mustJSON(t, tk)}); !resp.OK {
			t.Fatal(resp.Msg)
		}
	}
	now := time.Now()
	snap := d.snapshot()
	for _, id := range []string{"waitt", "skipt"} {
		ssidFn, chargingFn, unlockFn := d.condReaders()
		d.fireTask(*snap.task(id), now, ssidFn, chargingFn, unlockFn)
	}
	time.Sleep(300 * time.Millisecond)
	if _, err := os.Stat(outWait); err == nil {
		t.Fatal("条件不满足时不应执行")
	}
	d.mu.Lock()
	pending := d.tstate["waitt"].PendingCond
	d.mu.Unlock()
	if !pending {
		t.Fatal("wait 模式应记等补跑")
	}
	// 条件满足后补跑一次，skip 的不补。
	charging = true
	d.featureTick(time.Now())
	waitFor(t, "条件满足补跑", 5*time.Second, func() bool {
		b, err := os.ReadFile(outWait)
		return err == nil && strings.Count(string(b), "x") == 1
	})
	time.Sleep(300 * time.Millisecond)
	if _, err := os.Stat(outSkip); err == nil {
		t.Fatal("skip 模式不应补跑")
	}
	d.mu.Lock()
	pending = d.tstate["waitt"].PendingCond
	d.mu.Unlock()
	if pending {
		t.Fatal("补跑后应清等补跑标记")
	}
}

// 叠加：手动停优先级最高——条件满足、依赖就绪、探活都不能拉起；
// 手动关禁用规则，条件翻转也不拉起，手动开才重新启用。
func TestManualStopNotRevived(t *testing.T) {
	old := chargingState
	charging := true
	chargingState = func() (bool, bool) { return charging, true }
	defer func() { chargingState = old }()

	d := newTestDaemon(t)
	addSvc(t, d, Service{ID: "ms", Name: "手动停", Auto: true, Restart: true, CondCharging: true})
	defer lockedStop(d, "ms")
	d.featureTick(time.Now())
	waitFor(t, "条件满足启动", 10*time.Second, func() bool { return svcRunning(d, "ms") })
	if _, err := lockedStop(d, "ms"); err != nil {
		t.Fatal(err)
	}
	d.noteManualStop("ms")
	// 条件持续满足 + 监督多轮：不拉起。
	for i := 0; i < 3; i++ {
		d.featureTick(time.Now())
		d.superviseOnce()
	}
	time.Sleep(300 * time.Millisecond)
	if svcRunning(d, "ms") {
		t.Fatal("手动停后不应被条件/监督拉起")
	}
	// 手动停已禁用规则（1.0.200）：条件翻转一轮也不拉起，
	// 手动开重新启用才启动。
	charging = false
	tickCond(d)
	tickCond(d)
	charging = true
	tickCond(d)
	tickCond(d)
	time.Sleep(300 * time.Millisecond)
	if svcRunning(d, "ms") {
		t.Fatal("手动停禁用规则后条件翻转不应拉起")
	}
	if r := d.dispatch(Request{Cmd: "start", Args: []string{"ms"}}); !r.OK {
		t.Fatal(r.Msg)
	}
	waitFor(t, "手动开重新启用规则启动", 10*time.Second, func() bool { return svcRunning(d, "ms") })
}

// 叠加：依赖链拓扑序 C→B→A；手动启动等依赖。
func TestDependencyChainOrderAndManualWait(t *testing.T) {
	d := newTestDaemon(t)
	addSvc(t, d, Service{ID: "cc", Name: "C", Auto: true, Exe: copyExe(t, sleepExe(t), "cc-bin"), Args: []string{"300"}})
	addSvc(t, d, Service{ID: "cb", Name: "B", Auto: true, DependsOn: "cc", Exe: copyExe(t, sleepExe(t), "cb-bin"), Args: []string{"300"}})
	addSvc(t, d, Service{ID: "ca", Name: "A", Auto: true, DependsOn: "cb", Exe: copyExe(t, sleepExe(t), "ca-bin"), Args: []string{"300"}})
	defer lockedStop(d, "ca")
	defer lockedStop(d, "cb")
	defer lockedStop(d, "cc")
	got := d.topoOrderIDs([]string{"ca", "cb", "cc"})
	if strings.Join(got, ",") != "cc,cb,ca" {
		t.Fatalf("拓扑序应为 cc,cb,ca，得到 %v", got)
	}
	// 手动启动 A：依赖未就绪进等待，不直接启动。
	sv, _ := d.svcByID("ca")
	d.noteManualStart("ca")
	if reason := d.manualStartGate(sv); reason == "" {
		t.Fatal("手动启动应等依赖")
	}
	if svcRunning(d, "ca") {
		t.Fatal("等待依赖时不应已启动")
	}
	if w := d.waitingReasonWithApp(sv, false, nil); !strings.Contains(w, "等待依赖") {
		t.Fatalf("状态应显示等待依赖，得到 %q", w)
	}
	// C、B 依次起来后，A 自动启动。
	if _, err := lockedStart(d, "cc"); err != nil {
		t.Fatal(err)
	}
	d.bootStartWithRetry("cb")
	waitFor(t, "B 依赖就绪启动", 10*time.Second, func() bool { return svcRunning(d, "cb") })
	d.featureTick(time.Now())
	waitFor(t, "A 依赖就绪自动启动", 10*time.Second, func() bool { return svcRunning(d, "ca") })
	// 依赖被手动停：下级保持运行，状态提示。
	if _, err := lockedStop(d, "cb"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if !svcRunning(d, "ca") {
		t.Fatal("依赖停止不应连带停下级")
	}
	if w := d.waitingReasonWithApp(sv, true, nil); !strings.Contains(w, "已停止") {
		t.Fatalf("状态应提示依赖已停，得到 %q", w)
	}
}

// 叠加：探活重启与崩溃重启共用计数，一次假死只计一次。
func TestHealthRestartSingleBudgetCount(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	d := newTestDaemon(t)
	addSvc(t, d, Service{ID: "hb", Name: "探活计数", Restart: true,
		HealthKind: "port", HealthTarget: strconv.Itoa(port), HealthIntervalSec: 1, HealthFailLimit: 1})
	if _, err := lockedStart(d, "hb"); err != nil {
		t.Fatal(err)
	}
	defer lockedStop(d, "hb")
	time.Sleep(1200 * time.Millisecond)
	ln.Close()
	s, _ := d.svcByID("hb")
	d.runHealthProbePIDs(s, time.Now(), d.pidsOf(s))
	waitFor(t, "假死被杀", 5*time.Second, func() bool { return !svcRunning(d, "hb") })
	waitFor(t, "监督重启", 10*time.Second, func() bool {
		d.superviseOnce()
		return svcRunning(d, "hb")
	})
	d.mu.Lock()
	count := 0
	if ri := d.rst["hb"]; ri != nil {
		count = ri.Count
	}
	d.mu.Unlock()
	if count != 1 {
		t.Fatalf("一次假死重启应只计 1 次，得到 %d", count)
	}
}

// 叠加：任务补跑只补一次，多次到点不积压。
func TestTaskPendingOnlyOnce(t *testing.T) {
	old := chargingState
	charging := false
	chargingState = func() (bool, bool) { return charging, true }
	defer func() { chargingState = old }()

	d := newTestDaemon(t)
	out := filepath.Join(t.TempDir(), "once.txt")
	resp := d.cmdAddTask(Request{Data: mustJSON(t, Task{
		ID: "once", Name: "只补一次", Trigger: "every@1m",
		Cmd: "echo x >> " + out, TimeoutSec: 10, Enabled: true,
		CondCharging: true, CondMiss: "wait",
	})})
	if !resp.OK {
		t.Fatal(resp.Msg)
	}
	snap := d.snapshot()
	tk := snap.task("once")
	// 条件不满足时到点三次：只记一份等补跑。
	for i := 0; i < 3; i++ {
		ssidFn, chargingFn, unlockFn := d.condReaders()
		d.fireTask(*tk, time.Now(), ssidFn, chargingFn, unlockFn)
	}
	charging = true
	d.featureTick(time.Now())
	waitFor(t, "补跑执行", 5*time.Second, func() bool {
		b, err := os.ReadFile(out)
		return err == nil && strings.Count(string(b), "x") == 1
	})
	d.featureTick(time.Now())
	time.Sleep(300 * time.Millisecond)
	b, _ := os.ReadFile(out)
	if strings.Count(string(b), "x") != 1 {
		t.Fatalf("补跑应只跑一次，跑了 %d 次", strings.Count(string(b), "x"))
	}
}

// 条件兜底节奏固定 15 秒（1.0.201 事件驱动，旧字段忽略）；无条件时不缩短等待。
func TestCondCheckIntervalCustom(t *testing.T) {
	d := newTestDaemon(t)
	if got := condFallbackEvery; got != 15*time.Second {
		t.Fatalf("默认条件检查间隔应为 15 秒，得到 %v", got)
	}
	if resp := d.cmdCondCheckEvery(Request{Args: []string{"30"}}); !resp.OK {
		t.Fatal(resp.Msg)
	}
	if got := condFallbackEvery; got != 15*time.Second {
		t.Fatalf("旧命令不应改变固定兜底节奏，得到 %v", got)
	}
	// 没有任何条件服务/任务时，nextFeatureWait 不缩短主循环等待。
	if w := d.nextFeatureWait(); w != 0 {
		t.Fatalf("无条件时不应有额外检查节奏，得到 %v", w)
	}
	addSvc(t, d, Service{ID: "cw", Name: "条件等待", Auto: true, CondCharging: true})
	if w := d.nextFeatureWait(); w != 15*time.Second {
		t.Fatalf("有条件服务时等待应为固定兜底 15 秒，得到 %v", w)
	}
	lockedStop(d, "cw")
}

// 条件硬门（1.0.188）：手动启动不绕过 WiFi 条件。没连指定 WiFi
// 时手动启动只进等待，状态显示等待 WiFi；连上后自动拉起；
// 再断开自动停掉手动拉起的服务。
func TestManualStartConditionHardGate(t *testing.T) {
	old := wifiSSID
	ssid := ""
	wifiSSID = func() (string, bool) { return ssid, true }
	defer func() { wifiSSID = old }()

	d := newTestDaemon(t)
	addSvc(t, d, Service{ID: "wifiapp", Name: "音乐", CondWifiSSID: "阿佑",
		CondTimeStart: "00:00", CondTimeEnd: "23:59"})
	defer lockedStop(d, "wifiapp")
	sv, _ := d.svcByID("wifiapp")
	d.noteManualStart("wifiapp")
	reason := d.manualStartGate(sv)
	if !strings.Contains(reason, "等待 WiFi") {
		t.Fatalf("没连 WiFi 手动启动应进等待，得到 %q", reason)
	}
	if svcRunning(d, "wifiapp") {
		t.Fatal("条件未满足时手动启动不应真的启动")
	}
	if w := d.waitingReasonWithApp(sv, false, nil); !strings.Contains(w, "等待 WiFi") {
		t.Fatalf("状态应显示等待 WiFi，得到 %q", w)
	}
	clearWifiCache := func() {
		f := d.features()
		d.mu.Lock()
		f.wifiCacheAt = time.Time{}
		d.mu.Unlock()
	}
	// 连上指定 WiFi：防抖确认后自动拉起。
	ssid = "阿佑"
	clearWifiCache()
	tickCond(d)
	clearWifiCache()
	tickCond(d)
	waitFor(t, "连上 WiFi 后自动启动", 10*time.Second, func() bool { return svcRunning(d, "wifiapp") })
	// 断开 WiFi：手动拉起的服务也自动停。
	ssid = ""
	clearWifiCache()
	tickCond(d)
	clearWifiCache()
	tickCond(d)
	waitFor(t, "断开 WiFi 后自动停止", 10*time.Second, func() bool { return !svcRunning(d, "wifiapp") })
}

// 门控单一收口（1.0.189）：每条启动路径在 WiFi 未连时都不启动，
// 连上后由 featureTick 拉起。覆盖 startSvc 直调（手动/监督/探活/
// 条件拉起共用）、dispatch restart、startall、bootStartWithRetry、
// superviseOnce 监督重启。
func TestAllStartPathsGateOnWifi(t *testing.T) {
	old := wifiSSID
	ssid := ""
	wifiSSID = func() (string, bool) { return ssid, true }
	defer func() { wifiSSID = old }()
	clearCache := func(d *Daemon) {
		f := d.features()
		d.mu.Lock()
		f.wifiCacheAt = time.Time{}
		d.mu.Unlock()
	}
	mk := func(t *testing.T, auto bool) *Daemon {
		d := newTestDaemon(t)
		addSvc(t, d, Service{ID: "wifiapp", Name: "音乐", Auto: auto, Restart: true,
			CondWifiSSID: "阿佑", CondTimeStart: "00:00", CondTimeEnd: "23:59"})
		t.Cleanup(func() { lockedStop(d, "wifiapp") })
		return d
	}
	// startSvc 直调（手动与监督共用收口）。
	d := mk(t, false)
	msg, err := d.startSvc("wifiapp", true)
	if err != nil || !strings.Contains(msg, "等待 WiFi") || svcRunning(d, "wifiapp") {
		t.Fatalf("startSvc 未连 WiFi 应等待不启动: msg=%q err=%v running=%v", msg, err, svcRunning(d, "wifiapp"))
	}
	// dispatch restart。
	d = mk(t, false)
	resp := d.dispatch(Request{Cmd: "restart", Args: []string{"wifiapp"}})
	if svcRunning(d, "wifiapp") || !strings.Contains(resp.Msg, "等待 WiFi") {
		t.Fatalf("restart 未连 WiFi 应停后等待: msg=%q running=%v", resp.Msg, svcRunning(d, "wifiapp"))
	}
	// startall。
	d = mk(t, false)
	out := d.startAll()
	if svcRunning(d, "wifiapp") || !strings.Contains(out, "等待 WiFi") {
		t.Fatalf("startall 未连 WiFi 应等待: out=%q running=%v", out, svcRunning(d, "wifiapp"))
	}
	// 开机路径。
	d = mk(t, true)
	d.bootStartWithRetry("wifiapp")
	if svcRunning(d, "wifiapp") {
		t.Fatal("boot 未连 WiFi 不应启动")
	}
	// 监督重启路径：desired=true 且没在跑，superviseOnce 不应拉起。
	d = mk(t, true)
	d.markDesired("wifiapp", true)
	d.superviseOnce()
	time.Sleep(300 * time.Millisecond)
	if svcRunning(d, "wifiapp") {
		t.Fatal("监督重启未连 WiFi 不应启动")
	}
	// 连上后 featureTick 拉起（用 startall 那台，pendingGate 已记）。
	d = mk(t, false)
	d.startAll()
	ssid = "阿佑"
	clearCache(d)
	tickCond(d)
	clearCache(d)
	tickCond(d)
	waitFor(t, "连上 WiFi 后自动启动", 10*time.Second, func() bool { return svcRunning(d, "wifiapp") })
	ssid = ""
}

// 条件服务手动杀死语义（1.0.189 定死）：
// ① Ayu-go 里点停止：不自动拉起，直到条件翻转一轮或手动启动。
// ② 外面杀进程：视为崩溃，开崩溃守护且条件满足自动拉起（退避）；
//
//	没开崩溃守护不拉起，等条件翻转。
//
// ③ 条件不满足时任何情况不拉起（TestAllStartPathsGateOnWifi 覆盖）。
func TestConditionKillSemantics(t *testing.T) {
	old := wifiSSID
	ssid := "阿佑"
	wifiSSID = func() (string, bool) { return ssid, true }
	defer func() { wifiSSID = old }()
	clearCache := func(d *Daemon) {
		f := d.features()
		d.mu.Lock()
		f.wifiCacheAt = time.Time{}
		d.mu.Unlock()
	}
	start := func(t *testing.T, restart bool) *Daemon {
		d := newTestDaemon(t)
		addSvc(t, d, Service{ID: "wifiapp", Name: "音乐", Restart: restart,
			CondWifiSSID: "阿佑", CondTimeStart: "00:00", CondTimeEnd: "23:59"})
		t.Cleanup(func() { lockedStop(d, "wifiapp") })
		if _, err := d.startSvc("wifiapp", true); err != nil || !svcRunning(d, "wifiapp") {
			t.Fatalf("连 WiFi 时应能启动: err=%v running=%v", err, svcRunning(d, "wifiapp"))
		}
		return d
	}
	killExternal := func(t *testing.T, d *Daemon) {
		s, _ := d.svcByID("wifiapp")
		for _, pid := range d.pidsOf(s) {
			if p, err := os.FindProcess(pid); err == nil {
				_ = p.Kill()
			}
		}
		waitFor(t, "外部杀死后进程消失", 10*time.Second, func() bool { return !svcRunning(d, "wifiapp") })
	}

	// ① 手动停：条件仍满足也不拉起；翻转一轮后拉起。
	d := start(t, true)
	d.dispatch(Request{Cmd: "stop", Args: []string{"wifiapp"}})
	clearCache(d)
	tickCond(d)
	d.superviseOnce()
	time.Sleep(300 * time.Millisecond)
	if svcRunning(d, "wifiapp") {
		t.Fatal("手动停后条件仍满足不应自动拉起")
	}
	ssid = ""
	clearCache(d)
	tickCond(d)
	clearCache(d)
	tickCond(d)
	ssid = "阿佑"
	clearCache(d)
	tickCond(d)
	clearCache(d)
	tickCond(d)
	time.Sleep(300 * time.Millisecond)
	if svcRunning(d, "wifiapp") {
		t.Fatal("手动关开关禁用规则后翻转不应拉起（1.0.200）")
	}
	d.dispatch(Request{Cmd: "start", Args: []string{"wifiapp"}})
	waitFor(t, "手动开开关重新启用规则", 10*time.Second, func() bool { return svcRunning(d, "wifiapp") })

	// ② 外杀 + 崩溃守护开：自动拉起。
	d = start(t, true)
	killExternal(t, d)
	d.superviseOnce()
	waitFor(t, "外杀后崩溃守护自动拉起", 15*time.Second, func() bool { return svcRunning(d, "wifiapp") })

	// ② 外杀 + 崩溃守护关：不拉起，多轮 tick 也不拉，
	// pendingGate 残留也不能复活；条件翻转一轮后拉起。
	d = start(t, false)
	killExternal(t, d)
	f := d.features()
	d.mu.Lock()
	// 单阶段状态机：started 与 waiting 互斥，等门残留不可能与
	// 已启动共存（旧 pendingGate+cycleStarted 残留复活已构造消除）。
	if f.phase["wifiapp"] != phaseStarted {
		t.Fatalf("启动后阶段应为 started，得到 %q", f.phase["wifiapp"])
	}
	d.mu.Unlock()
	for i := 0; i < 3; i++ {
		d.superviseOnce()
		clearCache(d)
		tickCond(d)
	}
	time.Sleep(500 * time.Millisecond)
	if svcRunning(d, "wifiapp") {
		t.Fatal("没开崩溃守护外杀后不应自动拉起")
	}
	ssid = ""
	clearCache(d)
	tickCond(d)
	clearCache(d)
	tickCond(d)
	ssid = "阿佑"
	clearCache(d)
	tickCond(d)
	clearCache(d)
	tickCond(d)
	waitFor(t, "条件翻转一轮后自动拉起", 10*time.Second, func() bool { return svcRunning(d, "wifiapp") })
}
