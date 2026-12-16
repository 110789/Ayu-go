//go:build linux

package main

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// 1.0.196：WiFi 中间态读数是未知不是未连接；未知保持现状。
func TestWifiUnknownReadingKeepsState(t *testing.T) {
	for _, out := range []string{
		"Wifi is connecting to \"阿佑\"\n",
		"Wifi is scanning\n",
		"Wifi is enabled\n",
		"Wifi is connected to \"<unknown ssid>\"\n",
	} {
		if _, known := parseWifiStatus(out); known {
			t.Fatalf("中间态应为未知: %q", out)
		}
	}
	// 驻留已缩到事件确认最小值（候选后 2 秒采样确认、总驻留
	// 约 3 秒），与条件检查间隔无关，见 TestCondDwellFastConfirm。
	for _, every := range []time.Duration{5 * time.Second, 15 * time.Second, 3600 * time.Second} {
		if got := condDwell; got != 2*time.Second {
			t.Fatalf("condDwell(%v)=%v，应恒为 2 秒", every, got)
		}
	}
	sat, known, reason, _ := evalCondSetKind(condSet{wifiSSID: "阿佑"}, time.Now(),
		func() (bool, bool) { return true, true },
		func() (string, bool) { return "", false }, deviceUnlocked)
	if known || sat || !strings.Contains(reason, "读不到") {
		t.Fatalf("未知读数不应判不满足: sat=%v known=%v reason=%q", sat, known, reason)
	}
	_, _, reason, _ = evalCondSetKind(condSet{wifiSSID: "阿佑"}, time.Now(),
		func() (bool, bool) { return true, true },
		func() (string, bool) { return "别的", true }, deviceUnlocked)
	if !strings.Contains(reason, "别的") || !strings.Contains(reason, "阿佑") {
		t.Fatalf("翻转原因应写明读数: %q", reason)
	}
}

// 1.0.196 真机日志反复启停：WiFi 读数在满足/不满足间抖动、
// 或读不到，都不启停；真实持续断开驻留满后才停。
func TestWifiJitterNoFlap(t *testing.T) {
	old := wifiSSID
	ssid, known := "阿佑", true
	wifiSSID = func() (string, bool) { return ssid, known }
	defer func() { wifiSSID = old }()

	d := newTestDaemon(t)
	logs := captureLog(d)
	addSvc(t, d, Service{ID: "wifiapp", Name: "音乐", Exe: copyExe(t, sleepExe(t), "wifiapp196-bin"), Args: []string{"300"},
		CondWifiSSID: "阿佑", CondTimeStart: "00:00", CondTimeEnd: "23:59", Log: true})
	defer lockedStop(d, "wifiapp")
	if _, err := d.startSvc("wifiapp", true); err != nil || !svcRunning(d, "wifiapp") {
		t.Fatalf("连 WiFi 应能启动: %v", err)
	}
	tickCond(d) // 基线满足
	for i := 0; i < 3; i++ {
		ssid, known = "", true // 漫游瞬间读成未连接
		tickCond(d)
		known = false // 扫描中读不到
		tickCond(d)
		ssid, known = "阿佑", true
		tickCond(d)
		if !svcRunning(d, "wifiapp") {
			t.Fatalf("抖动第 %d 轮不应停止:\n%s", i, logs.String())
		}
	}
	if strings.Contains(logs.String(), "已停止") {
		t.Fatalf("抖动不应记已停止:\n%s", logs.String())
	}
	// 真实持续断开：驻留确认后停，日志只记已停止结果行。
	ssid = ""
	tickCond(d)
	tickCond(d)
	tickCond(d)
	waitFor(t, "真实断开后停止", 10*time.Second, func() bool { return !svcRunning(d, "wifiapp") })
	waitFor(t, "已停止结果行", 5*time.Second, func() bool {
		return strings.Contains(logs.String(), "音乐 已停止")
	})
	if strings.Contains(logs.String(), "候选") || strings.Contains(logs.String(), "运行条件已不满足") {
		t.Fatalf("日志只留结果行:\n%s", logs.String())
	}
}

