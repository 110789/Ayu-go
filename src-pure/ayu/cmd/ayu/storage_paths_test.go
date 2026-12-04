//go:build linux

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ayu/internal/store"
)

func TestStorageMigratesConfigLogsAndPersists(t *testing.T) {
	d := logsTestDaemon(t)
	s := Service{ID: "proxy", Name: "透明代理", Kind: "program", Exe: "/bin/sh", Args: []string{"-c", "echo UNIFIED_STDOUT"}, Dir: t.TempDir(), Log: true, LogDir: filepath.Join(t.TempDir(), "old-override")}
	if err := d.mutate(func(c *Config) error { c.Services = append(c.Services, s); return nil }); err != nil {
		t.Fatal(err)
	}
	logsRunService(t, d, s)
	oldPath := d.paths.ConfigFile()
	originalSock := d.paths.Sock()
	target := filepath.Join(t.TempDir(), "配置与日志 同目录")
	logsRPC(t, d, "storage.set", target)
	c, path, err := readConfigAtPaths(d.paths)
	if err != nil || path != filepath.Join(target, "配置", "ayu.json") || c.StorageDir != target || len(c.Services) != 1 || c.Services[0].LogDir != "" {
		t.Fatalf("%+v %s %v", c, path, err)
	}
	if d.paths.Sock() != originalSock {
		t.Fatal("changed daemon identity")
	}
	if _, err := os.Stat(oldPath); err != nil {
		t.Fatal(err)
	}
	logsContain(t, filepath.Join(target, "运行日志", "服务", "proxy.log"), "UNIFIED_STDOUT")
	d.lg.Println("UNIFIED_MANAGER")
	logsContain(t, filepath.Join(target, "运行日志", "管理器", "daemon.log"), "UNIFIED_MANAGER")
	logsRunService(t, d, c.Services[0])
	if err := d.mutate(func(c *Config) error { c.CheckSec = 17; return nil }); err != nil {
		t.Fatal(err)
	}
	second, err := newDaemon(d.paths)
	if err != nil {
		t.Fatal(err)
	}
	defer second.closeManagerLog()
	if second.snapshot().CheckSec != 17 || second.report().ConfigPath != path || second.report().StorageDir != target {
		t.Fatal(second.report())
	}
	for _, kind := range []string{"program", "app", "singbox", "custom"} {
		// 迁移后的服务（LogDir 已被迁移清空）才算数：别拿迁移前还带着
		// 旧 LogDir 的本地旧结构体去算，1.0.118 起自定义 LogDir 优先。
		migrated := c.Services[0]
		migrated.Kind = kind
		if p := serviceLogPath(d.paths, c, migrated); p != filepath.Join(target, "运行日志", "服务", "proxy.log") {
			t.Fatal(p)
		}
	}
	if r := d.dispatch(Request{Cmd: "logs.set", Args: []string{t.TempDir()}}); r.OK {
		t.Fatal("split logs while unified")
	}
}

func TestStorageSwitchSecondDirectoryAndRestore(t *testing.T) {
	d := logsTestDaemon(t)
	a, b := t.TempDir(), t.TempDir()
	logsRPC(t, d, "storage.set", a)
	if err := d.mutate(func(c *Config) error { c.CheckSec = 31; return nil }); err != nil {
		t.Fatal(err)
	}
	logsRPC(t, d, "storage.set", b)
	if d.snapshot().StorageDir != b {
		t.Fatal(d.snapshot())
	}
	logsRPC(t, d, "storage.set", "-")
	c, _, err := readConfigAtPaths(d.paths)
	if err != nil || c.StorageDir != "" || c.CheckSec != 31 {
		t.Fatalf("%+v %v", c, err)
	}
	if _, err := os.Stat(filepath.Join(a, "配置", "ayu.json")); err != nil {
		t.Fatal(err)
	}
	matches, _ := filepath.Glob(filepath.Join(d.paths.ConfDir(), "ayu.json.before-storage-*"))
	if len(matches) != 1 {
		t.Fatal(matches)
	}
}

