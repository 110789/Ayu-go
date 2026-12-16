//go:build linux

package main

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// 卸载清理测试：全部用临时目录/假二进制模拟，不碰真机路径。
// 包级路径变量（uninstallAppDataDir 等）在这里覆盖、用完恢复；
// 生产值不受影响。1.0.153 起清理只删开机脚本，覆盖的也只剩
// 开机脚本路径与 App 数据目录。
func overrideUninstallPaths(t *testing.T, bootScript, appDir string) {
	t.Helper()
	oldApp, oldCE, oldParent, oldBoot := uninstallAppDataDir, uninstallAppCEDataDir, uninstallAppDataParentDir, uninstallBootScriptPath
	uninstallAppDataDir = appDir
	uninstallAppCEDataDir = appDir + "-ce"
	uninstallAppDataParentDir = filepath.Dir(appDir)
	uninstallBootScriptPath = bootScript
	t.Cleanup(func() {
		uninstallAppDataDir, uninstallAppCEDataDir, uninstallAppDataParentDir, uninstallBootScriptPath = oldApp, oldCE, oldParent, oldBoot
	})
}

// fakeSidecarContent 给 1.0.152 的边车文件配“真实”的内容：边车
// 文件现在住在守护进程正在管的 Root/运行状态/ 里，启动时定位备份与自定义
// 标记会被读到——写垃圾内容会让守护进程 fail-closed（这是生产
// 行为，不是 bug）。各文件的内容与真实守护进程写的一致：
// 选择文件记 Root、定位备份指回 Root、自定义标记指向 Root 外的
// 一个真实存在的自定义目录、token 是 32 位十六进制、锁文件为空。
func fakeSidecarContent(path, root string) string {
	base := filepath.Base(path)
	switch {
	case strings.HasPrefix(base, "Ayu-go.last-dir."):
		return `{"root":` + strconv.Quote(root) + `}`
	case strings.HasPrefix(base, "Ayu-go.storage-backup."):
		return `{"storage_dir":` + strconv.Quote(root) + `}`
	case strings.HasPrefix(base, "Ayu-go.custom-storage."):
		return `{"root":` + strconv.Quote(root) + `,"storage_dir":` + strconv.Quote(filepath.Join(filepath.Dir(root), "custom-storage")) + `}`
	case base == "Ayu-go.notify-token":
		return "0123456789abcdef0123456789abcdef"
	default:
		return ""
	}
}

// ensureFakeCustomDir 建出 fakeSidecarContent 里自定义标记指向的
// 目录（与 Root 并列的兄弟目录，卸载清理绝不能删它）。
func ensureFakeCustomDir(t *testing.T, root string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(filepath.Dir(root), "custom-storage"), 0o755); err != nil {
		t.Fatal(err)
	}
}

// setupFakeBinary 在 binDir 里放一个假开机二进制及旁边小文件，
// 返回“清理后应该还在”的路径清单（1.0.153 起：配置根与二进制都在
// 设备加密区，卸载时系统自动删，守护进程只删开机脚本，二进制与
// 边车文件一律不动）。unrelated 是同目录下不该动的文件。
// （1.0.150：要删的二进制是开机二进制，工作二进制在私有目录、
// 卸载时系统自己删，不在清单里——见 setupFakeExe。1.0.152：
// 边车文件已搬进配置根/运行状态/。1.0.153：这些全都不再由守护进程删。）
func setupFakeBinary(t *testing.T, binDir, root string) (mustStay []string, unrelated string) {
	t.Helper()
	exe := filepath.Join(binDir, "Ayu-go")
	writeFile(t, exe, "fake-binary")
	mustStay = append(mustStay, exe)
	uid := os.Geteuid()
	ensureFakeCustomDir(t, root)
	for _, p := range []string{
		selectionFilePath(root, uid),
		storageBackupFilePath(root, uid),
		customStorageMarkerPath(root, uid),
		notifyTokenPathFor(root),
		notifyTokenPathFor(root) + ".lock",
	} {
		writeFile(t, p, fakeSidecarContent(p, root))
		mustStay = append(mustStay, p)
	}
	// 其他 UID 留下的同款文件也在运行状态/ 里，同样不动。
	otherUID := filepath.Join(root, "运行状态", "Ayu-go.last-dir.999.json")
	writeFile(t, otherUID, fakeSidecarContent(otherUID, root))
	mustStay = append(mustStay, otherUID)
	// 1.0.151 之前的遗留文件：二进制旁的旧版边车，同样不动
	// （DE 迁移时才由 migrateDE153 收，卸载清理不管它）。
	legacy := exe + ".last-dir." + strconv.Itoa(uid) + ".json"
	writeFile(t, legacy, fakeSidecarContent(legacy, root))
	mustStay = append(mustStay, legacy)
	unrelated = filepath.Join(binDir, "keep-me.txt")
	writeFile(t, unrelated, "别删我")
	return mustStay, unrelated
}

