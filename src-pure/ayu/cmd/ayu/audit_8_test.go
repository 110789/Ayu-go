//go:build linux

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 1.0.121（A8-P1-1）：logs.service 收到以 .log 结尾的值时，只校验其父
// 目录、绝不能把 run.log 本身 MkdirAll 成目录——以前会建出目录，
// 服务随后启动失败（openLogFile 对目录报 is a directory），连
// start.sh 自己写 run.log 也被堵住。
func TestAudit8LogServiceFilePathNotCreatedAsDir(t *testing.T) {
	d := logsTestDaemon(t)
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip(err)
	}
	s := Service{ID: "filelog", Name: "filelog", Exe: sh, Args: []string{"-c", "echo file-log-ok"}, Log: true}
	if r := d.cmdAddProgram(Request{Data: mustJSON(t, s)}); !r.OK {
		t.Fatal(r.Msg)
	}
	filePath := filepath.Join(t.TempDir(), "sub_store", "run.log")
	logsRPC(t, d, "logs.service", s.ID, filePath)
	// 父目录可以建出来，文件本身绝不能变成目录。
	if fi, err := os.Stat(filepath.Dir(filePath)); err != nil || !fi.IsDir() {
		t.Fatalf("父目录应被建出来: %v", err)
	}
	if fi, err := os.Stat(filePath); err == nil && fi.IsDir() {
		t.Fatal("run.log 被建成了目录（A8-P1-1 回归）")
	}
	s, _ = d.svcByID(s.ID)
	if got := serviceLogPath(d.paths, d.snapshot(), s); got != filePath {
		t.Fatalf("serviceLogPath 应仍指向该文件: %s", got)
	}
	// 关键：服务真能启动、日志真能写进这个文件。
	logsRunService(t, d, s)
	logsContain(t, filePath, "file-log-ok")
	// 大小写后缀同款：RUN.LOG 也不建目录。
	upper := filepath.Join(t.TempDir(), "sub_store", "RUN.LOG")
	logsRPC(t, d, "logs.service", s.ID, upper)
	if fi, err := os.Stat(upper); err == nil && fi.IsDir() {
		t.Fatal("RUN.LOG 被建成了目录")
	}
}

// 1.0.121（A8-P2-3）：确实已存在、名字以 .log 结尾的目录仍按目录
// 语义走（比如 1.0.119 之前被误建出来的 run.log 目录），拼
// <目录>/<服务ID>.log；以 / 结尾的值本来就不命中后缀规则。
func TestAudit8LogDirNamedDotLogFallsBackToFileInside(t *testing.T) {
	p := Paths{Root: t.TempDir()}
	dir := filepath.Join(t.TempDir(), "weird.log")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	s := Service{ID: "svc", Kind: "program", LogDir: dir}
	if got := serviceLogPath(p, Config{}, s); got != filepath.Join(dir, "svc.log") {
		t.Fatalf("已存在的 *.log 目录应按目录语义走: %s", got)
	}
	// 不存在的 *.log 路径仍是文件语义（audit_119 的回归面）。
	missing := filepath.Join(t.TempDir(), "gone.log")
	s.LogDir = missing
	if got := serviceLogPath(p, Config{}, s); got != missing {
		t.Fatalf("不存在的 *.log 路径应原样返回: %s", got)
	}
	// 尾斜杠：目录语义。
	s.LogDir = filepath.Join(t.TempDir(), "x.log") + string(filepath.Separator)
	if got := serviceLogPath(p, Config{}, s); got != filepath.Join(s.LogDir, "svc.log") {
		t.Fatalf("尾斜杠应按目录语义走: %s", got)
	}
}

