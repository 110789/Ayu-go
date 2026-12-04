package main

// 监督与开机启动竞态（1.0.159）的回归测试。
//
// 复现场景（用户 2026-12-04 18:06–18:08 日志，1.0.158/守护进程
// 2.1.44）：用户先停掉全部服务、卸载、重装 1.0.158、导入配置、
// 打开 App。此时并没有“已在运行的孤儿进程”可认领（1.0.157 的
// adoptRunningAtStartup 正确地什么也没找到），bug 还是复现了：
// 守护进程启动时配置还是空的（配置是之后才导入的），bootSequence
// 瞬间跑完、coldStart 解除；配置导入后重载的 addedAuto 路径异步
// 拉起自启服务（无延迟门、无监督协同），监督在拉起途中看到
// desired=true、pidsOf 为空，就当成崩溃排重启；重启 goroutine
// 又在拉起前删掉 procs 登记，pidsOf 再也认不出刚拉起来的活进程，
// 端口守卫把它当外来进程拦下，无限循环（Ayu 8080）；AdGuard 的
// 脚本退后真身出现得慢，waitReady 第一拍没扫到就判“启动后退出”。
//
// 三个测试各钉一个根因（F1/F2/F4），关闭对应修法时必须失败。

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// TestBootRaceSupervisionSkipsStartingService（F1）：配置导入后
// addedAuto 正在拉起自启服务时，监督器必须跳过它，不能把它当成
// 意外退出排重启；拉起来之后监督器要认出它，也不能进重启循环。
func TestBootRaceSupervisionSkipsStartingService(t *testing.T) {
	sleepBin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("系统里没有 sleep 命令")
	}
	d := logsTestDaemon(t)
	s := Service{ID: "race-boot", Name: "RaceBoot", Kind: "program", Exe: sleepBin, Args: []string{"300"}, Auto: true, Restart: true}
	addTestService(t, d, s)

	// 模拟 bootSequence 已结束（coldStart 解除，例如启动时配置还是
	// 空的、配置是之后才导入的），监督门不再拦着。
	d.mu.Lock()
	d.coldStart = false
	d.mu.Unlock()

	// bootStartFn 注入：拉起先卡住（模拟 startSvc 还没登记 procs
	// 的窗口），放行后再走真正的 startSvc，并把结果发出来——
	// 测试必须等 startSvc 完整跑完（waitReady 结束）再断言和清理，
	// 否则 lockedStop 会撞上还在 waitReady 里的 startSvc。
	entered := make(chan struct{})
	unblock := make(chan struct{})
	startDone := make(chan error, 1)
	var enterOnce sync.Once
	d.bootStartFn = func(id string) (string, error) {
		enterOnce.Do(func() { close(entered) })
		<-unblock
		msg, err := d.startSvc(id, false)
		startDone <- err
		return msg, err
	}
	// addedAuto 路径：异步拉起（goBootStartWithRetry）。
	d.goBootStartWithRetry(s.ID)
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("bootStartWithRetry 没有开始拉起")
	}
	// 拉起途中监督跑一轮：绝不能把它当崩溃。
	d.superviseOnce()
	d.mu.Lock()
	_, hasRestart := d.rst[s.ID]
	d.mu.Unlock()
	if hasRestart {
		t.Fatal("拉起途中监督器不应排重启（应跳过正在拉起的服务）")
	}
	// 放行拉起，等 startSvc 完整跑完（waitReady 结束）再断言。
	close(unblock)
	select {
	case err := <-startDone:
		if err != nil {
			t.Fatalf("拉起应成功，得到错误: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("startSvc 没有在 5 秒内完成")
	}
	stored, _ := d.svcByID(s.ID)
	orig := d.pidsOf(stored)
	if len(orig) != 1 {
		t.Fatalf("拉起后应恰好一个进程，得到 %v", orig)
	}
	t.Cleanup(func() { _ = syscall.Kill(orig[0], syscall.SIGKILL) })
	d.superviseOnce()
	d.mu.Lock()
	_, hasRestart = d.rst[s.ID]
	d.mu.Unlock()
	if hasRestart {
		t.Fatal("拉起来之后监督器不应排重启")
	}
	if pids := d.pidsOf(stored); len(pids) != 1 || pids[0] != orig[0] {
		t.Fatalf("监督后进程应仍是 %d，得到 %v", orig[0], pids)
	}
	if _, err := lockedStop(d, s.ID); err != nil {
		t.Fatal(err)
	}
}

// TestRestartDoesNotDeleteLiveProcs（F2）：重启 goroutine 在退避
// 到期后拉起之前，必须先复核存活——服务已被别的路径拉起来时，
// 绝不能删 procs 登记、绝不能再拉一个副本。
//
// 场景特意做成“pidsOf 认不出来”：服务用 StartCmd 直接 exec 一个
// 睡眠副本，真身的 exe 是副本路径，与配置的 Exe（系统 sleep）
// 不一致——端口/Match/脚本扫描都认不出它，唯一能认出它的是 procs
// 登记。F2 删了登记，startSvc 就会再拉一个副本（真实故障里 Ayu
// 就是这么撞上端口守卫的：pidsOf 认不出活进程，端口守卫把它当外
// 来进程拦下）。
func TestRestartDoesNotDeleteLiveProcs(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("系统里没有 sh")
	}
	sleepBin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("系统里没有 sleep 命令")
	}
	d := logsTestDaemon(t)
	dir := t.TempDir()
	sleepCopy := copySleep(t, dir)
	s := Service{ID: "race-restart", Name: "RaceRestart", Kind: "program", Exe: sleepBin, Args: []string{"300"}, StartCmd: sh + " -c 'exec \"" + sleepCopy + "\" 300'", Restart: true}
	addTestService(t, d, s)
	if _, err := lockedStart(d, s.ID); err != nil {
		t.Fatal(err)
	}
	stored, _ := d.svcByID(s.ID)
	orig := d.pidsOf(stored)
	if len(orig) != 1 {
		t.Fatalf("启动后应恰好一个进程，得到 %v", orig)
	}
	copies := scanExeInDir(dir)
	if len(copies) != 1 {
		t.Fatalf("启动后应恰好一个睡眠副本，得到 %v", copies)
	}
	t.Cleanup(func() {
		for _, pid := range scanExeInDir(dir) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
		_ = syscall.Kill(orig[0], syscall.SIGKILL)
		if pids := d.pidsOf(stored); len(pids) > 0 && pids[0] != orig[0] {
			_ = syscall.Kill(pids[0], syscall.SIGKILL)
		}
	})

	// 直接排一次重启（模拟监督器在服务还活着时误判崩溃）：1 秒退避。
	d.tryRestart(stored)
	// 等重启 goroutine 跑完（退避 1 秒 + 拉起）。
	waitFor(t, "重启 goroutine 收尾", 5*time.Second, func() bool {
		d.mu.Lock()
		ri := d.rst[s.ID]
		d.mu.Unlock()
		return ri == nil || !ri.Starting
	})
	// 复核通过：登记还在、进程还是原来那个、没有拉副本。
	if pids := d.pidsOf(stored); len(pids) != 1 || pids[0] != orig[0] {
		t.Fatalf("重启复核后进程应仍是 %d，得到 %v（登记被删或拉了副本）", orig[0], pids)
	}
	if got := scanExeInDir(dir); len(got) != 1 || got[0] != copies[0] {
		t.Fatalf("重启复核后应仍只有一个睡眠副本 %d，得到 %v", copies[0], got)
	}
}

