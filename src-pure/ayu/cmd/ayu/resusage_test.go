//go:build linux

package main

import (
	"os"
	"os/exec"
	"testing"
)

func TestParseProcStat(t *testing.T) {
	// 括号后字段：3 S, 4 1, 5 12345, 6 12345, 7 0, 8 -1, 9 4194304, 10 100,
	// 11 0, 12 0, 13 0, 14 500, 15 200, 16 0, 17 0, 18 20,
	// 19 0, 20 1, 21 0, 22 123456, 23 987654321, 24 100(rss 页)
	line := "12345 (my proc) S 1 12345 12345 0 -1 4194304 100 0 0 0 500 200 0 0 20 0 1 0 123456 987654321 100 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0"
	rssKB, ok := parseProcStat([]byte(line))
	if !ok {
		t.Fatal("解析失败")
	}
	wantRSS := int64(100) * int64(os.Getpagesize()) / 1024
	if rssKB != wantRSS {
		t.Fatalf("rssKB=%d, want %d", rssKB, wantRSS)
	}
	// comm 里带括号和空格也要能解析（按最后一个 ')' 定位）。
	line2 := "12345 (a)b c) S 1 2 3 0 -1 0 0 0 0 0 10 20 0 0 0 0 0 0 0 0 5 0"
	rss2, ok := parseProcStat([]byte(line2))
	if !ok {
		t.Fatal("带括号的 comm 解析失败")
	}
	if rss2 != int64(5)*int64(os.Getpagesize())/1024 {
		t.Fatalf("rssKB=%d, want 5 页", rss2)
	}
	// 字段不够、没有括号都应失败，不崩。
	if _, ok := parseProcStat([]byte("1 (x) S 1")); ok {
		t.Fatal("过短的行应解析失败")
	}
	if _, ok := parseProcStat([]byte("no parens here")); ok {
		t.Fatal("没有括号的行应解析失败")
	}
}

func TestReadOwnRSS(t *testing.T) {
	rssKB, ok := readProcRSS(os.Getpid())
	if !ok {
		t.Fatal("读自己的 /proc/stat 失败")
	}
	if rssKB <= 0 {
		t.Fatalf("自己的 RSS 应大于 0，得到 %d KB", rssKB)
	}
}

func TestReportMemLive(t *testing.T) {
	shBin, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("系统里没有 sh")
	}
	d := newTestDaemon(t)
	resp := d.cmdAddProgram(Request{Data: mustJSON(t, Service{ID: "spin", Name: "转圈", Exe: shBin, Args: []string{"-c", "while true; do :; done"}, Restart: false})})
	if !resp.OK {
		t.Fatalf("添加失败: %s", resp.Msg)
	}
	if _, err := lockedStart(d, "spin"); err != nil {
		t.Fatalf("启动失败: %v", err)
	}
	defer lockedStop(d, "spin")
	rep := d.report()
	st, found := rep.service("spin")
	if !found || !st.Running {
		t.Fatal("服务应为运行中")
	}
	if st.MemKB <= 0 {
		t.Fatalf("内存应大于 0，得到 %d KB", st.MemKB)
	}
}
