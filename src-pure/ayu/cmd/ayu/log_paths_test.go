//go:build linux

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"ayu/internal/store"
)

func logsTestDaemon(t *testing.T) *Daemon {
	t.Helper()
	d := newTestDaemon(t)
	t.Cleanup(d.closeManagerLog)
	return d
}

func logsRPC(t *testing.T, d *Daemon, cmd string, args ...string) {
	t.Helper()
	if r := d.dispatch(Request{Cmd: cmd, Args: args}); !r.OK {
		t.Fatalf("%s %v: %s", cmd, args, r.Msg)
	}
}

func logsContain(t *testing.T, path, text string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(b), text) {
		t.Fatalf("日志 %s 未包含 %q: %q, %v", path, text, b, err)
	}
}

func logsRunService(t *testing.T, d *Daemon, s Service) {
	t.Helper()
	cmd, f, err := d.buildCmd(s)
	if err != nil {
		t.Fatal(err)
	}
	if f != nil {
		defer f.Close()
	}
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
}

func TestLogPathsDefaultsAndPrecedence(t *testing.T) {
	p := Paths{Root: t.TempDir()}
	s := Service{ID: "sample", Kind: "program", Dir: filepath.Join(p.Root, "work")}
	if got := serviceLogPath(p, Config{}, s); got != filepath.Join(p.ProgLogDir(), "sample.log") {
		t.Fatal(got)
	}
	s.Kind = "app"
	if got := serviceLogPath(p, Config{}, s); got != filepath.Join(s.Dir, "run.log") {
		t.Fatalf("app: %s", got)
	}
	s.Kind = "program"
	c := Config{LogDir: filepath.Join(p.Root, "global")}
	if got := serviceLogPath(p, c, s); got != filepath.Join(c.LogDir, "自定义程序", "sample.log") {
		t.Fatal(got)
	}
	s.LogDir = filepath.Join(p.Root, "override")
	if got := serviceLogPath(p, c, s); got != filepath.Join(s.LogDir, "sample.log") {
		t.Fatal(got)
	}
	if got := taskLogPath(p, c, "job"); got != filepath.Join(c.LogDir, "定时任务", "job.log") {
		t.Fatal(got)
	}
	if got := managerLogDir(p, c); got != filepath.Join(c.LogDir, "开机") {
		t.Fatal(got)
	}
	if effectiveLogRoot(p, Config{}) != p.Root {
		t.Fatal("清空后应回到旧数据根目录")
	}
}

func TestLogsValidationAndFailedChangesPreserveConfig(t *testing.T) {
	d := logsTestDaemon(t)
	root := filepath.Join(t.TempDir(), "有效目录", "nested")
	logsRPC(t, d, "logs.set", root)
	badFile := filepath.Join(t.TempDir(), "not-directory")
	writeFile(t, badFile, "keep")
	for _, args := range [][]string{nil, {root, root}, {"relative/logs"}, {badFile}, {filepath.Join(badFile, "child")}, {"/proc/ayu-impossible-logs"}, {"/sys"}} {
		r := d.dispatch(Request{Cmd: "logs.set", Args: args})
		if r.OK || r.Msg == "" {
			t.Fatalf("应拒绝无效日志路径 %v: %+v", args, r)
		}
		if d.snapshot().LogDir != root {
			t.Fatal("无效设置改变了原配置")
		}
	}
	logsContain(t, badFile, "keep")
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".ayu-write-test-") {
			t.Fatal("验证临时文件没有清理")
		}
	}
	if r := d.dispatch(Request{Cmd: "logs.service", Args: []string{"missing", root}}); r.OK || !strings.Contains(r.Msg, "没有这个服务") {
		t.Fatal(r)
	}
	if r := d.dispatch(Request{Cmd: "logs.service", Args: []string{"missing"}}); r.OK {
		t.Fatal(r)
	}
}

