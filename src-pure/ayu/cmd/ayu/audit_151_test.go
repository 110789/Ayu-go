package main

// 1.0.151：边车文件（选择文件、定位备份、自定义标记、通知 token）
// 全部搬进所管的 Root/主文件夹，二进制旁边不再留散文件。
// 1.0.152：边车文件再由 Root 直放搬进 Root/运行状态/，与 state.json
// 同目录；Root 下不再直放边车文件。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// overrideDefaultRoot 把默认 Root 锚点覆盖到临时目录，测完恢复。
func overrideDefaultRoot(t *testing.T, dir string) {
	t.Helper()
	old := defaultRoot
	defaultRoot = dir
	t.Cleanup(func() { defaultRoot = old })
}

// 所有边车路径函数都应返回 Root/运行状态/ 里的路径。
func TestSidecarPathsAreInsideRoot(t *testing.T) {
	root := "/data/local/tmp/Ayu-go-app"
	uid := 0
	for name, got := range map[string]string{
		"选择文件":     selectionFilePath(root, uid),
		"定位备份":     storageBackupFilePath(root, uid),
		"自定义标记":    customStorageMarkerPath(root, uid),
		"通知 token": notifyTokenPathFor(root),
	} {
		if !strings.HasPrefix(got, root+"/运行状态/") {
			t.Errorf("%s 不在 Root/运行状态/ 里: %q", name, got)
		}
	}
}

// rememberDirectory 只写 Root 里（所管 Root + 默认 Root 锚点），
// 二进制旁边一个文件也不留；discoverSelectedRoot 靠锚点找回来。
func TestRememberDirectoryWritesOnlyInsideRoots(t *testing.T) {
	base := t.TempDir()
	exeDir := filepath.Join(base, "priv")
	root := filepath.Join(base, "root")
	defaultDir := filepath.Join(base, "default")
	for _, d := range []string{exeDir, root, defaultDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	overrideDefaultRoot(t, defaultDir)
	if err := rememberDirectory(Paths{Root: root}); err != nil {
		t.Fatalf("rememberDirectory: %v", err)
	}
	uid := os.Geteuid()
	// 所管 Root 里有选择文件，默认 Root 里有锚点。
	for _, p := range []string{selectionFilePath(root, uid), selectionFilePath(defaultDir, uid)} {
		if _, err := os.ReadFile(p); err != nil {
			t.Errorf("应有选择文件 %s: %v", p, err)
		} else if got, err := readSelection(p); err != nil || got != canonicalRoot(root) {
			t.Errorf("选择文件 %s 应记 %q，得到 %q (%v)", p, canonicalRoot(root), got, err)
		}
	}
	// 二进制旁边一个文件也不留。
	ents, err := os.ReadDir(exeDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(ents) != 0 {
		t.Fatalf("二进制旁边不应留文件，得到 %v", ents)
	}
	// discoverSelectedRoot 靠锚点找回 Root。
	if saved, err := discoverSelectedRoot(); err != nil || saved != canonicalRoot(root) {
		t.Fatalf("discoverSelectedRoot 应找回 %q，得到 %q (%v)", canonicalRoot(root), saved, err)
	}
}

// 所管 Root 就是默认 Root 时，只写一份，不重复。
func TestRememberDirectoryDefaultRootWritesOnce(t *testing.T) {
	root := t.TempDir()
	overrideDefaultRoot(t, root)
	if err := rememberDirectory(Paths{Root: root}); err != nil {
		t.Fatalf("rememberDirectory: %v", err)
	}
	ents, err := os.ReadDir(filepath.Join(root, "运行状态"))
	if err != nil {
		t.Fatal(err)
	}
	sel := 0
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), "Ayu-go.last-dir.") {
			sel++
		}
	}
	if sel != 1 {
		t.Fatalf("默认 Root/运行状态/ 里应恰好一份选择文件，得到 %d 个：%v", sel, ents)
	}
	// Root 下不直放选择文件。
	if loose, err := os.ReadDir(root); err == nil {
		for _, e := range loose {
			if strings.HasPrefix(e.Name(), "Ayu-go.last-dir.") {
				t.Fatalf("Root 下不应直放选择文件，得到 %v", loose)
			}
		}
	}
}

