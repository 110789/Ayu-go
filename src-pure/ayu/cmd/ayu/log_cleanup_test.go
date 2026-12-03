//go:build linux

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writeAgedFile 建一个指定内容与修改时间的文件（目录自动建）。
func writeAgedFile(t *testing.T, path, content string, age time.Duration) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	mt := time.Now().Add(-age)
	if err := os.Chtimes(path, mt, mt); err != nil {
		t.Fatal(err)
	}
}

func fileExists(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Stat(path)
	return err == nil
}

// TestLogCleanupDeletesExpiredOnly：过期删、未过期不删、非日志不删、
// 自定义日志目录只认解析出的那一个文件、daemon.log 不删只截断。
func TestLogCleanupDeletesExpiredOnly(t *testing.T) {
	d := newTestDaemon(t)
	t.Cleanup(d.closeManagerLog)
	root := d.paths.Root
	store := filepath.Join(root, "store")
	customDir := filepath.Join(root, "custom")
	cfg := Config{
		StorageDir:        store,
		StorageLayout:     categorizedLayout,
		LogCleanupDays:    30,
		LogCleanupEnabled: true,
		Services: []Service{
			{ID: "svc1", Kind: "program"},
			{ID: "svc2", Kind: "program"},
			{ID: "svc3", Kind: "program", LogDir: customDir},
		},
		Tasks: []Task{{ID: "job1"}},
	}
	old := 40 * 24 * time.Hour
	fresh := 5 * 24 * time.Hour
	// 过期（应删）：服务日志、任务日志、已删服务的孤儿日志、自定义目录解析出的文件。
	writeAgedFile(t, filepath.Join(store, "日志", "服务", "svc1.log"), "old svc1\n", old)
	writeAgedFile(t, filepath.Join(store, "日志", "任务", "job1.log"), "old job1\n", old)
	writeAgedFile(t, filepath.Join(store, "日志", "服务", "deleted-svc.log"), "orphan\n", old)
	writeAgedFile(t, filepath.Join(customDir, "svc3.log"), "old svc3\n", old)
	// 未过期（应留）：服务日志。
	writeAgedFile(t, filepath.Join(store, "日志", "服务", "svc2.log"), "fresh svc2\n", fresh)
	// 非日志（应留）：统一目录里的 txt、自定义目录里的其他 .log。
	writeAgedFile(t, filepath.Join(store, "日志", "服务", "notes.txt"), "old txt\n", old)
	writeAgedFile(t, filepath.Join(customDir, "other.log"), "other\n", old)
	// 管理器日志（应留，不走删除）：daemon.log 新文件。
	writeAgedFile(t, filepath.Join(store, "日志", "管理器", "daemon.log"), "fresh daemon\n", fresh)
	// 配置文件本身（应留）：即使改成旧时间也不动。
	cfgPath := filepath.Join(store, "配置", "ayu.json")
	writeAgedFile(t, cfgPath, `{"version":1,"check_sec":60,"services":[],"tasks":[]}`+"\n", old)

	res := d.cleanupLogs(cfg)
	if res.Deleted != 4 {
		t.Fatalf("应删 4 个过期日志，删了 %d（释放 %d 字节）", res.Deleted, res.Freed)
	}
	for _, p := range []string{
		filepath.Join(store, "日志", "服务", "svc1.log"),
		filepath.Join(store, "日志", "任务", "job1.log"),
		filepath.Join(store, "日志", "服务", "deleted-svc.log"),
		filepath.Join(customDir, "svc3.log"),
	} {
		if fileExists(t, p) {
			t.Fatalf("过期日志 %s 应已删掉", p)
		}
	}
	for _, p := range []string{
		filepath.Join(store, "日志", "服务", "svc2.log"),
		filepath.Join(store, "日志", "服务", "notes.txt"),
		filepath.Join(customDir, "other.log"),
		filepath.Join(store, "日志", "管理器", "daemon.log"),
		cfgPath,
	} {
		if !fileExists(t, p) {
			t.Fatalf("文件 %s 不应被删", p)
		}
	}
}

