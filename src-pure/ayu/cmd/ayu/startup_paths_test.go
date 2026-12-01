//go:build linux

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStartupNoHomeOrXDGFallback(t *testing.T) {
	t.Setenv("AYU_ROOT", "")
	t.Setenv("HOME", "/")
	t.Setenv("XDG_CONFIG_HOME", "/.config")
	out := new(bytes.Buffer)
	if p := loadPaths(); p.Root != "" {
		t.Fatal(p)
	}
	if _, _, err := resolveStartupPaths(nil, strings.NewReader("0\n"), out); err == nil {
		t.Fatal("empty selection accepted")
	}
	if !strings.Contains(out.String(), "没有预设") {
		t.Fatal(out.String())
	}
	if err := (Paths{}).ensure(); err == nil {
		t.Fatal("empty root created relative defaults")
	}
}

func TestStartupExplicitAndInteractivePaths(t *testing.T) {
	t.Setenv("AYU_ROOT", "")
	t.Setenv("HOME", "/")
	dir := filepath.Join(t.TempDir(), "用户目录 with spaces")
	out := new(bytes.Buffer)
	p, args, err := resolveStartupPaths([]string{"--dir", dir, "status"}, strings.NewReader(""), out)
	if err != nil || p.Root != dir || len(args) != 1 || args[0] != "status" {
		t.Fatalf("%+v %v %v", p, args, err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("parser wrote directory", err)
	}
	in := strings.NewReader(dir + "\n0\n")
	p, _, err = resolveStartupPaths(nil, in, out)
	if err != nil || p.Root != dir {
		t.Fatal(p, err)
	}
	remain := make([]byte, 2)
	_, _ = in.Read(remain)
	if string(remain) != "0\n" {
		t.Fatalf("consumed menu input: %q", remain)
	}
	if err := prepareStartupDirectory(p); err != nil {
		t.Fatal(err)
	}
	cfg, path, err := readConfigAtPaths(p)
	if err != nil || path != filepath.Join(dir, "配置", "ayu.json") || cfg.StorageDir != dir {
		t.Fatalf("%+v %s %v", cfg, path, err)
	}
	if err := os.Remove(p.StorageLocatorFile()); err != nil {
		t.Fatal(err)
	}
	if err := prepareStartupDirectory(p); err != nil {
		t.Fatal("failed rediscovery", err)
	}
	if _, _, err := resolveStartupPaths([]string{"daemon"}, strings.NewReader(""), out); err == nil {
		t.Fatal("daemon guessed directory")
	}
	if _, _, err := resolveStartupPaths([]string{"--dir", "relative"}, strings.NewReader(""), out); err == nil {
		t.Fatal("relative accepted")
	}
}

func TestStartupHelpAndVersionNeverNeedDirectory(t *testing.T) {
	t.Setenv("AYU_ROOT", "")
	for _, arg := range []string{"--version", "version", "--help", "help"} {
		out := new(bytes.Buffer)
		p, args, err := resolveStartupPaths([]string{arg}, strings.NewReader(""), out)
		if err != nil || p.Root != "" || len(args) != 1 || out.Len() != 0 {
			t.Fatalf("%s %+v %v %v", arg, p, args, err)
		}
	}
}
