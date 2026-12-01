//go:build linux

package main

import (
	"os/exec"
	"syscall"
	"testing"
	"time"
)

func mustSaveTest(t *testing.T, d *Daemon, s Service) {
	t.Helper()
	if r := d.cmdAddProgram(Request{Data: mustJSON(t, s)}); !r.OK {
		t.Fatal(r.Msg)
	}
}

func runningTest(d *Daemon, id string) bool {
	s, ok := d.svcByID(id)
	if !ok {
		return false
	}
	return len(d.pidsOf(s)) > 0
}

func TestColdStartSuperviseOnceSkipsRecovery(t *testing.T) {
	d := newTestDaemon(t)
	exe, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("no sleep")
	}
	mustSaveTest(t, d, Service{ID: "auto", Name: "Auto", Exe: exe, Args: []string{"300"}, Dir: "/tmp", Auto: true, Restart: true})
	d.mu.Lock()
	d.coldStart = true
	d.desired["auto"] = true
	d.mu.Unlock()
	// 冷启动阶段 superviseOnce 不应启动任何进程。
	d.superviseOnce()
	time.Sleep(200 * time.Millisecond)
	if runningTest(d, "auto") {
		t.Fatal("cold start should not trigger crash recovery")
	}
}

func TestBootSequenceClearsColdStart(t *testing.T) {
	d := newTestDaemon(t)
	d.mu.Lock()
	d.coldStart = true
	d.mu.Unlock()
	d.bootSequence()
	d.mu.Lock()
	cold := d.coldStart
	d.mu.Unlock()
	if cold {
		t.Fatal("boot sequence should clear cold start")
	}
}

func TestColdStartDoesNotRestoreDeadProcessAsRunning(t *testing.T) {
	d := newTestDaemon(t)
	d.mu.Lock()
	d.procs["dead"] = procInfo{PID: 999999, Start: "0"}
	d.desired["dead"] = true
	d.mu.Unlock()
	d.saveState()

	// 模拟手机重启：让保存的 BootID 与当前系统不同。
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
	_, tracked := next.procs["dead"]
	next.mu.Unlock()
	if !cold || tracked {
		t.Fatalf("cold start should not track dead pid: cold=%v tracked=%v", cold, tracked)
	}
}

func TestAdoptedProcessSurvivesManagerRestartWithoutBootRestart(t *testing.T) {
	d := newTestDaemon(t)
	exe, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("no sleep")
	}
	mustSaveTest(t, d, Service{ID: "adopted", Name: "Adopted", Exe: exe, Args: []string{"300"}, Dir: "/tmp", Restart: true})
	if _, err := lockedStart(d, "adopted"); err != nil {
		t.Fatal(err)
	}
	before := d.pidsOf(Service{ID: "adopted"})
	if len(before) != 1 {
		t.Fatal(before)
	}
	d.saveState()

	next, err := newDaemon(d.paths)
	if err != nil {
		t.Fatal(err)
	}
	after := next.pidsOf(Service{ID: "adopted"})
	if len(after) != 1 || after[0] != before[0] {
		t.Fatalf("adopted pid changed: %v -> %v", before, after)
	}
	next.mu.Lock()
	cold := next.coldStart
	next.mu.Unlock()
	if cold {
		t.Fatal("adopted live process should not mark cold start")
	}
	// 停止接管的服务，避免测试清理时进程仍持有日志目录。
	if _, err := lockedStop(next, "adopted"); err != nil {
		t.Fatal(err)
	}
	_ = syscall.Kill(before[0], syscall.SIGKILL)
}