// 1.0.196：手动杀后条件抖动不拉起，真实翻转一轮才拉起。
func TestManualKillJitterNoRevive(t *testing.T) {
	old := wifiSSID
	ssid := "阿佑"
	wifiSSID = func() (string, bool) { return ssid, true }
	defer func() { wifiSSID = old }()

	d := newTestDaemon(t)
	addSvc(t, d, Service{ID: "wifiapp", Name: "音乐", Exe: copyExe(t, sleepExe(t), "wifiapp196b-bin"), Args: []string{"300"},
		CondWifiSSID: "阿佑", CondTimeStart: "00:00", CondTimeEnd: "23:59"})
	defer lockedStop(d, "wifiapp")
	if _, err := d.startSvc("wifiapp", true); err != nil {
		t.Fatal(err)
	}
	tickCond(d)
	s, _ := d.svcByID("wifiapp")
	for _, pid := range d.pidsOf(s) {
		if p, err := os.FindProcess(pid); err == nil {
			_ = p.Kill()
		}
	}
	waitFor(t, "外杀后消失", 10*time.Second, func() bool { return !svcRunning(d, "wifiapp") })
	for i := 0; i < 3; i++ {
		ssid = ""
		tickCond(d)
		ssid = "阿佑"
		tickCond(d)
		d.superviseOnce()
		if svcRunning(d, "wifiapp") {
			t.Fatal("手动杀后抖动不应拉起")
		}
	}
	// 真实翻转一轮：持续断开确认，再持续连上确认，拉起。
	ssid = ""
	tickCond(d)
	tickCond(d)
	tickCond(d)
	ssid = "阿佑"
	tickCond(d)
	tickCond(d)
	tickCond(d)
	waitFor(t, "真实翻转一轮后拉起", 10*time.Second, func() bool { return svcRunning(d, "wifiapp") })
}

func mockSuppress(t *testing.T, top string) *[]string {
	t.Helper()
	oldTop, oldStop := topActivityPkg, forceStopApp
	stopped := &[]string{}
	topActivityPkg = func() (string, bool) { return top, true }
	forceStopApp = func(pkg string) error {
		*stopped = append(*stopped, pkg)
		killPkg(pkg)
		return nil
	}
	t.Cleanup(func() { topActivityPkg, forceStopApp = oldTop, oldStop })
	return stopped
}

func startExternalPkg(t *testing.T, pkg string) {
	t.Helper()
	ext := exec.Command("bash", "-c", fmt.Sprintf("exec -a %s sleep 300", pkg))
	if err := ext.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ext.Process.Kill() })
	waitFor(t, "外部包名进程出现", 10*time.Second, func() bool { return len(scanAppPackage(pkg)) > 0 })
}

// 1.0.196 通用压制：条件不满足时外部无界面复活被 force-stop。
func TestSuppressExternalReviveCondUnsat(t *testing.T) {
	old := wifiSSID
	wifiSSID = func() (string, bool) { return "", true }
	defer func() { wifiSSID = old }()
	pkg := fmt.Sprintf("com.example.suppress%d", os.Getpid())
	stopped := mockSuppress(t, "com.example.launcher")

	d := newTestDaemon(t)
	logs := captureLog(d)
	addSvc(t, d, Service{ID: "music", Name: "Music", Kind: "app", AppPackage: pkg,
		StartCmd: "true", CondWifiSSID: "阿佑", Log: true})
	defer killPkg(pkg)
	d.markDesired("music", true)
	tickCond(d) // 基线：条件不满足
	startExternalPkg(t, pkg)
	tickCond(d)
	waitFor(t, "无界面复活被压制", 10*time.Second, func() bool { return len(scanAppPackage(pkg)) == 0 })
	if len(*stopped) != 1 || (*stopped)[0] != pkg {
		t.Fatalf("应 force-stop %s 一次，得到 %v", pkg, *stopped)
	}
	if !strings.Contains(logs.String(), "已压制") {
		t.Fatalf("压制日志缺失:\n%s", logs.String())
	}
}