func TestLogsPersistReportAndManagerSwitch(t *testing.T) {
	d := logsTestDaemon(t)
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip(err)
	}
	s := Service{ID: "sample", Exe: sh, Args: []string{"-c", "echo program-output; echo program-stderr >&2"}, Log: true}
	if r := d.cmdAddProgram(Request{Data: mustJSON(t, s)}); !r.OK {
		t.Fatal(r)
	}
	root := filepath.Join(t.TempDir(), "新日志 根")
	override := filepath.Join(t.TempDir(), "服务目录")
	logsRPC(t, d, "logs.set", root)
	logsRPC(t, d, "logs.service", s.ID, override)
	d.lg.Print("manager-in-new-root")
	d.bootLogSvc("sample", "boot-in-new-root")
	logsContain(t, filepath.Join(root, "开机", "daemon.log"), "manager-in-new-root")
	logsContain(t, filepath.Join(root, "开机", "boot.log"), "boot-in-new-root")
	s, _ = d.svcByID(s.ID)
	logsRunService(t, d, s)
	logsContain(t, filepath.Join(override, "sample.log"), "program-output")
	logsContain(t, filepath.Join(override, "sample.log"), "program-stderr")
	rep := d.report()
	st, _ := rep.service(s.ID)
	if rep.LogDir != root || rep.LogRoot != root || st.LogDir != override || st.LogPath != filepath.Join(override, "sample.log") {
		t.Fatalf("报告路径不正确: %+v %+v", rep, st)
	}
	// 1.0.118 起：svc.add 的 UPSERT 也带 log_dir——显式给出的字段才改，
	// 没给出的沿用旧值。旧客户端不发 log_dir 时旧值不动；新客户端
	// 发了就按发的走（下面这行发了新值，持久化后就该是新值）。
	replacement := filepath.Join(t.TempDir(), "should-not-replace")
	s.LogDir = replacement
	if r := d.cmdAddProgram(Request{Data: mustJSON(t, s)}); !r.OK {
		t.Fatal(r)
	}
	c, err := configuredLogs(d.paths)
	if err != nil || c.LogDir != root || c.service(s.ID).LogDir != replacement {
		t.Fatalf("持久化失败: %+v %v", c, err)
	}
	restarted, err := newDaemon(d.paths)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restarted.closeManagerLog)
	restarted.lg.Print("manager-after-restart")
	logsContain(t, filepath.Join(root, "开机", "daemon.log"), "manager-after-restart")
	logsRPC(t, d, "logs.service", s.ID, "-")
	s, _ = d.svcByID(s.ID)
	logsRunService(t, d, s)
	logsContain(t, filepath.Join(root, "自定义程序", "sample.log"), "program-output")
	logsRPC(t, d, "logs.set", "-")
	d.lg.Print("manager-restored")
	s, _ = d.svcByID(s.ID)
	logsRunService(t, d, s)
	logsContain(t, filepath.Join(d.paths.BootLogDir(), "daemon.log"), "manager-restored")
	logsContain(t, filepath.Join(d.paths.ProgLogDir(), "sample.log"), "program-output")
	logsContain(t, filepath.Join(override, "sample.log"), "program-output")
	logsContain(t, filepath.Join(root, "开机", "daemon.log"), "manager-in-new-root")
	c, err = configuredLogs(d.paths)
	if err != nil || c.LogDir != "" || c.service(s.ID).LogDir != "" || d.report().LogRoot != d.paths.Root {
		t.Fatalf("恢复默认未持久化: %+v %v", c, err)
	}
}

func TestLogsCaptureLegacyAndGenericServices(t *testing.T) {
	d := logsTestDaemon(t)
	root := filepath.Join(t.TempDir(), "central")
	for _, kind := range []string{"app", "program", "script"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			exeName := "runner"
			if kind == "script" {
				exeName = "runner.sh"
			}
			exe := filepath.Join(dir, exeName)
			writeFile(t, exe, scriptWith(t, "echo kind-output; echo kind-error >&2\n"))
			if err := os.Chmod(exe, 0o755); err != nil {
				t.Fatal(err)
			}
			s := Service{ID: kind, Kind: kind, Dir: dir, Exe: exeName, Log: true}
			if kind != "app" {
				s.Exe = exe
			}
			// 1.0.117：任何 kind 都只在勾选“保存运行日志”时才记服务日志
			//（以前 script/app 不勾选也记；svc add 默认会把 Log 打开）。
			firstLog := filepath.Join(dir, "run.log")
			if kind != "app" {
				firstLog = filepath.Join(d.paths.ProgLogDir(), kind+".log")
			}
			logsRPC(t, d, "logs.set", "-")
			logsRunService(t, d, s)
			logsContain(t, firstLog, "kind-output")
			logsContain(t, firstLog, "kind-error")
			logsRPC(t, d, "logs.set", root)
			logsRunService(t, d, s)
			logsContain(t, filepath.Join(root, "自定义程序", kind+".log"), "kind-output")
			s.LogDir = filepath.Join(t.TempDir(), "specific")
			logsRunService(t, d, s)
			logsContain(t, filepath.Join(s.LogDir, kind+".log"), "kind-output")
		})
	}
}

