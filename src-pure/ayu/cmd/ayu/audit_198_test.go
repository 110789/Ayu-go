//go:build linux

package main

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"ayu/internal/store"
)

// backdateAppGone 把第一次消失观察拨到确认间隔之前，模拟真正
// 隔开的下一轮观察（1.0.198 消失确认要求两次观察时间隔开）。
func backdateAppGone(d *Daemon, id string) {
	f := d.features()
	d.mu.Lock()
	if at, ok := f.appGoneAt[id]; ok {
		f.appGoneAt[id] = at.Add(-appGoneConfirmGap - time.Second)
	}
	d.mu.Unlock()
}

func phaseOf198(d *Daemon, id string) svcPhase {
	f := d.features()
	d.mu.Lock()
	defer d.mu.Unlock()
	return f.phase[id]
}

func setPhase198(d *Daemon, id string, ph svcPhase) {
	f := d.features()
	d.mu.Lock()
	if ph == "" {
		delete(f.phase, id)
	} else {
		f.phase[id] = ph
	}
	d.mu.Unlock()
}

func readState198(t *testing.T, d *Daemon) stateFile {
	t.Helper()
	b, err := os.ReadFile(d.paths.StateFile())
	if err != nil {
		t.Fatal(err)
	}
	var st stateFile
	if err := json.Unmarshal(b, &st); err != nil {
		t.Fatal(err)
	}
	return st
}

// gateBlocked 不得覆盖手动停抑制与本轮已启动；真正进 waiting
// 时阶段落盘。
func TestGateBlockedPreservesSuppressedAndStarted198(t *testing.T) {
	d := newTestDaemon(t)
	addSvc(t, d, Service{ID: "svc", Name: "服务", CondWifiSSID: "Home"})
	s, _ := d.svcByID("svc")

	setPhase198(d, "svc", phaseSuppressed)
	d.gateBlocked(s, "等待 WiFi Home")
	if got := phaseOf198(d, "svc"); got != phaseSuppressed {
		t.Fatalf("gateBlocked 覆盖了手动停抑制: %q", got)
	}
	setPhase198(d, "svc", phaseStarted)
	d.gateBlocked(s, "等待 WiFi Home")
	if got := phaseOf198(d, "svc"); got != phaseStarted {
		t.Fatalf("gateBlocked 覆盖了本轮已启动: %q", got)
	}
	setPhase198(d, "svc", "")
	d.gateBlocked(s, "等待 WiFi Home")
	if got := phaseOf198(d, "svc"); got != phaseWaiting {
		t.Fatalf("空闲服务被门挡应进 waiting，得到 %q", got)
	}
	if st := readState198(t, d); st.Phase["svc"] != phaseWaiting {
		t.Fatalf("waiting 阶段应落盘，state=%v", st.Phase)
	}
}

// 启动成功与 adoptApps 条件不满足分支都不得覆盖手动停抑制。
func TestStartAndAdoptPreserveSuppressed198(t *testing.T) {
	d := newTestDaemon(t)
	addSvc(t, d, Service{ID: "prog", Name: "程序"})
	setPhase198(d, "prog", phaseSuppressed)
	if _, err := lockedStart(d, "prog"); err != nil {
		t.Fatal(err)
	}
	defer lockedStop(d, "prog")
	if got := phaseOf198(d, "prog"); got != phaseSuppressed {
		t.Fatalf("startSvc 成功覆盖了手动停抑制: %q", got)
	}

	oldWifi := wifiSSID
	wifiSSID = func() (string, bool) { return "", true }
	defer func() { wifiSSID = oldWifi }()
	pkg := fmt.Sprintf("com.example.adopt198_%d", os.Getpid())
	addSvc(t, d, Service{ID: "app", Name: "应用", Kind: "app", AppPackage: pkg,
		StartCmd: "true", Auto: true, Restart: true, CondWifiSSID: "Home"})
	defer killPkg(pkg)
	startExternalPkg(t, pkg)
	setPhase198(d, "app", phaseSuppressed)
	d.adoptApps()
	if got := phaseOf198(d, "app"); got != phaseSuppressed {
		t.Fatalf("adoptApps 覆盖了手动停抑制: %q", got)
	}
	d.mu.Lock()
	want := d.desired["app"]
	d.mu.Unlock()
	if !want {
		t.Fatal("条件规则启用时 desired 应为真，条件满足后自动启动")
	}
}

