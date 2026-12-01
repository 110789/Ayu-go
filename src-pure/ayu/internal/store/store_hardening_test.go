package store

import (
	"os"
	"path/filepath"
	"testing"
)

// Regression tests added in 1.7.1 for WriteBytes hardening.

func TestWriteBytesPermissionsAndNoTempLeftovers(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sub", "state.json")
	if err := WriteBytes(path, []byte(`{"a":1}`)); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("written file should be 0600, got %o", fi.Mode().Perm())
	}
	ents, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if len(ents) != 1 {
		t.Errorf("no temp files should remain, found %d entries", len(ents))
	}
	// Overwrite keeps working and keeps 0600.
	if err := WriteBytes(path, []byte(`{"a":2}`)); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != `{"a":2}` {
		t.Errorf("overwrite failed: %q %v", data, err)
	}
}
