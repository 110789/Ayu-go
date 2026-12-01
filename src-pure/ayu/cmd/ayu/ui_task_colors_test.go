//go:build linux

package main

import (
	"bufio"
	"strings"
	"testing"
)

func TestTaskIndicatorsRemainGreenOrGrayInRealRenderedOutput(t *testing.T) {
	for _, width := range []string{"24", "40", "56", "72"} {
		t.Setenv("COLUMNS", width)
		u := &UI{}
		tasks := []TaskStatus{{ID: "on", Name: "tg签到", Enabled: true, Text: "每天 08:30", LastUnix: 1, LastRC: 126}, {ID: "off", Name: "停用任务", Enabled: false, Text: "每天 09:00"}}
		out := captureUniversalOutput(t, func() { u.taskRows(tasks) })
		if !strings.Contains(out, cGreen+cBold+"●"+cReset) {
			t.Fatalf("green lamp stripped: %q", out)
		}
		if !strings.Contains(out, cDim+"○"+cReset) {
			t.Fatalf("gray lamp missing: %q", out)
		}
		if !strings.Contains(out, cRed) || !strings.Contains(out, "失败(rc=126)") {
			t.Fatal(out)
		}
		assertPanelWidth(t, out, termWidth())
	}
}
func TestTaskDetailEnabledStateKeepsColor(t *testing.T) {
	t.Setenv("COLUMNS", "56")
	rep := panelFixture()
	rep.Tasks[0].Enabled = true
	u := &UI{rep: rep, c: fixtureClient(t, rep), in: bufio.NewReader(strings.NewReader("0\n"))}
	out := captureUniversalOutput(t, func() { u.taskDetail(rep.Tasks[0].ID) })
	if !strings.Contains(out, cGreen+cBold+"● 已启用"+cReset) {
		t.Fatalf("task detail lost green %q", out)
	}
	if !strings.Contains(out, "停用任务") {
		t.Fatal(out)
	}
}
