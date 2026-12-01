//go:build linux

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testEnvMap(env []string) map[string]string {
	out := map[string]string{}
	for _, entry := range env {
		key, value, _ := strings.Cut(entry, "=")
		out[key] = value
	}
	return out
}
func clearTaskXDG(t *testing.T) {
	t.Helper()
	for _, key := range []string{"XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME"} {
		t.Setenv(key, "")
	}
}
func TestTaskHomeRepairsSuRootFromExplicitWorkDir(t *testing.T) {
	work := t.TempDir()
	for _, bad := range []string{"/", "", filepath.Join(t.TempDir(), "missing"), "relative"} {
		t.Run(bad, func(t *testing.T) {
			t.Setenv("HOME", bad)
			clearTaskXDG(t)
			env := testEnvMap(taskExecutionEnv("echo test", work))
			if env["HOME"] != work || env["XDG_CONFIG_HOME"] != filepath.Join(work, ".config") || env["XDG_CACHE_HOME"] != filepath.Join(work, ".cache") || env["XDG_DATA_HOME"] != filepath.Join(work, ".local", "share") || env["XDG_STATE_HOME"] != filepath.Join(work, ".local", "state") {
				t.Fatal(env)
			}
			if os.Getenv("HOME") != bad {
				t.Fatal("manager HOME mutated")
			}
			if _, err := os.Stat(filepath.Join(work, ".config")); !os.IsNotExist(err) {
				t.Fatal("environment builder created config", err)
			}
		})
	}
}
func TestTaskHomePreservesValidInheritedEnvironment(t *testing.T) {
	original := t.TempDir()
	work := t.TempDir()
	t.Setenv("HOME", original)
	clearTaskXDG(t)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(original, "custom-config"))
	env := testEnvMap(taskExecutionEnv("echo test", work))
	if env["HOME"] != original || env["XDG_CONFIG_HOME"] != os.Getenv("XDG_CONFIG_HOME") {
		t.Fatal(env)
	}
	if env["XDG_CACHE_HOME"] != "" {
		t.Fatal("normal environment changed", env)
	}
}
func TestTaskHomePreservesExplicitXDGAndRepairsRootFallbacks(t *testing.T) {
	t.Setenv("HOME", "/")
	clearTaskXDG(t)
	work := t.TempDir()
	custom := filepath.Join(t.TempDir(), "custom-config")
	t.Setenv("XDG_CONFIG_HOME", custom)
	t.Setenv("XDG_CACHE_HOME", "/.cache")
	t.Setenv("XDG_DATA_HOME", "/.local/share")
	t.Setenv("XDG_STATE_HOME", "/.local/state")
	env := testEnvMap(taskExecutionEnv("echo test", work))
	if env["HOME"] != work || env["XDG_CONFIG_HOME"] != custom || env["XDG_CACHE_HOME"] != filepath.Join(work, ".cache") || env["XDG_DATA_HOME"] != filepath.Join(work, ".local", "share") {
		t.Fatal(env)
	}
	t.Setenv("XDG_CONFIG_HOME", "/.config")
	env = testEnvMap(taskExecutionEnv("echo test", work))
	if env["XDG_CONFIG_HOME"] != filepath.Join(work, ".config") {
		t.Fatal(env)
	}
}
func TestTaskHomeFromResolvedRuntimeOrScriptWithoutWorkDir(t *testing.T) {
	t.Setenv("HOME", "/")
	clearTaskXDG(t)
	files := filepath.Join(t.TempDir(), "different.package", "files")
	home := filepath.Join(files, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	runtime := filepath.Join(files, "usr", "bin", "python3")
	script := filepath.Join(home, "checkin.py")
	for _, command := range []string{shellQuote(script), shellQuote(runtime) + " '-u' " + shellQuote(script)} {
		if dir := taskWorkingDirectory(command, ""); dir != home {
			t.Fatal(dir)
		}
		env := testEnvMap(taskExecutionEnv(command, ""))
		if env["HOME"] != home {
			t.Fatal(env)
		}
	}
	other := t.TempDir()
	if dir := taskWorkingDirectory(shellQuote(script), other); dir != other {
		t.Fatal("explicit workdir overridden", dir)
	}
}
