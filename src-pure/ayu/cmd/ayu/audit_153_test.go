//go:build linux

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// 1.0.153 测试：默认 Root 与二进制搬进 App 设备加密区（DE 存储）、
// DE 迁移、导入配置（含老配置归一化）、简化后的卸载清理。
// 全部用临时目录模拟，不碰真机路径；包级路径变量在这里覆盖、用完恢复。

// 默认 Root 在 DE 存储里（与 Java DaemonManager.FIXED_ROOT 同值），
// 不再是 /data/local/tmp/Ayu-go-app。
func TestDEDefaultRoot(t *testing.T) {
	if defaultRoot != "/data/user_de/0/com.ayugo.manager/Ayu-go-app" {
		t.Fatalf("默认管理目录应在 DE 存储里，得到 %q", defaultRoot)
	}
	if strings.HasPrefix(defaultRoot, "/data/local/tmp") {
		t.Fatalf("默认管理目录不应再在 /tmp 里：%q", defaultRoot)
	}
}

// 默认 Root 下的配置/日志/运行状态路径都在 DE 存储里。
func TestDEPathsUnderDefaultRoot(t *testing.T) {
	p := Paths{Root: defaultRoot}
	for _, dir := range []string{p.ConfDir(), p.RunDir(), p.BootLogDir(), p.TaskLogDir(), p.ProgLogDir()} {
		if !strings.HasPrefix(dir, defaultRoot+"/") {
			t.Errorf("路径 %q 应在默认 Root %q 下", dir, defaultRoot)
		}
	}
	if got := p.ConfigFile(); got != filepath.Join(defaultRoot, "配置", "ayu.json") {
		t.Errorf("配置文件应在 %q，得到 %q", filepath.Join(defaultRoot, "配置", "ayu.json"), got)
	}
}

// overrideDERoots 把默认 Root / 旧 Root / 旧二进制 / 开机脚本
// 指到临时目录（迁移测试用），用完恢复。
func overrideDERoots(t *testing.T, de, legacy, legacyBin, bootScript string) {
	t.Helper()
	oldDE, oldLegacy, oldBin, oldScript := defaultRoot, legacyDefaultRoot, legacyBootBinaryPath, uninstallBootScriptPath
	defaultRoot, legacyDefaultRoot, legacyBootBinaryPath, uninstallBootScriptPath = de, legacy, legacyBin, bootScript
	t.Cleanup(func() {
		defaultRoot, legacyDefaultRoot, legacyBootBinaryPath, uninstallBootScriptPath = oldDE, oldLegacy, oldBin, oldScript
	})
}

// seedLegacyRoot 在旧 Root 里放一份“真实”的旧数据：配置、边车文件、
// 日志，返回它们的路径（迁移后应原样出现在 DE Root 里）。
// 注意：1.0.156 起旧 <Root>/备份 目录由启动清理删掉，不再是迁移
// 要保留的东西，这里不再放备份文件。
func seedLegacyRoot(t *testing.T, legacy string) []string {
	t.Helper()
	uid := os.Geteuid()
	files := []string{
		filepath.Join(legacy, "配置", "ayu.json"),
		filepath.Join(legacy, "运行状态", "Ayu-go.last-dir."+strconv.Itoa(uid)+".json"),
		filepath.Join(legacy, "运行状态", "Ayu-go.notify-token"),
		filepath.Join(legacy, "运行日志", "管理器", "daemon.log"),
	}
	for _, f := range files {
		writeFile(t, f, "内容:"+filepath.Base(f))
	}
	return files
}

// DE 迁移：旧 Root 整个搬到 DE Root，配置/边车/日志原样保留，
// 旧 Root 消失，所管 Root 改成 DE。
func TestMigrateDE153MovesLegacyRoot(t *testing.T) {
	base := t.TempDir()
	de := filepath.Join(base, "de", "Ayu-go-app")
	legacy := filepath.Join(base, "tmp", "Ayu-go-app")
	legacyBin := filepath.Join(base, "tmp", "Ayu-go")
	bootScript := filepath.Join(base, "ayu-go.sh")
	overrideDERoots(t, de, legacy, legacyBin, bootScript)
	seeded := seedLegacyRoot(t, legacy)
	writeFile(t, legacyBin, "fake-old-binary")
	// 开机脚本不存在（没开自启），旧二进制应被删掉。
	p := Paths{Root: legacy}
	migrateDE153(&p)
	if p.Root != de {
		t.Fatalf("迁移后所管 Root 应为 DE Root %q，得到 %q", de, p.Root)
	}
	for _, f := range seeded {
		rel, _ := filepath.Rel(legacy, f)
		dst := filepath.Join(de, rel)
		data, err := os.ReadFile(dst)
		if err != nil {
			t.Errorf("迁移后 %q 应在 DE Root 里：%v", dst, err)
			continue
		}
		if string(data) != "内容:"+filepath.Base(f) {
			t.Errorf("迁移后 %q 内容应原样保留，得到 %q", dst, string(data))
		}
	}
	if _, err := os.Lstat(legacy); !os.IsNotExist(err) {
		t.Errorf("迁移后旧 Root %q 应消失：%v", legacy, err)
	}
	if _, err := os.Lstat(legacyBin); !os.IsNotExist(err) {
		t.Errorf("迁移后旧 /tmp 二进制 %q 应被删掉", legacyBin)
	}
}