// 1.0.121（A8-P2-1）：logs.service 在 StorageDir 模式下也能设
// LogDir——与 svc.add 和 serviceLogPath 的 LogDir 优先设计一致；
// 以前这里直接拒绝，App 表单能填、TUI/CLI 却设不上。
func TestAudit8LogServiceAllowedInStorageDirMode(t *testing.T) {
	d := logsTestDaemon(t)
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip(err)
	}
	s := Service{ID: "stored", Name: "stored", Exe: sh, Args: []string{"-c", "echo hi"}, Log: true}
	if r := d.cmdAddProgram(Request{Data: mustJSON(t, s)}); !r.OK {
		t.Fatal(r.Msg)
	}
	logsRPC(t, d, "storage.set", t.TempDir())
	dir := filepath.Join(t.TempDir(), "per-svc")
	if r := d.dispatch(Request{Cmd: "logs.service", Args: []string{s.ID, dir}}); !r.OK {
		t.Fatalf("StorageDir 模式下 logs.service 应该能设 LogDir: %s", r.Msg)
	}
	s, _ = d.svcByID(s.ID)
	if s.LogDir != dir {
		t.Fatalf("LogDir 没存上: %+v", s)
	}
	// 全局 logs.set 的同款守卫保留：统一存放时改全局日志根仍应拒绝。
	if r := d.dispatch(Request{Cmd: "logs.set", Args: []string{t.TempDir()}}); r.OK {
		t.Fatal("StorageDir 模式下 logs.set 仍应拒绝")
	}
}

// 1.0.121（A8-P2-2）：storage.set 迁移清掉 per-service LogDir 时，
// 成功消息里要说清清掉了几个——以前静默清掉，用户还不知道自定义
// 日志目录已经被并入统一目录。
func TestAudit8StorageSetReportsClearedLogDirs(t *testing.T) {
	d := logsTestDaemon(t)
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip(err)
	}
	add := func(id string, logDir string) {
		s := Service{ID: id, Name: id, Exe: sh, Args: []string{"-c", "echo hi"}, LogDir: logDir}
		if r := d.cmdAddProgram(Request{Data: mustJSON(t, s)}); !r.OK {
			t.Fatalf("添加 %s 失败: %s", id, r.Msg)
		}
	}
	add("a", filepath.Join(t.TempDir(), "la"))
	add("b", filepath.Join(t.TempDir(), "lb"))
	add("c", "")
	r := d.dispatch(Request{Cmd: "storage.set", Args: []string{t.TempDir()}})
	if !r.OK {
		t.Fatal(r.Msg)
	}
	if !strings.Contains(r.Msg, "已清除 2 个服务的自定义日志目录") {
		t.Fatalf("迁移消息应说明清掉了几个 LogDir: %q", r.Msg)
	}
	for _, id := range []string{"a", "b"} {
		if s, _ := d.svcByID(id); s.LogDir != "" {
			t.Fatalf("%s 的 LogDir 应已被清除: %+v", id, s)
		}
	}
	// 一个都没清时，消息里不应出现这句。
	d2 := logsTestDaemon(t)
	add2 := Service{ID: "plain", Name: "plain", Exe: sh, Args: []string{"-c", "echo hi"}}
	if resp := d2.cmdAddProgram(Request{Data: mustJSON(t, add2)}); !resp.OK {
		t.Fatal(resp.Msg)
	}
	r2 := d2.dispatch(Request{Cmd: "storage.set", Args: []string{t.TempDir()}})
	if !r2.OK {
		t.Fatal(r2.Msg)
	}
	if strings.Contains(r2.Msg, "已清除") {
		t.Fatalf("没清掉任何 LogDir 时不应提清除: %q", r2.Msg)
	}
}

// 1.0.121（A8-P2-4）：Log=false 的服务重启失败时，daemon.log 里必须
// 有原因——重启失败与重启 panic 是守护进程诊断，不走 svcLog 门控；
// 其他生命周期行（意外退出尝试重启）仍按开关门控。
func TestAudit8RestartFailureLoggedWhenLogOff(t *testing.T) {
	d := logsTestDaemon(t)
	falseBin, err := exec.LookPath("false")
	if err != nil {
		t.Skip("系统里没有 false 命令")
	}
	// Log 故意不开：以前这行被 svcLog 门控吞掉，查不到重启失败的原因。
	s := Service{ID: "crashy", Name: "会崩的", Exe: falseBin, Restart: true}
	if r := d.cmdAddProgram(Request{Data: mustJSON(t, s)}); !r.OK {
		t.Fatal(r.Msg)
	}
	d.mu.Lock()
	d.desired["crashy"] = true
	d.mu.Unlock()
	s, _ = d.svcByID("crashy")
	d.tryRestart(s)
	daemonLog := filepath.Join(managerLogDir(d.paths, d.snapshot()), "daemon.log")
	waitFor(t, "重启失败记进 daemon.log", 8*time.Second, func() bool {
		b, err := os.ReadFile(daemonLog)
		return err == nil && strings.Contains(string(b), "重启失败")
	})
	b, err := os.ReadFile(daemonLog)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "意外退出") {
		t.Fatalf("Log=false 时“意外退出尝试重启”仍应被门控、不进 daemon.log: %q", string(b))
	}
}

