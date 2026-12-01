//go:build linux

package main

import (
	"net"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestFreshInstallHasNoBoundServices(t *testing.T) {
	p := Paths{Root: t.TempDir()}
	writeFile(t, filepath.Join(p.ConfDir(), "bins.conf"), "oldsvc|Old|/some/program|||\n")
	writeFile(t, filepath.Join(p.ConfDir(), "autostart"), "core u:oldsvc\n")
	d, err := newDaemon(p)
	if err != nil {
		t.Fatal(err)
	}
	cfg := d.snapshot()
	if len(cfg.Services) != 0 || len(cfg.Tasks) != 0 {
		t.Fatalf("fresh install must stay empty: %+v", cfg)
	}
	if ids := d.orderIDs(true); len(ids) != 0 {
		t.Fatalf("unexpected boot services: %v", ids)
	}
	if r := d.dispatch(Request{Cmd: "legacy.import"}); !r.OK {
		t.Fatal(r.Msg)
	}
	if s := d.snapshot().Services; len(s) != 1 || s[0].ID != "oldsvc" {
		t.Fatalf("manual migration: %+v", s)
	}
}

func TestUserPathsAndInstallOverride(t *testing.T) {
	base := t.TempDir()
	t.Setenv("AYU_ROOT", "")
	t.Setenv("XDG_CONFIG_HOME", base)
	if p := loadPaths(); p.Root != "" {
		t.Fatalf("unexpected defaults: %+v", p)
	}
	t.Setenv("AYU_ROOT", filepath.Join(base, "custom"))
	if p := loadPaths(); p.Root != filepath.Join(base, "custom") {
		t.Fatalf("override lost: %+v", p)
	}
	t.Setenv("AYU_INSTALL_DIR", filepath.Join(base, "bin"))
	if dir, err := installDir(); err != nil || dir != filepath.Join(base, "bin") {
		t.Fatalf("install override: %q %v", dir, err)
	}
}

func TestChildEnvPreservesUserAndOverridesOnce(t *testing.T) {
	t.Setenv("HOME", "/tmp/independent-home")
	t.Setenv("TMPDIR", "/tmp/independent-temp")
	t.Setenv("PREFIX", "/tmp/no-fixed-prefix")
	env := childEnv([]string{"AYU_GENERIC_TEST=one", "AYU_GENERIC_TEST=two"})
	values, counts := map[string]string{}, map[string]int{}
	for _, entry := range env {
		key, value, _ := strings.Cut(entry, "=")
		values[key] = value
		counts[key]++
	}
	if values["HOME"] != "/tmp/independent-home" || values["TMPDIR"] != "/tmp/independent-temp" || values["PREFIX"] != "/tmp/no-fixed-prefix" {
		t.Fatal("user environment was overwritten")
	}
	if values["AYU_GENERIC_TEST"] != "two" || counts["AYU_GENERIC_TEST"] != 1 {
		t.Fatal("override is not unique")
	}
}

func TestServiceNamesHaveNoWebSpecialCases(t *testing.T) {
	for _, id := range []string{"example", "magpie", "substore", "singbox"} {
		got, err := appURL(SvcStatus{ID: id, Port: 8080, Dir: t.TempDir()})
		if err != nil || got != "http://127.0.0.1:8080" {
			t.Fatalf("name-specific behavior for %q: %q %v", id, got, err)
		}
	}
	got, err := appURL(SvcStatus{URL: "https://example.invalid/custom"})
	if err != nil || got != "https://example.invalid/custom" {
		t.Fatalf("custom web URL lost: %q %v", got, err)
	}
}

func TestScriptServiceIsAddedWithoutPreset(t *testing.T) {
	d := newTestDaemon(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "custom service.sh")
	writeFile(t, path, "while :; do sleep 1; done\n")
	s := Service{ID: "arbitrary", Exe: path, Dir: dir}
	if r := d.cmdAddProgram(Request{Data: mustJSON(t, s)}); !r.OK {
		t.Fatal(r.Msg)
	}
	t.Cleanup(func() { _, _ = lockedStop(d, s.ID) })
	if _, err := lockedStart(d, s.ID); err != nil {
		t.Fatal(err)
	}
	got, _ := d.svcByID(s.ID)
	if len(d.pidsOf(got)) != 1 {
		t.Fatalf("script is not tracked: %v", d.pidsOf(got))
	}
}

func TestPeerAllowsDaemonOwner(t *testing.T) {
	addr := filepath.Join(t.TempDir(), "test.sock")
	ln, err := net.Listen("unix", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	client, err := net.Dial("unix", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	server, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	if !peerAllowed(server) {
		t.Fatal("daemon owner must be accepted")
	}
}

func TestProgramSharingExecutableIsNotAutoAdopted(t *testing.T) {
	exe, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip(err)
	}
	other := exec.Command(exe, "20")
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Process.Kill(); _ = other.Wait() }()
	d := newTestDaemon(t)
	s := Service{ID: "separate", Kind: "program", Exe: exe, Args: []string{"21"}}
	if ids := d.pidsOf(s); len(ids) != 0 {
		t.Fatalf("adopted unrelated process: %v", ids)
	}
}