// 编辑 AppPackage 是身份变更：旧 discovered/代际/压制状态清掉，
// 旧包进程不能让新包误报运行。无效包名/类名保存拒绝、手改清掉。
func TestEditAppPackageClearsIdentity198(t *testing.T) {
	d := newTestDaemon(t)
	oldPkg := fmt.Sprintf("com.example.old198_%d", os.Getpid())
	newPkg := fmt.Sprintf("com.example.new198_%d", os.Getpid())
	addSvc(t, d, Service{ID: "app", Name: "应用", Kind: "app", AppPackage: oldPkg, StartCmd: "true"})
	oldSvc, _ := d.svcByID("app")
	f := d.features()
	d.mu.Lock()
	d.discovered["app"] = []procInfo{{PID: os.Getpid(), Start: procStartTime(os.Getpid())}}
	d.portOwn["app"] = portOwnEntry{}
	f.appSeen["app"] = true
	f.appAlive["app"] = true
	f.appAyuPIDs["app"] = map[int]bool{os.Getpid(): true}
	f.appSuppress["app"] = true
	f.appUserOpened["app"] = true
	d.mu.Unlock()

	next := oldSvc
	next.AppPackage = newPkg
	d.resetServiceFeatureStateOnEdit(oldSvc, next)
	d.mu.Lock()
	_, hasDiscovered := d.discovered["app"]
	_, hasPortOwn := d.portOwn["app"]
	seen, alive := f.appSeen["app"], f.appAlive["app"]
	ayu, suppress, opened := len(f.appAyuPIDs["app"]), f.appSuppress["app"], f.appUserOpened["app"]
	d.mu.Unlock()
	if hasDiscovered || hasPortOwn || seen || alive || ayu != 0 || suppress || opened {
		t.Fatalf("改包名后旧身份状态未清: discovered=%v portOwn=%v seen=%v alive=%v ayu=%d suppress=%v opened=%v",
			hasDiscovered, hasPortOwn, seen, alive, ayu, suppress, opened)
	}
	if pids := d.pidsOf(next); len(pids) != 0 {
		t.Fatalf("旧包 PID 不应让新包误报运行，得到 %v", pids)
	}

	if err := validateServiceFeatures(Service{ID: "x", AppPackage: "com.example;rm"}); err == nil {
		t.Fatal("带分号的包名应拒绝保存")
	}
	if err := validateServiceFeatures(Service{ID: "x", AppServiceClass: "com.example.Main Activity"}); err == nil {
		t.Fatal("带空格的服务类名应拒绝保存")
	}
	bad := Service{ID: "x", AppPackage: "bad pkg", AppServiceClass: "bad;class",
		CondWifiSSID: strings.Repeat("x", 65)}
	d.clampServiceFeatures(&bad)
	if bad.AppPackage != "" || bad.AppServiceClass != "" || bad.CondWifiSSID != "" {
		t.Fatalf("手改配置无效字段应清掉: %+v", bad)
	}
}