// DE 迁移：开机脚本还指着旧二进制时，旧二进制先留着（脚本还要用它），
// 等 App 重写脚本后再删。
func TestMigrateDE153KeepsLegacyBinaryWhileScriptUsesIt(t *testing.T) {
	base := t.TempDir()
	de := filepath.Join(base, "de", "Ayu-go-app")
	legacy := filepath.Join(base, "tmp", "Ayu-go-app")
	legacyBin := filepath.Join(base, "tmp", "Ayu-go")
	bootScript := filepath.Join(base, "ayu-go.sh")
	overrideDERoots(t, de, legacy, legacyBin, bootScript)
	seedLegacyRoot(t, legacy)
	writeFile(t, legacyBin, "fake-old-binary")
	writeFile(t, bootScript, "#!/system/bin/sh\nBIN='"+legacyBin+"'\n\"$BIN\" --dir '"+legacy+"' daemon\n")
	p := Paths{Root: legacy}
	migrateDE153(&p)
	if p.Root != de {
		t.Fatalf("迁移后所管 Root 应为 DE Root %q，得到 %q", de, p.Root)
	}
	if _, err := os.Lstat(legacyBin); err != nil {
		t.Errorf("开机脚本还指着旧二进制时它应先留着：%v", err)
	}
	// 脚本改成指 DE 二进制后，再跑一次迁移（幂等重跑），旧二进制应被删掉。
	writeFile(t, bootScript, "#!/system/bin/sh\nBIN='/data/user_de/0/com.ayugo.manager/files/Ayu-go'\n")
	// 旧 Root 已搬走，这次 p.Root 是 DE；直接调 removeLegacyTmpFiles
	// 验证“脚本不指旧二进制时删二进制”这一步。
	if bootScriptUsesLegacyBinary() {
		t.Fatal("脚本已改成 DE 二进制，不应再被判定为指着旧二进制")
	}
	removeLegacyTmpFiles()
	if _, err := os.Lstat(legacyBin); !os.IsNotExist(err) {
		t.Errorf("脚本不再指旧二进制后它应被删掉")
	}
}

// DE 迁移幂等：跑两次，第二遍是空操作，DE Root 里的内容不动。
func TestMigrateDE153Idempotent(t *testing.T) {
	base := t.TempDir()
	de := filepath.Join(base, "de", "Ayu-go-app")
	legacy := filepath.Join(base, "tmp", "Ayu-go-app")
	legacyBin := filepath.Join(base, "tmp", "Ayu-go")
	bootScript := filepath.Join(base, "ayu-go.sh")
	overrideDERoots(t, de, legacy, legacyBin, bootScript)
	seedLegacyRoot(t, legacy)
	p := Paths{Root: legacy}
	migrateDE153(&p)
	if p.Root != de {
		t.Fatalf("第一次迁移后 Root 应为 DE，得到 %q", p.Root)
	}
	cfgPath := filepath.Join(de, "配置", "ayu.json")
	before, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	migrateDE153(&p)
	if p.Root != de {
		t.Fatalf("第二次迁移后 Root 应仍为 DE，得到 %q", p.Root)
	}
	after, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Error("第二次迁移不应改动 DE Root 里的配置")
	}
}

