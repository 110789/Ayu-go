//go:build linux

package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCustomStartCmdRunsInsteadOfExe(t *testing.T) {
	sleepBin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("系统里没有 sleep 命令")
	}
	d := newTestDaemon(t)
	dir := t.TempDir()
	marker := filepath.Join(dir, "started.txt")
	svc := Service{ID: "custom-start", Name: "custom-start", Exe: sleepBin, Args: []string{"300"}, Dir: dir,
		StartCmd: "echo started > " + marker + " && sleep 30"}
	if resp := d.cmdAddProgram(Request{Data: mustJSON(t, svc)}); !resp.OK {
		t.Fatalf("添加失败: %s", resp.Msg)
	}
	if _, err := lockedStart(d, "custom-start"); err != nil {
		t.Fatalf("启动失败: %v", err)
	}
	// 标记文件只能是自定义启动命令写出来的，说明它真的跑了、且优先于 Exe。
	waitFor(t, "自定义启动命令执行", 5*time.Second, func() bool {
		b, err := os.ReadFile(marker)
		return err == nil && strings.TrimSpace(string(b)) == "started"
	})
	s, _ := d.svcByID("custom-start")
	if len(d.pidsOf(s)) != 1 {
		t.Fatal("自定义启动命令应该正跑着 1 个进程")
	}
	if _, err := lockedStop(d, "custom-start"); err != nil {
		t.Fatalf("停止失败: %v", err)
	}
	if len(d.pidsOf(s)) != 0 {
		t.Fatal("停止后不应该还有进程")
	}
}

func TestCustomStopCmdRunsOnStop(t *testing.T) {
	sleepBin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("系统里没有 sleep 命令")
	}
	d := newTestDaemon(t)
	dir := t.TempDir()
	marker := filepath.Join(dir, "stopped.txt")
	svc := Service{ID: "custom-stop", Name: "custom-stop", Exe: sleepBin, Args: []string{"300"}, Dir: dir,
		StopCmd: "echo stopped > " + marker}
	if resp := d.cmdAddProgram(Request{Data: mustJSON(t, svc)}); !resp.OK {
		t.Fatalf("添加失败: %s", resp.Msg)
	}
	if _, err := lockedStart(d, "custom-stop"); err != nil {
		t.Fatalf("启动失败: %v", err)
	}
	s, _ := d.svcByID("custom-stop")
	waitFor(t, "服务起来", 5*time.Second, func() bool { return len(d.pidsOf(s)) == 1 })
	if _, err := lockedStop(d, "custom-stop"); err != nil {
		t.Fatalf("停止失败: %v", err)
	}
	// 停止命令跑过（写了标记），且进程已经不在了（后面的 kill 逻辑收了尾）。
	waitFor(t, "自定义停止命令执行", 5*time.Second, func() bool {
		b, err := os.ReadFile(marker)
		return err == nil && strings.TrimSpace(string(b)) == "stopped"
	})
	if len(d.pidsOf(s)) != 0 {
		t.Fatal("停止后不应该还有进程")
	}
}

func TestCustomCmdsInReport(t *testing.T) {
	sleepBin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("系统里没有 sleep 命令")
	}
	d := newTestDaemon(t)
	svc := Service{ID: "custom-rep", Name: "custom-rep", Exe: sleepBin, Args: []string{"300"},
		StartCmd: "sleep 30", StopCmd: "echo bye"}
	if resp := d.cmdAddProgram(Request{Data: mustJSON(t, svc)}); !resp.OK {
		t.Fatalf("添加失败: %s", resp.Msg)
	}
	rep := d.report()
	st, ok := rep.service("custom-rep")
	if !ok {
		t.Fatal("报告里找不到服务")
	}
	if st.StartCmd != "sleep 30" || st.StopCmd != "echo bye" {
		t.Fatalf("报告里的自定义命令不对: start=%q stop=%q", st.StartCmd, st.StopCmd)
	}
	// JSON 字段名也要对，App 靠它们回填编辑页。
	b, _ := json.Marshal(svc)
	if !strings.Contains(string(b), `"start_cmd":"sleep 30"`) || !strings.Contains(string(b), `"stop_cmd":"echo bye"`) {
		t.Fatalf("Service JSON 字段不对: %s", b)
	}
}