// reload 改任务触发/禁用：事件基线、SchedDay、PendingCond 清掉。
func TestReloadTaskEditClearsBaselinePending198(t *testing.T) {
	d := newTestDaemon(t)
	resp := d.cmdAddTask(Request{Data: mustJSON(t, Task{
		ID: "job", Name: "任务", Trigger: "wifi@Home", Cmd: "true",
		TimeoutSec: 10, Enabled: true, CondCharging: true, CondMiss: "wait",
	})})
	if !resp.OK {
		t.Fatal(resp.Msg)
	}
	f := d.features()
	d.mu.Lock()
	f.taskEventPrev["job"] = true
	f.taskEventKnown["job"] = true
	f.taskEventCand["job"] = false
	f.taskEventCandN["job"] = 1
	ts := d.tstate["job"]
	ts.PendingCond = true
	ts.SchedDay = "2026-12-16"
	d.tstate["job"] = ts
	d.mu.Unlock()

	cfg := d.snapshot()
	cfg.Tasks[0].Trigger = "wifi@Office"
	cfg.Tasks[0].Enabled = false
	if err := store.WriteJSON(d.paths.ConfigFile(), cfg); err != nil {
		t.Fatal(err)
	}
	if err := d.reloadConfigFromDisk(); err != nil {
		t.Fatal(err)
	}
	d.mu.Lock()
	_, known := f.taskEventKnown["job"]
	_, cand := f.taskEventCand["job"]
	ts = d.tstate["job"]
	d.mu.Unlock()
	if known || cand || ts.PendingCond || ts.SchedDay != "" {
		t.Fatalf("reload 改触发/禁用后旧任务状态未清: known=%v cand=%v pending=%v schedDay=%q",
			known, cand, ts.PendingCond, ts.SchedDay)
	}
	if st := readState198(t, d); st.Tasks["job"].PendingCond {
		t.Fatal("reload 清掉的 PendingCond 应落盘")
	}
}

// state 新旧字段并存时新版 phase 优先；只有旧标记时仍按优先级迁移。
func TestStateNewPhaseWinsLegacy198(t *testing.T) {
	d := newTestDaemon(t)
	addSvc(t, d, Service{ID: "a", Name: "甲"})
	addSvc(t, d, Service{ID: "b", Name: "乙"})
	bootID := systemBootID()
	if bootID == "" {
		t.Skip("测试环境读不到 boot id")
	}
	st := stateFile{
		BootID:       bootID,
		Phase:        map[string]svcPhase{"a": phaseWaiting},
		CondSuppress: map[string]bool{"a": true},
		CycleStarted: map[string]bool{"b": true},
		PendingGate:  map[string]bool{"b": true},
	}
	data, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(d.paths.StateFile(), data, 0o600); err != nil {
		t.Fatal(err)
	}
	d.loadState()
	if got := phaseOf198(d, "a"); got != phaseWaiting {
		t.Fatalf("新版 phase 应优先于旧标记，得到 %q", got)
	}
	if got := phaseOf198(d, "b"); got != phaseStarted {
		t.Fatalf("旧标记迁移优先级错误，得到 %q", got)
	}
}

// 应用消失两次观察背靠背不确认；时间隔开后才确认退出并压制。
func TestAppGoneObservationsNeedTimeGap198(t *testing.T) {
	pkg := fmt.Sprintf("com.example.gap198_%d", os.Getpid())
	stopped := mockSuppress(t, "com.example.launcher")
	d, s, _ := setupAppGen(t, pkg, 11111)
	d.observeAppProcess(s, nil)
	d.observeAppProcess(s, nil) // 与第一次同一瞬时空窗
	f := d.features()
	d.mu.Lock()
	suppress, alive, misses := f.appSuppress["music"], f.appAlive["music"], f.appGoneMisses["music"]
	d.mu.Unlock()
	if suppress || !alive || misses != 1 {
		t.Fatalf("背靠背两次消失不应确认: suppress=%v alive=%v misses=%d", suppress, alive, misses)
	}
	backdateAppGone(d, "music")
	d.observeAppProcess(s, nil)
	d.mu.Lock()
	suppress, alive = f.appSuppress["music"], f.appAlive["music"]
	d.mu.Unlock()
	if !suppress || alive {
		t.Fatalf("隔开的第二次消失应确认退出并压制: suppress=%v alive=%v", suppress, alive)
	}
	if len(*stopped) != 0 {
		t.Fatalf("只观察消失不应 force-stop: %v", *stopped)
	}
}

