//go:build linux

package main

import (
	"os"
	"path/filepath"
	"testing"

	"ayu/internal/store"
)

func TestCategorizedFlatUpgradePreservesFilesAndState(t *testing.T) {
	root := t.TempDir()
	p := Paths{Root: root}
	s := Service{ID: "proxy", Name: "Proxy", Kind: "program", Exe: "/bin/sh", Dir: root, Log: true}
	cfg := defaultConfig(p)
	cfg.StorageDir = root
	cfg.Services = []Service{s}
	// 1.0.191：loadState 按配置过滤 tstate，已删任务状态不再保留；
	// job 任务要在配置里，它的运行状态才应被保留。
	cfg.Tasks = []Task{{ID: "job", Name: "Job", Trigger: "daily@08:30", Cmd: "true", Enabled: true}}
	if err := store.WriteJSON(filepath.Join(root, "ayu.json"), cfg); err != nil {
		t.Fatal(err)
	}
	if err := store.WriteJSON(filepath.Join(root, "storage.json"), storageLocator{StorageDir: root}); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(root, "service-proxy.log"), "OLD_SERVICE")
	writeFile(t, filepath.Join(root, "daemon.log"), "OLD_MANAGER")
	st := stateFile{Procs: map[string]procInfo{}, Tasks: map[string]TaskState{"job": {LastUnix: 12345, RC: 0, LogPath: filepath.Join(root, "task-job.log")}}}
	if err := store.WriteJSON(p.StateFile(), st); err != nil {
		t.Fatal(err)
	}
	d, err := newDaemon(p)
	if err != nil {
		t.Fatal(err)
	}
	defer d.closeManagerLog()
	logsRPC(t, d, "storage.set", root)
	if d.snapshot().StorageLayout != categorizedLayout {
		t.Fatal(d.snapshot())
	}
	logsContain(t, filepath.Join(root, "运行日志", "服务", "proxy.log"), "OLD_SERVICE")
	logsContain(t, filepath.Join(root, "运行日志", "管理器", "daemon.log"), "OLD_MANAGER")
	for _, old := range []string{"ayu.json", "storage.json", "service-proxy.log", "daemon.log"} {
		if _, e := os.Stat(filepath.Join(root, old)); e != nil {
			t.Fatal(e)
		}
	}
	d.saveState()
	next, err := newDaemon(p)
	if err != nil {
		t.Fatal(err)
	}
	defer next.closeManagerLog()
	if next.report().ConfigPath != filepath.Join(root, "配置", "ayu.json") || next.report().RuntimeDir != filepath.Join(root, "运行状态") {
		t.Fatal(next.report())
	}
	if next.tstate["job"].LastUnix != 12345 {
		t.Fatal(next.tstate)
	}
}

func TestCategorizedMigrationMovesStateFileAndStandaloneDiscovery(t *testing.T) {
	d := logsTestDaemon(t)
	d.mu.Lock()
	d.tstate["recent"] = TaskState{LastUnix: 777, RC: 0, LogPath: "/existing/actual.log"}
	d.mu.Unlock()
	d.saveState()
	target := t.TempDir()
	logsRPC(t, d, "storage.set", target)
	if got := d.paths.StateFile(); got != filepath.Join(target, "运行状态", "state.json") {
		t.Fatal(got)
	}
	var st stateFile
	if err := store.ReadJSON(d.paths.StateFile(), &st); err != nil || st.Tasks["recent"].LastUnix != 777 {
		t.Fatal(st, err)
	}
	if err := prepareStartupDirectory(Paths{Root: target}); err != nil {
		t.Fatal(err)
	}
	c, path, err := readConfigAtPaths(Paths{Root: target})
	if err != nil || path != filepath.Join(target, "配置", "ayu.json") || c.StorageLayout != categorizedLayout {
		t.Fatal(path, c, err)
	}
}
