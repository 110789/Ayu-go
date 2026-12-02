//go:build linux

package main

import (
	"testing"
)

// audit_130_test.go — 1.0.130 图标轮次：任务图标名要能存进配置、出现在
// report 里、从磁盘重读后还在；UPSERT 不带 icon 时不丢旧值；非法图标名
// 在任务新增与编辑时都被拒绝；59 个新图标名与原有 37 个都要过 validIcon。

func TestTaskIconRoundTrip130(t *testing.T) {
	d := newTestDaemon(t)
	// 新增带新图标（singbox 是 1.0.130 新增的官方 logo 类图标）。
	if r := d.cmdAddTask(Request{Data: mustJSON(t, Task{ID: "icontask", Name: "icontask", Trigger: "every@1h", Cmd: "true", TimeoutSec: 60, Enabled: true, Icon: "singbox"})}); !r.OK {
		t.Fatalf("带图标的任务新增被拒绝: %s", r.Msg)
	}
	st, ok := d.report().task("icontask")
	if !ok || st.Icon != "singbox" {
		t.Fatalf("report 里任务图标不对: %+v", st)
	}
	// 从磁盘重读配置：图标必须还在（ayu.json 持久化）。
	if err := d.reloadConfigFromDisk(); err != nil {
		t.Fatal(err)
	}
	onDisk := d.snapshot()
	if got := onDisk.task("icontask"); got == nil || got.Icon != "singbox" {
		t.Fatalf("重新读取配置文件后任务图标丢了: %+v", got)
	}
	st, _ = d.report().task("icontask")
	if st.Icon != "singbox" {
		t.Fatalf("重读后 report 里任务图标不对: %+v", st)
	}
	// UPSERT 不带 icon：旧图标要留住（与服务同款行为）。
	if r := d.cmdAddTask(Request{Data: mustJSON(t, Task{ID: "icontask", Trigger: "every@1h", Cmd: "true", TimeoutSec: 60, Enabled: true})}); !r.OK {
		t.Fatalf("不带图标的任务更新被拒绝: %s", r.Msg)
	}
	st, _ = d.report().task("icontask")
	if st.Icon != "singbox" {
		t.Fatalf("UPSERT 不带 icon 时旧任务图标丢了: %+v", st)
	}
	// 改成另一个新图标。
	if r := d.cmdAddTask(Request{Data: mustJSON(t, Task{ID: "icontask", Trigger: "every@1h", Cmd: "true", TimeoutSec: 60, Enabled: true, Icon: "gift"})}); !r.OK {
		t.Fatalf("改任务图标被拒绝: %s", r.Msg)
	}
	st, _ = d.report().task("icontask")
	if st.Icon != "gift" {
		t.Fatalf("任务图标没改过来: %+v", st)
	}
	// 非法图标名：新增要被拒绝。
	if r := d.cmdAddTask(Request{Data: mustJSON(t, Task{ID: "badicontask", Trigger: "every@1h", Cmd: "true", TimeoutSec: 60, Enabled: true, Icon: "nope"})}); r.OK {
		t.Error("非法图标名的任务新增应该被拒绝")
	}
	afterBad := d.snapshot()
	if got := afterBad.task("badicontask"); got != nil {
		t.Fatalf("被拒绝的新增不该落盘: %+v", got)
	}
	// 非法图标名：编辑已有任务也要被拒绝，且旧图标不动。
	if r := d.cmdAddTask(Request{Data: mustJSON(t, Task{ID: "icontask", Trigger: "every@1h", Cmd: "true", TimeoutSec: 60, Enabled: true, Icon: "nope"})}); r.OK {
		t.Error("非法图标名的任务编辑应该被拒绝")
	}
	st, _ = d.report().task("icontask")
	if st.Icon != "gift" {
		t.Fatalf("非法编辑后任务图标变了: %+v", st)
	}
}

// 1.0.130 新增的 59 个图标名与原有 37 个都要过 validIcon；特殊值保持原样。
func TestValidIcon130Allowlist(t *testing.T) {
	newNames := []string{
		"singbox", "mihomo", "adguard", "substore", "magpie",
		"tunnel", "proxy", "shieldglobe", "vpn", "dns", "globearrow",
		"block", "megablock", "shieldblock", "filter", "purify", "eyeoff",
		"code", "scroll", "gearplay", "scriptdoc", "termplay", "fingerprint", "satellite",
		"film", "tv", "podcast", "camera", "game", "dice", "trophy",
		"bulb", "thermostat", "smartlock", "heart", "run",
		"wallet", "card", "chart", "coin",
		"map", "compass", "plane", "car", "calc", "hammer", "brush", "bug",
		"note", "book", "doc", "sun", "rain", "snow",
		"user", "share", "cart", "gift", "tag",
	}
	if len(newNames) != 59 {
		t.Fatalf("新图标名应该是 59 个，实际 %d 个", len(newNames))
	}
	oldNames := []string{
		"globe", "wifi", "signal", "link", "shield", "server", "cloud", "radar", "key", "lock",
		"db", "folder", "drive", "archive", "dl", "upload",
		"chat", "mail", "bell", "phone",
		"music", "play", "image", "mic", "headphones",
		"term", "gear", "slider", "wrench", "chip", "battery", "clock",
		"spark", "robot", "star", "bookmark", "home",
	}
	if len(oldNames) != 37 {
		t.Fatalf("原有图标名应该是 37 个，实际 %d 个", len(oldNames))
	}
	for _, name := range append(newNames, oldNames...) {
		if !validIcon(name) {
			t.Errorf("图标 %q 应该合法却被拒绝", name)
		}
	}
	for _, special := range []string{"", "letter", "none"} {
		if !validIcon(special) {
			t.Errorf("特殊值 %q 应该合法却被拒绝", special)
		}
	}
	if validIcon("nope") {
		t.Error("图标 nope 应该非法却通过了")
	}
}
