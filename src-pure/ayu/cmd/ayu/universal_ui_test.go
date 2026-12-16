//go:build linux

package main

import (
	"encoding/json"
	"io"
	"os"
	"reflect"
	"strings"
	"testing"
)

func captureUniversalOutput(t *testing.T, fn func()) string {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "output")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	saved := os.Stdout
	os.Stdout = f
	defer func() { os.Stdout = saved }()
	fn()
	if _, err := f.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestUniversalMainListsServicesWithoutDedicatedControls(t *testing.T) {
	u := &UI{rep: Report{Root: t.TempDir(), Services: []SvcStatus{
		{ID: "one", Name: "User Alpha", Kind: "program", Running: true},
		{ID: "two", Name: "User Beta", Kind: "program", Running: true},
		{ID: "old", Name: "Imported Service", Kind: "custom", Running: true},
	}}}
	out := captureUniversalOutput(t, u.drawMain)
	for _, text := range []string{"User Alpha", "User Beta", "Imported Service", "添加服务", "服务列表", "更换配置目录", "Ayu面板"} {
		if !strings.Contains(out, text) {
			t.Fatalf("missing %q: %s", text, out)
		}
	}
	for _, text := range []string{"切换核心", "添加核心", "选择节点", "测速", "sing-box", "mihomo"} {
		if strings.Contains(out, text) {
			t.Fatalf("dedicated entry %q remains", text)
		}
	}
}

func TestUniversalHelpHasNoDedicatedCommands(t *testing.T) {
	out := captureUniversalOutput(t, usage)
	for _, text := range []string{"Ayu-go core", "Ayu-go switch", "Ayu-go reload ", "singbox", "mihomo"} {
		if strings.Contains(out, text) {
			t.Fatalf("dedicated help remains: %q", text)
		}
	}
}

func TestUniversalFreshJSONDoesNotAdvertiseProviderSettings(t *testing.T) {
	b, err := json.Marshal(defaultConfig(Paths{}))
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(b, &fields); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"current", "auto_core", "clash_api", "secret", "test_url"} {
		if _, ok := fields[key]; ok {
			t.Fatalf("provider field %q present in fresh config", key)
		}
	}
}

func TestServiceStartRequiresExplicitIdentifier(t *testing.T) {
	for _, cmd := range []string{"start", "stop", "restart"} {
		if got := runCommand(nil, cmd, nil); got != 2 {
			t.Fatalf("%s without ID: %d", cmd, got)
		}
	}
}

func TestUniversalServiceOrderUsesUserRegistrationOrder(t *testing.T) {
	d := newTestDaemon(t)
	d.cfg = Config{Services: []Service{
		{ID: "first", Kind: "program", Auto: true},
		{ID: "old", Kind: "program", Auto: true},
		{ID: "third", Kind: "program"},
		{ID: "hidden", Kind: "program", Auto: true, Hidden: true},
	}}
	if got := d.orderIDs(false); !reflect.DeepEqual(got, []string{"first", "old", "third"}) {
		t.Fatalf("order: %v", got)
	}
	if got := d.orderIDs(true); !reflect.DeepEqual(got, []string{"first", "old"}) {
		t.Fatalf("boot order: %v", got)
	}
}

func TestUserCanNameOrdinaryServiceCore(t *testing.T) {
	d := newTestDaemon(t)
	d.cfg.Services = []Service{{ID: "core", Kind: "program"}}
	// "core" 是普通服务 ID，没有保留别名：dispatch 直接按 ID 查。
	if _, found := d.svcByID("core"); !found {
		t.Fatal("core service not found by plain ID")
	}
	if r := d.cmdAuto("core", true); !r.OK {
		t.Fatal(r.Msg)
	}
	if !d.snapshot().Services[0].Auto {
		t.Fatal("ordinary service autostart lost")
	}
}

func TestDaemonReportsCurrentBuildVersion(t *testing.T) {
	d := newTestDaemon(t)
	r := d.dispatch(Request{Cmd: "daemon.version"})
	if !r.OK || r.Msg != version {
		t.Fatalf("version report: %+v", r)
	}
}
