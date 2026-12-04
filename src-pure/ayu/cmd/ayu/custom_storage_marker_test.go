//go:build linux

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ayu/internal/store"
)

// 1.0.109（audit #5 A-P1-1 残留边界）：定位+备份全丢时，Root 下那份
// 旧配置只有在“从没设过自定义目录”时才能认领；设过自定义目录的，
// 它就是迁移后留下的残留，必须 fail-closed。

// hasCustomStorageMarker 是已删的生产函数（D7-G1）的测试等价物：
// 只供测试判断标记是否存在且有效——标记文件存在且内容有效（Root
// 对得上、StorageDir 非空）即为真，同时返回标记内容。标记损坏时
// 返回 false；认领决策绝不能用它，要区分“不存在”与“存在但损坏”
// 请走 lookupCustomStorageMarker（A6-P1-5）。
func hasCustomStorageMarker(p Paths) (customStorageMarker, bool) {
	m, err := readCustomStorageMarker(p)
	if err != nil {
		return customStorageMarker{}, false
	}
	if m.StorageDir == "" {
		return customStorageMarker{}, false
	}
	return m, true
}

// plantCustomStorageMarker 在配置根里种一份自定义目录标记（模拟之前
// 某次 storage set 留下的），测试结束时删掉。
func plantCustomStorageMarker(t *testing.T, p Paths, dir string) {
	t.Helper()
	if err := writeCustomStorageMarker(p, dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = removeCustomStorageMarker(p) })
}

func cleanupCustomStorageMarker(t *testing.T, p Paths) {
	t.Helper()
	t.Cleanup(func() { _ = removeCustomStorageMarker(p) })
}

// 标记本身：写、读、删一轮。
func TestCustomStorageMarkerRoundTrip(t *testing.T) {
	p := Paths{Root: t.TempDir()}
	cleanupCustomStorageMarker(t, p)
	if _, ok := hasCustomStorageMarker(p); ok {
		t.Fatal("没写过标记时不应有标记")
	}
	if err := writeCustomStorageMarker(p, "/data/local/tmp/某自定义目录"); err != nil {
		t.Fatal(err)
	}
	m, ok := hasCustomStorageMarker(p)
	if !ok || m.StorageDir != "/data/local/tmp/某自定义目录" {
		t.Fatalf("标记应读回自定义目录，得到 %+v %v", m, ok)
	}
	if err := removeCustomStorageMarker(p); err != nil {
		t.Fatal(err)
	}
	if _, ok := hasCustomStorageMarker(p); ok {
		t.Fatal("删掉标记后不应再有标记")
	}
}

// (a) 标记缺失 + 旧配置在 → 认领分支正常工作（真·老用户）。
func TestLegacyClaimWithoutMarker(t *testing.T) {
	p := Paths{Root: t.TempDir()}
	cleanupCustomStorageMarker(t, p)
	writeFile(t, filepath.Join(p.ConfDir(), "ayu.json"),
		`{"version":1,"check_sec":60,"services":[],"tasks":[]}`)
	if err := prepareStartupDirectory(p); err != nil {
		t.Fatalf("无标记时旧配置应被认领，得到 %v", err)
	}
	cfg, path, err := readConfigAtPaths(p)
	if err != nil {
		t.Fatal(err)
	}
	if path != filepath.Join(p.ConfDir(), "ayu.json") || cfg.Version != 1 {
		t.Fatalf("认领后应读到旧配置，得到 %s %+v", path, cfg)
	}
}

// (b) 标记在 + 旧配置在 + 定位/备份全丢 → fail-closed，指引 storage set。
// 1.0.110（A6-P1-1）：两种残留形态都要覆盖——分类残留（StorageDir ==
// Root，默认布局迁移后留下的标准形态）与平铺残留（StorageDir == ""）。
func TestLegacyClaimBlockedWithMarker(t *testing.T) {
	checkBlocked := func(t *testing.T, err error) {
		t.Helper()
		if err == nil {
			t.Fatal("有标记时旧配置残留应 fail-closed，不再认领")
		}
		if !strings.Contains(err.Error(), "storage set") {
			t.Fatalf("报错应指引 storage set，得到 %v", err)
		}
		if !strings.Contains(err.Error(), "残留") {
			t.Fatalf("报错应说明这是迁移残留，得到 %v", err)
		}
		if !strings.Contains(err.Error(), "/data/local/tmp/某自定义目录") {
			t.Fatalf("报错应写清标记记录的自定义目录，得到 %v", err)
		}
	}
	t.Run("categorized", func(t *testing.T) {
		p := Paths{Root: t.TempDir()}
		plantCustomStorageMarker(t, p, "/data/local/tmp/某自定义目录")
		writeFile(t, filepath.Join(p.ConfDir(), "ayu.json"),
			`{"version":1,"check_sec":60,"services":[],"tasks":[],"storage_dir":"`+p.Root+`","storage_layout":"categorized-v1"}`)
		if _, err := os.Lstat(p.StorageLocatorFile()); !os.IsNotExist(err) {
			t.Fatal("本测试要求定位文件不存在")
		}
		checkBlocked(t, prepareStartupDirectory(p))
	})
	t.Run("flat", func(t *testing.T) {
		p := Paths{Root: t.TempDir()}
		plantCustomStorageMarker(t, p, "/data/local/tmp/某自定义目录")
		writeFile(t, filepath.Join(p.Root, "ayu.json"),
			`{"version":1,"check_sec":60,"services":[],"tasks":[]}`)
		if _, err := os.Lstat(p.StorageLocatorFile()); !os.IsNotExist(err) {
			t.Fatal("本测试要求定位文件不存在")
		}
		checkBlocked(t, prepareStartupDirectory(p))
	})
	t.Run("unbound", func(t *testing.T) {
		p := Paths{Root: t.TempDir()}
		plantCustomStorageMarker(t, p, "/data/local/tmp/某自定义目录")
		writeFile(t, filepath.Join(p.ConfDir(), "ayu.json"),
			`{"version":1,"check_sec":60,"services":[],"tasks":[]}`)
		if _, err := os.Lstat(p.StorageLocatorFile()); !os.IsNotExist(err) {
			t.Fatal("本测试要求定位文件不存在")
		}
		checkBlocked(t, prepareStartupDirectory(p))
	})
}

