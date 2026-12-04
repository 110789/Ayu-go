//go:build linux

package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func panelFixture() Report {
	root := "/data/local/tmp/My"
	return Report{Root: root, StorageDir: root, StorageLayout: categorizedLayout, ConfigPath: root + "/配置/ayu.json", LogRoot: root + "/运行日志", RuntimeDir: root + "/运行状态", CheckSec: 60, Services: []SvcStatus{
		{ID: "sing-box", Name: "sing-box", Kind: "program", Running: true, PIDs: []int{7908}, Uptime: 2106, Port: 9090, PortUp: true, Exe: "/data/local/tmp/Proxy/ebpf/sing-box/sing-box", Args: "run -c /data/local/tmp/Proxy/ebpf/sing-box/ebpf.json", Dir: "/data/local/tmp/Proxy/ebpf/sing-box", Log: true, Restart: true},
		{ID: "sub-store", Name: "sub-store", Kind: "program", Running: true, PIDs: []int{7582}, Uptime: 787, Port: 3001, PortUp: true, Exe: "/data/local/tmp/sub_store/start.sh", Dir: "/data/local/tmp/sub_store", Log: true},
		{ID: "ayu", Name: "Ayu", Kind: "program", Running: true, PIDs: []int{18527}, Uptime: 434, Port: 8080, PortUp: true},
		{ID: "magpie", Name: "magpie", Kind: "program", Running: true, PIDs: []int{24997}, Uptime: 327},
		{ID: "long", Name: "中文超长服务名称需要在窄屏内对齐显示", Kind: "program", Running: false},
	}, Tasks: []TaskStatus{{ID: "backup", Name: "备份任务", Enabled: true, Text: "每天 08:30", Cmd: "echo backup", Dir: "/data/local/tmp/My", Trigger: "daily@08:30"}}}
}
func fixtureClient(t *testing.T, rep Report) *Client {
	t.Helper()
	addr := fmt.Sprintf("@ayu-layout-%d-%d", os.Getpid(), time.Now().UnixNano())
	ln, err := net.Listen("unix", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				var req Request
				if json.NewDecoder(c).Decode(&req) != nil {
					return
				}
				resp := okMsg("已保存")
				if req.Cmd == "status" {
					resp = okData("", rep)
				}
				_ = json.NewEncoder(c).Encode(resp)
			}()
		}
	}()
	return &Client{sock: addr}
}
func assertPanelWidth(t *testing.T, out string, width int) {
	t.Helper()
	for _, line := range strings.Split(stripTerminal(out), "\n") {
		if n := dispWidth(line); n > width {
			t.Fatalf("overflow %d>%d: %q\n%s", n, width, line, out)
		}
	}
}
func TestPanelLabelsAndNoRemovedEntries(t *testing.T) {
	t.Setenv("COLUMNS", "72")
	u := &UI{rep: panelFixture()}
	out := captureUniversalOutput(t, u.drawMain)
	for _, want := range []string{"Ayu面板", "配置文件", "添加服务", "服务列表", "更换配置目录"} {
		if !strings.Contains(out, want) {
			t.Fatal(want)
		}
	}
	for _, old := range []string{"服务均由使用者自行添加", "专用控制接口", "程序 / 配置信息", "配置与日志目录", "添加服务 / 脚本", "服务列表 / 编辑"} {
		if strings.Contains(out, old) {
			t.Fatalf("old text %q", old)
		}
	}
	if !strings.Contains(stripTerminal(out), "8  更换配置目录") {
		t.Fatal("option 8 missing", out)
	}
	for _, line := range strings.Split(stripTerminal(out), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "9  ") {
			t.Fatal("gap menu 9 remains")
		}
	}
	for _, m := range []string{"1  添加服务", "2  服务列表", "3  全部状态", "4  自启设置", "5  全部启动", "6  全部停止", "7  定时任务", "8  更换配置目录"} {
		if !strings.Contains(stripTerminal(out), m) {
			t.Fatal(m, out)
		}
	}
}
func TestPanelAllScreensFitNarrowAndWideTerminals(t *testing.T) {
	rep := panelFixture()
	client := fixtureClient(t, rep)
	for _, width := range []int{24, 32, 40, 56, 72, 100} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			t.Setenv("COLUMNS", fmt.Sprint(width))
			pages := map[string]struct {
				input string
				draw  func(*UI)
			}{
				"main":             {"", func(u *UI) { u.drawMain() }},
				"services":         {"0\n", func(u *UI) { u.servicesScreen() }},
				"service-detail":   {"0\n", func(u *UI) { u.serviceDetail("sing-box") }},
				"guard-settings":   {"0\n", func(u *UI) { u.tuneForm(rep.Services[0]) }},
				"status":           {"\n", func(u *UI) { u.statusScreen() }},
				"autostart":        {"0\n", func(u *UI) { u.autostartScreen() }},
				"tasks":            {"0\n", func(u *UI) { u.tasksScreen() }},
				"task-detail":      {"0\n", func(u *UI) { u.taskDetail("backup") }},
				"directory":        {"0\n", func(u *UI) { u.logSettingsScreen() }},
				"classified-files": {"\n", func(u *UI) { u.storageFilesScreen() }},
				"add-service":      {"0\n", func(u *UI) { u.programForm(nil) }},
				"add-task":         {"0\n", func(u *UI) { u.taskForm(nil) }},
			}
			for name, page := range pages {
				u := &UI{rep: rep, c: client, p: Paths{Root: rep.Root}, in: bufio.NewReader(strings.NewReader(page.input))}
				out := captureUniversalOutput(t, func() { page.draw(u) })
				assertPanelWidth(t, out, width)
				if dir := os.Getenv("AYU_UI_SNAPSHOT_DIR"); dir != "" {
					_ = os.MkdirAll(dir, 0o755)
					_ = os.WriteFile(filepath.Join(dir, fmt.Sprintf("%s-%d.txt", name, width)), []byte(out), 0o600)
				}
				if name == "directory" {
					for _, old := range []string{"下次启动", "迁移配置", "原文件", "预设目录", "此设置", "daemon.out 在"} {
						if strings.Contains(out, old) {
							t.Fatalf("directory commentary %q", old)
						}
					}
				}
			}
		})
	}
}
func TestPanelVisibleColumnsAlign(t *testing.T) {
	t.Setenv("COLUMNS", "100")
	u := &UI{rep: panelFixture()}
	out := captureUniversalOutput(t, func() { u.serviceRows(u.rep.Services, false) })
	column := -1
	for _, line := range strings.Split(stripTerminal(out), "\n") {
		if idx := strings.Index(line, "PID "); idx >= 0 {
			n := dispWidth(line[:idx])
			if column < 0 {
				column = n
			}
			if n != column {
				t.Fatalf("PID columns differ: %d/%d %q", n, column, line)
			}
		}
	}
	for _, s := range []string{"e\u0301", "中文", "\x1b[32m中文\x1b[0m"} {
		if dispWidth(s) == 0 {
			t.Fatal(s)
		}
	}
	if dispWidth("e\u0301") != 1 || dispWidth(cGreen+"中文"+cReset) != 4 {
		t.Fatal("ANSI or combining width")
	}
}