// 定位备份、自定义标记、通知 token 都落在 Root/运行状态/ 里，读回一致。
func TestSidecarFilesLiveInRuntimeDir(t *testing.T) {
	root := t.TempDir()
	p := Paths{Root: root}
	if err := writeStorageLocatorBackup(p, storageLocator{StorageDir: "/data/local/tmp/某目录"}); err != nil {
		t.Fatal(err)
	}
	if err := writeCustomStorageMarker(p, "/data/local/tmp/某自定义目录"); err != nil {
		t.Fatal(err)
	}
	tok, err := loadOrCreateNotifyTokenAt(notifyTokenPathFor(root))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := readStorageLocatorBackup(p); err != nil || got.StorageDir != "/data/local/tmp/某目录" {
		t.Fatalf("定位备份读回不对：%+v (%v)", got, err)
	}
	if m, err := readCustomStorageMarker(p); err != nil || m.StorageDir != "/data/local/tmp/某自定义目录" {
		t.Fatalf("自定义标记读回不对：%+v (%v)", m, err)
	}
	if tok2, err := loadOrCreateNotifyTokenAt(notifyTokenPathFor(root)); err != nil || tok2 != tok {
		t.Fatalf("通知 token 应稳定：%q vs %q (%v)", tok, tok2, err)
	}
	// 运行状态/ 里应只有这几份边车文件（定位备份、自定义标记、通知 token
	// 及其锁），没有别的东西；Root 下不直放边车文件。
	ents, err := os.ReadDir(filepath.Join(root, "运行状态"))
	if err != nil {
		t.Fatal(err)
	}
	if len(ents) != 4 {
		t.Fatalf("运行状态/ 里应恰好 4 个边车文件，得到 %v", ents)
	}
	if loose, err := os.ReadDir(root); err != nil {
		t.Fatal(err)
	} else if len(loose) != 1 || loose[0].Name() != "运行状态" {
		t.Fatalf("Root 下应只有运行状态/ 一个目录，得到 %v", loose)
	}
}

// removeLegacySideFiles 删掉二进制旁的 1.0.151 之前遗留文件，
// Root/运行状态/ 里的新版文件不动。当前二进制就是测试二进制本身，
// 遗留文件写在它旁边（测完兜底清理）；开机二进制用变量覆盖。
func TestRemoveLegacySideFiles(t *testing.T) {
	base := t.TempDir()
	bootDir := filepath.Join(base, "tmp")
	root := filepath.Join(base, "root")
	for _, d := range []string{bootDir, root} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bootBin := filepath.Join(bootDir, "Ayu-go")
	oldBoot := legacyBootBinaryPath
	legacyBootBinaryPath = bootBin
	t.Cleanup(func() { legacyBootBinaryPath = oldBoot })
	uid := os.Geteuid()
	legacy := []string{}
	for _, bin := range []string{exe, bootBin} {
		for _, suffix := range legacySideSuffixes(uid, root) {
			f := bin + suffix
			if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			legacy = append(legacy, f)
		}
	}
	t.Cleanup(func() {
		for _, f := range legacy {
			_ = os.Remove(f)
		}
	})
	keep := selectionFilePath(root, uid)
	// 1.0.152：选择文件在 运行状态/ 里，裸写前先建出父目录
	// （生产写路径经 store.WriteBytes 会自己建目录）。
	if err := os.MkdirAll(filepath.Dir(keep), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keep, []byte(`{"root":"`+root+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	removeLegacySideFiles(Paths{Root: root})
	for _, f := range legacy {
		if _, err := os.Stat(f); !os.IsNotExist(err) {
			t.Errorf("遗留文件应被删掉：%s", f)
		}
	}
	if _, err := os.Stat(keep); err != nil {
		t.Errorf("Root/运行状态/ 里的新版文件不应被删：%v", err)
	}
}

// （1.0.153：TestUninstallSideFilesAreInsideRoot 已删——卸载清理不再
// 收边车文件清单，collectUninstallSideFiles 随功能一起删掉；边车文件
// 在设备加密区里，卸载时系统自动删。）
