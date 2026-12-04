package main

// 1.0.152：日志目录“日志”→“运行日志”，边车文件由 Root 直放
// → <Root>/运行状态/，守护进程启动时迁移一次。

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// 分类布局的日志路径一律落在 <存储目录>/运行日志/ 下。
func TestLogDirName152(t *testing.T) {
	p := Paths{Root: t.TempDir()}
	storage := filepath.Join(t.TempDir(), "store")
	c := Config{StorageDir: storage, StorageLayout: categorizedLayout}
	if got := effectiveLogRoot(p, c); got != filepath.Join(storage, "运行日志") {
		t.Fatalf("日志根目录应为 运行日志，得到 %q", got)
	}
	if got := managerLogDir(p, c); got != filepath.Join(storage, "运行日志", "管理器") {
		t.Fatalf("管理器日志目录不对，得到 %q", got)
	}
	s := Service{ID: "svc", Kind: "program"}
	if got := serviceLogPath(p, c, s); got != filepath.Join(storage, "运行日志", "服务", "svc.log") {
		t.Fatalf("服务日志路径不对，得到 %q", got)
	}
	if got := taskLogPath(p, c, "job"); got != filepath.Join(storage, "运行日志", "任务", "job.log") {
		t.Fatalf("任务日志路径不对，得到 %q", got)
	}
	if got := prepareLogRoot(p, c); got != nil {
		t.Fatalf("prepareLogRoot: %v", got)
	}
	for _, dir := range []string{
		filepath.Join(storage, "运行日志", "服务"),
		filepath.Join(storage, "运行日志", "任务"),
		filepath.Join(storage, "运行日志", "管理器"),
	} {
		if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
			t.Fatalf("应建出日志目录 %s: %v", dir, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(storage, "日志")); !os.IsNotExist(err) {
		t.Fatalf("不应再建出旧日志目录 日志/")
	}
}

// 边车文件路径一律落在 <Root>/运行状态/ 下。
func TestSidecarsUnderRuntimeDir152(t *testing.T) {
	root := "/data/local/tmp/Ayu-go-app"
	uid := 0
	for name, got := range map[string]string{
		"选择文件":     selectionFilePath(root, uid),
		"定位备份":     storageBackupFilePath(root, uid),
		"自定义标记":    customStorageMarkerPath(root, uid),
		"通知 token": notifyTokenPathFor(root),
	} {
		if got != filepath.Join(root, "运行状态", filepath.Base(got)) {
			t.Errorf("%s 不在 Root/运行状态/ 里: %q", name, got)
		}
	}
	if got := sidecarDir(root); got != filepath.Join(root, "运行状态") {
		t.Fatalf("边车目录不对，得到 %q", got)
	}
}

// writeOldLayout152 在 root 下搭一份 1.0.151 版旧布局：旧日志目录
// （服务/任务/管理器各一份日志）+ Root 下直放的边车文件。
func writeOldLayout152(t *testing.T, root string) {
	t.Helper()
	uid := os.Geteuid()
	writeFile(t, filepath.Join(root, "日志", "服务", "proxy.log"), "OLD_SERVICE\n")
	writeFile(t, filepath.Join(root, "日志", "任务", "job.log"), "OLD_TASK\n")
	writeFile(t, filepath.Join(root, "日志", "管理器", "daemon.log"), "OLD_MANAGER\n")
	writeFile(t, filepath.Join(root, "日志", "管理器", "boot.log"), "OLD_BOOT\n")
	writeFile(t, legacySelectionFilePath(root, uid), `{"root":`+strconv.Quote(root)+`}`)
	writeFile(t, legacyStorageBackupFilePath(root, uid), `{"storage_dir":`+strconv.Quote(root)+`,"root":`+strconv.Quote(root)+`}`)
	writeFile(t, legacyCustomStorageMarkerPath(root, uid), `{"root":`+strconv.Quote(root)+`,"storage_dir":`+strconv.Quote(filepath.Join(filepath.Dir(root), "custom-storage"))+`}`)
	writeFile(t, filepath.Join(root, "Ayu-go.notify-token"), "0123456789abcdef0123456789abcdef")
	writeFile(t, filepath.Join(root, "Ayu-go.notify-token.lock"), "")
	if err := os.MkdirAll(filepath.Join(filepath.Dir(root), "custom-storage"), 0o755); err != nil {
		t.Fatal(err)
	}
}

// 旧日志目录整个改名搬进运行日志/，内容原样保留，旧目录消失。
func TestMigrateLayout152OldLogsMoved(t *testing.T) {
	root := t.TempDir()
	overrideDefaultRoot(t, t.TempDir())
	writeOldLayout152(t, root)
	migrateLayout152(Paths{Root: root})
	for _, p := range []string{
		filepath.Join(root, "运行日志", "服务", "proxy.log"),
		filepath.Join(root, "运行日志", "任务", "job.log"),
		filepath.Join(root, "运行日志", "管理器", "daemon.log"),
		filepath.Join(root, "运行日志", "管理器", "boot.log"),
	} {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("迁移后应有 %s: %v", p, err)
		}
		if !strings.HasPrefix(string(b), "OLD_") {
			t.Fatalf("迁移后 %s 内容不对: %q", p, b)
		}
	}
	if _, err := os.Lstat(filepath.Join(root, "日志")); !os.IsNotExist(err) {
		t.Fatalf("旧日志目录应已消失 (err=%v)", err)
	}
}