// 1.0.110（A6-P1-5）：标记文件存在但损坏（JSON 坏了）时按 fail-closed，
// 不再当成“没有标记”放行认领；报错里要指明标记文件路径与 storage set 指引。
func TestBadMarkerFailClosed(t *testing.T) {
	p := Paths{Root: t.TempDir()}
	path, err := currentCustomStorageMarkerFile(p)
	if err != nil {
		t.Fatal(err)
	}
	// 1.0.152：标记在 运行状态/ 里，裸写前先建出父目录
	// （生产写路径经 store.WriteBytes 会自己建目录）。
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{不是 json"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(path) })
	writeFile(t, filepath.Join(p.ConfDir(), "ayu.json"),
		`{"version":1,"check_sec":60,"services":[],"tasks":[]}`)
	err = prepareStartupDirectory(p)
	if err == nil {
		t.Fatal("标记损坏时旧配置残留应 fail-closed，不再认领")
	}
	if !strings.Contains(err.Error(), path) {
		t.Fatalf("报错应指明标记文件路径，得到 %v", err)
	}
	if !strings.Contains(err.Error(), "storage set") {
		t.Fatalf("报错应指引 storage set，得到 %v", err)
	}
}

// 1.0.110（A6-P1-5 + A6-P2-14）：自愈重写损坏/陈旧的标记——
// ensureCustomStorageMarker 按定位文件里的真实自定义目录重写，
// 而不是当无标记处理（损坏）或一直留着旧目录（陈旧）。
func TestEnsureMarkerRewritesBadAndStale(t *testing.T) {
	t.Run("bad", func(t *testing.T) {
		p := Paths{Root: t.TempDir()}
		path, err := currentCustomStorageMarkerFile(p)
		if err != nil {
			t.Fatal(err)
		}
		// 1.0.152：标记在 运行状态/ 里，裸写前先建出父目录
		// （生产写路径经 store.WriteBytes 会自己建目录）。
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("{不是 json"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Remove(path) })
		custom := t.TempDir()
		ensureCustomStorageMarker(p, custom)
		m, ok := hasCustomStorageMarker(p)
		if !ok || m.StorageDir != custom {
			t.Fatalf("损坏的标记应按定位目录重写，得到 %+v %v", m, ok)
		}
	})
	t.Run("stale", func(t *testing.T) {
		p := Paths{Root: t.TempDir()}
		cleanupCustomStorageMarker(t, p)
		oldCustom := t.TempDir()
		newCustom := t.TempDir()
		if err := writeCustomStorageMarker(p, oldCustom); err != nil {
			t.Fatal(err)
		}
		ensureCustomStorageMarker(p, newCustom)
		m, ok := hasCustomStorageMarker(p)
		if !ok || m.StorageDir != newCustom {
			t.Fatalf("陈旧的标记应按新目录重写，得到 %+v %v", m, ok)
		}
	})
}

// 1.0.110（A6-P2-13）：定位缺失、靠备份恢复成功后，同样自愈补写标记。
func TestBackupRestoreSelfHealsMarker(t *testing.T) {
	p := Paths{Root: t.TempDir()}
	cleanupCustomStorageMarker(t, p)
	custom := t.TempDir()
	cfg := Config{Version: 1, CheckSec: 60, Services: []Service{}, Tasks: []Task{}, StorageDir: custom, StorageLayout: categorizedLayout}
	if err := store.WriteJSON(filepath.Join(custom, "配置", "ayu.json"), cfg); err != nil {
		t.Fatal(err)
	}
	if err := writeStorageLocatorBackup(p, storageLocator{StorageDir: custom, Layout: categorizedLayout}); err != nil {
		t.Fatal(err)
	}
	if bak, err := currentStorageBackupFile(p); err == nil {
		t.Cleanup(func() { _ = os.Remove(bak) })
	}
	if _, err := os.Lstat(p.StorageLocatorFile()); !os.IsNotExist(err) {
		t.Fatal("本测试要求定位文件不存在")
	}
	if err := prepareStartupDirectory(p); err != nil {
		t.Fatalf("备份恢复应照常启动，得到 %v", err)
	}
	m, ok := hasCustomStorageMarker(p)
	if !ok || m.StorageDir != custom {
		t.Fatalf("备份恢复后应补写自定义目录标记，得到 %+v %v", m, ok)
	}
}

