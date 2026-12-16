//go:build linux

package main

import (
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// 1. 探活 kill 只对 desired=true；dep-only 只记 healthOK=false
// 限频通知；Restart=false 不重复通知。
func TestAudit217HealthKillOnlyDesired(t *testing.T) {
	d := newTestDaemon(t)
	logs := captureLog(d)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	addSvc(t, d, Service{ID: "dep", Name: "依赖", Restart: false, Log: true,
		HealthKind: "port", HealthTarget: strconv.Itoa(port), HealthIntervalSec: 1, HealthFailLimit: 1})
	if _, err := lockedStart(d, "dep"); err != nil {
		t.Fatal(err)
	}
	defer lockedStop(d, "dep")
	time.Sleep(1100 * time.Millisecond) // 过启动宽限（间隔 1 秒）
	s, _ := d.svcByID("dep")
	// dep-only：desired=false 只被下级依赖才探，不杀。
	d.markDesired("dep", false)
	d.runHealthProbePIDs(s, time.Now(), d.pidsOf(s))
	d.runHealthProbePIDs(s, time.Now(), d.pidsOf(s))
	if !svcRunning(d, "dep") {
		t.Fatal("dep-only 探活失败不应杀进程")
	}
	f := d.features()
	d.mu.Lock()
	ok, seen := f.healthOK["dep"], f.healthSeen["dep"]
	d.mu.Unlock()
	if !seen || ok {
		t.Fatalf("dep-only 应记 healthOK=false，seen=%v ok=%v", seen, ok)
	}
	if n := strings.Count(logs.String(), "探活失败"); n != 1 {
		t.Fatalf("dep-only 通知应限频只记一次，得到 %d 行: %s", n, logs.String())
	}
	// desired=true 但 Restart=false：同样不杀、不重复通知。
	d.mu.Lock()
	delete(f.healthAlerted, "dep")
	d.mu.Unlock()
	d.markDesired("dep", true)
	d.runHealthProbePIDs(s, time.Now(), d.pidsOf(s))
	d.runHealthProbePIDs(s, time.Now(), d.pidsOf(s))
	if !svcRunning(d, "dep") {
		t.Fatal("Restart=false 探活失败不应杀进程")
	}
	if n := strings.Count(logs.String(), "探活失败"); n != 2 {
		t.Fatalf("Restart=false 本轮失败只应再记一次，累计 %d 行", n)
	}
	flushNotifyQueue()
}

// 2. svc.del 清理下级 DependsOn 并落盘。
func TestAudit217DelClearsDependsOn(t *testing.T) {
	d := newTestDaemon(t)
	addSvc(t, d, Service{ID: "base", Name: "base"})
	addSvc(t, d, Service{ID: "child", Name: "child", DependsOn: "base"})
	if resp := d.cmdDelService("base"); !resp.OK {
		t.Fatal(resp.Msg)
	}
	child, found := d.svcByID("child")
	if !found || child.DependsOn != "" {
		t.Fatalf("下级 DependsOn 应清掉，得到 %+v", child)
	}
	b, err := os.ReadFile(d.paths.ConfigFile())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), `"depends_on": "base"`) {
		t.Fatalf("落盘配置不应残留 depends_on base: %s", b)
	}
}

// 3. 环境事件 loop 退出清对应 env 标志记一行日志，兜底降级。
func TestAudit217EnvLoopExitDowngrades(t *testing.T) {
	d := newTestDaemon(t)
	logs := captureLog(d)
	addSvc(t, d, Service{ID: "w", Name: "w", Kind: "app", CondWifiSSID: "x"})
	f := d.features()
	d.mu.Lock()
	d.envWifiOn = true
	f.lastCondTick = time.Now()
	d.mu.Unlock()
	if w := d.nextFeatureWait(); w < 4*time.Minute {
		t.Fatalf("事件源活着时兜底应约 5 分钟，得到 %v", w)
	}
	d.envLoopExited("wifi")
	d.mu.Lock()
	on := d.envWifiOn
	d.mu.Unlock()
	if on {
		t.Fatal("loop 退出应清 envWifiOn")
	}
	if n := strings.Count(logs.String(), "环境事件监听 wifi 已退出"); n != 1 {
		t.Fatalf("应记一行退出日志，得到 %d", n)
	}
	if w := d.nextFeatureWait(); w > time.Minute {
		t.Fatalf("降级后兜底应 15 秒量级，得到 %v", w)
	}
	// envEvents 自身标志清 + 主动 close 不回调。
	called := 0
	e := &envEvents{wifiOK: true, onExit: func(string) { called++ }}
	e.loopExited("wifi")
	if e.wifiOK || called != 1 {
		t.Fatalf("loopExited 应清 wifiOK 并回调一次: ok=%v called=%d", e.wifiOK, called)
	}
	e.closed = true
	e.loopExited("wifi")
	if called != 1 {
		t.Fatal("主动 close 引起的退出不应回调")
	}
}

