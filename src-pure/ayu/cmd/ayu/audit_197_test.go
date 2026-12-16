//go:build linux

package main

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// 1.0.197 真机脱敏固件：同一份 cmd wifi status 里 connected
// 真 SSID、WifiInfo 真 SSID、NetworkCapabilities 的
// <unknown ssid> 并存（MAC/IP/BSSID 已脱敏），必须解析出真
// SSID，unknown 不覆盖。
func TestWifiStatusRealDeviceFixture(t *testing.T) {
	out := "Wifi is enabled\n" +
		"Wifi is connected to \"阿佑\"\n" +
		"WifiInfo: SSID: \"阿佑\", BSSID: 00:11:22:33:44:55, MAC: 02:00:00:00:00:00, IP: 192.168.1.100, Link speed: 866Mbps\n" +
		"NetworkCapabilities: [ Transports: WIFI Capabilities: NOT_METERED&INTERNET&NOT_RESTRICTED&TRUSTED&NOT_VPN&NOT_ROAMING&FOREGROUND&NOT_CONGESTED&NOT_SUSPENDED LinkUpBandwidth>=1200000Kbps LinkDnBandwidth>=1200000Kbps SignalStrength: -40 TransportInfo: WifiInfo: SSID: <unknown ssid>, BSSID: <none>, MAC: 02:00:00:00:00:00 ]\n"
	ssid, known := parseWifiStatus(out)
	if ssid != "阿佑" || !known {
		t.Fatalf("真机固件应解析阿佑，得到 %q known=%v", ssid, known)
	}
}

// 1.0.197：全篇收集候选按优先级，不被首个结论截断。
func TestWifiStatusFullScanPriority(t *testing.T) {
	cases := []struct {
		name  string
		out   string
		ssid  string
		known bool
	}{
		{"多实例首个未连接后面已连接",
			"Wifi is not connected\nWifi is connected to \"阿佑\"\n", "阿佑", true},
		{"多实例首个禁用后面已连接",
			"Wifi is disabled\nWifi is connected to \"阿佑\"\n", "阿佑", true},
		{"connected unknown 后面 WifiInfo 真 SSID",
			"Wifi is connected to \"<unknown ssid>\"\nWifiInfo: SSID: \"阿佑\", BSSID: 00:11:22:33:44:55\n", "阿佑", true},
		{"connected unknown 无引号后面 WifiInfo",
			"Wifi is connected to <unknown ssid>\nWifiInfo: SSID: \"阿佑\"\n", "阿佑", true},
		{"只有 WifiInfo",
			"Wifi is enabled\nWifiInfo: SSID: \"阿佑\", BSSID: 00:11:22:33:44:55\n", "阿佑", true},
		{"只有 NetworkCapabilities 引号 SSID",
			"NetworkCapabilities: [ TransportInfo: WifiInfo: SSID: \"阿佑\", BSSID: <none> ]\n", "阿佑", true},
		{"NetworkCapabilities 在前 WifiInfo 优先",
			"NetworkCapabilities: [ TransportInfo: WifiInfo: SSID: \"别的\" ]\nWifiInfo: SSID: \"阿佑\"\n", "阿佑", true},
		{"connected 优先于 WifiInfo 与 NetworkCapabilities",
			"WifiInfo: SSID: \"别的\"\nWifi is connected to \"阿佑\"\nNetworkCapabilities: [ TransportInfo: WifiInfo: SSID: \"第三个\" ]\n", "阿佑", true},
		{"WifiInfo unknown 不挡 NetworkCapabilities 真 SSID",
			"WifiInfo: SSID: <unknown ssid>\nNetworkCapabilities: [ TransportInfo: WifiInfo: SSID: \"阿佑\" ]\n", "阿佑", true},
		{"未连接但有 WifiInfo 候选",
			"Wifi is not connected\nWifiInfo: SSID: \"阿佑\"\n", "阿佑", true},
		{"禁用但有 connected 候选",
			"Wifi is disabled\nWifiInfo: SSID: \"阿佑\"\n", "阿佑", true},
		{"只有禁用已知未连接",
			"Wifi is disabled\nWifi scanning is always available\n", "", true},
		{"只有未连接已知未连接",
			"Wifi is enabled\nWifi is not connected\n", "", true},
		{"未连接加 unknown 已知未连接",
			"Wifi is not connected\nNetworkCapabilities: [ TransportInfo: WifiInfo: SSID: <unknown ssid> ]\n", "", true},
		{"只有 enabled 未知",
			"Wifi is enabled\n", "", false},
		{"只有 connected unknown 未知",
			"Wifi is connected to \"<unknown ssid>\"\n", "", false},
		{"只有 WifiInfo unknown 未知",
			"WifiInfo: SSID: <unknown ssid>, BSSID: <none>\n", "", false},
		{"中间态未知",
			"Wifi is connecting to \"阿佑\"\nWifi is scanning\n", "", false},
	}
	for _, c := range cases {
		ssid, known := parseWifiStatus(c.out)
		if ssid != c.ssid || known != c.known {
			t.Fatalf("%s: 得到 %q known=%v，想要 %q known=%v", c.name, ssid, known, c.ssid, c.known)
		}
	}
}