// 1.0.121（A8-P2-5）：bootLogSvc——开机流程带服务名的行，boot.log
// 照写；往 daemon.log 的镜像按该服务的 Log 开关走。查不到的服务
// 照常镜像（无法判断开关）。
func TestAudit8BootLogSvcRespectsLogSwitch(t *testing.T) {
	d := logsTestDaemon(t)
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip(err)
	}
	off := Service{ID: "off", Name: "off", Exe: sh, Args: []string{"-c", "echo hi"}}
	on := Service{ID: "on", Name: "on", Exe: sh, Args: []string{"-c", "echo hi"}, Log: true}
	for _, s := range []Service{off, on} {
		if r := d.cmdAddProgram(Request{Data: mustJSON(t, s)}); !r.OK {
			t.Fatal(r.Msg)
		}
	}
	d.bootLogSvc("off", "A8P2-5-off-marker")
	d.bootLogSvc("on", "A8P2-5-on-marker")
	d.bootLogSvc("no-such-id", "A8P2-5-unknown-marker")
	bootLog := filepath.Join(managerLogDir(d.paths, d.snapshot()), "boot.log")
	daemonLog := filepath.Join(d.paths.BootLogDir(), "daemon.log")
	logsContain(t, bootLog, "A8P2-5-off-marker")
	logsContain(t, bootLog, "A8P2-5-on-marker")
	logsContain(t, bootLog, "A8P2-5-unknown-marker")
	b, err := os.ReadFile(daemonLog)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "A8P2-5-off-marker") {
		t.Fatal("Log=false 的服务，开机行不应镜像进 daemon.log")
	}
	if !strings.Contains(string(b), "A8P2-5-on-marker") {
		t.Fatal("Log=true 的服务，开机行应镜像进 daemon.log")
	}
	if !strings.Contains(string(b), "A8P2-5-unknown-marker") {
		t.Fatal("查不到的服务，开机行应照常镜像进 daemon.log")
	}
}

// 1.0.121（A8-P2-6）：taskShebang 首行超长时，警告经回调交回调用方
//（由调用方记进 daemon.log），不再用标准库 log.Printf 丢到 stderr。
func TestAudit8TaskShebangTooLongWarnsViaCallback(t *testing.T) {
	dir := t.TempDir()
	huge := filepath.Join(dir, "huge.sh")
	if err := os.WriteFile(huge, []byte(strings.Repeat("x", (1<<20)+10)), 0o755); err != nil {
		t.Fatal(err)
	}
	var warned []string
	warnf := func(format string, a ...any) {
		warned = append(warned, fmt.Sprintf(format, a...))
	}
	if got := taskShebang(huge, warnf); got != nil {
		t.Fatalf("超长首行应忽略 shebang: %v", got)
	}
	if len(warned) != 1 || !strings.Contains(warned[0], "超过 1MB") {
		t.Fatalf("超长首行应经回调警告一次: %q", warned)
	}
	// 正常 shebang：解析正常、不警告。
	normal := filepath.Join(dir, "normal.sh")
	if err := os.WriteFile(normal, []byte("#!/bin/sh\necho hi\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	warned = nil
	if got := taskShebang(normal, warnf); len(got) == 0 || got[0] != "/bin/sh" {
		t.Fatalf("正常 shebang 解析不对: %v", got)
	}
	if len(warned) != 0 {
		t.Fatalf("正常 shebang 不应警告: %q", warned)
	}
	// scriptInterpreter 透传警告（服务脚本走这条路）。
	warned = nil
	if _, _, err := scriptInterpreter(huge, dir, warnf); err != nil {
		t.Fatalf("超长首行的脚本应回退默认解释器、不报错: %v", err)
	}
	if len(warned) != 1 || !strings.Contains(warned[0], "超过 1MB") {
		t.Fatalf("scriptInterpreter 应透传警告: %q", warned)
	}
	// warnf 为 nil 时不 panic（旧调用点传 nil 的兜底）。
	if got := taskShebang(huge, nil); got != nil {
		t.Fatalf("warnf=nil 时超长首行仍应忽略 shebang: %v", got)
	}
}