// setupFakeExe 在 exeDir 里放一个假“当前工作二进制”（私有目录替身）
// 及旁边小文件：清理后二进制与旁边小文件都应该还在（卸载时系统删
// App 目录，守护进程绝不删工作二进制；1.0.153 起边车文件也一样不动）。
// 1.0.152：边车文件已搬进配置根/运行状态/，与开机二进制共用同一份。
func setupFakeExe(t *testing.T, exeDir, root string) (sideFiles []string, exe string, unrelated string) {
	t.Helper()
	exe = filepath.Join(exeDir, "Ayu-go")
	writeFile(t, exe, "fake-working-binary")
	uid := os.Geteuid()
	ensureFakeCustomDir(t, root)
	for _, p := range []string{
		selectionFilePath(root, uid),
		storageBackupFilePath(root, uid),
		customStorageMarkerPath(root, uid),
		notifyTokenPathFor(root),
		notifyTokenPathFor(root) + ".lock",
	} {
		writeFile(t, p, fakeSidecarContent(p, root))
		sideFiles = append(sideFiles, p)
	}
	unrelated = filepath.Join(exeDir, "keep-me.txt")
	writeFile(t, unrelated, "别删我")
	return sideFiles, exe, unrelated
}

func assertGone(t *testing.T, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Errorf("应该被删掉的文件还在: %s (err=%v)", p, err)
		}
	}
}

func assertExists(t *testing.T, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if _, err := os.Lstat(p); err != nil {
			t.Errorf("不该动的文件没了: %s (%v)", p, err)
		}
	}
}

// 只删开机脚本：1.0.153 起卸载清理的唯一文件删除就是开机脚本，
// 配置根、二进制、边车文件一律不动（设备加密区里，卸载时系统自动删）；
// 清单外的用户文件更不能动。空清单不应该有失败。
func TestUninstallRemoveOnlyOwnFiles(t *testing.T) {
	base := t.TempDir()
	binDir := filepath.Join(base, "bin")
	exeDir := filepath.Join(base, "priv")
	root := filepath.Join(base, "root")
	bootScript := filepath.Join(base, "ayu-go.sh")
	userDir := filepath.Join(base, "userdata")
	writeFile(t, filepath.Join(root, "ayu.json"), "{}")
	writeFile(t, filepath.Join(root, "运行状态", "state.json"), "{}")
	writeFile(t, bootScript, "#!/system/bin/sh\n")
	writeFile(t, filepath.Join(userDir, "service.conf"), "用户服务的配置，绝不能动")
	mustStay, unrelated := setupFakeBinary(t, binDir, root)
	exeSideFiles, exePath, exeUnrelated := setupFakeExe(t, exeDir, root)

	targets := uninstallTargets{BootScript: bootScript}
	if failed := removeUninstallFiles(targets, t.Logf); len(failed) != 0 {
		t.Fatalf("不应该有删失败的: %v", failed)
	}
	assertGone(t, bootScript)
	assertExists(t, append(append(append([]string{root}, mustStay...), exeSideFiles...),
		filepath.Join(userDir, "service.conf"), unrelated, exePath, exeUnrelated)...)
	if failed := removeUninstallFiles(uninstallTargets{}, t.Logf); len(failed) != 0 {
		t.Errorf("空清单不应该有失败: %v", failed)
	}
}