// setupAppGen 建一个本轮已启动、Ayu-go 拉起 PID 已认到的应用
// 服务，拉起时刻拨到宽限外，确保保护来自代际记录本身。
func setupAppGen(t *testing.T, pkg string, ayuPID int) (*Daemon, Service, *syncBuf) {
	t.Helper()
	d := newTestDaemon(t)
	logs := captureLog(d)
	addSvc(t, d, Service{ID: "music", Name: "Music", Kind: "app", AppPackage: pkg,
		StartCmd: "true", CondWifiSSID: "阿佑", Log: true})
	s, _ := d.svcByID("music")
	f := d.features()
	d.mu.Lock()
	d.desired["music"] = true
	f.phase["music"] = phaseStarted
	f.condPrev["music"], f.condKnown["music"] = true, true
	d.mu.Unlock()
	d.noteAppLaunchedPIDs(s, []int{ayuPID})
	d.mu.Lock()
	f.appLaunchAt["music"] = time.Now().Add(-2 * time.Minute)
	d.mu.Unlock()
	d.observeAppProcess(s, []int{ayuPID})
	return d, s, logs
}

// 1.0.197：单轮漏扫不记退出、不置压制、不清代际；同一
// Ayu-go 拉起 PID 下一轮重现不被认外部、不被 force-stop。
func TestAppTransientMissNoSelfSuppress(t *testing.T) {
	pkg := fmt.Sprintf("com.example.transient%d", os.Getpid())
	stopped := mockSuppress(t, "com.example.launcher")
	d, s, logs := setupAppGen(t, pkg, 11111)

	d.observeAppProcess(s, nil) // 单轮扫描瞬时为空
	f := d.features()
	d.mu.Lock()
	suppress, alive := f.appSuppress["music"], f.appAlive["music"]
	ayuKept := f.appAyuPIDs["music"][11111]
	d.mu.Unlock()
	if suppress || !alive || !ayuKept {
		t.Fatalf("单轮漏扫不应动作: suppress=%v alive=%v ayuKept=%v", suppress, alive, ayuKept)
	}
	if strings.Contains(logs.String(), "进程已退出") {
		t.Fatalf("单轮漏扫不应记退出:\n%s", logs.String())
	}

	d.observeAppProcess(s, []int{11111}) // 同一 PID 重现
	d.maybeSuppressAppTop(s, []int{11111}, lazyTopLookup())
	if len(*stopped) != 0 {
		t.Fatalf("自己拉起的进程不应被压制: %v\n%s", *stopped, logs.String())
	}
	if strings.Contains(logs.String(), "来源外部") || strings.Contains(logs.String(), "已压制") {
		t.Fatalf("同一 PID 重现不应记外部/压制:\n%s", logs.String())
	}
}

// 1.0.197：真划卡连续两轮消失才确认退出并置压制，之后外部
// 新 PID 无界面复活仍被 force-stop，只记压制结果行。
func TestAppGoneTwoObservationsThenSuppressExternal(t *testing.T) {
	pkg := fmt.Sprintf("com.example.gonetwo%d", os.Getpid())
	stopped := mockSuppress(t, "com.example.launcher")
	d, s, logs := setupAppGen(t, pkg, 11111)

	d.observeAppProcess(s, nil)
	backdateAppGone(d, "music") // 1.0.198：两次观察须隔开才确认
	d.observeAppProcess(s, nil) // 第二轮确认
	d.observeAppProcess(s, nil) // 已确认，不重复记
	f := d.features()
	d.mu.Lock()
	suppress, alive := f.appSuppress["music"], f.appAlive["music"]
	ayuKept := len(f.appAyuPIDs["music"]) > 0
	d.mu.Unlock()
	if !suppress || alive || ayuKept {
		t.Fatalf("两轮消失应确认退出并置压制清代际: suppress=%v alive=%v ayuKept=%v", suppress, alive, ayuKept)
	}
	if strings.Contains(logs.String(), "进程已退出") {
		t.Fatalf("日志只留结果行，不应记退出细节:\n%s", logs.String())
	}

	d.observeAppProcess(s, []int{22222}) // 外部新 PID 复活
	d.maybeSuppressAppTop(s, []int{22222}, lazyTopLookup())
	waitFor(t, "外部复活被压制", 10*time.Second, func() bool { return len(*stopped) == 1 })
	if (*stopped)[0] != pkg {
		t.Fatalf("外部复活应被压制一次，得到 %v\n%s", *stopped, logs.String())
	}
	if !strings.Contains(logs.String(), "已压制") {
		t.Fatalf("压制日志缺失:\n%s", logs.String())
	}
}

// 1.0.197：真消失确认后用户手动打开界面（前台是该包）放行
// 本代进程，切后台也不压制。
func TestAppGoneTwoObservationsUserOpenAllowed(t *testing.T) {
	pkg := fmt.Sprintf("com.example.goneopen%d", os.Getpid())
	stopped := mockSuppress(t, pkg)
	d, s, logs := setupAppGen(t, pkg, 11111)

	d.observeAppProcess(s, nil)
	backdateAppGone(d, "music") // 1.0.198：两次观察须隔开才确认
	d.observeAppProcess(s, nil)
	d.observeAppProcess(s, []int{22222}) // 手动打开，新 PID 有前台界面
	d.maybeSuppressAppTop(s, []int{22222}, lazyTopLookup())
	if len(*stopped) != 0 {
		t.Fatalf("手动打开应放行: %v\n%s", *stopped, logs.String())
	}
	if strings.Contains(logs.String(), "放行") || strings.Contains(logs.String(), "已压制") {
		t.Fatalf("手动打开放行不应记日志:\n%s", logs.String())
	}
	topActivityPkg = func() (string, bool) { return "com.example.launcher", true }
	d.maybeSuppressAppTop(s, []int{22222}, lazyTopLookup())
	if len(*stopped) != 0 {
		t.Fatalf("切后台后本代进程不应压制: %v\n%s", *stopped, logs.String())
	}
}
