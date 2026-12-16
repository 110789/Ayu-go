//go:build linux

package main

import (
	"bytes"
	"fmt"
	"log"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// syncBuf 是并发安全的日志捕获缓冲（reap/重启 goroutine 也会写日志）。
type syncBuf struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func captureLog(d *Daemon) *syncBuf {
	b := &syncBuf{}
	d.lg = log.New(b, "", 0)
	return b
}

func killPkg(pkg string) {
	for _, pid := range scanAppPackage(pkg) {
		syscall.Kill(pid, syscall.SIGKILL)
	}
}

// 1.0.195 划卡场景：应用服务本轮已启动、包名进程被外部杀掉、
// 没开崩溃守护，多轮监督/条件检查不拉起，日志记一行不拉起且
// 只记一次；之后进程被外部重新拉起（系统重启应用）记来源外部，
// 同样只记一次。
func TestAppSwipeKillNoReviveLogSource(t *testing.T) {
	pkg := fmt.Sprintf("com.example.swipe%d", os.Getpid())
	d := newTestDaemon(t)
	logs := captureLog(d)
	start := fmt.Sprintf("bash -c 'exec -a %s sleep 300' >/dev/null 2>&1 &", pkg)
	addSvc(t, d, Service{ID: "music", Name: "Music", Kind: "app", AppPackage: pkg, StartCmd: start, Log: true})
	defer killPkg(pkg)
	if r := d.dispatch(Request{Cmd: "start", Args: []string{"music"}}); !r.OK {
		t.Fatal(r.Msg)
	}
	waitFor(t, "包名进程出现", 10*time.Second, func() bool { return len(scanAppPackage(pkg)) > 0 })
	for i := 0; i < 2; i++ {
		d.superviseOnce()
		d.featureTick(time.Now())
	}
	if strings.Contains(logs.String(), "来源外部") {
		t.Fatalf("Ayu-go 拉起的进程不应记来源外部:\n%s", logs.String())
	}
	// 划卡杀掉包名进程。
	killPkg(pkg)
	waitFor(t, "包名进程消失", 10*time.Second, func() bool { return len(scanAppPackage(pkg)) == 0 })
	for i := 0; i < 3; i++ {
		backdateAppGone(d, "music") // 1.0.198：模拟隔开的观察轮次
		d.superviseOnce()
		d.featureTick(time.Now())
		time.Sleep(200 * time.Millisecond)
	}
	if got := scanAppPackage(pkg); len(got) != 0 {
		t.Fatalf("无守护划卡杀后不应复活，包名进程=%v", got)
	}
	if strings.Contains(logs.String(), "进程已退出") || strings.Contains(logs.String(), "来源外部") {
		t.Fatalf("日志只留结果行，不应记进程出现/消失细节:\n%s", logs.String())
	}
	d.mu.Lock()
	phase := d.feat.phase["music"]
	d.mu.Unlock()
	if phase != phaseStarted {
		t.Fatalf("划卡杀后阶段应保持 started，得到 %q", phase)
	}
	// 外部把应用重新拉起（如系统 START_STICKY 重启）：记来源外部。
	ext := exec.Command("bash", "-c", fmt.Sprintf("exec -a %s sleep 300", pkg))
	if err := ext.Start(); err != nil {
		t.Fatal(err)
	}
	defer ext.Process.Kill()
	waitFor(t, "外部包名进程出现", 10*time.Second, func() bool { return len(scanAppPackage(pkg)) > 0 })
	for i := 0; i < 3; i++ {
		d.superviseOnce()
		d.featureTick(time.Now())
		time.Sleep(100 * time.Millisecond)
	}
	if got := scanAppPackage(pkg); len(got) != 1 {
		t.Fatalf("外部进程在跑时不应重复拉起，包名进程=%v", got)
	}
	if strings.Contains(logs.String(), "来源外部") {
		t.Fatalf("日志只留结果行，不应记来源细节:\n%s", logs.String())
	}
}

// 1.0.195 开崩溃守护：划卡杀掉包名进程后监督拉起，且不记
// “不自动拉起”/“来源外部”。
func TestAppSwipeKillWithRestartRevives(t *testing.T) {
	pkg := fmt.Sprintf("com.example.guard%d", os.Getpid())
	d := newTestDaemon(t)
	logs := captureLog(d)
	start := fmt.Sprintf("bash -c 'exec -a %s sleep 300' >/dev/null 2>&1 &", pkg)
	addSvc(t, d, Service{ID: "music", Name: "Music", Kind: "app", AppPackage: pkg, StartCmd: start, Log: true, Restart: true})
	defer killPkg(pkg)
	if r := d.dispatch(Request{Cmd: "start", Args: []string{"music"}}); !r.OK {
		t.Fatal(r.Msg)
	}
	waitFor(t, "包名进程出现", 10*time.Second, func() bool { return len(scanAppPackage(pkg)) > 0 })
	d.superviseOnce()
	killPkg(pkg)
	waitFor(t, "包名进程消失", 10*time.Second, func() bool { return len(scanAppPackage(pkg)) == 0 })
	d.superviseOnce()
	waitFor(t, "崩溃守护拉起包名进程", 15*time.Second, func() bool { return len(scanAppPackage(pkg)) > 0 })
	d.superviseOnce()
	d.featureTick(time.Now())
	if strings.Contains(logs.String(), "不自动拉起") {
		t.Fatalf("开守护不应记不拉起:\n%s", logs.String())
	}
	if strings.Contains(logs.String(), "来源外部") {
		t.Fatalf("守护拉起不应记来源外部:\n%s", logs.String())
	}
}

// 1.0.195 等门段：phase=waiting 且进程已在跑时转 phaseStarted
// 不删阶段；之后划卡杀掉、无守护不复活。
func TestWaitingRunningBecomesStarted(t *testing.T) {
	pkg := fmt.Sprintf("com.example.waiting%d", os.Getpid())
	d := newTestDaemon(t)
	logs := captureLog(d)
	start := fmt.Sprintf("bash -c 'exec -a %s sleep 300' >/dev/null 2>&1 &", pkg)
	addSvc(t, d, Service{ID: "music", Name: "Music", Kind: "app", AppPackage: pkg, StartCmd: start, Log: true})
	defer killPkg(pkg)
	// 进程先在跑（外部拉起），服务处于等门阶段、期望运行。
	ext := exec.Command("bash", "-c", fmt.Sprintf("exec -a %s sleep 300", pkg))
	if err := ext.Start(); err != nil {
		t.Fatal(err)
	}
	defer ext.Process.Kill()
	waitFor(t, "包名进程出现", 10*time.Second, func() bool { return len(scanAppPackage(pkg)) > 0 })
	f := d.features()
	d.mu.Lock()
	d.desired["music"] = true
	f.phase["music"] = phaseWaiting
	d.mu.Unlock()
	d.featureTick(time.Now())
	d.mu.Lock()
	phase := d.feat.phase["music"]
	d.mu.Unlock()
	if phase != phaseStarted {
		t.Fatalf("waiting+进程在跑应转 started，得到 %q", phase)
	}
	if got := scanAppPackage(pkg); len(got) != 1 {
		t.Fatalf("不应重复拉起，包名进程=%v", got)
	}
	killPkg(pkg)
	waitFor(t, "包名进程消失", 10*time.Second, func() bool { return len(scanAppPackage(pkg)) == 0 })
	for i := 0; i < 3; i++ {
		backdateAppGone(d, "music") // 1.0.198：模拟隔开的观察轮次
		d.superviseOnce()
		d.featureTick(time.Now())
		time.Sleep(100 * time.Millisecond)
	}
	if got := scanAppPackage(pkg); len(got) != 0 {
		t.Fatalf("阶段转 started 后划卡杀不应复活，包名进程=%v", got)
	}
	if strings.Contains(logs.String(), "进程已退出") || strings.Contains(logs.String(), "来源外部") {
		t.Fatalf("日志只留结果行，不应记进程出现/消失细节:\n%s", logs.String())
	}
}

// 1.0.195 条件首评假翻转：phase=started、没开崩溃守护、进程
// 不在跑时，条件评估即使当成翻转也不拉起。
func TestCondFirstEvalStartedNoRestartNoRevive(t *testing.T) {
	d := newTestDaemon(t)
	now := time.Now()
	addSvc(t, d, Service{
		ID: "cond", Name: "Cond", Auto: true,
		CondTimeStart: now.Add(-time.Hour).Format("15:04"),
		CondTimeEnd:   now.Add(time.Hour).Format("15:04"),
	})
	f := d.features()
	d.mu.Lock()
	d.desired["cond"] = true
	f.phase["cond"] = phaseStarted
	d.mu.Unlock()
	d.featureTick(now)
	time.Sleep(300 * time.Millisecond)
	s, _ := d.svcByID("cond")
	if got := d.pidsOf(s); len(got) != 0 {
		t.Fatalf("started+无守护不应被条件首评拉起，进程=%v", got)
	}
}
