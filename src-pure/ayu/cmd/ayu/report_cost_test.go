//go:build linux

package main

import (
	"net"
	"os"
	"testing"
	"time"
)

// 报告成本实测：5 个带端口服务（端口全由测试进程持有、服务进程记测试
// 进程 PID），冷报告与热报告的耗时对比。只用 report() 与既有测试辅助，
// 不引用 2.1.33 的新符号，以便在 1.0.132（旧逻辑）与 1.0.133（新逻辑）
// 两棵树上都跑出前后对比数字。
func TestReportPortCost(t *testing.T) {
	d := newTestDaemon(t)
	me := os.Getpid()
	ids := []string{"svc-a", "svc-b", "svc-c", "svc-d", "svc-e"}
	var listeners []net.Listener
	for _, id := range ids {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		listeners = append(listeners, ln)
		port := ln.Addr().(*net.TCPAddr).Port
		if err := d.mutate(func(c *Config) error {
			c.Services = append(c.Services, Service{ID: id, Name: id, Port: port, Restart: true})
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		start := procStartTime(me)
		if start == "" {
			t.Fatal("读不到测试进程的启动时间")
		}
		d.mu.Lock()
		d.procs[id] = procInfo{PID: me, Start: start}
		d.mu.Unlock()
	}
	defer func() {
		for _, ln := range listeners {
			ln.Close()
		}
	}()

	// 冷报告（第 1 份）：缓存是空的。
	start := time.Now()
	rep := d.report()
	cold := time.Since(start)
	for _, st := range rep.Services {
		if !st.PortUp {
			t.Fatalf("cold report: service %s should be PortUp", st.ID)
		}
	}
	// 热报告：缓存已建好，取 200 份的平均。
	const warmN = 200
	start = time.Now()
	for i := 0; i < warmN; i++ {
		rep = d.report()
	}
	warmAvg := time.Since(start) / warmN
	for _, st := range rep.Services {
		if !st.PortUp {
			t.Fatalf("warm report: service %s should be PortUp", st.ID)
		}
	}
	t.Logf("report cost: cold=%v warm_avg=%v services=%d", cold, warmAvg, len(ids))
}
