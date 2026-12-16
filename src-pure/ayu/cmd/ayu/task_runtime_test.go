//go:build linux

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fakeRuntime(t *testing.T, path string) {
	t.Helper()
	writeFile(t, path, "#!/bin/sh\nprintf 'RUNTIME_OK\\n'\nprintf '%s\\n' \"$@\"\n")
	if err := os.Chmod(path, 0o755); err != nil {
		t.Fatal(err)
	}
}
func TestTaskPythonFoundFromUserScriptInstallationWithNoTermuxPath(t *testing.T) {
	t.Setenv("PATH", "/system/bin:/system/xbin")
	t.Setenv("PREFIX", "")
	t.Setenv("VIRTUAL_ENV", "")
	files := filepath.Join(t.TempDir(), "custom.package", "files")
	script := filepath.Join(files, "home", "签到任务.py")
	runtime := filepath.Join(files, "usr", "bin", "python3")
	writeFile(t, script, "#!/usr/bin/env python3\nprint('test')\n")
	fakeRuntime(t, runtime)
	cmd, err := taskCommand(script, filepath.Dir(script), nil)
	if err != nil || cmd != shellQuote(runtime)+" "+shellQuote(script) {
		t.Fatal(cmd, err)
	}
	d := logsTestDaemon(t)
	task := Task{ID: "checkin", Name: "tg签到", Trigger: "daily@08:30", Dir: filepath.Dir(script), Cmd: script, TimeoutSec: 10, Enabled: false}
	code, out := d.execTask(task, false)
	if code != 0 || !strings.Contains(out, "RUNTIME_OK") {
		t.Fatal(code, out)
	}
	if strings.Contains(out, "bad interpreter") {
		t.Fatal(out)
	}
}
func TestTaskRuntimeRespectsQuotedPathArgumentsAndPipelines(t *testing.T) {
	t.Setenv("PATH", "/system/bin")
	t.Setenv("PREFIX", "")
	t.Setenv("VIRTUAL_ENV", "")
	base := t.TempDir()
	script := filepath.Join(base, "home", "with space.py")
	runtime := filepath.Join(base, "usr", "bin", "python3")
	writeFile(t, script, "#!/usr/bin/env python3\n")
	fakeRuntime(t, runtime)
	input := shellQuote(script) + ` --name "hello world" | /bin/cat > '/tmp/test out'`
	got, err := taskCommand(input, filepath.Dir(script), nil)
	expected := shellQuote(runtime) + " " + input
	if err != nil || got != expected {
		t.Fatal(got, expected, err)
	}
	for _, raw := range []string{`echo hello | cat`, `python3 "/any/script.py"`, `FOO=bar /a/b.py`, `"$HOME/checkin.py"`} {
		if got, err := taskCommand(raw, base, nil); err != nil || got != raw {
			t.Fatal(raw, got, err)
		}
	}
}
func TestTaskRuntimeUsesPrefixAndShebangFlags(t *testing.T) {
	t.Setenv("PATH", "/system/bin")
	t.Setenv("VIRTUAL_ENV", "")
	prefix := filepath.Join(t.TempDir(), "usr")
	t.Setenv("PREFIX", prefix)
	runtime := filepath.Join(prefix, "bin", "python3")
	fakeRuntime(t, runtime)
	script := filepath.Join(t.TempDir(), "checkin.py")
	writeFile(t, script, "#!/usr/bin/env -S python3 -u\n")
	cmd, err := taskCommand(script, filepath.Dir(script), nil)
	if err != nil || !strings.HasPrefix(cmd, shellQuote(runtime)+" '-u' ") {
		t.Fatal(cmd, err)
	}
	env := taskRuntimeEnv(cmd)
	found := false
	for _, v := range env {
		if strings.HasPrefix(v, "PATH="+filepath.Dir(runtime)+":") {
			found = true
		}
	}
	if !found {
		t.Fatal(env)
	}
}
func TestTaskRuntimeMissingGivesActionableErrorNotDirectExecute(t *testing.T) {
	t.Setenv("PATH", "/system/bin")
	t.Setenv("PREFIX", "")
	t.Setenv("VIRTUAL_ENV", "")
	script := filepath.Join(t.TempDir(), "checkin.py")
	writeFile(t, script, "#!/usr/bin/env python3\n")
	if cmd, err := taskCommand(script, filepath.Dir(script), nil); err == nil || cmd != "" || !strings.Contains(err.Error(), "解释器未找到") {
		t.Fatal(cmd, err)
	}
}
func TestTaskRuntimeExplicitAbsoluteShebangAndRelativeScript(t *testing.T) {
	t.Setenv("PATH", "/system/bin")
	t.Setenv("PREFIX", "")
	t.Setenv("VIRTUAL_ENV", "")
	base := t.TempDir()
	runtime := filepath.Join(base, "python3")
	fakeRuntime(t, runtime)
	script := filepath.Join(base, "checkin.py")
	writeFile(t, script, "#!"+runtime+" -u\n")
	cmd, err := taskCommand("checkin.py --yes", base, nil)
	if err != nil || cmd != shellQuote(runtime)+" '-u' "+shellQuote(script)+" --yes" {
		t.Fatal(cmd, err)
	}
}

// 定时任务失败走通知路径（notifyOnFail=true）：通知发不出去（测试环境
// 没有 /system/bin/cmd）只记日志，不能影响任务的退出码。
func TestExecTaskFailWithNotifyDoesNotBreak(t *testing.T) {
	d := logsTestDaemon(t)
	task := Task{ID: "failtask", Name: "失败任务", Trigger: "daily@08:30", Cmd: "exit 3", TimeoutSec: 10}
	code, _ := d.execTask(task, true)
	flushNotifyQueue() // 通知异步发：等它写完 token 再让 TempDir 清理
	if code != 3 {
		t.Fatalf("失败任务应该返回退出码 3，得到 %d", code)
	}
}