// 4. nextFeatureWait 纳入 waiting 复核时点，依赖就绪约 1 秒拉起。
func TestAudit217WaitingRecheckWait(t *testing.T) {
	d := newTestDaemon(t)
	addSvc(t, d, Service{ID: "base", Name: "base"})
	addSvc(t, d, Service{ID: "child", Name: "child", DependsOn: "base"})
	f := d.features()
	d.mu.Lock()
	d.desired["child"] = true
	f.phase["child"] = phaseWaiting
	f.lastWaitingAt = time.Now()
	d.mu.Unlock()
	if w := d.nextFeatureWait(); w == 0 || w > 1100*time.Millisecond {
		t.Fatalf("waiting 复核等待应约 1 秒，得到 %v", w)
	}
	if _, err := lockedStart(d, "base"); err != nil {
		t.Fatal(err)
	}
	defer lockedStop(d, "base")
	defer lockedStop(d, "child")
	d.mu.Lock()
	f.lastWaitingAt = time.Now().Add(-2 * time.Second)
	d.mu.Unlock()
	d.featureTick(time.Now())
	waitFor(t, "依赖就绪后等门拉起", 5*time.Second, func() bool { return svcRunning(d, "child") })
}

// 5. 条件/等门启动失败回置 phase=waiting 带退避重试。
func TestAudit217FeatureStartFailWaitingBackoff(t *testing.T) {
	d := newTestDaemon(t)
	falseBin, err := exec.LookPath("false")
	if err != nil {
		t.Skip("没有 false")
	}
	addSvc(t, d, Service{ID: "bad", Name: "bad", Exe: falseBin})
	d.markDesired("bad", true)
	s, _ := d.svcByID("bad")
	if !d.goStartFeature(s) {
		t.Fatal("goStartFeature 应派发")
	}
	f := d.features()
	waitFor(t, "启动失败回置 waiting", 5*time.Second, func() bool {
		d.mu.Lock()
		defer d.mu.Unlock()
		return f.phase["bad"] == phaseWaiting && f.startFailCount["bad"] == 1 &&
			time.Until(f.startRetryAt["bad"]) > time.Second
	})
	if w := d.nextFeatureWait(); w < time.Second {
		t.Fatalf("退避重试时点应纳入 nextFeatureWait，得到 %v", w)
	}
	for count, want := range map[int]time.Duration{
		1: 5 * time.Second, 2: 10 * time.Second, 3: 20 * time.Second,
		4: 40 * time.Second, 5: 60 * time.Second, 9: 60 * time.Second,
	} {
		if got := startRetryDelay(count); got != want {
			t.Fatalf("退避第 %d 次应为 %v，得到 %v", count, want, got)
		}
	}
}

// 6. manualStartGate 前查已在跑直接报已在运行，不清
// userOpened 不记 waiting。
func TestAudit217ManualGateAlreadyRunning(t *testing.T) {
	old := wifiSSID
	ssid := "阿佑"
	wifiSSID = func() (string, bool) { return ssid, true }
	defer func() { wifiSSID = old }()
	d := newTestDaemon(t)
	addSvc(t, d, Service{ID: "music", Name: "Music", CondWifiSSID: "阿佑"})
	if _, err := lockedStart(d, "music"); err != nil {
		t.Fatal(err)
	}
	defer lockedStop(d, "music")
	f := d.features()
	d.mu.Lock()
	f.appUserOpened["music"] = true
	d.mu.Unlock()
	ssid = "别的WiFi"
	sv, _ := d.svcByID("music")
	if reason := d.manualStartGate(sv); reason != manualAlreadyRunning {
		t.Fatalf("已在运行应直接报已在运行，得到 %q", reason)
	}
	d.noteManualStart("music")
	d.mu.Lock()
	phase, opened := f.phase["music"], f.appUserOpened["music"]
	d.mu.Unlock()
	if phase == phaseWaiting {
		t.Fatal("已在运行不应记 waiting")
	}
	if !opened {
		t.Fatal("已在运行不应清 userOpened")
	}
}