// DE 迁移：DE Root 已有配置时直接改用它，不再搬旧 Root
// （旧 Root 是升级前残留的 stale 目录，别覆盖 DE 里的新配置）。
func TestMigrateDE153AlreadyMigrated(t *testing.T) {
	base := t.TempDir()
	de := filepath.Join(base, "de", "Ayu-go-app")
	legacy := filepath.Join(base, "tmp", "Ayu-go-app")
	legacyBin := filepath.Join(base, "tmp", "Ayu-go")
	bootScript := filepath.Join(base, "ayu-go.sh")
	overrideDERoots(t, de, legacy, legacyBin, bootScript)
	writeFile(t, filepath.Join(de, "配置", "ayu.json"), "新的配置")
	writeFile(t, filepath.Join(legacy, "配置", "ayu.json"), "旧的配置")
	p := Paths{Root: legacy}
	migrateDE153(&p)
	if p.Root != de {
		t.Fatalf("DE 已有配置时应改用 DE Root，得到 %q", p.Root)
	}
	data, err := os.ReadFile(filepath.Join(de, "配置", "ayu.json"))
	if err != nil || string(data) != "新的配置" {
		t.Errorf("DE 里的新配置不应被旧配置覆盖，得到 %q (%v)", string(data), err)
	}
	if _, err := os.Lstat(filepath.Join(legacy, "配置", "ayu.json")); err != nil {
		t.Errorf("DE 已有配置时旧 Root 应原样保留（不删用户数据）：%v", err)
	}
}

// DE 迁移：自定义目录不动（用户的明确选择，只改默认）。
func TestMigrateDE153CustomRootUntouched(t *testing.T) {
	base := t.TempDir()
	de := filepath.Join(base, "de", "Ayu-go-app")
	legacy := filepath.Join(base, "tmp", "Ayu-go-app")
	legacyBin := filepath.Join(base, "tmp", "Ayu-go")
	bootScript := filepath.Join(base, "ayu-go.sh")
	overrideDERoots(t, de, legacy, legacyBin, bootScript)
	custom := filepath.Join(base, "custom")
	writeFile(t, filepath.Join(custom, "配置", "ayu.json"), "自定义配置")
	writeFile(t, filepath.Join(legacy, "配置", "ayu.json"), "旧的配置")
	p := Paths{Root: custom}
	migrateDE153(&p)
	if p.Root != custom {
		t.Fatalf("自定义目录不应被迁移，得到 %q", p.Root)
	}
	if _, err := os.Lstat(filepath.Join(custom, "配置", "ayu.json")); err != nil {
		t.Errorf("自定义目录里的配置应还在：%v", err)
	}
	if _, err := os.Lstat(filepath.Join(legacy, "配置", "ayu.json")); err != nil {
		t.Errorf("自定义目录时旧 Root 不应被动：%v", err)
	}
}

// DE 迁移：旧 Root 与 DE Root 都没有配置时不动（全新安装，
// 守护进程会在 DE Root 建新配置）。
func TestMigrateDE153FreshInstallUntouched(t *testing.T) {
	base := t.TempDir()
	de := filepath.Join(base, "de", "Ayu-go-app")
	legacy := filepath.Join(base, "tmp", "Ayu-go-app")
	legacyBin := filepath.Join(base, "tmp", "Ayu-go")
	bootScript := filepath.Join(base, "ayu-go.sh")
	overrideDERoots(t, de, legacy, legacyBin, bootScript)
	p := Paths{Root: de}
	migrateDE153(&p)
	if p.Root != de {
		t.Fatalf("全新安装时 Root 应仍为 DE，得到 %q", p.Root)
	}
}

