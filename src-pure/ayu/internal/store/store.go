package store

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// MaxJSONBytes 是 ReadJSON 的读取上限：config/state/locator 正常
// 都远小于它，损坏或异常巨大的文件不该全量读进内存。超限返回
// 明确错误；文件不存在仍返回 os.ErrNotExist（调用方靠它区分
// “没文件”和“文件坏了”）。
const MaxJSONBytes = 16 << 20

func WriteJSON(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return WriteBytes(path, data)
}

// WriteTempFile 把 data 写进 dir 下的临时文件（0600、fsync 落盘），
// 返回临时文件路径；调用方用 os.Rename 原子提交。提交失败时临时
// 文件由调用方删掉。WriteBytes 与 cmdSetStorage 的 writeTmpFile 共用
// 同一份临时文件逻辑（R-G4）。
func WriteTempFile(dir string, data []byte) (string, error) {
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return "", err
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(name)
		return "", err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(name)
		return "", err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(name)
		return "", err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return "", err
	}
	return name, nil
}

// WriteBytes atomically replaces path via a same-directory temp file.
// The temp file is created 0600, fsynced before the rename, and the parent
// directory is fsynced after it, so a crash cannot resurrect the old file
// or lose the new one. Permissions are tightened before the rename, so the
// destination never exists with looser permissions than 0600.
func WriteBytes(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	name, err := WriteTempFile(dir, data)
	if err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			os.Remove(name)
		}
	}()
	if err := os.Rename(name, path); err != nil {
		return err
	}
	committed = true
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

func ReadJSON(path string, v any) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, MaxJSONBytes+1))
	if err != nil {
		return err
	}
	if len(data) > MaxJSONBytes {
		return fmt.Errorf("%s 太大（超过 %d MB），拒绝读取", path, MaxJSONBytes>>20)
	}
	return json.Unmarshal(data, v)
}