// TestWaitReadyWaitsForDelayedDaemonizedChild（F4）：StartCmd 脚本
// 退后真身出现得慢（1.2 秒后才 exec），waitReady 必须等满预算再
// 判，不能第一拍没扫到就报“启动后退出了”。
func TestWaitReadyWaitsForDelayedDaemonizedChild(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("系统里没有 sh")
	}
	if _, err := exec.LookPath("setsid"); err != nil {
		t.Skip("系统里没有 setsid")
	}
	d := logsTestDaemon(t)
	dir := t.TempDir()
	sleepCopy := copySleep(t, dir)
	scriptPath := filepath.Join(dir, "run.sh")
	// 外层脚本立即退出；真身（与脚本同目录的 sleep 副本）1.2 秒后
	// 才在新会话里 exec 出来——waitReady 第一拍（0.5 秒）扫不到它。
	script := "#!" + sh + "\nsetsid sh -c 'sleep 1.2; exec \"" + sleepCopy + "\" 300' < /dev/null > /dev/null 2>&1 &\n"
	if err := os.WriteFile(scriptPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	s := Service{ID: "race-waitready", Name: "RaceWaitReady", Kind: "program", Exe: "", StartCmd: sh + " " + scriptPath, Restart: true}
	addTestService(t, d, s)
	t.Cleanup(func() {
		for _, pid := range scanExeInDir(dir) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})

	msg, err := lockedStart(d, s.ID)
	if err != nil {
		t.Fatalf("真身出现得慢的服务启动应成功，得到错误: %v", err)
	}
	if !strings.Contains(msg, "已启动") {
		t.Fatalf("启动应报已启动，得到 %q", msg)
	}
	stored, _ := d.svcByID(s.ID)
	if pids := d.pidsOf(stored); len(pids) == 0 {
		t.Fatal("启动后应认出迟到的守护化真身进程")
	}
	// 监督器不应把它当崩溃、排重启。
	d.superviseOnce()
	d.mu.Lock()
	_, hasRestart := d.rst[s.ID]
	d.mu.Unlock()
	if hasRestart {
		t.Fatal("迟到的真身服务不应被排重启")
	}
}

// TestStartSvcAdoptsRunningInstanceWithoutProcs（F3）：服务已在跑
// 但没有任何 procs 登记（别的路径刚拉起来、还没登记，或外部起
// 的），startSvc 应报“已在运行”而不是撞端口守卫。
func TestStartSvcAdoptsRunningInstanceWithoutProcs(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("系统里没有 python3")
	}
	port := freeTestPort(t)
	script := fmt.Sprintf("import socket,time; s=socket.socket(); s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1); s.bind(('127.0.0.1', %d)); s.listen(1); time.sleep(300)", port)
	d := logsTestDaemon(t)
	s := Service{ID: "race-startsvc", Name: "RaceStartSvc", Kind: "program", Exe: py, Args: []string{"-c", script}, Port: port, Restart: true}
	addTestService(t, d, s)

	// 在守护进程之外先把服务跑起来（无 procs 登记、无 discovered 缓存）。
	ext := exec.Command(py, "-c", script)
	ext.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := ext.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ext.Process.Kill() })
	extPID := ext.Process.Pid
	waitFor(t, "端口监听", 5*time.Second, func() bool {
		conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 200*time.Millisecond)
		if err != nil {
			return false
		}
		conn.Close()
		return true
	})

	// 直接 startSvc：应认出已在运行，不能报“端口已被其他进程占用”。
	msg, err := lockedStart(d, s.ID)
	if err != nil {
		t.Fatalf("已在运行的服务再次启动应报已在运行，得到错误: %v", err)
	}
	if !strings.Contains(msg, "已在运行") {
		t.Fatalf("再次启动应报已在运行，得到 %q", msg)
	}
	if pids := d.pidsOf(s); len(pids) != 1 || pids[0] != extPID {
		t.Fatalf("启动后应只有一个进程 %d，得到 %v", extPID, pids)
	}
}
