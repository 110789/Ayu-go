package main

// 面板地址校验（1.0.157）的回归测试。
//
// 背景：编辑表单的面板地址栏写着“只填端口会自动拼成
// http://127.0.0.1:端口”，但保存时守护进程的 cmdAddProgram 只放行
// http(s):// 开头的地址，"9090" 与 ":9090" 都被
// “网页地址需要 http:// 或 https://”拒绝。表单存的是原始值，打开
// 时由 PanelActivity.resolvePanelUrl 归一化，所以保存侧只应放行
// 它能处理的形式。

import (
	"os/exec"
	"testing"
)

// TestValidPanelURL：放行空、纯数字端口、:端口、http(s):// 完整地址；
// 其余拒绝（裸主机名、非数字端口、超范围端口、别的 scheme）。
func TestValidPanelURL(t *testing.T) {
	accept := []string{
		"",
		"9090",
		"1",
		"65535",
		":9090",
		":1",
		":65535",
		"http://127.0.0.1:9090",
		"https://127.0.0.1:9090",
		"HTTP://127.0.0.1:9090",
		"https://example.com:8443/panel",
		"http://192.168.1.2:3000/",
	}
	for _, u := range accept {
		if !validPanelURL(u) {
			t.Fatalf("面板地址 %q 应被接受", u)
		}
	}
	reject := []string{
		"abc",
		"example.com",
		"192.168.1.2:3000",
		":abc",
		":",
		"9090x",
		"x9090",
		"0",
		"65536",
		"99999",
		":0",
		":65536",
		"ftp://example.com",
		"http://",
		"//127.0.0.1:9090",
	}
	for _, u := range reject {
		if validPanelURL(u) {
			t.Fatalf("面板地址 %q 应被拒绝", u)
		}
	}
}

// TestAddServicePanelURLForms：经 cmdAddProgram 保存 "9090" 与
// ":9090" 应成功、且存的是填入的原始值（不改写）；非法地址仍拒绝。
func TestAddServicePanelURLForms(t *testing.T) {
	d := logsTestDaemon(t)
	sleepBin := mustSleepBin(t)
	for _, url := range []string{"9090", ":9090"} {
		id := "panel-" + url
		if url == ":9090" {
			id = "panel-colon-9090"
		}
		s := Service{ID: id, Name: id, Kind: "program", Exe: sleepBin, Args: []string{"300"}, URL: url}
		if r := d.cmdAddProgram(Request{Data: mustJSON(t, s)}); !r.OK {
			t.Fatalf("面板地址 %q 保存应成功，得到: %s", url, r.Msg)
		}
		stored, ok := d.svcByID(id)
		if !ok {
			t.Fatalf("服务 %s 未登记", id)
		}
		if stored.URL != url {
			t.Fatalf("面板地址应原样保存 %q，得到 %q", url, stored.URL)
		}
	}
	bad := Service{ID: "panel-bad", Name: "panel-bad", Kind: "program", Exe: sleepBin, Args: []string{"300"}, URL: "abc"}
	if r := d.cmdAddProgram(Request{Data: mustJSON(t, bad)}); r.OK {
		t.Fatal("面板地址 \"abc\" 保存应被拒绝")
	}
}

func mustSleepBin(t *testing.T) string {
	t.Helper()
	sleepBin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("系统里没有 sleep 命令")
	}
	return sleepBin
}