// 压制判定后、force-stop 前用户打开界面：执行前复核放行，不误杀。
func TestSuppressRecheckUserOpened198(t *testing.T) {
	pkg := fmt.Sprintf("com.example.recheck198_%d", os.Getpid())
	d, s, _ := setupAppGen(t, pkg, 11111)
	d.observeAppProcess(s, nil)
	backdateAppGone(d, "music")
	d.observeAppProcess(s, nil)

	oldTop, oldStop := topActivityPkg, forceStopApp
	calls := 0
	var stopped []string
	topActivityPkg = func() (string, bool) {
		calls++
		if calls == 1 {
			return "com.example.launcher", true
		}
		return pkg, true // 执行前复核时用户已打开界面
	}
	forceStopApp = func(p string) error {
		stopped = append(stopped, p)
		return nil
	}
	t.Cleanup(func() { topActivityPkg, forceStopApp = oldTop, oldStop })

	d.observeAppProcess(s, []int{22222})
	d.maybeSuppressAppTop(s, []int{22222}, lazyTopLookup())
	f := d.features()
	waitFor(t, "执行前复核放行", 5*time.Second, func() bool {
		d.mu.Lock()
		defer d.mu.Unlock()
		return f.appUserOpened["music"]
	})
	if len(stopped) != 0 {
		t.Fatalf("用户已打开界面不应 force-stop: %v", stopped)
	}
	if d.suppressStillValid(s, []int{22222}) {
		t.Fatal("已放行本代进程后压制前提不应成立")
	}
}

// 条件停止在途时 phase=started 保留、停止命令不并发重跑；
// 进程真消失后下一轮才回 idle。
func TestConditionStopKeepsPhaseAndNoConcurrentStop198(t *testing.T) {
	oldCharging := chargingState
	chargingState = func() (bool, bool) { return false, true }
	defer func() { chargingState = oldCharging }()

	pkg := fmt.Sprintf("com.example.condstop198_%d", os.Getpid())
	d := newTestDaemon(t)
	out := filepath.Join(t.TempDir(), "stop.txt")
	addSvc(t, d, Service{ID: "app", Name: "应用", Kind: "app", AppPackage: pkg,
		StartCmd: "true", StopCmd: "echo x >> " + out + "; sleep 0.2",
		StopTimeoutSec: 1, CondCharging: true})
	defer killPkg(pkg)
	ext := exec.Command("bash", "-c", fmt.Sprintf("trap '' TERM; exec -a %s sleep 300", pkg))
	if err := ext.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ext.Process.Kill() })
	waitFor(t, "外部包名进程出现", 10*time.Second, func() bool { return len(scanAppPackage(pkg)) > 0 })

	f := d.features()
	d.mu.Lock()
	d.desired["app"] = false // 认领的服务：只靠 phase=started 托管
	f.phase["app"] = phaseStarted
	f.condPrev["app"], f.condKnown["app"] = true, true
	f.appSeen["app"], f.appAlive["app"] = true, true
	d.mu.Unlock()

	tickCond(d)
	tickCond(d) // 停止在途：不并发重跑停止命令
	if got := phaseOf198(d, "app"); got != phaseStarted {
		t.Fatalf("停止未确认前 phase 应保留 started，得到 %q", got)
	}
	waitFor(t, "条件停止完成", 10*time.Second, func() bool { return len(scanAppPackage(pkg)) == 0 })
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(b), "x"); n != 1 {
		t.Fatalf("停止命令应只跑一次，跑了 %d 次", n)
	}
	tickCond(d)
	if got := phaseOf198(d, "app"); got != "" {
		t.Fatalf("进程消失后条件周期应回 idle，得到 %q", got)
	}
}

// 依赖服务本身不 desired、外部运行时也要探活，否则下级永远等不到就绪。
func TestDependencyHealthProbeWhenDepNotDesired198(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	d := newTestDaemon(t)
	depExe := copyExe(t, sleepExe(t), "dep198-bin")
	mainExe := copyExe(t, sleepExe(t), "main198-bin")
	addSvc(t, d, Service{ID: "dep", Name: "依赖", Exe: depExe, Args: []string{"300"},
		HealthKind: "port", HealthTarget: strconv.Itoa(port), HealthIntervalSec: 1, HealthFailLimit: 3})
	addSvc(t, d, Service{ID: "main", Name: "主服务", Exe: mainExe, Args: []string{"300"}, DependsOn: "dep"})
	if _, err := lockedStart(d, "dep"); err != nil {
		t.Fatal(err)
	}
	defer lockedStop(d, "dep")
	defer lockedStop(d, "main")
	d.markDesired("dep", false) // 外部运行，不归 Ayu-go 期望
	d.markDesired("main", true)
	setPhase198(d, "main", phaseWaiting)
	time.Sleep(1200 * time.Millisecond) // 过探活启动宽限
	f := d.features()
	d.mu.Lock()
	f.healthNext["dep"] = time.Now().Add(-time.Second)
	d.mu.Unlock()
	d.featureTick(time.Now())
	d.mu.Lock()
	seen, ok := f.healthSeen["dep"], f.healthOK["dep"]
	d.mu.Unlock()
	if !seen || !ok {
		t.Fatalf("被下级依赖的外部服务应被探活: seen=%v ok=%v", seen, ok)
	}
}

