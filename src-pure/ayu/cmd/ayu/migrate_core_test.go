//go:build linux

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"ayu/internal/store"
)

// A pre-2.0 config that still registers a singbox core must load as an
// ordinary program with the adapter's command line baked into Args, and
// the saved config must no longer carry the core kind or dropped fields.
func TestLegacyCoreConfigMigratesOnLoad(t *testing.T) {
	p := Paths{Root: t.TempDir()}
	if err := p.ensure(); err != nil {
		t.Fatal(err)
	}
	coreDir := t.TempDir()
	writeFile(t, filepath.Join(coreDir, "alt.json"), "{}")
	raw := fmt.Sprintf(`{
  "version": 1,
  "check_sec": 60,
  "current": "sb",
  "auto_core": true,
  "services": [
    {"id": "sb", "name": "SB", "kind": "singbox", "dir": %q, "exe": "sing-box",
     "cfg": "alt.json", "default_cfg": "ebpf.json", "auto": true, "restart": true, "log": true},
    {"id": "plain", "name": "Plain", "kind": "program", "exe": "/bin/true", "auto": false, "restart": false, "log": false}
  ],
  "tasks": []
}`, coreDir)
	path := filepath.Join(p.ConfDir(), "ayu.json")
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	d, err := newDaemon(p)
	if err != nil {
		t.Fatal(err)
	}
	s, found := d.svcByID("sb")
	if !found {
		t.Fatal("migrated service missing")
	}
	if s.Kind != "program" || s.Exe != filepath.Join(coreDir, "sing-box") || !reflect.DeepEqual(s.Args, []string{"run", "-D", ".", "-c", "alt.json"}) {
		t.Fatalf("core not converted as expected: %+v", s)
	}
	if !s.Auto || !s.Restart {
		t.Fatalf("guard/autostart settings lost in migration: %+v", s)
	}
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{"singbox", "default_cfg", "auto_core", "\"current\""} {
		if strings.Contains(string(saved), gone) {
			t.Errorf("saved config still contains %s:\n%s", gone, saved)
		}
	}
	var round Config
	if err := store.ReadJSON(path, &round); err != nil {
		t.Fatal(err)
	}
	if got := round.service("plain"); got == nil || got.Kind != "program" {
		t.Errorf("unrelated service changed: %+v", got)
	}
}

// A python script added through the generic service path is classified as
// a script and started through its interpreter, with no shebang or exec
// bit required.
func TestPythonScriptServiceRunsViaInterpreter(t *testing.T) {
	d := newTestDaemon(t)
	dir := t.TempDir()
	script := filepath.Join(dir, "worker.py")
	writeFile(t, script, "import time\nprint('py-service-up', flush=True)\ntime.sleep(30)\n")
	s := Service{ID: "pyjob", Name: "PyJob", Exe: script, Dir: dir}
	if r := d.cmdAddProgram(Request{Data: mustJSON(t, s)}); !r.OK {
		t.Fatal(r.Msg)
	}
	got, _ := d.svcByID("pyjob")
	if got.Kind != "script" {
		t.Fatalf("python file should be a script service, got kind %q", got.Kind)
	}
	t.Cleanup(func() { _, _ = lockedStop(d, "pyjob") })
	if _, err := lockedStart(d, "pyjob"); err != nil {
		t.Fatal(err)
	}
	if pids := d.pidsOf(got); len(pids) != 1 {
		t.Fatalf("script service not tracked: %v", pids)
	}
}
