//go:build linux

package main

import (
	"strings"
	"testing"
)

func TestUnifiedStorageUIShowsCommonDirectoryAndServices(t *testing.T) {
	rep := Report{Root: "/original/data", StorageDir: "/shared/我的目录", ConfigPath: "/shared/我的目录/ayu.json", Services: []SvcStatus{{ID: "proxy", Name: "透明代理", Running: true, PIDs: []int{1234}}}}
	u := &UI{rep: rep}
	out := captureUniversalOutput(t, u.drawMain)
	for _, want := range []string{"更换配置目录", "/shared/我的目录", "透明代理", "运行中", "1234"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q: %s", want, out)
		}
	}
	if got := reportConfigPath(rep, Paths{Root: "/old"}); got != rep.ConfigPath {
		t.Fatal(got)
	}
	// 1.0.118 起：服务自填的日志目录优先于统一存放目录，展示的也是它。
	if got := serviceReportedLogPath(rep, SvcStatus{ID: "proxy", LogDir: "/old/log"}); got != "/old/log/proxy.log" {
		t.Fatal(got)
	}
	if got := taskReportedLogPath(rep, TaskStatus{ID: "job"}); got != "/shared/我的目录/task-job.log" {
		t.Fatal(got)
	}
	if got := taskReportedLogPath(rep, TaskStatus{ID: "job", LogPath: "/old/actual.log"}); got != "/old/actual.log" {
		t.Fatal(got)
	}
}