// 1.0.196 通用压制放行：用户手动打开界面（前台是该包）不压制，
// 之后切后台本代进程也不压制。
func TestSuppressUserOpenedForeground(t *testing.T) {
	old := wifiSSID
	wifiSSID = func() (string, bool) { return "", true }
	defer func() { wifiSSID = old }()
	pkg := fmt.Sprintf("com.example.opened%d", os.Getpid())
	stopped := mockSuppress(t, pkg)

	d := newTestDaemon(t)
	logs := captureLog(d)
	addSvc(t, d, Service{ID: "music", Name: "Music", Kind: "app", AppPackage: pkg,
		StartCmd: "true", CondWifiSSID: "阿佑", Log: true})
	defer killPkg(pkg)
	d.markDesired("music", true)
	tickCond(d)
	startExternalPkg(t, pkg)
	tickCond(d)
	if len(scanAppPackage(pkg)) == 0 || len(*stopped) != 0 {
		t.Fatalf("手动打开界面应放行: stopped=%v", *stopped)
	}
	if strings.Contains(logs.String(), "放行") || strings.Contains(logs.String(), "已压制") {
		t.Fatalf("手动打开放行不应记日志:\n%s", logs.String())
	}
	// 切后台后本代进程仍放行。
	topActivityPkg = func() (string, bool) { return "com.example.launcher", true }
	tickCond(d)
	if len(scanAppPackage(pkg)) == 0 || len(*stopped) != 0 {
		t.Fatalf("切后台后本代进程不应压制: stopped=%v", *stopped)
	}
}

// 1.0.196 通用压制：划卡杀后粘性服务无界面复活被压制。
func TestSuppressStickyReviveAfterSwipeKill(t *testing.T) {
	old := wifiSSID
	wifiSSID = func() (string, bool) { return "阿佑", true }
	defer func() { wifiSSID = old }()
	pkg := fmt.Sprintf("com.example.sticky%d", os.Getpid())
	stopped := mockSuppress(t, "com.example.launcher")

	d := newTestDaemon(t)
	logs := captureLog(d)
	start := fmt.Sprintf("bash -c 'exec -a %s sleep 300' >/dev/null 2>&1 &", pkg)
	addSvc(t, d, Service{ID: "music", Name: "Music", Kind: "app", AppPackage: pkg,
		StartCmd: start, CondWifiSSID: "阿佑", Log: true})
	defer killPkg(pkg)
	if r := d.dispatch(Request{Cmd: "start", Args: []string{"music"}}); !r.OK {
		t.Fatal(r.Msg)
	}
	waitFor(t, "包名进程出现", 10*time.Second, func() bool { return len(scanAppPackage(pkg)) > 0 })
	tickCond(d)
	d.superviseOnce()
	killPkg(pkg) // 划卡
	waitFor(t, "包名进程消失", 10*time.Second, func() bool { return len(scanAppPackage(pkg)) == 0 })
	d.superviseOnce() // 观察到消失，记本轮压制
	tickCond(d)
	startExternalPkg(t, pkg) // 粘性服务被系统重启，无界面
	tickCond(d)
	waitFor(t, "粘性复活被压制", 10*time.Second, func() bool { return len(scanAppPackage(pkg)) == 0 })
	if len(*stopped) == 0 {
		t.Fatalf("应 force-stop 压制:\n%s", logs.String())
	}
	if !strings.Contains(logs.String(), "已压制") {
		t.Fatalf("压制日志缺失:\n%s", logs.String())
	}
}

// 1.0.196 自动旋转排查：旧 monkey 模板运行时替换为确定性
// 启动命令（monkey 带伪随机事件可能误触界面）；手改命令原样。
func TestNormalizeMonkeyTemplate(t *testing.T) {
	pkg := "com.ayu.music"
	launch := "cmd activity start -a android.intent.action.MAIN -c android.intent.category.LAUNCHER -p " + pkg
	cases := map[string]string{
		"monkey -p " + pkg + " -c android.intent.category.LAUNCHER 1":                            launch,
		"monkey -p " + pkg + " -c android.intent.category.LAUNCHER 1; sleep 1; input keyevent 3": launch + "; sleep 1; input keyevent 3",
		"monkey -p " + pkg + " -c android.intent.category.LAUNCHER 1; sleep 2; input keyevent 3": launch + "; sleep 1; input keyevent 3",
		"cmd activity start-foreground-service -n " + pkg + "/.PlayerService":                    "cmd activity start-foreground-service -n " + pkg + "/.PlayerService",
		"my-custom-cmd": "my-custom-cmd",
	}
	for in, want := range cases {
		s := Service{Kind: "app", AppPackage: pkg, StartCmd: in}
		if got := normalizeAppStartCmd(s); got != want {
			t.Fatalf("normalize(%q)=%q want %q", in, got, want)
		}
	}
	// 非应用服务不替换。
	s := Service{Kind: "program", StartCmd: "monkey -p " + pkg + " -c android.intent.category.LAUNCHER 1"}
	if got := normalizeAppStartCmd(s); got != s.StartCmd {
		t.Fatalf("程序服务不应替换: %q", got)
	}
}
