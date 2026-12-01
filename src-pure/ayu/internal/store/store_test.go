package store

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type sample struct {
	Name  string   `json:"name"`
	Items []string `json:"items"`
}

func TestRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "子目录", "a.json")
	in := sample{Name: "私人影院", Items: []string{"a", "b"}}
	if err := WriteJSON(path, in); err != nil {
		t.Fatal(err)
	}
	var out sample
	if err := ReadJSON(path, &out); err != nil {
		t.Fatal(err)
	}
	if out.Name != in.Name || len(out.Items) != 2 || out.Items[1] != "b" {
		t.Fatalf("读回来的内容不一致: %+v", out)
	}
}

func TestOverwriteLeavesNoTempFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.json")
	for i := 0; i < 5; i++ {
		if err := WriteJSON(path, sample{Name: strings.Repeat("x", i+1)}); err != nil {
			t.Fatal(err)
		}
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(ents) != 1 {
		t.Fatalf("目录里应该只有 1 个文件，实际 %d 个", len(ents))
	}
	var out sample
	if err := ReadJSON(path, &out); err != nil || out.Name != "xxxxx" {
		t.Fatalf("最后一次写入没生效: %+v %v", out, err)
	}
}

func TestReadMissing(t *testing.T) {
	var out sample
	err := ReadJSON(filepath.Join(t.TempDir(), "nope.json"), &out)
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("读不存在的文件应该返回 ErrNotExist，得到 %v", err)
	}
}

func TestReadCorruptKeepsError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(path, []byte("{oops"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out sample
	if err := ReadJSON(path, &out); err == nil {
		t.Fatal("损坏的 JSON 应该报错")
	}
}
