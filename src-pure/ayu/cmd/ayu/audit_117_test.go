//go:build linux

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 1.0.117：服务日志文件只在勾选“保存运行日志”时才建——
// script/app 服务也不例外；没勾选时子进程输出直接丢弃。
func TestServiceLogOnlyWhenLogOn(t *testing.T) {
	d := logsTestDaemon(t)
	dir := t.TempDir()
	script := filepath.Join(dir, "job.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho hello-log-test\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	// 没勾选：buildCmd 不开日志文件。
	off := Service{ID: "off", Name: "Off", Kind: "script", Exe: script, Dir: dir}
	logsRunService(t, d, off)
	if _, err := os.Stat(serviceLogPath(d.paths, d.snapshot(), off)); !os.IsNotExist(err) {
		t.Fatalf("没勾选保存运行日志时不应建服务日志文件: %v", err)
	}
	// 勾选：建文件并写启动标记与输出。
	on := Service{ID: "on", Name: "On", Kind: "script", Exe: script, Dir: dir, Log: true}
	logsRunService(t, d, on)
	b, err := os.ReadFile(serviceLogPath(d.paths, d.snapshot(), on))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "启动 =====") || !strings.Contains(string(b), "hello-log-test") {
		t.Fatalf("勾选时服务日志应有启动标记与输出: %q", string(b))
	}
}
