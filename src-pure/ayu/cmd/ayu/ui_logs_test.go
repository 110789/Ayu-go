//go:build linux

package main

import (
	"path/filepath"
	"testing"
)

func TestUILogPathsFollowReportedConfiguration(t *testing.T) {
	rep := Report{Root: "/data/user-config", LogDir: "/custom/logs", LogRoot: "/custom/logs"}
	s := SvcStatus{ID: "server", Kind: "program"}
	if got := serviceReportedLogPath(rep, s); got != filepath.Join(rep.LogRoot, "自定义程序", "server.log") {
		t.Fatal(got)
	}
	s.LogDir = "/service/logs"
	if got := serviceReportedLogPath(rep, s); got != "/service/logs/server.log" {
		t.Fatal(got)
	}
	s.LogPath = "/reported/effective/server.log"
	if got := serviceReportedLogPath(rep, s); got != s.LogPath {
		t.Fatal(got)
	}
}
