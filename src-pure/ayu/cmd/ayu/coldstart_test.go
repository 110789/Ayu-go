//go:build linux

package main

import (
	"os"
	"testing"
)

func TestColdStartFlagDetectedWhenNoLiveProcess(t *testing.T) {
	d := newTestDaemon(t)
	d.mu.Lock()
	d.procs["gone"] = procInfo{PID: 999999, Start: "0"}
	d.desired["gone"] = true
	d.mu.Unlock()
	d.saveState()
	// 模拟手机重启：状态里的 BootID 与当前系统不同。
	var st stateFile
	if err := readJSONFile(d.paths.StateFile(), &st); err != nil {
		t.Fatal(err)
	}
	st.BootID = "different-boot-id"
	if err := writeJSONFile(d.paths.StateFile(), st); err != nil {
		t.Fatal(err)
	}

	next, err := newDaemon(d.paths)
	if err != nil {
		t.Fatal(err)
	}
	next.mu.Lock()
	cold := next.coldStart
	desired := next.desired["gone"]
	next.mu.Unlock()
	if !cold {
		t.Fatal("different boot id should mark cold start")
	}
	if desired {
		t.Fatal("cold start should not restore desired for dead service")
	}
}

func TestColdStartFlagClearedWhenAliveProcessFound(t *testing.T) {
	d := newTestDaemon(t)
	self := procStartTime(os.Getpid())
	d.mu.Lock()
	d.procs["alive"] = procInfo{PID: os.Getpid(), Start: self}
	d.desired["alive"] = true
	d.mu.Unlock()
	d.saveState()

	next, err := newDaemon(d.paths)
	if err != nil {
		t.Fatal(err)
	}
	next.mu.Lock()
	cold := next.coldStart
	desired := next.desired["alive"]
	next.mu.Unlock()
	if cold {
		t.Fatal("same boot id should not mark cold start")
	}
	if !desired {
		t.Fatal("live adopted process should keep desired")
	}
}