// 7. 同服务启停串行化，start 见 stop 在途等收敛。
func TestAudit217StartStopSerialized(t *testing.T) {
	d := newTestDaemon(t)
	addSvc(t, d, Service{ID: "svc", Name: "svc", Exe: sleepExe(t),
		StartCmd: "sleep 300", StopCmd: "sleep 2"})
	if _, err := lockedStart(d, "svc"); err != nil {
		t.Fatal(err)
	}
	defer lockedStop(d, "svc")
	s, _ := d.svcByID("svc")
	first := d.pidsOf(s)
	stopDone := make(chan error, 1)
	go func() {
		_, err := d.stopSvc("svc")
		stopDone <- err
	}()
	time.Sleep(300 * time.Millisecond) // stop 在途（停止命令 2 秒）
	start := time.Now()
	msg, err := d.startSvc("svc", true)
	if err != nil {
		t.Fatalf("等 stop 收敛后 start 应成功: %s %v", msg, err)
	}
	if time.Since(start) < time.Second {
		t.Fatalf("start 应等 stop 收敛，实际只等了 %v（%s）", time.Since(start), msg)
	}
	if err := <-stopDone; err != nil {
		t.Fatal(err)
	}
	if !svcRunning(d, "svc") {
		t.Fatal("串行化后服务应真在运行")
	}
	if p := d.pidsOf(s); len(first) > 0 && len(p) > 0 && p[0] == first[0] {
		t.Fatal("应是 stop 后新拉起的进程")
	}
}

// 8. 卸载 watcher 复核不通过重建。
func TestAudit217UninstallWatcherRebuild(t *testing.T) {
	parent := t.TempDir()
	oldParent := uninstallAppDataParentDir
	uninstallAppDataParentDir = parent
	defer func() { uninstallAppDataParentDir = oldParent }()
	d := newTestDaemon(t)
	w, err := newUninstallWatcher(parent, d.uninstallCh)
	if err != nil {
		t.Fatal(err)
	}
	d.mu.Lock()
	d.uninstallWatcher = w
	d.mu.Unlock()
	if err := d.rebuildUninstallWatcher(); err != nil {
		t.Fatal(err)
	}
	d.mu.Lock()
	nw := d.uninstallWatcher
	d.mu.Unlock()
	if nw == nil || nw == w {
		t.Fatal("重建后应是新 watcher")
	}
	defer nw.Close()
	dir := filepath.Join(parent, uninstallAppPackageName)
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	select {
	case <-d.uninstallCh:
	case <-time.After(3 * time.Second):
		t.Fatal("重建的 watcher 应能发卸载信号")
	}
}