// Root 下直放的边车文件搬进运行状态/，内容原样保留，Root 下不再直放。
func TestMigrateLayout152LooseSidecarsMoved(t *testing.T) {
	root := t.TempDir()
	overrideDefaultRoot(t, t.TempDir())
	writeOldLayout152(t, root)
	migrateLayout152(Paths{Root: root})
	uid := os.Geteuid()
	for _, p := range []string{
		selectionFilePath(root, uid),
		storageBackupFilePath(root, uid),
		customStorageMarkerPath(root, uid),
		notifyTokenPathFor(root),
		notifyTokenPathFor(root) + ".lock",
	} {
		if _, err := os.Lstat(p); err != nil {
			t.Fatalf("迁移后应有边车文件 %s: %v", p, err)
		}
	}
	if got, err := readSelection(selectionFilePath(root, uid)); err != nil || got != canonicalRoot(root) {
		t.Fatalf("迁移后选择文件应仍记 Root，得到 %q (%v)", got, err)
	}
	if tok, err := loadOrCreateNotifyTokenAt(notifyTokenPathFor(root)); err != nil || tok != "0123456789abcdef0123456789abcdef" {
		t.Fatalf("迁移后通知 token 应原样保留，得到 %q (%v)", tok, err)
	}
	for _, name := range []string{
		"Ayu-go.last-dir." + strconv.Itoa(uid) + ".json",
		"Ayu-go.notify-token",
		"Ayu-go.notify-token.lock",
	} {
		if _, err := os.Lstat(filepath.Join(root, name)); !os.IsNotExist(err) {
			t.Fatalf("Root 下不应再直放 %s", name)
		}
	}
}