// 一轮 featureTick 最多探一个，第二个到点的下一轮再探。
func TestFeatureTickProbesAtMostOne198(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	d := newTestDaemon(t)
	for _, id := range []string{"h1", "h2"} {
		exe := copyExe(t, sleepExe(t), id+"198-bin")
		addSvc(t, d, Service{ID: id, Name: id, Exe: exe, Args: []string{"300"},
			HealthKind: "port", HealthTarget: strconv.Itoa(port), HealthIntervalSec: 1, HealthFailLimit: 3})
		if _, err := lockedStart(d, id); err != nil {
			t.Fatal(err)
		}
		defer lockedStop(d, id)
	}
	time.Sleep(1200 * time.Millisecond)
	f := d.features()
	now := time.Now()
	d.mu.Lock()
	f.healthNext["h1"] = now.Add(-time.Second)
	f.healthNext["h2"] = now.Add(-time.Second)
	d.mu.Unlock()
	seenCount := func() int {
		d.mu.Lock()
		defer d.mu.Unlock()
		n := 0
		for _, id := range []string{"h1", "h2"} {
			if f.healthSeen[id] {
				n++
			}
		}
		return n
	}
	d.featureTick(now)
	if n := seenCount(); n != 1 {
		t.Fatalf("一轮应只探一个，探了 %d 个", n)
	}
	d.featureTick(now.Add(200 * time.Millisecond))
	if n := seenCount(); n != 2 {
		t.Fatalf("下一轮应探第二个，共探 %d 个", n)
	}
}

// 等门复核非条件轮限频 1 秒：依赖刚起来不立刻拉，满 1 秒后拉起。
func TestWaitingRecheckThrottled198(t *testing.T) {
	d := newTestDaemon(t)
	depExe := copyExe(t, sleepExe(t), "wdep198-bin")
	mainExe := copyExe(t, sleepExe(t), "wmain198-bin")
	addSvc(t, d, Service{ID: "dep", Name: "依赖", Exe: depExe, Args: []string{"300"}})
	addSvc(t, d, Service{ID: "main", Name: "主服务", Exe: mainExe, Args: []string{"300"}, DependsOn: "dep"})
	defer lockedStop(d, "dep")
	defer lockedStop(d, "main")
	d.markDesired("main", true)
	setPhase198(d, "main", phaseWaiting)
	t0 := time.Now()
	d.featureTick(t0) // 条件轮复核：依赖未就绪
	if _, err := lockedStart(d, "dep"); err != nil {
		t.Fatal(err)
	}
	d.featureTick(t0.Add(200 * time.Millisecond)) // 非条件轮，限频内
	time.Sleep(150 * time.Millisecond)
	if svcRunning(d, "main") {
		t.Fatal("等门限频内不应立刻复核拉起")
	}
	d.featureTick(t0.Add(1100 * time.Millisecond))
	waitFor(t, "限频过后等门拉起", 10*time.Second, func() bool { return svcRunning(d, "main") })
}

// 一次扫描找多个包名，含 :remote 子进程，不误认同前缀兄弟包。
func TestScanAppPackagesMultiple198(t *testing.T) {
	base := fmt.Sprintf("com.example.scan198_%d", os.Getpid())
	other := fmt.Sprintf("com.example.other198_%d", os.Getpid())
	startExternalPkg(t, base)
	startExternalPkg(t, base+":remote")
	startExternalPkg(t, base+"2")
	startExternalPkg(t, other)
	defer killPkg(base)
	defer killPkg(base + ":remote")
	defer killPkg(base + "2")
	defer killPkg(other)
	found := scanAppPackages([]string{base, other, "com.example.absent198"})
	if len(found[base]) != 2 {
		t.Fatalf("主进程+:remote 应共 2 个，得到 %v", found[base])
	}
	if len(found[other]) != 1 {
		t.Fatalf("另一包应 1 个，得到 %v", found[other])
	}
	if pids, ok := found["com.example.absent198"]; !ok || len(pids) != 0 {
		t.Fatalf("不在跑的包名应在快照里且为空: %v ok=%v", pids, ok)
	}
}