// 9. 依赖探活首探立即探不推迟间隔。
func TestAudit217DependencyHealthFirstProbeImmediate(t *testing.T) {
	d := newTestDaemon(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	addSvc(t, d, Service{ID: "base", Name: "base", HealthKind: "port",
		HealthTarget: strconv.Itoa(port), HealthIntervalSec: 3600})
	addSvc(t, d, Service{ID: "child", Name: "child", DependsOn: "base"})
	if _, err := lockedStart(d, "base"); err != nil {
		t.Fatal(err)
	}
	defer lockedStop(d, "base")
	f := d.features()
	d.mu.Lock()
	d.desired["base"] = false
	d.desired["child"] = true
	f.phase["child"] = phaseWaiting
	delete(f.healthNext, "base")
	delete(f.healthSeen, "base")
	delete(f.healthOK, "base")
	d.mu.Unlock()
	d.featureTick(time.Now())
	d.mu.Lock()
	seen, ok := f.healthSeen["base"], f.healthOK["base"]
	d.mu.Unlock()
	if !seen || !ok {
		t.Fatalf("首探应立即探并通过，seen=%v ok=%v", seen, ok)
	}
	lockedStop(d, "child")
}

// 10. 压制观察短周期，nextFeatureWait 纳入压制观察时点。
func TestAudit217SuppressObserveShortCycle(t *testing.T) {
	d := newTestDaemon(t)
	addSvc(t, d, Service{ID: "app1", Name: "app1", Kind: "app", AppPackage: "com.example.app1",
		StartCmd: "sleep 300"})
	f := d.features()
	now := time.Now()
	d.mu.Lock()
	f.appSuppress["app1"] = true
	f.lastSuppressAt = now
	f.lastCondTick = now
	d.envWifiOn, d.envChargeOn, d.envUnlockOn = true, true, true
	d.mu.Unlock()
	if w := d.nextFeatureWait(); w == 0 || w > suppressObserveEvery+100*time.Millisecond {
		t.Fatalf("压制观察时点应纳入等待（约 2 秒），得到 %v", w)
	}
	// 短周期到点 featureTick 真观察（更新 lastSuppressAt），
	// 不等条件兜底。
	d.mu.Lock()
	f.lastSuppressAt = now.Add(-3 * time.Second)
	d.mu.Unlock()
	d.featureTick(now)
	d.mu.Lock()
	last := f.lastSuppressAt
	d.mu.Unlock()
	if !last.Equal(now) {
		t.Fatalf("压制观察应按短周期执行，lastSuppressAt=%v", last)
	}
}

// 11. 双 WiFi 候选集合任一命中。
func TestAudit217DualWifiAnyHit(t *testing.T) {
	out := "Wifi is connected to \"HomeA\"\nWifi is connected to \"HomeB\"\n" +
		"WifiInfo: SSID: \"HomeA\"\nNetworkCapabilities: SSID: \"<unknown ssid>\"\n"
	list, known := parseWifiStatusAll(out)
	if !known || len(list) != 2 || list[0] != "HomeA" || list[1] != "HomeB" {
		t.Fatalf("双 WiFi 候选不对: %v known=%v", list, known)
	}
	sat, known, _, _ := evalCondSetKindMulti(condSet{wifiSSID: "HomeB"}, time.Now(),
		func() (bool, bool) { return true, true },
		func() ([]string, bool) { return list, true },
		func() bool { return true })
	if !sat || !known {
		t.Fatal("第二个 WiFi 候选命中应满足条件")
	}
}

// 12. 条件未知候选存活上限或退避，不长期 1-2 秒 fork。
func TestAudit217UnknownCandidateBackoffCap(t *testing.T) {
	if candidateSampleInterval(time.Second) != condSampleEvery ||
		candidateSampleInterval(20*time.Second) != 5*time.Second ||
		candidateSampleInterval(50*time.Second) != 15*time.Second ||
		candidateSampleInterval(90*time.Second) != 30*time.Second {
		t.Fatal("候选采样应随年龄退避")
	}
	old := wifiSSID
	wifiSSID = func() (string, bool) { return "", false }
	defer func() { wifiSSID = old }()
	d := newTestDaemon(t)
	addSvc(t, d, Service{ID: "w", Name: "w", CondWifiSSID: "阿佑"})
	f := d.features()
	d.mu.Lock()
	f.condPrev["w"], f.condKnown["w"] = false, true
	f.condCandidate["w"], f.condCandCount["w"] = true, 1
	f.condCandAt["w"] = time.Now().Add(-condCandidateMaxAge - time.Minute)
	d.mu.Unlock()
	tickCond(d)
	d.mu.Lock()
	_, has := f.condCandAt["w"]
	d.mu.Unlock()
	if has {
		t.Fatal("未知候选超过存活上限应丢弃")
	}
}

// 13. booting 期条件翻转记 waiting，开机后等门拉起。
func TestAudit217BootingFlipWaiting(t *testing.T) {
	old := wifiSSID
	wifiSSID = func() (string, bool) { return "阿佑", true }
	defer func() { wifiSSID = old }()
	d := newTestDaemon(t)
	addSvc(t, d, Service{ID: "music", Name: "Music", CondWifiSSID: "阿佑"})
	defer lockedStop(d, "music")
	f := d.features()
	d.mu.Lock()
	d.booting["music"] = true
	f.condPrev["music"], f.condKnown["music"] = false, true
	d.mu.Unlock()
	tickCond(d) // 候选
	tickCond(d) // 确认翻转，booting 中
	d.mu.Lock()
	phase, want := f.phase["music"], d.desired["music"]
	d.mu.Unlock()
	if phase != phaseWaiting || !want {
		t.Fatalf("booting 期翻转应记 waiting+desired，phase=%q want=%v", phase, want)
	}
	if svcRunning(d, "music") {
		t.Fatal("booting 中不应直接拉起")
	}
	d.mu.Lock()
	delete(d.booting, "music")
	f.lastWaitingAt = time.Now().Add(-2 * time.Second)
	d.mu.Unlock()
	d.featureTick(time.Now())
	waitFor(t, "开机后等门拉起", 5*time.Second, func() bool { return svcRunning(d, "music") })
}

// 14. reload 删除运行中服务进程死后清残留登记。
func TestAudit217ReloadRemovedRunningCleanup(t *testing.T) {
	d := newTestDaemon(t)
	addSvc(t, d, Service{ID: "gone", Name: "gone"})
	if _, err := lockedStart(d, "gone"); err != nil {
		t.Fatal(err)
	}
	s, _ := d.svcByID("gone")
	pids := d.pidsOf(s)
	if len(pids) == 0 {
		t.Fatal("服务应运行中")
	}
	cfg := d.snapshot()
	cfg.Services = nil
	b, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(d.paths.ConfigFile(), b, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := d.reloadConfigFromDisk(); err != nil {
		t.Fatal(err)
	}
	d.mu.Lock()
	_, tracked := d.removedSvc["gone"]
	_, hasProc := d.procs["gone"]
	d.mu.Unlock()
	if !tracked || !hasProc {
		t.Fatal("删除运行中服务应保留登记并记待清理")
	}
	for _, pid := range pids {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
	waitFor(t, "进程退出", 3*time.Second, func() bool {
		d.invalidatePidsNeg("gone")
		return len(d.pidsOf(s)) == 0
	})
	d.superviseOnce()
	d.mu.Lock()
	_, tracked = d.removedSvc["gone"]
	_, hasProc = d.procs["gone"]
	want := d.desired["gone"]
	d.mu.Unlock()
	if tracked || hasProc || want {
		t.Fatalf("进程死后残留登记应清掉 tracked=%v proc=%v desired=%v", tracked, hasProc, want)
	}
}

// 15. config.import 复用 svc/task 字段校验，TimeoutSec 超限
// 不钳成不限时。
func TestAudit217ImportFieldValidation(t *testing.T) {
	bad := Config{Services: []Service{{ID: "a", Name: "a", Kind: "program", Exe: "/bin/sleep", Icon: "nope"}}}
	if err := validateImportedConfig(bad); err == nil {
		t.Fatal("导入坏图标应拒绝")
	}
	bad = Config{Services: []Service{{ID: "a", Name: "a", Kind: "program", Exe: "/bin/sleep", Env: []string{"NOEQ"}}}}
	if err := validateImportedConfig(bad); err == nil {
		t.Fatal("导入坏环境变量应拒绝")
	}
	bad = Config{Tasks: []Task{{ID: "j", Name: "j", Trigger: "daily@08:00", Cmd: "true", TimeoutSec: 999999}}}
	if err := validateImportedConfig(bad); err == nil {
		t.Fatal("导入 TimeoutSec 超限应拒绝")
	}
	d := newTestDaemon(t)
	c := Config{Tasks: []Task{{ID: "j", TimeoutSec: 999999}, {ID: "k", TimeoutSec: -5}}}
	d.clampConfigRanges(&c)
	if c.Tasks[0].TimeoutSec != 86400 || c.Tasks[1].TimeoutSec != 1800 {
		t.Fatalf("钳制不应成不限时，得到 %d/%d", c.Tasks[0].TimeoutSec, c.Tasks[1].TimeoutSec)
	}
}

// 16. pidsOf 负结果短 TTL 缓存。
func TestAudit217PidsNegativeCache(t *testing.T) {
	d := newTestDaemon(t)
	exe := copyExe(t, sleepExe(t), "audit217-neg-bin")
	s := Service{ID: "neg", Name: "neg", Kind: "app", Exe: exe, Match: exe}
	if p := d.pidsOf(s); len(p) != 0 {
		t.Fatalf("不应有进程 %v", p)
	}
	cmd := exec.Command(exe, "300")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	if p := d.pidsOf(s); len(p) != 0 {
		t.Fatalf("负缓存 TTL 内应直接返回空，得到 %v", p)
	}
	time.Sleep(pidsNegTTL + 100*time.Millisecond)
	if p := d.pidsOf(s); len(p) == 0 {
		t.Fatal("负缓存过期后应认出进程")
	}
}

// 17. 压制加 60 秒冷却日志去重（压制本身不去）。
func TestAudit217SuppressLogDedup(t *testing.T) {
	d := newTestDaemon(t)
	logs := captureLog(d)
	oldForce, oldTop := forceStopApp, topActivityPkg
	forces := 0
	forceStopApp = func(string) error { forces++; return nil }
	topActivityPkg = func() (string, bool) { return "com.other", true }
	defer func() { forceStopApp, topActivityPkg = oldForce, oldTop }()
	addSvc(t, d, Service{ID: "app1", Name: "app1", Kind: "app", AppPackage: "com.example.app1",
		StartCmd: "sleep 300", Log: true})
	s, _ := d.svcByID("app1")
	f := d.features()
	d.mu.Lock()
	f.appSuppress["app1"] = true
	f.suppressLogAt["app1"] = time.Now() // 冷却内
	d.mu.Unlock()
	d.maybeSuppressAppTop(s, []int{22222}, lazyTopLookup())
	waitFor(t, "压制执行", 3*time.Second, func() bool { return forces == 1 })
	if n := strings.Count(logs.String(), "已压制"); n != 0 {
		t.Fatalf("冷却内压制日志应去重，得到 %d 行", n)
	}
	d.mu.Lock()
	f.suppressLogAt["app1"] = time.Now().Add(-2 * time.Minute)
	d.mu.Unlock()
	d.maybeSuppressAppTop(s, []int{22222}, lazyTopLookup())
	waitFor(t, "冷却后压制日志", 3*time.Second, func() bool {
		return forces == 2 && strings.Count(logs.String(), "已压制") == 1
	})
}

// 18. startSvc 成功同步清 ri.GaveUp。
func TestAudit217StartClearsGaveUp(t *testing.T) {
	d := newTestDaemon(t)
	addSvc(t, d, Service{ID: "svc", Name: "svc", Restart: true})
	defer lockedStop(d, "svc")
	d.mu.Lock()
	d.rst["svc"] = &restartInfo{Count: 8, GaveUp: true}
	d.alerts["svc"] = "已达上限"
	d.mu.Unlock()
	if _, err := lockedStart(d, "svc"); err != nil {
		t.Fatal(err)
	}
	d.mu.Lock()
	gaveUp := d.rst["svc"] != nil && d.rst["svc"].GaveUp
	_, alert := d.alerts["svc"]
	d.mu.Unlock()
	if gaveUp || alert {
		t.Fatalf("启动成功应同步清 GaveUp 与告警 gaveUp=%v alert=%v", gaveUp, alert)
	}
}

// 19. 卸载残留扫描补包名，登记 PID 验 starttime。
func TestAudit217UninstallResidualPkgAndStarttime(t *testing.T) {
	d := newTestDaemon(t)
	// 包名进程（argv0=包名）。
	cmd := exec.Command(sleepExe(t), "300")
	cmd.Args[0] = "com.example.residual"
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	// 登记 PID 复用：另一个活进程的 PID 配错误 starttime。
	other := exec.Command(sleepExe(t), "300")
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Process.Kill(); _ = other.Wait() }()
	s := Service{ID: "app1", Name: "app1", Kind: "app", AppPackage: "com.example.residual"}
	d.mu.Lock()
	d.procs["app1"] = procInfo{PID: other.Process.Pid, Start: "1"}
	d.mu.Unlock()
	found := d.freshServicePIDs(s)
	hasPkg, hasReused := false, false
	for _, pid := range found {
		if pid == cmd.Process.Pid {
			hasPkg = true
		}
		if pid == other.Process.Pid {
			hasReused = true
		}
	}
	if !hasPkg {
		t.Fatalf("残留扫描应按包名认出进程，得到 %v", found)
	}
	if hasReused {
		t.Fatalf("登记 PID starttime 对不上不应算残留，得到 %v", found)
	}
}

// 20. 无关编辑不清 cond_disabled：同值不清、值变才清。
func TestAudit217CondDisabledOnlyOnValueChange(t *testing.T) {
	d := newTestDaemon(t)
	addSvc(t, d, Service{ID: "music", Name: "Music", CondWifiSSID: "阿佑"})
	if err := d.mutate(func(c *Config) error {
		c.service("music").CondDisabled = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// App 全量字段无关编辑（改名 + 同值条件）。
	resp := d.cmdAddProgram(Request{Data: json.RawMessage(
		`{"id":"music","name":"Music2","kind":"program","exe":"` + sleepExe(t) + `","args":["300"],"cond_wifi_ssid":"阿佑"}`)})
	if !resp.OK {
		t.Fatal(resp.Msg)
	}
	sv, _ := d.svcByID("music")
	if !sv.CondDisabled {
		t.Fatal("同值条件无关编辑不应清 cond_disabled")
	}
	resp = d.cmdAddProgram(Request{Data: json.RawMessage(`{"id":"music","cond_wifi_ssid":"新WiFi"}`)})
	if !resp.OK {
		t.Fatal(resp.Msg)
	}
	sv, _ = d.svcByID("music")
	if sv.CondDisabled {
		t.Fatal("条件值变化应清 cond_disabled")
	}
	lockedStop(d, "music")
}
