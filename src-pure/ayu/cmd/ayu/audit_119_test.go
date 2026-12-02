//go:build linux

package main

import (
	"path/filepath"
	"testing"
)

// 1.0.119：日志路径以 .log 结尾就当成完整文件路径原样用（比如
// start.sh 自己写的 run.log），且优先于统一存放目录。
func TestServiceLogFilePathUsedVerbatim(t *testing.T) {
	p := Paths{Root: t.TempDir()}
	storage := filepath.Join(t.TempDir(), "store")
	file := filepath.Join(t.TempDir(), "sub_store", "run.log")
	s := Service{ID: "substore", Kind: "script", LogDir: file}
	if got := serviceLogPath(p, Config{StorageDir: storage}, s); got != file {
		t.Fatalf("以 .log 结尾的日志路径应原样用: %s", got)
	}
	// 分类布局下也一样赢。
	if got := serviceLogPath(p, Config{StorageDir: storage, StorageLayout: categorizedLayout}, s); got != file {
		t.Fatalf("分类布局下 .log 文件路径也应原样用: %s", got)
	}
	// 大写后缀同款（不区分大小写）。
	upper := filepath.Join(t.TempDir(), "sub_store", "RUN.LOG")
	s.LogDir = upper
	if got := serviceLogPath(p, Config{}, s); got != upper {
		t.Fatalf("大写 .LOG 后缀也应原样用: %s", got)
	}
}

// 1.0.119：不带 .log 后缀仍是目录语义，拼 <目录>/<服务ID>.log。
func TestServiceLogDirStillDirectory(t *testing.T) {
	p := Paths{Root: t.TempDir()}
	dir := filepath.Join(t.TempDir(), "mylogs")
	s := Service{ID: "svc", Kind: "program", LogDir: dir}
	if got := serviceLogPath(p, Config{}, s); got != filepath.Join(dir, "svc.log") {
		t.Fatalf("目录语义变了: %s", got)
	}
}

// 1.0.119：日志路径留空时，回退顺序一处不变。
func TestServiceLogPathEmptyStillFallsBack(t *testing.T) {
	p := Paths{Root: t.TempDir()}
	storage := filepath.Join(t.TempDir(), "store")
	s := Service{ID: "svc", Kind: "program"}
	if got := serviceLogPath(p, Config{StorageDir: storage}, s); got != filepath.Join(storage, "service-svc.log") {
		t.Fatalf("留空回退变了: %s", got)
	}
	if got := serviceLogPath(p, Config{}, s); got != filepath.Join(p.ProgLogDir(), "svc.log") {
		t.Fatalf("留空默认回退变了: %s", got)
	}
}