// SSID 引号内转义还原；等待原因按实际失败条件写。
func TestWifiEscapedSSIDAndWaitReason198(t *testing.T) {
	ssid, known := parseWifiStatus("Wifi is connected to \"A\\\"B\\\\C\"\n")
	if !known || ssid != `A"B\C` {
		t.Fatalf("转义 SSID 解析错误: %q known=%v", ssid, known)
	}
	sat, known, _, kind := evalCondSetKind(
		condSet{charging: true, wifiSSID: "Home"}, time.Now(),
		func() (bool, bool) { return false, true },
		func() (string, bool) { return "Home", true },
		func() bool { return true })
	if sat || !known || kind != "charging" {
		t.Fatalf("WiFi 已连未充电应判 charging 不满足: sat=%v known=%v kind=%q", sat, known, kind)
	}
	d := newTestDaemon(t)
	addSvc(t, d, Service{ID: "svc", Name: "服务", CondCharging: true, CondWifiSSID: "Home"})
	s, _ := d.svcByID("svc")
	d.markDesired("svc", true)
	f := d.features()
	d.mu.Lock()
	f.condKnown["svc"], f.condPrev["svc"], f.condFailKind["svc"] = true, false, "charging"
	d.mu.Unlock()
	if got := d.waitingReasonWithApp(s, false, nil); got != "等待充电" {
		t.Fatalf("等待原因应为等待充电，得到 %q", got)
	}
}

