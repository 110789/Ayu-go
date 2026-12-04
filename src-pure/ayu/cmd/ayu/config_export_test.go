//go:build linux

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 1.0.156 测试：配置导出（config.export）与旧备份的移除。
// 导出返回守护进程内存里正在跑的那份配置，不是读文件；
// 已移除的 config.backup / config.backups / config.restore /
// config.backup.del 应报未知命令；启动时旧 <Root>/备份 目录应被删掉。

// TestConfigExportReturnsLiveConfig：导出应返回当前内存配置，
// 改了监督间隔再导出，值跟着变（证明是 live 快照，不是读文件）。
func TestConfigExportReturnsLiveConfig(t *testing.T) {
	d := newTestDaemon(t)
	t.Cleanup(d.closeManagerLog)
	if r := d.dispatch(Request{Cmd: "sched.check", Args: []string{"300"}}); !r.OK {
		t.Fatalf("改监督间隔失败: %s", r.Msg)
	}
	exported := exportConfig(t, d)
	if exported.CheckSec != 300 {
		t.Fatalf("导出应返回当前监督间隔 300，得到 %d", exported.CheckSec)
	}
	if r := d.dispatch(Request{Cmd: "sched.check", Args: []string{"120"}}); !r.OK {
		t.Fatalf("二次改监督间隔失败: %s", r.Msg)
	}
	exported = exportConfig(t, d)
	if exported.CheckSec != 120 {
		t.Fatalf("改完再导出应返回 120，得到 %d", exported.CheckSec)
	}
}

// TestConfigExportIsValidConfig：导出的 JSON 应是合法配置，
// 能原样再导入（导出与导入同格式）。
func TestConfigExportIsValidConfig(t *testing.T) {
	d := newTestDaemon(t)
	t.Cleanup(d.closeManagerLog)
	r := d.dispatch(Request{Cmd: "config.export"})
	if !r.OK {
		t.Fatalf("导出失败: %s", r.Msg)
	}
	var c Config
	if err := json.Unmarshal(r.Data, &c); err != nil {
		t.Fatalf("导出的应是合法配置 JSON: %v", err)
	}
	if c.Version != 1 {
		t.Fatalf("导出的配置 version 应为 1，得到 %d", c.Version)
	}
	if c.Services == nil || c.Tasks == nil {
		t.Fatal("导出的配置 services/tasks 不应为 null")
	}
}

// TestRemovedBackupIPCsAreUnknown：已移除的备份 IPC 应报未知命令，
// 不再静默成功或当成别的命令。
func TestRemovedBackupIPCsAreUnknown(t *testing.T) {
	d := newTestDaemon(t)
	t.Cleanup(d.closeManagerLog)
	for _, cmd := range []string{"config.backup", "config.backups", "config.restore", "config.backup.del"} {
		r := d.dispatch(Request{Cmd: cmd, Args: []string{"ayu-20261204-120000.json"}})
		if r.OK {
			t.Fatalf("已移除的 %s 不应再成功", cmd)
		}
		if !strings.HasPrefix(r.Msg, "未知命令: ") {
			t.Fatalf("%s 应报未知命令，得到 %q", cmd, r.Msg)
		}
	}
}

// TestRemoveLegacyConfigBackups：只删 Root 下确切的“备份”目录，
// 旁边的其他文件不动；目录不存在或已删过时不报错；
// “备份”是个普通文件（不是目录）时不动它。
func TestRemoveLegacyConfigBackups(t *testing.T) {
	root := t.TempDir()
	backupDir := filepath.Join(root, "备份")
	keep := filepath.Join(root, "配置", "ayu.json")
	if err := os.MkdirAll(backupDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(backupDir, "ayu-20261204-120000.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(keep), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keep, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	removeLegacyConfigBackups(Paths{Root: root})
	if _, err := os.Lstat(backupDir); !os.IsNotExist(err) {
		t.Fatalf("旧备份目录 %s 应被删掉", backupDir)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("旁边的配置文件不应被动: %v", err)
	}
	// 幂等：再跑一次不报错，配置还在。
	removeLegacyConfigBackups(Paths{Root: root})
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("二次清理后配置文件应还在: %v", err)
	}
	// “备份”是普通文件时不动它。
	fileAsDir := filepath.Join(t.TempDir(), "备份")
	if err := os.WriteFile(fileAsDir, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	removeLegacyConfigBackups(Paths{Root: filepath.Dir(fileAsDir)})
	if _, err := os.Stat(fileAsDir); err != nil {
		t.Fatalf("叫“备份”的普通文件不应被删: %v", err)
	}
}

func exportConfig(t *testing.T, d *Daemon) Config {
	t.Helper()
	r := d.dispatch(Request{Cmd: "config.export"})
	if !r.OK {
		t.Fatalf("导出失败: %s", r.Msg)
	}
	var c Config
	if err := json.Unmarshal(r.Data, &c); err != nil {
		t.Fatalf("导出结果解析失败: %v", err)
	}
	return c
}