// 重扫认领：服务从没经守护进程启动过（无 procs 记录、state 里也没有），
// freshServicePIDs 仍要按 exe+参数 / Match 把它找出来；参数不同的
// 同名进程不能误认。
func TestUninstallFreshScanFindsOrphanService(t *testing.T) {
	sleepBin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("系统里没有 sleep 命令")
	}
	d := newTestDaemon(t)
	orphan := exec.Command(sleepBin, "30199")
	if err := orphan.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = orphan.Process.Kill()
		_ = orphan.Wait()
	})
	other := exec.Command(sleepBin, "30200")
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = other.Process.Kill()
		_ = other.Wait()
	})
	if err := d.mutate(func(c *Config) error {
		c.Services = append(c.Services,
			// Kind 必须填：正式配置经 cmdAddProgram 一定带 Kind，
			// 重扫按 Kind 分流，空 Kind 没有可扫描的特征。
			Service{ID: "orphan", Name: "孤儿", Kind: "program", Exe: sleepBin, Args: []string{"30199"}},
			Service{ID: "appmatch", Name: "匹配", Kind: "app", Exe: "start.sh", Match: "sleep 30199"},
		)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	s, _ := d.svcByID("orphan")
	found := d.freshServicePIDs(s)
	if len(found) != 1 || found[0] != orphan.Process.Pid {
		t.Fatalf("exe+参数重扫应该找到孤儿进程 %d，得到 %v", orphan.Process.Pid, found)
	}
	for _, pid := range found {
		if pid == other.Process.Pid {
			t.Fatal("参数不同的同名进程不应该被认进来")
		}
	}
	s, _ = d.svcByID("appmatch")
	found = d.freshServicePIDs(s)
	if len(found) != 1 || found[0] != orphan.Process.Pid {
		t.Fatalf("Match 重扫应该找到孤儿进程 %d，得到 %v", orphan.Process.Pid, found)
	}
	// 记录的 PID 也要算进来：登记一个已死的 PID 不应影响结果，
	// 登记的活 PID 即使扫不到特征也要在清单里。
	d.mu.Lock()
	d.procs["orphan"] = procInfo{PID: orphan.Process.Pid, Start: procStartTime(orphan.Process.Pid)}
	d.mu.Unlock()
	if found := d.freshServicePIDs(s); len(found) == 0 {
		t.Fatal("有登记时重扫不应该为空")
	}
}

// 端口不独立认领（G-147-P1-2）：服务已有 Exe 可扫时，别的进程占着
// 它的端口也不能被认成残留；只有无任何特征的纯 StartCmd 服务才
// 以端口为唯一抓手。
func TestUninstallPortHolderNotKilledWhenServiceHasIdentity(t *testing.T) {
	sleepBin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("系统里没有 sleep 命令")
	}
	pythonBin, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("系统里没有 python3，无法起无关监听进程")
	}
	// 先在 Go 里占一个空闲端口再放掉，免得固定端口撞上别的测试。
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip("占不到空闲端口")
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	// 无关进程：只占着端口，与服务没有任何关系。
	foreign := exec.Command(pythonBin, "-c",
		"import socket,time; s=socket.socket(); s.bind(('127.0.0.1', "+strconv.Itoa(port)+")); s.listen(1); time.sleep(60)")
	if err := foreign.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = foreign.Process.Kill()
		_ = foreign.Wait()
	})
	waitFor(t, "无关进程进入 LISTEN", 5*time.Second, func() bool {
		return len(portHolders(port)) > 0
	})
	d := newTestDaemon(t)
	orphan := exec.Command(sleepBin, "30199")
	if err := orphan.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = orphan.Process.Kill()
		_ = orphan.Wait()
	})
	if err := d.mutate(func(c *Config) error {
		c.Services = append(c.Services,
			Service{ID: "with-exe", Name: "有身份", Kind: "program", Exe: sleepBin, Args: []string{"30199"}, Port: port},
			Service{ID: "no-feature", Name: "无特征", Kind: "program", Port: port},
		)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	s, _ := d.svcByID("with-exe")
	found := d.freshServicePIDs(s)
	if len(found) != 1 || found[0] != orphan.Process.Pid {
		t.Fatalf("有 Exe 的服务只应认领自己的进程 %d，得到 %v", orphan.Process.Pid, found)
	}
	for _, pid := range found {
		if pid == foreign.Process.Pid {
			t.Fatal("无关监听进程不应该被认成残留")
		}
	}
	// 无任何特征的服务：端口是唯一抓手，仍应认领到监听者。
	s, _ = d.svcByID("no-feature")
	found = d.freshServicePIDs(s)
	hit := false
	for _, pid := range found {
		if pid == foreign.Process.Pid {
			hit = true
		}
	}
	if !hit {
		t.Fatalf("无特征服务的端口认领应找到监听进程 %d，得到 %v", foreign.Process.Pid, found)
	}
}

// 整流程：起一个真服务 + 一个在途任务，走清理，断言服务停了、
// 任务杀了、无进程残留、文件删对、saveState 不再把配置根建回来。
func TestUninstallCleanupStopsServiceAndTaskAndLeavesNoProcess(t *testing.T) {
	sleepBin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("系统里没有 sleep 命令")
	}
	base := t.TempDir()
	binDir := filepath.Join(base, "bin")
	exeDir := filepath.Join(base, "priv")
	bootScript := filepath.Join(base, "ayu-go.sh")
	userDir := filepath.Join(base, "userdata")
	writeFile(t, bootScript, "#!/system/bin/sh\n")
	writeFile(t, filepath.Join(userDir, "service.conf"), "用户服务的配置，绝不能动")
	d := newTestDaemon(t)
	mustStay, unrelated := setupFakeBinary(t, binDir, d.paths.Root)
	exeSideFiles, exePath, _ := setupFakeExe(t, exeDir, d.paths.Root)
	overrideUninstallPaths(t, bootScript, filepath.Join(base, "no-app-dir"))

	resp := d.cmdAddProgram(Request{Data: mustJSON(t, Service{ID: "zz", Name: "测试程序", Exe: sleepBin, Args: []string{"300"}, Restart: true})})
	if !resp.OK {
		t.Fatalf("添加程序失败: %s", resp.Msg)
	}
	if _, err := lockedStart(d, "zz"); err != nil {
		t.Fatalf("启动失败: %v", err)
	}
	s, _ := d.svcByID("zz")
	svcPID := d.pidsOf(s)[0]
	if !procExists(svcPID) {
		t.Fatalf("服务进程 %d 应该活着", svcPID)
	}
	added := d.cmdAddTask(Request{Data: mustJSON(t, Task{ID: "t1", Name: "慢任务", Trigger: "every@1h", Cmd: "sleep 30", Enabled: true})})
	if !added.OK {
		t.Fatalf("添加任务失败: %s", added.Msg)
	}
	if res := d.cmdRunTask("t1"); !res.OK {
		t.Fatalf("下发任务失败: %+v", res)
	}
	var taskPID int
	waitFor(t, "任务跑起来并登记 PID", 5*time.Second, func() bool {
		d.mu.Lock()
		defer d.mu.Unlock()
		taskPID, _ = d.taskProcs["t1"]
		return taskPID != 0 && d.running["t1"]
	})
	if !procExists(taskPID) {
		t.Fatalf("任务进程 %d 应该活着", taskPID)
	}

	start := time.Now()
	d.performUninstallCleanup("test")
	if took := time.Since(start); took > 30*time.Second {
		t.Errorf("清理花了 %v，太久（停服务+杀任务+两遍重扫应是秒级）", took)
	}
	if procExists(svcPID) {
		t.Fatalf("清理后服务进程 %d 还在", svcPID)
	}
	if procExists(taskPID) {
		t.Fatalf("清理后任务进程 %d 还在", taskPID)
	}
	if left := d.residualServicePIDs(); len(left) != 0 {
		t.Fatalf("清理后重扫应无残留，得到 PID %v", left)
	}
	assertGone(t, bootScript)
	// 1.0.153：配置根、二进制、边车文件一律不动（设备加密区里，
	// 卸载时系统自动删）；用户文件与工作二进制更不能动。
	assertExists(t, append(append(append([]string{d.paths.Root}, mustStay...), exeSideFiles...),
		filepath.Join(userDir, "service.conf"), unrelated, exePath)...)
	// saveState 时序：清理后配置根还在（系统卸载时才删），saveState 被压住
	// （卸载中不再写状态），但根目录本身必须还在。
	d.saveState()
	if _, err := os.Lstat(d.paths.Root); err != nil {
		t.Fatalf("清理后配置根应该还在（卸载时系统才删）: %v", err)
	}
	// 清理后不再接受新启动。
	if _, err := lockedStart(d, "zz"); err == nil || !strings.Contains(err.Error(), "正在卸载清理") {
		t.Errorf("清理后启动服务应该被拒绝，得到 err=%v", err)
	}
	if res := d.cmdRunTask("t1"); res.OK {
		t.Errorf("清理后下发任务应该被拒绝，得到 %+v", res)
	}
}