func TestLogsRunningServiceKeepsFileUntilRestart(t *testing.T) {
	d := logsTestDaemon(t)
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip(err)
	}
	s := Service{ID: "held", Exe: sh, Log: true, Args: []string{"-c", "echo before-change; read line; echo after-change"}}
	if r := d.cmdAddProgram(Request{Data: mustJSON(t, s)}); !r.OK {
		t.Fatal(r)
	}
	s, _ = d.svcByID(s.ID)
	oldPath := serviceLogPath(d.paths, d.snapshot(), s)
	cmd, f, err := d.buildCmd(s)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	root := filepath.Join(t.TempDir(), "switched")
	logsRPC(t, d, "logs.set", root)
	st, _ := d.report().service(s.ID)
	newPath := filepath.Join(root, "自定义程序", "held.log")
	if st.LogPath != newPath {
		t.Fatal(st)
	}
	if _, err := input.Write([]byte("continue\n")); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	logsContain(t, oldPath, "after-change")
	if _, err := os.Stat(newPath); !os.IsNotExist(err) {
		t.Fatalf("运行中服务不应该提前切换到 %s: %v", newPath, err)
	}
	// Starting the same command again now opens the configured destination.
	s.Args = []string{"-c", "echo restarted-output"}
	logsRunService(t, d, s)
	logsContain(t, newPath, "restarted-output")
}

func TestLogsTasksUseActualPathAcrossRootChanges(t *testing.T) {
	d := logsTestDaemon(t)
	root := filepath.Join(t.TempDir(), "task-root")
	logsRPC(t, d, "logs.set", root)
	task := Task{ID: "job", Trigger: "every@1h", Cmd: "echo task-actual-output", Enabled: true}
	if r := d.cmdAddTask(Request{Data: mustJSON(t, task)}); !r.OK {
		t.Fatal(r)
	}
	logsRPC(t, d, "task.run", "job")
	// task.run 是异步下发：等任务跑完再查日志。
	waitFor(t, "任务 job 执行完", 5*time.Second, func() bool {
		st := d.taskStatus(task)
		return !st.Running && st.LastDay != ""
	})
	oldPath := filepath.Join(root, "定时任务", "job.log")
	logsContain(t, oldPath, "task-actual-output")
	logsRPC(t, d, "logs.set", "-")
	if st := d.taskStatus(task); st.LogPath != oldPath {
		t.Fatalf("末次执行日志应仍可访问: %+v", st)
	}
	newPath := filepath.Join(d.paths.TaskLogDir(), "job.log")
	// beginTask pins the path even if the global root changes before execTask.
	if !d.beginTask(task, false) {
		t.Fatal("beginTask")
	}
	logsRPC(t, d, "logs.set", filepath.Join(t.TempDir(), "new-task-root"))
	if rc, _ := d.execTask(task, false); rc != 0 {
		t.Fatal(rc)
	}
	logsContain(t, newPath, "task-actual-output")
	if st := d.taskStatus(task); st.LogPath != newPath {
		t.Fatal(st)
	}
	restarted, err := newDaemon(d.paths)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restarted.closeManagerLog)
	if st := restarted.taskStatus(task); st.LogPath != newPath {
		t.Fatalf("实际任务日志路径应持久化: %+v", st)
	}
	logsRPC(t, d, "task.del", "job")
	if _, err := os.Stat(newPath); !os.IsNotExist(err) {
		t.Fatalf("任务删除没有移除实际日志: %v", err)
	}
	logsContain(t, oldPath, "task-actual-output")
}

func TestLogsReloadSwitchesManagerAndConcurrentWrites(t *testing.T) {
	d := logsTestDaemon(t)
	c := d.snapshot()
	c.LogDir = filepath.Join(t.TempDir(), "disk-root")
	if err := store.WriteJSON(d.paths.ConfigFile(), c); err != nil {
		t.Fatal(err)
	}
	logsRPC(t, d, "reload")
	d.lg.Print("reload-output")
	logsContain(t, filepath.Join(c.LogDir, "开机", "daemon.log"), "reload-output")
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 300; i++ {
			d.lg.Printf("concurrent-log-%d", i)
		}
	}()
	for i := 0; i < 5; i++ {
		logsRPC(t, d, "logs.set", filepath.Join(t.TempDir(), "concurrent"))
	}
	wg.Wait()
	d.lg.Print("last-output")
	logsContain(t, filepath.Join(d.report().LogRoot, "开机", "daemon.log"), "last-output")
}

func TestLogsDisabledProgramDoesNotCapture(t *testing.T) {
	d := logsTestDaemon(t)
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip(err)
	}
	s := Service{ID: "disabled", Kind: "program", Exe: sh, Args: []string{"-c", "echo silent"}}
	logsRunService(t, d, s)
	if _, err := os.Stat(serviceLogPath(d.paths, d.snapshot(), s)); !os.IsNotExist(err) {
		t.Fatal("关闭日志的自定义程序不应创建日志", err)
	}
}
