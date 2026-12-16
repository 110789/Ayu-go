package store

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 1.0.191：ReadJSON 有大小上限，超限明确报错；不存在仍是
// os.ErrNotExist（调用方靠它区分没文件/坏文件）。
func TestReadJSONSizeCap(t *testing.T) {
	dir := t.TempDir()
	big := filepath.Join(dir, "big.json")
	if err := os.WriteFile(big, []byte(`"`+strings.Repeat("a", MaxJSONBytes)+`"`), 0o600); err != nil {
		t.Fatal(err)
	}
	var v any
	if err := ReadJSON(big, &v); err == nil {
		t.Fatal("超限文件应拒绝读取")
	}
	if err := ReadJSON(filepath.Join(dir, "nope.json"), &v); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("不存在文件应返回 ErrNotExist，得到 %v", err)
	}
	ok := filepath.Join(dir, "ok.json")
	if err := WriteJSON(ok, map[string]int{"a": 1}); err != nil {
		t.Fatal(err)
	}
	var m map[string]int
	if err := ReadJSON(ok, &m); err != nil || m["a"] != 1 {
		t.Fatalf("正常文件应读回: %v %+v", err, m)
	}
}