// TestLogCleanupDailyGate：开关关着不跑；24 小时内清过不跑；
// 超过 24 小时跑，跑完把时间记进 state。
func TestLogCleanupDailyGate(t *testing.T) {
	d := newTestDaemon(t)
	t.Cleanup(d.closeManagerLog)
	root := d.paths.Root
	store := filepath.Join(root, "store")
	logPath := filepath.Join(store, "日志", "服务", "svc1.log")
	writeAgedFile(t, logPath, "old\n", 40*24*time.Hour)
	cfg := Config{
		StorageDir:        store,
		StorageLayout:     categorizedLayout,
		LogCleanupDays:    30,
		LogCleanupEnabled: false,
		Services:          []Service{{ID: "svc1", Kind: "program"}},
	}
	// 开关关着：不跑。
	d.maybeCleanupLogs(cfg)
	if !fileExists(t, logPath) {
		t.Fatal("开关关着时不应清理")
	}
	// 开关开着、24 小时内清过：不跑。
	cfg.LogCleanupEnabled = true
	d.mu.Lock()
	d.lastLogCleanupUnix = time.Now().Unix()
	d.mu.Unlock()
	d.maybeCleanupLogs(cfg)
	if !fileExists(t, logPath) {
		t.Fatal("24 小时内清过时不应重复清理")
	}
	// 超过 24 小时：跑，文件删掉，时间记下来并持久化进 state。
	d.mu.Lock()
	d.lastLogCleanupUnix = time.Now().Add(-25 * time.Hour).Unix()
	d.mu.Unlock()
	d.maybeCleanupLogs(cfg)
	if fileExists(t, logPath) {
		t.Fatal("超过 24 小时应清理")
	}
	d.mu.Lock()
	last := d.lastLogCleanupUnix
	d.mu.Unlock()
	if time.Since(time.Unix(last, 0)) > time.Minute {
		t.Fatalf("上次清理时间应记为刚才，得到 %d", last)
	}
	var st stateFile
	if err := readStateFileForTest(t, d.paths.StateFile(), &st); err != nil {
		t.Fatal(err)
	}
	if st.LastLogCleanupUnix != last {
		t.Fatalf("state 里上次清理时间应为 %d，得到 %d", last, st.LastLogCleanupUnix)
	}
}

func readStateFileForTest(t *testing.T, path string, st *stateFile) error {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, st)
}

// TestLogCleanupZeroDaysDoesNotDeleteAll：防御性回归——
// cleanupLogs 收到天数非法（0）的配置时按 30 天算，绝不能把 cutoff
// 算成现在、把全部日志删光。
func TestLogCleanupZeroDaysDoesNotDeleteAll(t *testing.T) {
	d := newTestDaemon(t)
	t.Cleanup(d.closeManagerLog)
	store := filepath.Join(d.paths.Root, "store")
	fresh := filepath.Join(store, "日志", "服务", "svc1.log")
	writeAgedFile(t, fresh, "fresh\n", 5*24*time.Hour)
	cfg := Config{
		StorageDir:        store,
		StorageLayout:     categorizedLayout,
		LogCleanupDays:    0,
		LogCleanupEnabled: true,
		Services:          []Service{{ID: "svc1", Kind: "program"}},
	}
	res := d.cleanupLogs(cfg)
	if res.Deleted != 0 || !fileExists(t, fresh) {
		t.Fatalf("天数非法时应按 30 天算、不删 5 天前的日志，删了 %d", res.Deleted)
	}
}

