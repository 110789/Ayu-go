//go:build linux

package main

import (
	"encoding/json"
	"os/exec"
	"testing"
)

// 1.0.205：服务分组字段透传——svc.add 带 group 存下、只发 id+group
// 部分更新改组不清其它字段、status 报告带 group。
func TestServiceGroupPassthrough(t *testing.T) {
	sleepBin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("系统里没有 sleep 命令")
	}
	d := newTestDaemon(t)
	resp := d.cmdAddProgram(Request{Data: mustJSON(t, Service{
		ID: "g1", Name: "g1", Exe: sleepBin, Args: []string{"300"}, Group: "网络代理",
	})})
	if !resp.OK {
		t.Fatalf("svc.add 应成功，得到 %v", resp)
	}
	// 只发 id+group 改组，其它字段原样保留。
	data, _ := json.Marshal(map[string]string{"id": "g1", "group": "应用工具"})
	resp = d.cmdAddProgram(Request{Data: data})
	if !resp.OK {
		t.Fatalf("部分更新分组应成功，得到 %v", resp)
	}
	s, ok := d.svcByID("g1")
	if !ok || s.Group != "应用工具" || s.Exe != sleepBin {
		t.Fatalf("分组应更新且其它字段保留，得到 %+v %v", s, ok)
	}
	rep := d.report()
	found := false
	for _, st := range rep.Services {
		if st.ID == "g1" && st.Group == "应用工具" {
			found = true
		}
	}
	if !found {
		t.Fatal("status 报告应带 group")
	}
}