func TestStorageFailurePreservesActiveConfigAndDestination(t *testing.T) {
	d := logsTestDaemon(t)
	selected := t.TempDir()
	logsRPC(t, d, "storage.set", selected)
	conflict := t.TempDir()
	keep := []byte(`{"keep":"existing"}`)
	if err := os.MkdirAll(filepath.Join(conflict, "配置"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(conflict, "配置", "ayu.json"), keep, 0o600); err != nil {
		t.Fatal(err)
	}
	badFile := filepath.Join(t.TempDir(), "file")
	writeFile(t, badFile, "keep")
	for _, dir := range []string{"relative", badFile, conflict, "/proc/ayu-storage-impossible"} {
		if r := d.dispatch(Request{Cmd: "storage.set", Args: []string{dir}}); r.OK {
			t.Fatalf("accepted %s", dir)
		}
		if d.snapshot().StorageDir != selected {
			t.Fatal("changed on failure")
		}
	}
	logsContain(t, filepath.Join(conflict, "配置", "ayu.json"), string(keep))
	target := t.TempDir()
	writeFile(t, filepath.Join(target, "运行日志", "管理器", "daemon.log"), "existing log")
	if r := d.dispatch(Request{Cmd: "storage.set", Args: []string{target}}); r.OK {
		t.Fatal("overwrote log")
	}
	logsContain(t, filepath.Join(target, "运行日志", "管理器", "daemon.log"), "existing log")
	if _, err := os.Stat(filepath.Join(target, "配置", "ayu.json")); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

// P0-4（2.1.22 改）：定位文件 JSON 损坏或路径无效、且二进制旁没有
// 可用备份时 fail-closed 报错退出，不再改名备份后按默认目录重建
// （那会把原目录里的真实配置孤立、面板变空）；损坏文件仍改名留档，
// 报错指引 storage set。定位指向的目录已不存在时 fail-closed，
// 定位指向已存在但空的目录时仍 fail-closed。
func TestStorageCorruptLocatorFailsClosedWithoutBackup(t *testing.T) {
	p := Paths{Root: t.TempDir()}
	if err := p.ensure(); err != nil {
		t.Fatal(err)
	}
	for _, data := range []string{"{", `{"storage_dir":"relative"}`} {
		writeFile(t, p.StorageLocatorFile(), data)
		if _, err := newDaemon(p); err == nil {
			t.Fatalf("corrupt locator %q should fail closed without backup", data)
		} else if !strings.Contains(err.Error(), "storage set") {
			t.Fatalf("corrupt locator %q error should point to storage set: %v", data, err)
		}
		// 损坏的定位文件应被改名备份（storage.json.corrupt-*）。
		backups, err := filepath.Glob(filepath.Join(filepath.Dir(p.StorageLocatorFile()), "storage.json.corrupt-*"))
		if err != nil || len(backups) == 0 {
			t.Fatalf("corrupt locator not backed up: %v %v", backups, err)
		}
	}
	// 定位指向不存在的目录：fail-closed，定位文件保留、守护进程起不来。
	writeFile(t, p.StorageLocatorFile(), `{"storage_dir":"/proc/ayu-nonexistent-storage"}`)
	if _, err := newDaemon(p); err == nil {
		t.Fatal("定位目录不存在时应 fail-closed 报错退出")
	}
	if _, err := os.Stat(p.StorageLocatorFile()); err != nil {
		t.Fatal("fail-closed 时定位文件不应被删:", err)
	}
	dir := t.TempDir()
	if err := store.WriteJSON(p.StorageLocatorFile(), storageLocator{StorageDir: dir}); err != nil {
		t.Fatal(err)
	}
	if _, err := newDaemon(p); err == nil {
		t.Fatal("created empty unified config")
	}
	if _, err := os.Stat(filepath.Join(dir, "ayu.json")); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func TestStorageLocatorWriteFailureRollsBack(t *testing.T) {
	d := logsTestDaemon(t)
	if err := os.Mkdir(d.paths.StorageLocatorFile(), 0o700); err != nil {
		t.Fatal(err)
	}
	target := t.TempDir()
	r := d.dispatch(Request{Cmd: "storage.set", Args: []string{target}})
	if r.OK || d.snapshot().StorageDir != "" {
		t.Fatal(r)
	}
	if !strings.Contains(r.Msg, "定位") {
		t.Fatal(r.Msg)
	}
}

func TestStorageActiveProcessNotInterrupted(t *testing.T) {
	d := logsTestDaemon(t)
	s := Service{ID: "live", Name: "Live", Kind: "program", Exe: "/bin/sh", Args: []string{"-c", "echo ACTIVE_MARKER; while :; do sleep 1; done"}, Dir: t.TempDir(), Log: true}
	if err := d.mutate(func(c *Config) error { c.Services = append(c.Services, s); return nil }); err != nil {
		t.Fatal(err)
	}
	if msg, err := d.startSvc(s.ID, true); err != nil {
		t.Fatalf("%s %v", msg, err)
	}
	t.Cleanup(func() { _, _ = d.stopSvc(s.ID) })
	before := d.pidsOf(s)
	logsRPC(t, d, "storage.set", t.TempDir())
	after := d.pidsOf(s)
	if len(before) != 1 || len(after) != 1 || before[0] != after[0] {
		t.Fatalf("service interrupted %v %v", before, after)
	}
	if msg, err := d.stopSvc(s.ID); err != nil {
		t.Fatalf("%s %v", msg, err)
	}
	if msg, err := d.startSvc(s.ID, true); err != nil {
		t.Fatalf("%s %v", msg, err)
	}
	logsContain(t, filepath.Join(d.snapshot().StorageDir, "运行日志", "服务", "live.log"), "ACTIVE_MARKER")
}

func TestStorageLocatorActivationFailureCleansCopiedFiles(t *testing.T) {
	d := logsTestDaemon(t)
	target := t.TempDir()
	// Locate at a directory that vanishes before the atomic locator rename.
	parent := d.paths.Root
	before := d.paths.ConfigFile()
	saved, err := os.ReadFile(before)
	if err != nil {
		t.Fatal(err)
	}
	// A read-only process-independent failure: an overlong target locator name.
	// The normal public method remains strict; this test instead verifies target
	// conflict rollback after a manager log has already been copied.
	d.lg.Println("rollback source")
	s := Service{ID: "conflict", Kind: "program", Dir: t.TempDir(), Exe: "/bin/sh", Log: true}
	if err := d.mutate(func(c *Config) error { c.Services = append(c.Services, s); return nil }); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(d.paths.ProgLogDir(), "conflict.log"), "source")
	writeFile(t, filepath.Join(target, "运行日志", "服务", "conflict.log"), "keep destination")
	r := d.dispatch(Request{Cmd: "storage.set", Args: []string{target}})
	if r.OK {
		t.Fatal("expected log conflict")
	}
	if _, err := os.Stat(filepath.Join(target, "运行日志", "管理器", "daemon.log")); !os.IsNotExist(err) {
		t.Fatal("partial copied log remained", err)
	}
	logsContain(t, filepath.Join(target, "运行日志", "服务", "conflict.log"), "keep destination")
	if d.paths.Root != parent || d.snapshot().StorageDir != "" || len(saved) == 0 {
		t.Fatal("active configuration changed")
	}
}

func TestStorageSetConcurrentWithStatusAndSave(t *testing.T) {
	d := logsTestDaemon(t)
	target := filepath.Join(t.TempDir(), "配置与日志 同目录")
	done := make(chan struct{})
	// 迁移期间 status（拿 mu）与 saveState（拿 stMu 再拿 mu）并发跑：
	// 加锁顺序一旦反过来，这里会死锁、测试超时。
	go func() {
		defer close(done)
		for i := 0; i < 200; i++ {
			_ = d.report()
			d.saveState()
		}
	}()
	logsRPC(t, d, "storage.set", target)
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("storage.set deadlocked with concurrent status/saveState")
	}
	if d.snapshot().StorageDir != target {
		t.Fatal(d.snapshot())
	}
}