// TestTruncateManagerLog：daemon.log 超 1MB 截断到最后 200KB、
// 第一行是完整行、截断后守护进程的日志句柄照常写。
func TestTruncateManagerLog(t *testing.T) {
	d := logsTestDaemon(t)
	mgrDir := managerLogDir(d.paths, d.snapshot())
	path := filepath.Join(mgrDir, "daemon.log")
	// 往 daemon.log 里追加 1.5MB 带行号的日志（守护进程的句柄是 O_APPEND，
	// 另开一个 O_APPEND 句柄追加不会破坏它）。
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	var sb strings.Builder
	for i := 0; i < 60000; i++ {
		sb.WriteString("line-000000\n")
	}
	// 每行 12 字节：60000 行约 720KB，不够 1MB，再补一份。
	if _, err := f.WriteString(sb.String()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(sb.String()); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	if fi, err := os.Stat(path); err != nil || fi.Size() <= managerLogMaxSize {
		t.Fatalf("测试前置：daemon.log 应超过 1MB，得到 %v", fi.Size())
	}
	ok, err := d.truncateManagerLog(path)
	if err != nil || !ok {
		t.Fatalf("应截断，ok=%v err=%v", ok, err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Size() > managerLogKeepSize {
		t.Fatalf("截断后应不超过 200KB，得到 %d", fi.Size())
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(content), "line-") {
		t.Fatalf("截断后第一行应是完整行，开头为 %q", string(content[:20]))
	}
	// 守护进程的日志句柄重开后照常写。
	d.lg.Printf("截断后探针")
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(after), "截断后探针") {
		t.Fatal("截断后守护进程的日志应继续写进 daemon.log")
	}
	// 未超限不截。
	ok, err = d.truncateManagerLog(path)
	if err != nil || ok {
		t.Fatalf("未超限不应截断，ok=%v err=%v", ok, err)
	}
}

// TestTruncateLogFile：boot.log 这类普通日志文件同样截断（无句柄要换）。
func TestTruncateLogFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "boot.log")
	var sb strings.Builder
	for i := 0; i < 120000; i++ {
		sb.WriteString("bootline-000000\n")
	}
	if err := os.WriteFile(path, []byte(sb.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	ok, err := truncateLogFile(path)
	if err != nil || !ok {
		t.Fatalf("应截断，ok=%v err=%v", ok, err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Size() > managerLogKeepSize {
		t.Fatalf("截断后应不超过 200KB，得到 %d", fi.Size())
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(content), "bootline-") {
		t.Fatalf("截断后第一行应是完整行，开头为 %q", string(content[:20]))
	}
	if ok, err := truncateLogFile(filepath.Join(dir, "missing.log")); err != nil || ok {
		t.Fatalf("不存在的文件不应截断，ok=%v err=%v", ok, err)
	}
}

// TestLogCleanupSettings：旧配置默认开启 30 天；超限天数钳到 30 天；
// IPC 设定保存只改给过的字段、非法天数拒绝；报告里带设定。
func TestLogCleanupSettings(t *testing.T) {
	d := newTestDaemon(t)
	t.Cleanup(d.closeManagerLog)
	// 旧配置（没有两个字段）：默认开启、30 天。
	c := Config{}
	d.clampConfigRanges(&c)
	if !c.LogCleanupEnabled || c.LogCleanupDays != 30 {
		t.Fatalf("旧配置应默认开启、30 天，得到 enabled=%v days=%d", c.LogCleanupEnabled, c.LogCleanupDays)
	}
	// 天数超限：只钳天数，不动开关。
	c = Config{LogCleanupDays: 500, LogCleanupEnabled: false}
	d.clampConfigRanges(&c)
	if c.LogCleanupDays != 30 || c.LogCleanupEnabled {
		t.Fatalf("超限天数应钳到 30 天且不动开关，得到 enabled=%v days=%d", c.LogCleanupEnabled, c.LogCleanupDays)
	}
	// IPC：非法天数拒绝。
	for _, days := range []int{0, 366} {
		r := d.dispatch(Request{Cmd: "logs.cleanup.set", Data: mustJSON(t, logCleanupSetting{Days: intPtr(days)})})
		if r.OK {
			t.Fatalf("天数 %d 应被拒绝", days)
		}
	}
	// IPC：保存开关 + 天数，报告里能读到。
	r := d.dispatch(Request{Cmd: "logs.cleanup.set", Data: mustJSON(t, logCleanupSetting{Enabled: boolPtr(false), Days: intPtr(7)})})
	if !r.OK {
		t.Fatalf("保存清理设定失败: %s", r.Msg)
	}
	rep := d.report()
	if rep.LogCleanupEnabled || rep.LogCleanupDays != 7 {
		t.Fatalf("报告里设定应为关/7 天，得到 enabled=%v days=%d", rep.LogCleanupEnabled, rep.LogCleanupDays)
	}
	// 只改开关，天数不动。
	r = d.dispatch(Request{Cmd: "logs.cleanup.set", Data: mustJSON(t, logCleanupSetting{Enabled: boolPtr(true)})})
	if !r.OK {
		t.Fatalf("只改开关失败: %s", r.Msg)
	}
	rep = d.report()
	if !rep.LogCleanupEnabled || rep.LogCleanupDays != 7 {
		t.Fatalf("只改开关后天数应仍为 7，得到 enabled=%v days=%d", rep.LogCleanupEnabled, rep.LogCleanupDays)
	}
	// 手动立即清理：开关关着也能清（用户点了就是要清），并记下时间。
	r = d.dispatch(Request{Cmd: "logs.cleanup.set", Data: mustJSON(t, logCleanupSetting{Enabled: boolPtr(false)})})
	if !r.OK {
		t.Fatalf("关开关失败: %s", r.Msg)
	}
	// 回归：报告 JSON 里 log_cleanup_enabled=false 必须原样出现，
	// 不能被 omitempty 省掉——否则 App 会把“关掉”误读成“开启”。
	repJSON, err := json.Marshal(d.report())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(repJSON), `"log_cleanup_enabled":false`) {
		t.Fatalf("报告 JSON 应含 \"log_cleanup_enabled\":false，得到 %s", repJSON)
	}
	r = d.dispatch(Request{Cmd: "logs.cleanup"})
	if !r.OK {
		t.Fatalf("立即清理失败: %s", r.Msg)
	}
	var res LogCleanupResult
	if err := json.Unmarshal(r.Data, &res); err != nil {
		t.Fatalf("立即清理应返回结果: %v", err)
	}
	rep = d.report()
	if rep.LastLogCleanup == 0 {
		t.Fatal("立即清理后应记下上次清理时间")
	}
}

// TestConfigBackupFlow：备份生成/列表/恢复/删除、只留 10 份、
// 恢复损坏备份拒绝、非法备份名拒绝。
func TestConfigBackupFlow(t *testing.T) {
	d := newTestDaemon(t)
	t.Cleanup(d.closeManagerLog)
	// 备份前先改个配置值，恢复时能验证回来了。
	if r := d.dispatch(Request{Cmd: "sched.check", Args: []string{"300"}}); !r.OK {
		t.Fatalf("改监督间隔失败: %s", r.Msg)
	}
	if got := d.snapshot().CheckSec; got != 300 {
		t.Fatalf("监督间隔应为 300，得到 %d", got)
	}
	// 生成第一份。
	r := d.dispatch(Request{Cmd: "config.backup"})
	if !r.OK {
		t.Fatalf("备份失败: %s", r.Msg)
	}
	list := decodeBackups(t, r.Data)
	if len(list) != 1 {
		t.Fatalf("备份后列表应有 1 份，得到 %d", len(list))
	}
	first := list[0].Name
	if !fileExists(t, filepath.Join(d.configBackupDir(), first)) {
		t.Fatalf("备份文件 %s 不存在", first)
	}
	// 再改配置，然后恢复第一份：监督间隔应回到备份时的 300。
	if r := d.dispatch(Request{Cmd: "sched.check", Args: []string{"120"}}); !r.OK {
		t.Fatalf("二次改监督间隔失败: %s", r.Msg)
	}
	r = d.dispatch(Request{Cmd: "config.restore", Args: []string{first}})
	if !r.OK {
		t.Fatalf("恢复失败: %s", r.Msg)
	}
	if got := d.snapshot().CheckSec; got != 300 {
		t.Fatalf("恢复后监督间隔应回到备份时的 300，得到 %d", got)
	}
	// 列表命令。
	r = d.dispatch(Request{Cmd: "config.backups"})
	if !r.OK {
		t.Fatalf("列备份失败: %s", r.Msg)
	}
	if list := decodeBackups(t, r.Data); len(list) != 1 {
		t.Fatalf("列表应有 1 份，得到 %d", len(list))
	}
	// 只留 10 份：再建 11 份（同秒会顺延 -2、-3… 后缀），列表应只剩 10 份。
	for i := 0; i < 11; i++ {
		if r := d.dispatch(Request{Cmd: "config.backup"}); !r.OK {
			t.Fatalf("第 %d 次备份失败: %s", i+2, r.Msg)
		}
	}
	r = d.dispatch(Request{Cmd: "config.backups"})
	if list := decodeBackups(t, r.Data); len(list) != maxConfigBackups {
		t.Fatalf("备份应只留 %d 份，得到 %d", maxConfigBackups, len(list))
	}
	// 损坏的备份：恢复拒绝，文件还在。
	badName := "ayu-20990101-000000.json"
	if err := os.WriteFile(filepath.Join(d.configBackupDir(), badName), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	r = d.dispatch(Request{Cmd: "config.restore", Args: []string{badName}})
	if r.OK {
		t.Fatal("损坏的备份应拒绝恢复")
	}
	if !fileExists(t, filepath.Join(d.configBackupDir(), badName)) {
		t.Fatal("拒绝恢复后损坏的备份文件应还在")
	}
	// 非法备份名：带路径分隔符的拒绝。
	for _, name := range []string{"../ayu.json", "ayu.json", "x.json", "/etc/passwd"} {
		r = d.dispatch(Request{Cmd: "config.restore", Args: []string{name}})
		if r.OK {
			t.Fatalf("非法备份名 %q 应被拒绝", name)
		}
		r = d.dispatch(Request{Cmd: "config.backup.del", Args: []string{name}})
		if r.OK {
			t.Fatalf("非法备份名 %q 删除应被拒绝", name)
		}
	}
	// 删除：删掉第一份，列表少一份；再删一次应失败。
	r = d.dispatch(Request{Cmd: "config.backup.del", Args: []string{first}})
	if !r.OK {
		t.Fatalf("删除备份失败: %s", r.Msg)
	}
	if fileExists(t, filepath.Join(d.configBackupDir(), first)) {
		t.Fatal("删除后备份文件应不存在")
	}
	r = d.dispatch(Request{Cmd: "config.backup.del", Args: []string{first}})
	if r.OK {
		t.Fatal("重复删除应失败")
	}
	// 缺参数。
	if r := d.dispatch(Request{Cmd: "config.restore"}); r.OK {
		t.Fatal("恢复缺备份名应失败")
	}
}

func decodeBackups(t *testing.T, data json.RawMessage) []ConfigBackup {
	t.Helper()
	var list []ConfigBackup
	if err := json.Unmarshal(data, &list); err != nil {
		t.Fatalf("备份列表解析失败: %v", err)
	}
	return list
}

func fileSize(t *testing.T, path string) int64 {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Size()
}

func fileContent(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestCleanupLogsNowTruncatesAll：立即清理把范围内全部日志截断到 0，
// 不看新旧、不删文件；非日志、配置、工作目录其他文件一律不动；
// 开关关着也能清（用户点了就是要清）。
func TestCleanupLogsNowTruncatesAll(t *testing.T) {
	d := newTestDaemon(t)
	t.Cleanup(d.closeManagerLog)
	root := d.paths.Root
	store := filepath.Join(root, "store")
	customDir := filepath.Join(root, "custom")
	workDir := filepath.Join(root, "work")
	standalone := filepath.Join(root, "standalone.log")
	cfg := Config{
		StorageDir:        store,
		StorageLayout:     categorizedLayout,
		LogCleanupDays:    30,
		LogCleanupEnabled: false,
		Services: []Service{
			{ID: "svc1", Kind: "program"},
			{ID: "svc2", Kind: "program"},
			{ID: "svc3", Kind: "program", LogDir: customDir},
			{ID: "svc4", Kind: "program", LogDir: standalone},
			{ID: "svc5", Kind: "program", Dir: workDir},
		},
		Tasks: []Task{{ID: "job1"}},
	}
	old := 40 * 24 * time.Hour
	fresh := 5 * 24 * time.Hour
	// 范围内（应截断到 0、文件仍在）：新鲜与过期都要清。
	writeAgedFile(t, filepath.Join(store, "日志", "服务", "svc1.log"), "fresh svc1\n", fresh)
	writeAgedFile(t, filepath.Join(store, "日志", "服务", "svc2.log"), "old svc2\n", old)
	writeAgedFile(t, filepath.Join(store, "日志", "任务", "job1.log"), "fresh job1\n", fresh)
	writeAgedFile(t, filepath.Join(store, "日志", "服务", "deleted-svc.log"), "orphan\n", old)
	writeAgedFile(t, filepath.Join(customDir, "svc3.log"), "fresh svc3\n", fresh)
	writeAgedFile(t, standalone, "standalone\n", fresh)
	writeAgedFile(t, filepath.Join(store, "日志", "管理器", "daemon.log"), "daemon\n", fresh)
	writeAgedFile(t, filepath.Join(store, "日志", "管理器", "boot.log"), "boot\n", old)
	// 不在范围内（应原样不动）：统一目录里的 txt、自定义目录里的其他 .log、
	// 配置文件（即使旧时间）、服务工作目录里的非日志文件、已是空文件的日志。
	writeAgedFile(t, filepath.Join(store, "日志", "服务", "notes.txt"), "old txt\n", old)
	writeAgedFile(t, filepath.Join(customDir, "other.log"), "other\n", old)
	cfgPath := filepath.Join(store, "配置", "ayu.json")
	writeAgedFile(t, cfgPath, `{"version":1,"check_sec":60,"services":[],"tasks":[]}`+"\n", old)
	writeAgedFile(t, filepath.Join(workDir, "data.bin"), "bindata", old)
	emptyLog := filepath.Join(store, "日志", "服务", "empty.log")
	writeAgedFile(t, emptyLog, "", fresh)

	// 直接调 truncateAllLogs（与现有清理测试同款做法）：
	// 立即清理的 IPC 入口在 TestCleanupLogsNowTruncatesDaemonLog 里走 dispatch 覆盖。
	res := d.truncateAllLogs(cfg)
	if res.Deleted != 0 {
		t.Fatalf("立即清理不应删文件，删了 %d", res.Deleted)
	}
	if res.Truncated != 8 {
		t.Fatalf("应截断 8 个日志，截断了 %d（释放 %d 字节）", res.Truncated, res.Freed)
	}
	if res.Freed != 72 {
		t.Fatalf("应释放 72 字节，释放了 %d", res.Freed)
	}
	for _, p := range []string{
		filepath.Join(store, "日志", "服务", "svc1.log"),
		filepath.Join(store, "日志", "服务", "svc2.log"),
		filepath.Join(store, "日志", "任务", "job1.log"),
		filepath.Join(store, "日志", "服务", "deleted-svc.log"),
		filepath.Join(customDir, "svc3.log"),
		standalone,
		filepath.Join(store, "日志", "管理器", "daemon.log"),
		filepath.Join(store, "日志", "管理器", "boot.log"),
	} {
		if !fileExists(t, p) {
			t.Fatalf("日志 %s 应还在（截断不删文件）", p)
		}
		if fileSize(t, p) != 0 {
			t.Fatalf("日志 %s 应被截断到 0 字节，得到 %d", p, fileSize(t, p))
		}
	}
	// 不在范围内的文件：内容原样。
	if got := fileContent(t, filepath.Join(store, "日志", "服务", "notes.txt")); got != "old txt\n" {
		t.Fatalf("notes.txt 不应被动，得到 %q", got)
	}
	if got := fileContent(t, filepath.Join(customDir, "other.log")); got != "other\n" {
		t.Fatalf("自定义目录里的 other.log 不应被动，得到 %q", got)
	}
	if got := fileContent(t, cfgPath); !strings.Contains(got, `"check_sec":60`) {
		t.Fatalf("配置文件不应被动，得到 %q", got)
	}
	if got := fileContent(t, filepath.Join(workDir, "data.bin")); got != "bindata" {
		t.Fatalf("服务工作目录里的 data.bin 不应被动，得到 %q", got)
	}
	if !fileExists(t, emptyLog) {
		t.Fatal("已是空文件的日志应还在")
	}
}

// TestCleanupLogsNowTruncatesDaemonLog：daemon.log 截断在锁内、
// 截断后守护进程的日志句柄照常写（O_APPEND 落在文件头）。
func TestCleanupLogsNowTruncatesDaemonLog(t *testing.T) {
	d := logsTestDaemon(t)
	mgrDir := managerLogDir(d.paths, d.snapshot())
	path := filepath.Join(mgrDir, "daemon.log")
	// 守护进程句柄指向的就是这个文件：先写点内容。
	d.lg.Printf("截断前探针")
	sizeBefore := fileSize(t, path)
	if sizeBefore == 0 {
		t.Fatal("测试前置：daemon.log 应有内容")
	}
	// 守护进程当前是空配置（无 StorageDir），managerLogDir 与句柄指向同一文件。
	r := d.dispatch(Request{Cmd: "logs.cleanup"})
	if !r.OK {
		t.Fatalf("立即清理失败: %s", r.Msg)
	}
	var res LogCleanupResult
	if err := json.Unmarshal(r.Data, &res); err != nil {
		t.Fatalf("立即清理应返回结果: %v", err)
	}
	if res.Truncated != 1 || res.Deleted != 0 || res.Freed != sizeBefore {
		t.Fatalf("应截断 daemon.log 1 个、释放 %d 字节，得到 %+v", sizeBefore, res)
	}
	after := fileContent(t, path)
	if strings.Contains(after, "截断前探针") {
		t.Fatal("截断后旧内容应已清掉")
	}
	if !strings.Contains(after, "手动清理日志") {
		t.Fatalf("截断后应记“手动清理日志”，得到 %q", after)
	}
	// 句柄重开后照常写：截断后探针应落在文件里。
	d.lg.Printf("截断后探针")
	if !strings.Contains(fileContent(t, path), "截断后探针") {
		t.Fatal("截断后守护进程的日志应继续写进 daemon.log")
	}
}

// TestCleanupLogsNowEmpty：范围内一个有内容的日志都没有时返回全 0，
// App 侧据此显示“没有可清理的日志”。
func TestCleanupLogsNowEmpty(t *testing.T) {
	d := newTestDaemon(t)
	t.Cleanup(d.closeManagerLog)
	// 守护进程自己的 daemon.log 先清零，保证范围内没有任何有内容的日志。
	mgrDir := managerLogDir(d.paths, d.snapshot())
	if err := os.MkdirAll(mgrDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mgrDir, "daemon.log"), []byte{}, 0o644); err != nil {
		t.Fatal(err)
	}
	r := d.dispatch(Request{Cmd: "logs.cleanup"})
	if !r.OK {
		t.Fatalf("立即清理失败: %s", r.Msg)
	}
	var res LogCleanupResult
	if err := json.Unmarshal(r.Data, &res); err != nil {
		t.Fatalf("立即清理应返回结果: %v", err)
	}
	if res.Deleted != 0 || res.Truncated != 0 || res.Freed != 0 {
		t.Fatalf("没有可清理的日志时应返回全 0，得到 %+v", res)
	}
}

// TestCleanupLogsDailyUnchanged：立即清理改了之后，每天那次仍按天数删
// 过期日志、留未过期、管理器日志超 1MB 才截断。
func TestCleanupLogsDailyUnchanged(t *testing.T) {
	d := newTestDaemon(t)
	t.Cleanup(d.closeManagerLog)
	store := filepath.Join(d.paths.Root, "store")
	old := 40 * 24 * time.Hour
	fresh := 5 * 24 * time.Hour
	writeAgedFile(t, filepath.Join(store, "日志", "服务", "svc1.log"), "old\n", old)
	writeAgedFile(t, filepath.Join(store, "日志", "服务", "svc2.log"), "fresh\n", fresh)
	cfg := Config{
		StorageDir:        store,
		StorageLayout:     categorizedLayout,
		LogCleanupDays:    30,
		LogCleanupEnabled: true,
		Services: []Service{
			{ID: "svc1", Kind: "program"},
			{ID: "svc2", Kind: "program"},
		},
	}
	res := d.cleanupLogs(cfg)
	if res.Deleted != 1 {
		t.Fatalf("每天清理应删 1 个过期日志，删了 %d", res.Deleted)
	}
	if fileExists(t, filepath.Join(store, "日志", "服务", "svc1.log")) {
		t.Fatal("过期日志应已删掉")
	}
	if !fileExists(t, filepath.Join(store, "日志", "服务", "svc2.log")) {
		t.Fatal("未过期日志不应被删")
	}
	// 管理器日志未超 1MB：每天清理不应截断。
	mgrLog := filepath.Join(store, "日志", "管理器", "daemon.log")
	writeAgedFile(t, mgrLog, "small\n", fresh)
	res = d.cleanupLogs(cfg)
	if res.Truncated != 0 {
		t.Fatalf("未超 1MB 的 daemon.log 不应截断，截断了 %d", res.Truncated)
	}
	if fileSize(t, mgrLog) == 0 {
		t.Fatal("未超 1MB 的 daemon.log 内容不应被清")
	}
}