// 主循环集成：inotify 信号进 uninstallCh，主循环同步清理后退出，
// 服务停掉、配置根删掉。
func TestUninstallWatchTriggersCleanupInMainLoop(t *testing.T) {
	sleepBin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("系统里没有 sleep 命令")
	}
	base := t.TempDir()
	binDir := filepath.Join(base, "bin")
	exeDir := filepath.Join(base, "priv")
	bootScript := filepath.Join(base, "ayu-go.sh")
	writeFile(t, bootScript, "#!/system/bin/sh\n")
	d := newTestDaemon(t)
	mustStay, _ := setupFakeBinary(t, binDir, d.paths.Root)
	exeSideFiles, exePath, _ := setupFakeExe(t, exeDir, d.paths.Root)
	overrideUninstallPaths(t, bootScript, filepath.Join(base, "no-app-dir"))

	resp := d.cmdAddProgram(Request{Data: mustJSON(t, Service{ID: "zz", Name: "测试程序", Exe: sleepBin, Args: []string{"300"}, Restart: true})})
	if !resp.OK {
		t.Fatalf("添加程序失败: %s", resp.Msg)
	}
	if _, err := lockedStart(d, "zz"); err != nil {
		t.Fatalf("启动失败: %v", err)
	}
	s, _ := d.svcByID("zz")
	svcPID := d.pidsOf(s)[0]

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	d.quit = cancel
	parent := t.TempDir()
	target := filepath.Join(parent, uninstallAppPackageName)
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	w, err := newUninstallWatcher(parent, d.uninstallCh)
	if err != nil {
		t.Fatalf("建 watch 失败: %v", err)
	}
	defer w.Close()
	done := make(chan struct{})
	go func() {
		d.mainLoop(ctx)
		close(done)
	}()
	// 给主循环一点时间进 select，再删目标目录模拟卸载。
	time.Sleep(500 * time.Millisecond)
	if err := os.RemoveAll(target); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "主循环触发清理、停掉服务", 15*time.Second, func() bool {
		return !procExists(svcPID)
	})
	// 1.0.153：清理只删开机脚本，配置根不动（设备加密区里，卸载时系统自动删）。
	waitFor(t, "清理删掉开机脚本", 15*time.Second, func() bool {
		_, err := os.Lstat(bootScript)
		return os.IsNotExist(err)
	})
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("清理后主循环应该退出")
	}
	select {
	case <-ctx.Done():
	default:
		t.Fatal("清理后守护进程退出信号（quit）应该被触发")
	}
	assertGone(t, bootScript)
	assertExists(t, append(append([]string{d.paths.Root}, mustStay...), append(exeSideFiles, exePath)...)...)
}