// 解锁负结果缓存：CE 不存在时多次判定只 fork 一次 getprop；
// CE 目录出现立即判解锁。WiFi 读数 1 秒内单飞共用。
func TestUnlockAndWifiCaches198(t *testing.T) {
	oldDir, oldProp := ceAppDataDir, ceAvailableProp
	ceAppDataDir = filepath.Join(t.TempDir(), "ce-data")
	propCalls := 0
	ceAvailableProp = func() (string, bool) {
		propCalls++
		return "false", true
	}
	t.Cleanup(func() { ceAppDataDir, ceAvailableProp = oldDir, oldProp })
	if deviceUnlocked() || deviceUnlocked() {
		t.Fatal("CE 不存在且 prop=false 应判未解锁")
	}
	if propCalls != 1 {
		t.Fatalf("负结果缓存内 getprop 应只调一次，调了 %d 次", propCalls)
	}
	if err := os.MkdirAll(ceAppDataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if !deviceUnlocked() {
		t.Fatal("CE 目录出现应立即判解锁")
	}
	if propCalls != 1 {
		t.Fatalf("CE 目录判解锁不应再 fork getprop，共 %d 次", propCalls)
	}

	oldWifi := wifiSSID
	wifiCalls := 0
	wifiSSID = func() (string, bool) {
		wifiCalls++
		return "Home", true
	}
	defer func() { wifiSSID = oldWifi }()
	d := newTestDaemon(t)
	if v, k := d.cachedWifiSSID(); v != "Home" || !k {
		t.Fatalf("WiFi 读数错误: %q %v", v, k)
	}
	d.cachedWifiSSID()
	if wifiCalls != 1 {
		t.Fatalf("1 秒内 WiFi 应单飞共用，调了 %d 次", wifiCalls)
	}
	f := d.features()
	d.mu.Lock()
	f.wifiCacheAt = time.Time{}
	d.mu.Unlock()
	d.cachedWifiSSID()
	if wifiCalls != 2 {
		t.Fatalf("缓存过期后应重读，共 %d 次", wifiCalls)
	}
}

// 隐藏服务监督跳过；闲置应用服务监督不观察不压制。
func TestSuperviseHiddenAndIdleApp198(t *testing.T) {
	d := newTestDaemon(t)
	addSvc(t, d, Service{ID: "hidden", Name: "隐藏", Hidden: true, Restart: true, CondWifiSSID: "Home"})
	d.markDesired("hidden", true)
	d.superviseOnce()
	if got := phaseOf198(d, "hidden"); got != "" {
		t.Fatalf("隐藏服务不应被监督记 waiting，phase=%q", got)
	}
	d.mu.Lock()
	_, hasRst := d.rst["hidden"]
	d.mu.Unlock()
	if hasRst {
		t.Fatal("隐藏服务不应排重启")
	}

	pkg := fmt.Sprintf("com.example.idle198_%d", os.Getpid())
	stopped := mockSuppress(t, "com.example.launcher")
	addSvc(t, d, Service{ID: "idle", Name: "闲置", Kind: "app", AppPackage: pkg, StartCmd: "true"})
	defer killPkg(pkg)
	startExternalPkg(t, pkg)
	d.superviseOnce()
	f := d.features()
	d.mu.Lock()
	seen := f.appSeen["idle"]
	d.mu.Unlock()
	if seen {
		t.Fatal("闲置应用服务不应被监督观察")
	}
	if len(*stopped) != 0 {
		t.Fatalf("闲置应用服务不应被压制: %v", *stopped)
	}
}

// wifi@ 触发与 WiFi 执行条件不一致保存拒绝；一致放行。
func TestTaskWifiTriggerCondMismatch198(t *testing.T) {
	d := newTestDaemon(t)
	resp := d.cmdAddTask(Request{Data: mustJSON(t, Task{
		ID: "bad", Name: "坏任务", Trigger: "wifi@Home", Cmd: "true",
		TimeoutSec: 10, Enabled: true, CondWifiSSID: "Office",
	})})
	if resp.OK {
		t.Fatal("wifi@Home 触发加 Office 条件永远不满足，应拒绝保存")
	}
	resp = d.cmdAddTask(Request{Data: mustJSON(t, Task{
		ID: "good", Name: "好任务", Trigger: "wifi@Home", Cmd: "true",
		TimeoutSec: 10, Enabled: true, CondWifiSSID: "Home",
	})})
	if !resp.OK {
		t.Fatalf("触发与条件一致应放行: %s", resp.Msg)
	}
}

// 已在 waiting 时手动启动记 desired 必须落盘；fireTask 清
// PendingCond 后 beginTask 失败也必须落盘。
func TestManualGateAndFireTaskPersist198(t *testing.T) {
	oldWifi := wifiSSID
	wifiSSID = func() (string, bool) { return "", true }
	defer func() { wifiSSID = oldWifi }()
	d := newTestDaemon(t)
	addSvc(t, d, Service{ID: "svc", Name: "服务", CondWifiSSID: "Home"})
	s, _ := d.svcByID("svc")
	setPhase198(d, "svc", phaseWaiting)
	if reason := d.manualStartGate(s); reason == "" {
		t.Fatal("WiFi 未连手动启动应被硬门挡住")
	}
	st := readState198(t, d)
	if !st.Desired["svc"] || st.Phase["svc"] != phaseWaiting {
		t.Fatalf("手动等门意图应落盘: desired=%v phase=%v", st.Desired, st.Phase)
	}

	resp := d.cmdAddTask(Request{Data: mustJSON(t, Task{
		ID: "job", Name: "任务", Trigger: "daily@00:00", Cmd: "true",
		TimeoutSec: 10, Enabled: true,
	})})
	if !resp.OK {
		t.Fatal(resp.Msg)
	}
	d.mu.Lock()
	ts := d.tstate["job"]
	ts.PendingCond = true
	d.tstate["job"] = ts
	d.running["job"] = true // beginTask 必失败
	d.mu.Unlock()
	d.saveState()
	snap := d.snapshot()
	ssidFn, chargingFn, unlockFn := d.condReaders()
	d.fireTask(*snap.task("job"), time.Now(), ssidFn, chargingFn, unlockFn)
	if st := readState198(t, d); st.Tasks["job"].PendingCond {
		t.Fatal("PendingCond 清除应落盘，重启后不应重复补跑")
	}
}
