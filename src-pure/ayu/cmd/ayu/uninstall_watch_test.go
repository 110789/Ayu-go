//go:build linux

package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// 机制先行：先证明 inotify 能检测到目标目录被删，再集成进 runDaemon。
// 全部用临时目录模拟，不碰真机 /data/data。

func TestUninstallWatchDetectsDirectoryRemoval(t *testing.T) {
	parent := t.TempDir()
	target := filepath.Join(parent, uninstallAppPackageName)
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	notify := make(chan struct{}, 1)
	w, err := newUninstallWatcher(parent, notify)
	if err != nil {
		t.Fatalf("建 watch 失败: %v", err)
	}
	defer w.Close()
	if err := os.RemoveAll(target); err != nil {
		t.Fatal(err)
	}
	select {
	case <-notify:
	case <-time.After(5 * time.Second):
		t.Fatal("目标子目录被删后 5 秒内没收到信号")
	}
}

func TestUninstallWatchDetectsMoveAway(t *testing.T) {
	parent := t.TempDir()
	target := filepath.Join(parent, uninstallAppPackageName)
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	notify := make(chan struct{}, 1)
	w, err := newUninstallWatcher(parent, notify)
	if err != nil {
		t.Fatalf("建 watch 失败: %v", err)
	}
	defer w.Close()
	// 移走（卸载时系统也可能先移走再删）：IN_MOVED_FROM 同样触发。
	if err := os.Rename(target, filepath.Join(parent, "gone-elsewhere")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-notify:
	case <-time.After(5 * time.Second):
		t.Fatal("目标子目录被移走后 5 秒内没收到信号")
	}
}

func TestUninstallWatchIgnoresOtherDirectories(t *testing.T) {
	parent := t.TempDir()
	target := filepath.Join(parent, uninstallAppPackageName)
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(parent, "com.other.app")
	if err := os.Mkdir(other, 0o755); err != nil {
		t.Fatal(err)
	}
	notify := make(chan struct{}, 1)
	w, err := newUninstallWatcher(parent, notify)
	if err != nil {
		t.Fatalf("建 watch 失败: %v", err)
	}
	defer w.Close()
	// 删别的 App 目录、删普通文件、建删目标外的文件，都不该触发。
	if err := os.RemoveAll(other); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(parent, "somefile"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(parent, "somefile")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-notify:
		t.Fatal("别的目录被删不应该触发卸载信号")
	case <-time.After(500 * time.Millisecond):
	}
	// 目标还在时 watch 仍有效：删掉目标后信号照常来。
	if err := os.RemoveAll(target); err != nil {
		t.Fatal(err)
	}
	select {
	case <-notify:
	case <-time.After(5 * time.Second):
		t.Fatal("忽略无关事件后，目标被删仍应触发信号")
	}
}

func TestUninstallWatchMissingParentDir(t *testing.T) {
	notify := make(chan struct{}, 1)
	if _, err := newUninstallWatcher(filepath.Join(t.TempDir(), "no-such-dir"), notify); err == nil {
		t.Fatal("父目录不存在时建 watch 应该报错，调用方据此记 warning 继续跑")
	}
}

func TestIsDirGone(t *testing.T) {
	dir := t.TempDir()
	if isDirGone(dir) {
		t.Fatal("存在的目录不应该判为已消失")
	}
	missing := filepath.Join(dir, "no-such")
	if !isDirGone(missing) {
		t.Fatal("不存在的目录应该判为已消失")
	}
	if err := os.Mkdir(missing, 0o755); err != nil {
		t.Fatal(err)
	}
	if isDirGone(missing) {
		t.Fatal("新建的目录不应该判为已消失")
	}
}