// 1.0.110（A6-P1-6）：reload 不走 prepareStartupDirectory——定位+备份
// 丢失后，readConfigAtPaths（reload 的漏斗）同样要查标记，残留配置
// 不得读进来换掉运行中的配置；报错文案与启动路径一致（storage set 指引）。
func TestReloadGateBlocksResidualWithMarker(t *testing.T) {
	p := Paths{Root: t.TempDir()}
	plantCustomStorageMarker(t, p, "/data/local/tmp/某自定义目录")
	writeFile(t, filepath.Join(p.ConfDir(), "ayu.json"),
		`{"version":1,"check_sec":60,"services":[],"tasks":[]}`)
	if _, _, err := readConfigAtPaths(p); err == nil {
		t.Fatal("定位缺失且有标记时，reload 漏斗应拒绝读残留配置")
	} else if !strings.Contains(err.Error(), "storage set") {
		t.Fatalf("reload 拒绝文案应与启动路径一致（storage set 指引），得到 %v", err)
	}
}

// 1.0.110（A6-P1-6）：定位存在时（正常 reload）标记门不得多拦。
func TestReloadGateUnaffectedWithLocator(t *testing.T) {
	p := Paths{Root: t.TempDir()}
	cleanupCustomStorageMarker(t, p)
	custom := t.TempDir()
	cfg := Config{Version: 1, CheckSec: 60, Services: []Service{}, Tasks: []Task{}, StorageDir: custom, StorageLayout: categorizedLayout}
	if err := store.WriteJSON(filepath.Join(custom, "配置", "ayu.json"), cfg); err != nil {
		t.Fatal(err)
	}
	if err := store.WriteJSON(p.StorageLocatorFile(), storageLocator{StorageDir: custom, Layout: categorizedLayout}); err != nil {
		t.Fatal(err)
	}
	// 标记也在（指向同一自定义目录）：定位存在时正常 reload 不受影响。
	plantCustomStorageMarker(t, p, custom)
	if _, _, err := readConfigAtPaths(p); err != nil {
		t.Fatalf("定位存在时 reload 不应被标记门拦住，得到 %v", err)
	}
}

// (c) 正常定位路径不受影响：默认布局（定位指回 Root 本身）照常
// 启动，且不写标记。
func TestLocatorDefaultLayoutUnaffected(t *testing.T) {
	p := Paths{Root: t.TempDir()}
	cleanupCustomStorageMarker(t, p)
	root := p.Root
	cfg := Config{Version: 1, CheckSec: 60, Services: []Service{}, Tasks: []Task{}, StorageDir: root, StorageLayout: categorizedLayout}
	if err := store.WriteJSON(filepath.Join(p.ConfDir(), "ayu.json"), cfg); err != nil {
		t.Fatal(err)
	}
	if err := store.WriteJSON(p.StorageLocatorFile(), storageLocator{StorageDir: root, Layout: categorizedLayout}); err != nil {
		t.Fatal(err)
	}
	if err := prepareStartupDirectory(p); err != nil {
		t.Fatalf("默认布局定位应照常启动，得到 %v", err)
	}
	if _, ok := hasCustomStorageMarker(p); ok {
		t.Fatal("默认布局不应写自定义目录标记")
	}
}

// (c) 自愈：定位指着自定义目录、但标记缺失时，启动时补写标记。
func TestLocatorCustomDirSelfHealsMarker(t *testing.T) {
	p := Paths{Root: t.TempDir()}
	cleanupCustomStorageMarker(t, p)
	custom := t.TempDir()
	cfg := Config{Version: 1, CheckSec: 60, Services: []Service{}, Tasks: []Task{}, StorageDir: custom, StorageLayout: categorizedLayout}
	if err := store.WriteJSON(filepath.Join(custom, "配置", "ayu.json"), cfg); err != nil {
		t.Fatal(err)
	}
	if err := store.WriteJSON(p.StorageLocatorFile(), storageLocator{StorageDir: custom, Layout: categorizedLayout}); err != nil {
		t.Fatal(err)
	}
	if err := prepareStartupDirectory(p); err != nil {
		t.Fatalf("自定义目录定位应照常启动，得到 %v", err)
	}
	m, ok := hasCustomStorageMarker(p)
	if !ok || m.StorageDir != custom {
		t.Fatalf("启动后应补写自定义目录标记，得到 %+v %v", m, ok)
	}
}