// 启动自检：守护进程关着时 App 被卸载，下次 runDaemon 发现数据目录
// 没了，直接清理并 return——从没认领过的孤儿服务也要靠重扫杀掉。
func TestRunStartupUninstallCleansOrphanService(t *testing.T) {
	sleepBin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("系统里没有 sleep 命令")
	}
	base := t.TempDir()
	binDir := filepath.Join(base, "bin")
	exeDir := filepath.Join(base, "priv")
	bootScript := filepath.Join(base, "ayu-go.sh")
	userDir := filepath.Join(base, "userdata")
	writeFile(t, bootScript, "#!/system/bin/sh\n")
	writeFile(t, filepath.Join(userDir, "service.conf"), "用户服务的配置，绝不能动")
	p := Paths{Root: filepath.Join(base, "Ayu日志")}
	// 先走一次真实的首次启动路径：建默认配置（StorageDir/StorageLayout
	// 绑到 Root）+ 定位文件——生产里的守护进程永远是这么起来的，
	// 直接 newDaemon 造出的根是半初始化的（配置里没有存储绑定），
	// 之后往根里种定位备份/自定义标记会和它对不上。
	if err := prepareStartupDirectory(p); err != nil {
		t.Fatal(err)
	}
	d0, err := newDaemon(p)
	if err != nil {
		t.Fatal(err)
	}
	resp := d0.cmdAddProgram(Request{Data: mustJSON(t, Service{ID: "orphan", Name: "孤儿", Exe: sleepBin, Args: []string{"30399"}})})
	if !resp.OK {
		t.Fatalf("添加程序失败: %s", resp.Msg)
	}
	d0.closeManagerLog()
	// 服务从没经守护进程启动：孤儿进程，只靠重扫认领。
	orphan := exec.Command(sleepBin, "30399")
	if err := orphan.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = orphan.Process.Kill()
		_ = orphan.Wait()
	})
	mustStay, unrelated := setupFakeBinary(t, binDir, p.Root)
	exeSideFiles, exePath, _ := setupFakeExe(t, exeDir, p.Root)
	overrideUninstallPaths(t, bootScript, filepath.Join(base, "no-app-dir"))

	start := time.Now()
	if err := runDaemon(p); err != nil {
		t.Fatalf("启动自检清理应该返回 nil，得到 %v", err)
	}
	if took := time.Since(start); took > 30*time.Second {
		t.Errorf("启动自检清理花了 %v，太久", took)
	}
	if procExists(orphan.Process.Pid) {
		t.Fatalf("启动清理后孤儿进程 %d 还在", orphan.Process.Pid)
	}
	assertGone(t, bootScript)
	// 1.0.153：配置根、二进制、边车文件一律不动（设备加密区里，
	// 卸载时系统自动删）；用户文件与工作二进制更不能动。
	assertExists(t, append(append(append([]string{p.Root}, mustStay...), exeSideFiles...),
		filepath.Join(userDir, "service.conf"), unrelated, exePath)...)
}

// 开机未解锁误判回归（2026-12-16 真机）：CE 数据目录解锁前不存在、
// DE 还在时绝不能判卸载；DE 与 CE 都没了才是真卸载；DE 没了但
// CE 还在也按还在处理，宁可漏清理不可误清理。
func TestIsAppDataDirGoneNeedsBothDirs(t *testing.T) {
	dir := t.TempDir()
	de := filepath.Join(dir, "de")
	ce := filepath.Join(dir, "ce")
	overrideUninstallPaths(t, filepath.Join(dir, "ayu-go.sh"), de)
	uninstallAppCEDataDir = ce
	if err := os.MkdirAll(de, 0o755); err != nil {
		t.Fatal(err)
	}
	if isAppDataDirGone() {
		t.Fatal("DE 在、CE 不在（开机未解锁）误判为卸载")
	}
	if err := os.RemoveAll(de); err != nil {
		t.Fatal(err)
	}
	if !isAppDataDirGone() {
		t.Fatal("DE 与 CE 都不存在应判卸载")
	}
	if err := os.MkdirAll(ce, 0o755); err != nil {
		t.Fatal(err)
	}
	if isAppDataDirGone() {
		t.Fatal("CE 还在时不应判卸载")
	}
}