// newTestDaemonWithLocator 建一个带存储定位文件的测试守护进程
// （生产里的守护进程永远是 prepareStartupDirectory 建好定位后
// 才 newDaemon 的；newTestDaemon 跳过这一步，定位文件不存在，
// 导入归一化走的是另一条分支）。定位指回 Root，布局 categorized-v1。
func newTestDaemonWithLocator(t *testing.T) *Daemon {
	t.Helper()
	root := t.TempDir()
	p := Paths{Root: filepath.Join(root, "Ayu日志")}
	if err := prepareStartupDirectory(p); err != nil {
		t.Fatal(err)
	}
	d, err := newDaemon(p)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// 导入配置：合法配置导入成功，服务与任务都换成导入的。
func TestConfigImportValid(t *testing.T) {
	d := newTestDaemonWithLocator(t)
	t.Cleanup(d.closeManagerLog)
	cfg := `{"check_sec": 300, "services": [{"id": "s1", "name": "测试服务", "kind": "program", "exe": "/bin/true"}], "tasks": [{"id": "t1", "name": "测试任务", "trigger": "daily@08:30", "cmd": "true", "enabled": true}]}`
	r := d.dispatch(Request{Cmd: "config.import", Data: json.RawMessage(cfg)})
	if !r.OK {
		t.Fatalf("合法配置导入应成功：%s", r.Msg)
	}
	snap := d.snapshot()
	if snap.CheckSec != 300 {
		t.Fatalf("导入后监督间隔应为 300，得到 %d", snap.CheckSec)
	}
	if len(snap.Services) != 1 || snap.Services[0].ID != "s1" {
		t.Fatalf("导入后服务应为 s1，得到 %+v", snap.Services)
	}
	if len(snap.Tasks) != 1 || snap.Tasks[0].ID != "t1" {
		t.Fatalf("导入后任务应为 t1，得到 %+v", snap.Tasks)
	}
}

// 导入配置：不是合法 JSON 时拒绝，当前配置不动。
func TestConfigImportInvalid(t *testing.T) {
	d := newTestDaemon(t)
	t.Cleanup(d.closeManagerLog)
	before := d.snapshot()
	for _, bad := range []string{`{not json`, `[]`, `"just a string"`, ``} {
		r := d.dispatch(Request{Cmd: "config.import", Data: json.RawMessage(bad)})
		if r.OK {
			t.Fatalf("非法配置 %q 应被拒绝", bad)
		}
	}
	after := d.snapshot()
	if before.CheckSec != after.CheckSec || len(before.Services) != len(after.Services) {
		t.Error("拒绝导入后当前配置不应变")
	}
}

// 导入配置：老配置缺 storage_layout/storage_dir 时导入成功，
// 保存后按当前 Root 补全（2026-12-04 的恢复事故：缺这两个字段
// 会被 reload 挡住）。
func TestConfigImportNormalizesOldConfig(t *testing.T) {
	d := newTestDaemonWithLocator(t)
	t.Cleanup(d.closeManagerLog)
	cfg := `{"check_sec": 360, "services": [{"id": "s1", "name": "老服务", "kind": "program", "exe": "/bin/true"}]}`
	r := d.dispatch(Request{Cmd: "config.import", Data: json.RawMessage(cfg)})
	if !r.OK {
		t.Fatalf("缺布局字段的老配置导入应成功：%s", r.Msg)
	}
	cfgPath, err := d.paths.ConfigFileStrict()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	var saved Config
	if err := json.Unmarshal(data, &saved); err != nil {
		t.Fatal(err)
	}
	if saved.StorageLayout != categorizedLayout {
		t.Errorf("导入后 storage_layout 应补全为 %q，得到 %q", categorizedLayout, saved.StorageLayout)
	}
	if saved.StorageDir == "" {
		t.Error("导入后 storage_dir 不应为空")
	}
	if saved.StorageDir != d.paths.Root {
		t.Errorf("导入后 storage_dir 应为当前 Root %q，得到 %q", d.paths.Root, saved.StorageDir)
	}
}

// 导入配置：配置里带着旧 Root 的 storage_layout/storage_dir
// （如用户手里那份补过 /tmp 值的 ayu.json）时导入成功，
// 保存后改写成本 Root 的值，而不是原样留着旧 Root。
func TestConfigImportRewritesStaleLayout(t *testing.T) {
	d := newTestDaemonWithLocator(t)
	t.Cleanup(d.closeManagerLog)
	cfg := `{"check_sec": 360, "storage_layout": "categorized-v1", "storage_dir": "/data/local/tmp/Ayu-go-app", "services": []}`
	r := d.dispatch(Request{Cmd: "config.import", Data: json.RawMessage(cfg)})
	if !r.OK {
		t.Fatalf("带旧 Root 值的配置导入应成功：%s", r.Msg)
	}
	cfgPath, err := d.paths.ConfigFileStrict()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	var saved Config
	if err := json.Unmarshal(data, &saved); err != nil {
		t.Fatal(err)
	}
	if saved.StorageDir == "/data/local/tmp/Ayu-go-app" {
		t.Error("导入后 storage_dir 不应再是旧的 /tmp Root")
	}
	if saved.StorageDir != d.paths.Root {
		t.Errorf("导入后 storage_dir 应为当前 Root %q，得到 %q", d.paths.Root, saved.StorageDir)
	}
}

// 导入配置：缺 Data 时拒绝。
func TestConfigImportEmptyData(t *testing.T) {
	d := newTestDaemon(t)
	t.Cleanup(d.closeManagerLog)
	if r := d.dispatch(Request{Cmd: "config.import"}); r.OK {
		t.Fatal("导入缺配置内容应失败")
	}
}
