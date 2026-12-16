//go:build linux

package main

import (
	"fmt"
	"os"
	"syscall"
	"testing"
	"time"
)

// 1.0.194 应用服务存活按包名进程判定：启动命令退出不等于应用退出，
// 包名进程在跑不重复启动；包名进程消失无守护不复活、有守护拉起。
func TestAppPackageAliveNotLauncher(t *testing.T) {
	pkg := fmt.Sprintf("com.example.music%d", os.Getpid())
	d := newTestDaemon(t)
	// 启动命令：后台拉起 argv0=包名 的进程后立即退出（模拟 monkey）。
	start := fmt.Sprintf("bash -c 'exec -a %s sleep 300' >/dev/null 2>&1 &", pkg)
	addSvc(t, d, Service{ID: "music", Name: "Music", Kind: "app", AppPackage: pkg, StartCmd: start})
	defer func() {
		for _, pid := range scanAppPackage(pkg) {
			syscall.Kill(pid, syscall.SIGKILL)
		}
	}()
	if r := d.dispatch(Request{Cmd: "start", Args: []string{"music"}}); !r.OK {
		t.Fatal(r.Msg)
	}
	waitFor(t, "包名进程出现", 10*time.Second, func() bool { return len(scanAppPackage(pkg)) > 0 })
	s, _ := d.svcByID("music")
	if len(d.pidsOf(s)) == 0 {
		t.Fatal("启动命令退出后包名进程在跑，pidsOf 不应为空")
	}
	// 多轮监督/条件检查不重复启动：包名进程始终只有一个。
	for i := 0; i < 3; i++ {
		d.superviseOnce()
		d.featureTick(time.Now())
		time.Sleep(200 * time.Millisecond)
	}
	if got := scanAppPackage(pkg); len(got) != 1 {
		t.Fatalf("不应重复启动，包名进程=%v", got)
	}
	// 退出原因不应被启动命令的退出码污染。
	d.mu.Lock()
	exit := d.exits["music"]
	d.mu.Unlock()
	if exit != "" {
		t.Fatalf("启动命令退出不应记为服务退出: %q", exit)
	}
	// 外杀包名进程、无崩溃守护：不复活。
	for _, pid := range scanAppPackage(pkg) {
		syscall.Kill(pid, syscall.SIGKILL)
	}
	waitFor(t, "包名进程消失", 10*time.Second, func() bool { return len(scanAppPackage(pkg)) == 0 })
	for i := 0; i < 3; i++ {
		d.superviseOnce()
		d.featureTick(time.Now())
		time.Sleep(200 * time.Millisecond)
	}
	if got := scanAppPackage(pkg); len(got) != 0 {
		t.Fatalf("无守护外杀不应复活，包名进程=%v", got)
	}
}
