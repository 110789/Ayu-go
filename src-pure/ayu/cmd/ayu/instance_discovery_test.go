//go:build linux

package main

import (
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"ayu/internal/store"
)

func TestRememberedSelectionIsPerRootAndUser(t *testing.T) {
	rootA := t.TempDir()
	rootB := t.TempDir()
	a, b := selectionFilePath(rootA, 0), selectionFilePath(rootA, 1234)
	if a == b || !strings.HasPrefix(a, rootA+"/") {
		t.Fatal(a, b)
	}
	if c := selectionFilePath(rootB, 0); a == c {
		t.Fatal(a, c)
	}
	if dir, err := readSelection(a); err != nil || dir != "" {
		t.Fatal(dir, err)
	}
	target := t.TempDir()
	if err := store.WriteJSON(a, directorySelection{Root: target}); err != nil {
		t.Fatal(err)
	}
	if got, err := readSelection(a); err != nil || got != target {
		t.Fatal(got, err)
	}
	if err := os.WriteFile(a, []byte(`{"root":"relative"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readSelection(a); err == nil {
		t.Fatal("relative saved path accepted")
	}
	_ = os.Remove(a)
	if err := os.Symlink(b, a); err != nil {
		t.Fatal(err)
	}
	if _, err := readSelection(a); err == nil {
		t.Fatal("symlink selection accepted")
	}
}

func TestDaemonRootParsingRejectsUnrelatedProcesses(t *testing.T) {
	root := t.TempDir()
	for _, args := range [][]string{{"Ayu-go", "--dir", root, "daemon"}, {"Ayu-go", "--dir=" + root, "daemon"}, {"Ayu-go", "-d", root, "daemon"}, {"Ayu-go", "--dir", root, "daemon", "extra"}} {
		if got := parseDaemonRoot(0, args); got != root {
			t.Fatal(args, got)
		}
	}
	for _, args := range [][]string{{"sh", "-c", "Ayu-go --dir /x daemon"}, {"Ayu-go", "--dir", "relative", "daemon"}, {"Ayu-go", "--dir", root, "status"}} {
		if got := parseDaemonRoot(0, args); got != "" {
			t.Fatal(args, got)
		}
	}
}

// 1.0.116（A7-P2-7）：经 AYU_ROOT 环境变量启动、无 --dir 的守护进程，
// 用该进程的 /proc/<pid>/environ 补认；非守护进程 argv（没有 daemon
// 标记）即使带 AYU_ROOT 也不认。
func TestDaemonRootParsingFallsBackToEnviron(t *testing.T) {
	root := t.TempDir()
	sleepBin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("系统里没有 sleep 命令")
	}
	cmd := exec.Command(sleepBin, "30")
	cmd.Env = append(os.Environ(), "AYU_ROOT="+root)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()
	waitChildExec(t, cmd.Process.Pid)
	if got := parseDaemonRoot(cmd.Process.Pid, []string{"Ayu-go", "daemon"}); got != root {
		t.Fatalf("无 --dir 时应从 environ 的 AYU_ROOT 补认，得到 %q", got)
	}
	if got := parseDaemonRoot(cmd.Process.Pid, []string{"Ayu-go", "status"}); got != "" {
		t.Fatalf("非 daemon argv 不应从 environ 补认，得到 %q", got)
	}
	if got := parseDaemonRoot(cmd.Process.Pid, []string{"Ayu-go", "--dir", root, "daemon"}); got != root {
		t.Fatalf("--dir 仍优先，得到 %q", got)
	}
}

func TestDirectoryAliasesShareSocketAndManagedIdentity(t *testing.T) {
	root := t.TempDir()
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	if (Paths{Root: root}).Sock() != (Paths{Root: alias}).Sock() {
		t.Fatal("alias got different sockets")
	}
	if !sameManagedDirectory(root, alias) {
		t.Fatal("same directory not recognized")
	}
}

func TestLaunchGuardSerializesCompetingOpenOperations(t *testing.T) {
	p := Paths{Root: t.TempDir()}
	first, err := acquireLaunchGuard(p)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	acquired := make(chan bool, 1)
	go func() {
		second, err := acquireLaunchGuard(p)
		if err == nil {
			defer second.Close()
		}
		acquired <- err == nil
	}()
	select {
	case <-acquired:
		t.Fatal("second launch guard passed while first held")
	case <-time.After(100 * time.Millisecond):
	}
	_ = first.Close()
	select {
	case ok := <-acquired:
		if !ok {
			t.Fatal("waiting launch failed")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waiting launch never resumed")
	}
}

func TestLaunchGuardClearsStaleSocket(t *testing.T) {
	// 文件系统 socket：上一任已死、文件残留时应探活清掉、立即抢到。
	// （生产环境的守卫是抽象 socket，内核自动回收，没有残留文件；
	// 这里测的是 listenLaunchGuardOnce 的文件路径分支。）
	// 注意：net.Listener.Close 会删掉 socket 文件，模拟不了残留，
	// 得用 syscall 直接 bind 再关 fd，文件才会留在原地。
	addr := filepath.Join(t.TempDir(), "launch.sock")
	fd, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Bind(fd, &syscall.SockaddrUnix{Name: addr}); err != nil {
		_ = syscall.Close(fd)
		t.Fatal(err)
	}
	_ = syscall.Close(fd)
	if _, err := os.Stat(addr); err != nil {
		t.Fatal(err)
	}
	ln, err := listenLaunchGuardOnce(addr)
	if err != nil {
		t.Fatal("stale launch socket not cleared:", err)
	}
	defer ln.Close()
}

func TestLaunchGuardLiveHolderStaysBusy(t *testing.T) {
	addr := filepath.Join(t.TempDir(), "launch.sock")
	holder, err := net.Listen("unix", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	if _, err := listenLaunchGuardOnce(addr); !errors.Is(err, errLaunchGuardBusy) {
		t.Fatalf("live holder: got %v, want busy", err)
	}
}
