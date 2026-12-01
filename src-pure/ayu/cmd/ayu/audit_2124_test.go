//go:build linux

package main

import (
	"os/exec"
	"testing"
)

// 1.0.110（A6-P1-4）：svc.add 注入超大调参数字时，存下来的值已被钳制，
// 不会在活的守护进程上把 time.Duration 乘法溢出成负数。
func TestSvcAddClampsHugeTuneValues(t *testing.T) {
	sleepBin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("系统里没有 sleep 命令")
	}
	d := newTestDaemon(t)
	resp := d.cmdAddProgram(Request{Data: mustJSON(t, Service{
		ID: "huge", Name: "huge", Exe: sleepBin, Args: []string{"300"}, Restart: true,
		MaxRestarts: -2, BackoffMaxSec: 10000000000, StableSec: 10000000000,
		StopTimeoutSec: 10000000000, StartDelaySec: 10000000000,
	})})
	if !resp.OK {
		t.Fatalf("svc.add 应成功（钳制不拒绝），得到 %v", resp)
	}
	s, ok := d.svcByID("huge")
	if !ok {
		t.Fatal("svc.add 后应能查到服务")
	}
	if s.MaxRestarts != 0 || s.BackoffMaxSec != 0 || s.StableSec != 0 || s.StopTimeoutSec != 0 || s.StartDelaySec != 0 {
		t.Fatalf("超限调参值应被钳制为默认 0，得到 %+v", s)
	}
	// 钳制后换算不得溢出成负数：退避/稳定/停止等待都应是正的默认值。
	if s.backoffMax() <= 0 || s.stableAfter() <= 0 || s.stopTimeout() <= 0 {
		t.Fatalf("钳制后换算仍溢出/非正：backoff=%v stable=%v stop=%v", s.backoffMax(), s.stableAfter(), s.stopTimeout())
	}
	if s.maxRestarts() != defaultMaxRestarts {
		t.Fatalf("MaxRestarts=0 应按默认 8 次，得到 %d", s.maxRestarts())
	}
}

// 1.0.110（A6-P2-12）：storage set 迁到 Root 本身时不是自定义目录，
// 不写标记；已有旧标记时顺手清掉。flat→categorized 自动升级就走这条路。
func TestCmdSetStorageRootWritesNoMarker(t *testing.T) {
	d := newTestDaemon(t)
	// 先种一份陈旧标记（StorageDir == Root，1.0.109 的 flat 升级会写这种）。
	if err := writeCustomStorageMarker(d.paths, d.paths.Root); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = removeCustomStorageMarker(d.paths) })
	// 把配置改成平铺布局，模拟 runDaemon 的 flat→categorized 自动升级
	//（cmdSetStorage(Root) 在已是 categorized 时会因“未改变”提前返回，
	// 走不到标记处理；平铺布局才走到）。
	if err := d.mutate(func(c *Config) error {
		c.StorageLayout = ""
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	resp := d.cmdSetStorage(Request{Cmd: "storage.set", Args: []string{d.paths.Root}})
	if !resp.OK {
		t.Fatalf("storage set 到 Root 应成功，得到 %v", resp)
	}
	if _, ok := hasCustomStorageMarker(d.paths); ok {
		t.Fatal("迁到 Root 本身不是自定义目录，不应留自定义目录标记")
	}
}

// 1.0.110（A6-P2-12 对照）：迁到真·自定义目录时标记照写。
func TestCmdSetStorageCustomDirWritesMarker(t *testing.T) {
	d := newTestDaemon(t)
	t.Cleanup(func() { _ = removeCustomStorageMarker(d.paths) })
	custom := t.TempDir()
	resp := d.cmdSetStorage(Request{Cmd: "storage.set", Args: []string{custom}})
	if !resp.OK {
		t.Fatalf("storage set 到自定义目录应成功，得到 %v", resp)
	}
	m, ok := hasCustomStorageMarker(d.paths)
	if !ok || m.StorageDir != custom {
		t.Fatalf("迁到自定义目录应写标记，得到 %+v %v", m, ok)
	}
}