// 迁移幂等：跑两次，第二遍是空操作，文件完好，不产生 .old。
func TestMigrateLayout152Idempotent(t *testing.T) {
	root := t.TempDir()
	overrideDefaultRoot(t, t.TempDir())
	writeOldLayout152(t, root)
	migrateLayout152(Paths{Root: root})
	migrateLayout152(Paths{Root: root})
	b, err := os.ReadFile(filepath.Join(root, "运行日志", "服务", "proxy.log"))
	if err != nil || string(b) != "OLD_SERVICE\n" {
		t.Fatalf("两次迁移后服务日志应完好，得到 %q (%v)", b, err)
	}
	// 幂等重跑不应产生任何 .old 文件。
	if err := filepath.WalkDir(filepath.Join(root, "运行日志"), func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if strings.HasSuffix(path, ".old") {
			t.Errorf("幂等重跑不应产生 .old 文件，得到 %s", path)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	ents, err := os.ReadDir(filepath.Join(root, "运行状态"))
	if err != nil {
		t.Fatal(err)
	}
	if len(ents) != 5 {
		t.Fatalf("运行状态/ 里应恰好 5 个边车文件，得到 %v", ents)
	}
}

// 旧“日志”路径是个普通文件而不是目录时不动它：绝不能把它改名成
// 一个叫“运行日志”的文件，否则以后建日志目录的 MkdirAll 会被顶掉。
func TestMigrateLayout152OldLogPathIsFile(t *testing.T) {
	root := t.TempDir()
	overrideDefaultRoot(t, t.TempDir())
	writeFile(t, filepath.Join(root, "日志"), "NOT_A_DIR\n")
	migrateLayout152(Paths{Root: root})
	if b, err := os.ReadFile(filepath.Join(root, "日志")); err != nil || string(b) != "NOT_A_DIR\n" {
		t.Fatalf("叫“日志”的普通文件不应被动，得到 %q (%v)", b, err)
	}
	if _, err := os.Lstat(filepath.Join(root, "运行日志")); !os.IsNotExist(err) {
		t.Fatalf("不应凭空造出“运行日志” (err=%v)", err)
	}
}

// 新旧日志目录都存在时：新目录缺的文件搬过去，内容冲突的旧文件
// 改名保留（.old），旧目录随后删掉。
func TestMigrateLayout152BothExist(t *testing.T) {
	root := t.TempDir()
	overrideDefaultRoot(t, t.TempDir())
	writeFile(t, filepath.Join(root, "日志", "管理器", "daemon.log"), "OLD_MANAGER\n")
	writeFile(t, filepath.Join(root, "日志", "服务", "svc.log"), "OLD_SVC\n")
	writeFile(t, filepath.Join(root, "日志", "服务", "other.log"), "ONLY_OLD\n")
	writeFile(t, filepath.Join(root, "运行日志", "管理器", "daemon.log"), "NEW_MANAGER\n")
	writeFile(t, filepath.Join(root, "运行日志", "服务", "svc.log"), "NEW_SVC\n")
	migrateLayout152(Paths{Root: root})
	if b, _ := os.ReadFile(filepath.Join(root, "运行日志", "管理器", "daemon.log")); string(b) != "NEW_MANAGER\n" {
		t.Fatalf("新 daemon.log 不应被旧内容覆盖，得到 %q", b)
	}
	if b, err := os.ReadFile(filepath.Join(root, "运行日志", "管理器", "daemon.log.old")); err != nil || string(b) != "OLD_MANAGER\n" {
		t.Fatalf("旧 daemon.log 应保留为 .old，得到 %q (%v)", b, err)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "运行日志", "服务", "svc.log")); string(b) != "NEW_SVC\n" {
		t.Fatalf("新服务日志不应被旧内容覆盖，得到 %q", b)
	}
	if b, err := os.ReadFile(filepath.Join(root, "运行日志", "服务", "svc.log.old")); err != nil || string(b) != "OLD_SVC\n" {
		t.Fatalf("旧服务日志应保留为 .old，得到 %q (%v)", b, err)
	}
	if b, err := os.ReadFile(filepath.Join(root, "运行日志", "服务", "other.log")); err != nil || string(b) != "ONLY_OLD\n" {
		t.Fatalf("旧目录独有的文件应搬过来，得到 %q (%v)", b, err)
	}
	if _, err := os.Lstat(filepath.Join(root, "日志")); !os.IsNotExist(err) {
		t.Fatalf("旧日志目录应已消失 (err=%v)", err)
	}
}

// 自定义存储目录：旧日志在存储目录下，不在 Root 下，照样迁移。
func TestMigrateLayout152CustomStorage(t *testing.T) {
	root := t.TempDir()
	store := filepath.Join(t.TempDir(), "store")
	overrideDefaultRoot(t, t.TempDir())
	p := Paths{Root: root}
	if err := writeStorageLocator(p, storageLocator{StorageDir: store, Layout: categorizedLayout}); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(store, "日志", "服务", "proxy.log"), "OLD_SERVICE\n")
	writeFile(t, filepath.Join(store, "日志", "管理器", "daemon.log"), "OLD_MANAGER\n")
	migrateLayout152(p)
	for _, p := range []string{
		filepath.Join(store, "运行日志", "服务", "proxy.log"),
		filepath.Join(store, "运行日志", "管理器", "daemon.log"),
	} {
		if _, err := os.Lstat(p); err != nil {
			t.Fatalf("存储目录下的旧日志应已迁移，缺 %s: %v", p, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(store, "日志")); !os.IsNotExist(err) {
		t.Fatalf("存储目录下的旧日志目录应已消失 (err=%v)", err)
	}
}

// 迁移前无 --dir 启动的发现流程仍要靠 1.0.151 的旧锚点找到目录。
func TestMigrateLayout152DiscoversOldAnchor(t *testing.T) {
	base := t.TempDir()
	defDir := filepath.Join(base, "default")
	root := filepath.Join(base, "root")
	for _, d := range []string{defDir, root} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	overrideDefaultRoot(t, defDir)
	writeFile(t, legacySelectionFilePath(defDir, os.Geteuid()), `{"root":`+strconv.Quote(root)+`}`)
	saved, err := discoverSelectedRoot()
	if err != nil || saved != canonicalRoot(root) {
		t.Fatalf("旧锚点应仍能找回 Root，得到 %q (%v)", saved, err)
	}
}

// 迁移前的过渡读取：定位备份与自定义标记在 Root 直放的旧路径上时
// 仍能读到（定位丢失恢复与残留判定都靠它们）。
func TestMigrateLayout152LegacyBackupAndMarkerReadable(t *testing.T) {
	root := t.TempDir()
	overrideDefaultRoot(t, t.TempDir())
	uid := os.Geteuid()
	custom := filepath.Join(t.TempDir(), "custom-storage")
	if err := os.MkdirAll(custom, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, legacyStorageBackupFilePath(root, uid), `{"storage_dir":`+strconv.Quote(custom)+`,"layout":"categorized-v1","root":`+strconv.Quote(canonicalRoot(root))+`}`)
	writeFile(t, legacyCustomStorageMarkerPath(root, uid), `{"root":`+strconv.Quote(canonicalRoot(root))+`,"storage_dir":`+strconv.Quote(custom)+`}`)
	p := Paths{Root: root}
	if bak, err := readStorageLocatorBackup(p); err != nil || bak.StorageDir != custom {
		t.Fatalf("旧路径上的定位备份应能读到：%+v (%v)", bak, err)
	}
	if m, state, err := lookupCustomStorageMarker(p); err != nil || state != markerPresent || m.StorageDir != custom {
		t.Fatalf("旧路径上的自定义标记应能读到：%+v state=%v (%v)", m, state, err)
	}
}

// （1.0.153：TestCollectUninstallSideFiles152 已删——卸载清理不再收
// 边车文件清单，collectUninstallSideFiles 随功能一起删掉；边车文件在
// 设备加密区里，卸载时系统自动删。）
