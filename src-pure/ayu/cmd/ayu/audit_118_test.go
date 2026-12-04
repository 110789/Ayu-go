//go:build linux

package main

import (
	"encoding/json"
	"path/filepath"
	"testing"
)

// 1.0.118：服务自己填的日志目录优先于统一存放目录（普通与分类布局都一样），
// 否则统一目录会把所有日志收走，自定义路径等于白填。
func TestServiceLogDirWinsOverStorageDir(t *testing.T) {
	p := Paths{Root: t.TempDir()}
	custom := filepath.Join(t.TempDir(), "mylogs")
	storage := filepath.Join(t.TempDir(), "store")
	s := Service{ID: "svc", Kind: "program", LogDir: custom}
	// 普通布局：统一存放目录在时也赢。
	if got := serviceLogPath(p, Config{StorageDir: storage}, s); got != filepath.Join(custom, "svc.log") {
		t.Fatalf("自定义日志目录应优先于统一存放目录: %s", got)
	}
	// 分类布局同款。
	if got := serviceLogPath(p, Config{StorageDir: storage, StorageLayout: categorizedLayout}, s); got != filepath.Join(custom, "svc.log") {
		t.Fatalf("分类布局下自定义日志目录也应优先: %s", got)
	}
	// 文件名仍是 <日志目录>/<服务ID>.log（目录语义，不是完整文件路径）。
}

// 1.0.118：日志目录留空时，沿用原来的回退顺序，一处都不变。
func TestServiceLogDirEmptyFallsBack(t *testing.T) {
	p := Paths{Root: t.TempDir()}
	storage := filepath.Join(t.TempDir(), "store")
	s := Service{ID: "svc", Kind: "program", Dir: filepath.Join(p.Root, "work")}
	// 分类布局 → 统一目录下 运行日志/服务/。
	if got := serviceLogPath(p, Config{StorageDir: storage, StorageLayout: categorizedLayout}, s); got != filepath.Join(storage, "运行日志", "服务", "svc.log") {
		t.Fatalf("分类布局回退变了: %s", got)
	}
	// 普通布局 → 统一目录下 service-<id>.log。
	if got := serviceLogPath(p, Config{StorageDir: storage}, s); got != filepath.Join(storage, "service-svc.log") {
		t.Fatalf("普通布局回退变了: %s", got)
	}
	// 全局日志目录 → 其下 自定义程序/。
	logRoot := filepath.Join(t.TempDir(), "logs")
	if got := serviceLogPath(p, Config{LogDir: logRoot}, s); got != filepath.Join(logRoot, "自定义程序", "svc.log") {
		t.Fatalf("全局日志目录回退变了: %s", got)
	}
	// 都没有 → 默认程序日志目录。
	if got := serviceLogPath(p, Config{}, s); got != filepath.Join(p.ProgLogDir(), "svc.log") {
		t.Fatalf("默认回退变了: %s", got)
	}
	// app 服务 Dir 有值时仍是 <Dir>/run.log。
	app := Service{ID: "app", Kind: "app", Dir: filepath.Join(p.Root, "work")}
	if got := serviceLogPath(p, Config{}, app); got != filepath.Join(app.Dir, "run.log") {
		t.Fatalf("app 服务回退变了: %s", got)
	}
}

// 1.0.118：svc.add 的 UPSERT 编辑也要带上 log_dir——只改显式给出的字段，
// 没给的沿用旧值；给了空串就是清空（App 表单留空就是这个意思）。
func TestApplyServiceFieldsKeepsLogDir(t *testing.T) {
	present := func(raw string) map[string]json.RawMessage {
		var m map[string]json.RawMessage
		if err := json.Unmarshal([]byte(raw), &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	old := Service{ID: "svc", Name: "Svc", LogDir: "/old/logs"}
	// 没给 log_dir：沿用旧值。
	applyServiceFields(&old, Service{LogDir: "/new/logs"}, present(`{"name":"Svc"}`))
	if old.LogDir != "/old/logs" {
		t.Fatalf("没给 log_dir 时应沿用旧值: %s", old.LogDir)
	}
	// 给了新值：改掉。
	applyServiceFields(&old, Service{LogDir: "/new/logs"}, present(`{"log_dir":"/new/logs"}`))
	if old.LogDir != "/new/logs" {
		t.Fatalf("给了 log_dir 时应更新: %s", old.LogDir)
	}
	// 给了空串：清空。
	applyServiceFields(&old, Service{LogDir: ""}, present(`{"log_dir":""}`))
	if old.LogDir != "" {
		t.Fatalf("给了空 log_dir 时应清空: %s", old.LogDir)
	}
}
