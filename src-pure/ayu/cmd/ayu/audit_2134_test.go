//go:build linux

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 2.1.34：手动 restart 成功后，daemon.log 里要有“已启动 <服务> PID […]”
// 那行，与停那行（"停止 … 待杀 PID …"）一致；只在服务勾了保存运行日志
// （s.Log）时写。直接调 startSvc 启动不经过命令处理处、不记这行，
// 所以先直接启动、再走 dispatch restart，重启那行必须出现。
func TestManualRestartLogsStartToDaemonLog(t *testing.T) {
	sleepBin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("系统里没有 sleep 命令")
	}
	d := logsTestDaemon(t)
	s := Service{ID: "lg", Name: "lg", Exe: sleepBin, Args: []string{"30"}, Restart: true, Log: true}
	if r := d.cmdAddProgram(Request{Data: mustJSON(t, s)}); !r.OK {
		t.Fatal(r.Msg)
	}
	// 直接启动（不走 dispatch），此时 daemon.log 里应还没有启动行。
	if _, err := lockedStart(d, "lg"); err != nil {
		t.Fatalf("启动应成功：%v", err)
	}
	svc, _ := d.svcByID("lg")
	waitFor(t, "服务启动", 8*time.Second, func() bool {
		return len(d.pidsOf(svc)) > 0
	})
	daemonLog := filepath.Join(managerLogDir(d.paths, d.snapshot()), "daemon.log")
	if b, err := os.ReadFile(daemonLog); err == nil && strings.Contains(string(b), "已启动 lg  PID [") {
		t.Fatalf("直接 startSvc 不应记启动行，daemon.log 已有：%q", string(b))
	}
	// 走 dispatch restart：停成功、启动成功，启动行必须进 daemon.log。
	resp := d.dispatch(Request{Cmd: "restart", Args: []string{"lg"}})
	if !resp.OK {
		t.Fatalf("restart 应成功，得到 %+v", resp)
	}
	waitFor(t, "daemon.log 里有启动行", 8*time.Second, func() bool {
		b, err := os.ReadFile(daemonLog)
		return err == nil && strings.Contains(string(b), "已启动 lg  PID [")
	})
	logsContain(t, daemonLog, "停止 lg：待杀 PID [")
	logsContain(t, daemonLog, "已启动 lg  PID [")
	logsRPC(t, d, "stop", "lg")
}
