//go:build linux

package main

import (
	"testing"
)

// svc.reorder（1.0.131）：服务卡片拖动排序的守护进程侧命令。
// 展示顺序即 cfg.Services 的顺序；命令收完整 ID 全排列，严格校验。

func reorderTestDaemon(t *testing.T, ids ...string) *Daemon {
	t.Helper()
	d := newTestDaemon(t)
	for _, id := range ids {
		resp := d.cmdAddProgram(Request{Data: mustJSON(t, Service{ID: id, Name: id, StartCmd: "true"})})
		if !resp.OK {
			t.Fatalf("添加服务 %s 失败: %s", id, resp.Msg)
		}
	}
	return d
}

func reportServiceIDs(d *Daemon) []string {
	rep := d.report()
	ids := make([]string, 0, len(rep.Services))
	for _, s := range rep.Services {
		ids = append(ids, s.ID)
	}
	return ids
}

func diskServiceIDs(t *testing.T, d *Daemon) []string {
	t.Helper()
	c, _, err := readConfigAtPaths(d.paths)
	if err != nil {
		t.Fatalf("读回磁盘配置失败: %v", err)
	}
	ids := make([]string, 0, len(c.Services))
	for _, s := range c.Services {
		ids = append(ids, s.ID)
	}
	return ids
}

func equalIDs(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestSvcReorderValidPermutation(t *testing.T) {
	d := reorderTestDaemon(t, "aaa", "bbb", "ccc")
	resp := d.dispatch(Request{Cmd: "svc.reorder", Data: mustJSON(t, []string{"ccc", "aaa", "bbb"})})
	if !resp.OK {
		t.Fatalf("重排失败: %s", resp.Msg)
	}
	want := []string{"ccc", "aaa", "bbb"}
	if got := reportServiceIDs(d); !equalIDs(got, want) {
		t.Fatalf("report 顺序不对: 得到 %v，想要 %v", got, want)
	}
	if got := diskServiceIDs(t, d); !equalIDs(got, want) {
		t.Fatalf("磁盘配置顺序不对: 得到 %v，想要 %v", got, want)
	}
}

func TestSvcReorderViaArgs(t *testing.T) {
	d := reorderTestDaemon(t, "aaa", "bbb", "ccc")
	resp := d.dispatch(Request{Cmd: "svc.reorder", Args: []string{"ccc", "bbb", "aaa"}})
	if !resp.OK {
		t.Fatalf("Args 方式重排失败: %s", resp.Msg)
	}
	if got := reportServiceIDs(d); !equalIDs(got, []string{"ccc", "bbb", "aaa"}) {
		t.Fatalf("report 顺序不对: 得到 %v", got)
	}
}

func TestSvcReorderUnknownIDRejected(t *testing.T) {
	d := reorderTestDaemon(t, "aaa", "bbb", "ccc")
	resp := d.dispatch(Request{Cmd: "svc.reorder", Data: mustJSON(t, []string{"ccc", "aaa", "zzz"})})
	if resp.OK {
		t.Fatal("未知服务 ID 应该被拒绝")
	}
	want := []string{"aaa", "bbb", "ccc"}
	if got := reportServiceIDs(d); !equalIDs(got, want) {
		t.Fatalf("拒绝后顺序被改动: 得到 %v，想要 %v", got, want)
	}
	if got := diskServiceIDs(t, d); !equalIDs(got, want) {
		t.Fatalf("拒绝后磁盘配置被改动: 得到 %v，想要 %v", got, want)
	}
}

func TestSvcReorderDuplicateIDRejected(t *testing.T) {
	d := reorderTestDaemon(t, "aaa", "bbb", "ccc")
	resp := d.dispatch(Request{Cmd: "svc.reorder", Data: mustJSON(t, []string{"ccc", "aaa", "aaa"})})
	if resp.OK {
		t.Fatal("重复服务 ID 应该被拒绝")
	}
	want := []string{"aaa", "bbb", "ccc"}
	if got := reportServiceIDs(d); !equalIDs(got, want) {
		t.Fatalf("拒绝后顺序被改动: 得到 %v，想要 %v", got, want)
	}
}

func TestSvcReorderMissingIDRejected(t *testing.T) {
	d := reorderTestDaemon(t, "aaa", "bbb", "ccc")
	resp := d.dispatch(Request{Cmd: "svc.reorder", Data: mustJSON(t, []string{"ccc", "aaa"})})
	if resp.OK {
		t.Fatal("缺失服务 ID 应该被拒绝")
	}
	want := []string{"aaa", "bbb", "ccc"}
	if got := reportServiceIDs(d); !equalIDs(got, want) {
		t.Fatalf("拒绝后顺序被改动: 得到 %v，想要 %v", got, want)
	}
}

func TestSvcReorderEmptyRejected(t *testing.T) {
	d := reorderTestDaemon(t, "aaa", "bbb", "ccc")
	for _, req := range []Request{
		{Cmd: "svc.reorder", Data: mustJSON(t, []string{})},
		{Cmd: "svc.reorder"},
	} {
		resp := d.dispatch(req)
		if resp.OK {
			t.Fatalf("空列表应该被拒绝: %+v", req)
		}
	}
	want := []string{"aaa", "bbb", "ccc"}
	if got := reportServiceIDs(d); !equalIDs(got, want) {
		t.Fatalf("拒绝后顺序被改动: 得到 %v，想要 %v", got, want)
	}
}

func TestSvcReorderBadDataRejected(t *testing.T) {
	d := reorderTestDaemon(t, "aaa", "bbb", "ccc")
	resp := d.dispatch(Request{Cmd: "svc.reorder", Data: mustJSON(t, map[string]string{"aaa": "bbb"})})
	if resp.OK {
		t.Fatal("非数组参数应该被拒绝")
	}
	if got := reportServiceIDs(d); !equalIDs(got, []string{"aaa", "bbb", "ccc"}) {
		t.Fatalf("拒绝后顺序被改动: 得到 %v", got)
	}
}
