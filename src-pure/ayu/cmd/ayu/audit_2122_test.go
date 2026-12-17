//go:build linux

package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"ayu/internal/store"
)

// plantStorageBackup 在配置根里种一份定位备份（模拟之前某次正常
// 写入留下的），测试结束时删掉。
func plantStorageBackup(t *testing.T, p Paths, loc storageLocator) {
	t.Helper()
	path, err := currentStorageBackupFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.WriteJSON(path, storageLocatorBackup{StorageDir: loc.StorageDir, Layout: loc.Layout, Root: canonicalRoot(p.Root)}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(path) })
}

// A-P1-1：定位文件损坏且二进制旁没有可用备份时 fail-closed，不再
// 改名备份后按默认目录重建空配置（那会把原目录里的真实配置孤立、
// 面板变空）；报错必须指引 storage set。
func TestLocatorCorruptFailsClosedWithoutBackup(t *testing.T) {
	p := Paths{Root: t.TempDir()}
	if err := p.ensure(); err != nil {
		t.Fatal(err)
	}
	for _, data := range []string{"{", `{"storage_dir":"relative"}`} {
		writeFile(t, p.StorageLocatorFile(), data)
		if _, err := newDaemon(p); err == nil {
			t.Fatalf("损坏的定位文件 %q 无备份时应 fail-closed", data)
		} else if !strings.Contains(err.Error(), "storage set") {
			t.Fatalf("损坏的定位文件 %q 报错应指引 storage set: %v", data, err)
		}
		backups, _ := filepath.Glob(filepath.Join(filepath.Dir(p.StorageLocatorFile()), "storage.json.corrupt-*"))
		if len(backups) == 0 {
			t.Fatalf("损坏的定位文件 %q 应改名备份", data)
		}
	}
}

// A-P1-1：定位文件损坏但二进制旁有备份时，优先用备份恢复，
// 守护进程照常起来、指回原目录。
func TestLocatorCorruptRestoresFromBackup(t *testing.T) {
	root := t.TempDir()
	p := Paths{Root: filepath.Join(root, "Ayu日志")}
	target := t.TempDir()
	cfg := fmt.Sprintf(`{"version":1,"check_sec":60,"storage_dir":%q,"storage_layout":"categorized-v1","services":[],"tasks":[]}`, target)
	if err := os.MkdirAll(filepath.Join(target, "配置"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(target, "配置", "ayu.json"), cfg)
	plantStorageBackup(t, p, storageLocator{StorageDir: target, Layout: categorizedLayout})
	if err := p.ensure(); err != nil {
		t.Fatal(err)
	}
	writeFile(t, p.StorageLocatorFile(), "{")
	d, err := newDaemon(p)
	if err != nil {
		t.Fatalf("有备份时损坏的定位应被恢复: %v", err)
	}
	defer d.closeManagerLog()
	if d.snapshot().StorageDir != target {
		t.Fatalf("恢复后应指回备份的目录，得到 %q", d.snapshot().StorageDir)
	}
	loc, err := p.readStorageLocator()
	if err != nil || loc.StorageDir != target {
		t.Fatalf("定位文件应被恢复: %+v %v", loc, err)
	}
}

// A-P1-1：定位文件缺失、Root 下无配置、但 Root 里留着守护进程跑过
// 的痕迹（运行状态残留）时，prepareStartupDirectory 不建空配置，
// fail-closed 并指引 storage set。
func TestLocatorMissingWithTracesFailsClosed(t *testing.T) {
	p := Paths{Root: t.TempDir()}
	writeFile(t, filepath.Join(p.RunDir(), "state.json"), "{}")
	if err := prepareStartupDirectory(p); err == nil {
		t.Fatal("定位缺失且 Root 有旧痕迹时应 fail-closed，不建空配置")
	} else if !strings.Contains(err.Error(), "storage set") {
		t.Fatalf("报错应指引 storage set: %v", err)
	}
	if _, err := os.Stat(filepath.Join(p.ConfDir(), "ayu.json")); !os.IsNotExist(err) {
		t.Fatal("fail-closed 时不应新建配置")
	}
}

// A-P1-1：定位文件缺失但二进制旁有备份时，prepareStartupDirectory
// 用备份恢复定位、读到原目录配置（Root 里有旧痕迹也不 fail-closed）。
func TestLocatorMissingRestoresFromBackup(t *testing.T) {
	root := t.TempDir()
	p := Paths{Root: filepath.Join(root, "Ayu日志")}
	target := t.TempDir()
	cfg := fmt.Sprintf(`{"version":1,"check_sec":60,"storage_dir":%q,"storage_layout":"categorized-v1","services":[],"tasks":[]}`, target)
	if err := os.MkdirAll(filepath.Join(target, "配置"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(target, "配置", "ayu.json"), cfg)
	plantStorageBackup(t, p, storageLocator{StorageDir: target, Layout: categorizedLayout})
	writeFile(t, filepath.Join(p.RunDir(), "state.json"), "{}")
	if err := prepareStartupDirectory(p); err != nil {
		t.Fatalf("有备份时定位缺失应被恢复: %v", err)
	}
	c, _, err := readConfigAtPaths(p)
	if err != nil || c.StorageDir != target {
		t.Fatalf("恢复后应读到原目录配置: %+v %v", c, err)
	}
}

// A-P1-2：quit 竞态——退出标志立起来后，并发进来的 start/stop/
// reload 必须被拒绝（不再往可能已归零的 WaitGroup 上 Add），而
// waitInFlightOps 必须等到标志立起前已在途的操作完成才返回。
func TestQuitRejectsNewOpsAndWaitsInFlight(t *testing.T) {
	d := newTestDaemon(t)
	// 1.0.191：bootStartWithRetry 先查服务存在（删了的服务不记
	// desired/booting），测试服务要先登记进配置。
	d.mu.Lock()
	d.cfg.Services = append(d.cfg.Services, Service{ID: "booty", Name: "Booty", Kind: "program", Exe: "/bin/true"})
	d.mu.Unlock()
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	d.bootStartFn = func(id string) (string, error) {
		once.Do(func() { close(entered) })
		<-release
		return "ok", nil
	}
	d.goBootStartWithRetry("booty")
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("自启操作没有进入在途")
	}
	// 模拟 runDaemon 的退出序列：先立“正在退出”标志，再等在途操作。
	d.stopAcceptingOps()
	done := make(chan struct{})
	go func() {
		d.waitInFlightOps(10 * time.Second)
		close(done)
	}()
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				if _, err := d.startSvc("booty", true); err == nil || !strings.Contains(err.Error(), "正在退出") {
					t.Errorf("退出开始后 start 应被拒绝: %v", err)
					return
				}
				if _, err := d.stopSvc("booty"); err == nil || !strings.Contains(err.Error(), "正在退出") {
					t.Errorf("退出开始后 stop 应被拒绝: %v", err)
					return
				}
				d.goBootStartWithRetry("booty")
			}
		}()
	}
	wg.Wait()
	select {
	case <-done:
		t.Fatal("waitInFlightOps 在途操作未完成就返回了")
	default:
	}
	close(release)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("waitInFlightOps 没有等到在途操作完成")
	}
}

// A-P2-1/A-P2-2：clampConfigRanges 覆盖新增字段——端口 0-65535、
// 任务超时超上限钳到 86400（不钳成 0=不限时）、负数按默认 1800。
func TestClampConfigRangesCoversPortAndTimeout(t *testing.T) {
	d := newTestDaemon(t)
	c := Config{
		CheckSec: 60,
		Services: []Service{{ID: "a", Port: 70000}, {ID: "b", Port: -1}, {ID: "c", Port: 8080}},
		Tasks:    []Task{{ID: "x", TimeoutSec: 86401}, {ID: "y", TimeoutSec: -5}, {ID: "z", TimeoutSec: 60}},
	}
	d.clampConfigRanges(&c)
	if c.Services[0].Port != 0 || c.Services[1].Port != 0 || c.Services[2].Port != 8080 {
		t.Fatalf("端口应钳制到 0-65535: %+v", c.Services)
	}
	if c.Tasks[0].TimeoutSec != 86400 || c.Tasks[1].TimeoutSec != 1800 || c.Tasks[2].TimeoutSec != 60 {
		t.Fatalf("超时超限不应钳成不限时: %+v", c.Tasks)
	}
}

// A-P2-1：reload 从磁盘重读后同样钳制（手改配置绕过 svc.add 校验）。
func TestReloadClampsOutOfRange(t *testing.T) {
	d := logsTestDaemon(t)
	if err := d.mutate(func(c *Config) error {
		c.Services = append(c.Services, Service{ID: "zz", Kind: "program", Exe: "/bin/true", Port: 8080})
		c.Tasks = append(c.Tasks, Task{ID: "job", Trigger: "every@1h", Cmd: "true", TimeoutSec: 60, Enabled: true})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	path := d.paths.ConfigFile()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var c Config
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	c.Services[0].Port = 70000
	c.Tasks[0].TimeoutSec = 99999
	if err := store.WriteJSON(path, c); err != nil {
		t.Fatal(err)
	}
	if err := d.reloadConfigFromDisk(); err != nil {
		t.Fatal(err)
	}
	snap := d.snapshot()
	if snap.Services[0].Port != 0 {
		t.Fatalf("reload 后端口应钳制为 0，得到 %d", snap.Services[0].Port)
	}
	if snap.Tasks[0].TimeoutSec != 86400 {
		t.Fatalf("reload 后超时应钳制为 86400（不钳成不限时），得到 %d", snap.Tasks[0].TimeoutSec)
	}
}

// A-P2-1：legacy.import 导入的旧版配置同样钳制。
func TestLegacyImportClampsOutOfRange(t *testing.T) {
	root := t.TempDir()
	p := Paths{Root: filepath.Join(root, "Ayu日志")}
	dir := p.ConfDir()
	writeFile(t, filepath.Join(dir, "bins.conf"), "big|大端口|/bin/true||/tmp|70000\n")
	writeFile(t, filepath.Join(dir, "tasks.conf"), "bigjob|大超时|every@1h|/tmp|99999|1|echo hi\n")
	d, err := newDaemon(p)
	if err != nil {
		t.Fatal(err)
	}
	defer d.closeManagerLog()
	if r := d.dispatch(Request{Cmd: "legacy.import"}); !r.OK {
		t.Fatalf("导入失败: %s", r.Msg)
	}
	s, found := d.svcByID("big")
	if !found || s.Port != 0 {
		t.Fatalf("导入的端口 70000 应钳制为 0: %+v", s)
	}
	tk := d.snapshotTask("bigjob")
	if tk == nil || tk.TimeoutSec != 86400 {
		t.Fatalf("导入的超时 99999 应钳制为 86400（不钳成不限时）: %+v", tk)
	}
}

// A-P2-3：argv0 是 nodejs、参数里含 "node"，不应被认成 node 服务；
// python → python3 这类“前缀+词边界”仍应认。
// 注意：本机的 nodejs 是指向 node 二进制的软链，/proc exe 会解析
// 成 node、exe 锚定本来就会命中，所以诱饵改用同名软链指到 sleep：
// argv0 仍是 nodejs、exe 是 sleep，只测 argv0 前缀这一路。
func TestScanCmdlineNodejsNotNode(t *testing.T) {
	sleepBin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("系统里没有 sleep 命令")
	}
	pyBin, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("系统里没有 python3")
	}
	dir := t.TempDir()
	link := filepath.Join(dir, "nodejs")
	if err := os.Symlink(sleepBin, link); err != nil {
		t.Fatal(err)
	}
	node := exec.Command(link, "300")
	if err := node.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = node.Process.Kill()
		_ = node.Wait()
	})
	py := exec.Command(pyBin, "-c", "import time; time.sleep(300)")
	if err := py.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = py.Process.Kill()
		_ = py.Wait()
	})
	time.Sleep(300 * time.Millisecond)
	for _, pid := range scanCmdline("node") {
		if pid == node.Process.Pid {
			t.Fatalf("nodejs 进程不应被认成 node 服务: %v", scanCmdline("node"))
		}
	}
	foundPy := false
	for _, pid := range scanCmdline("python") {
		if pid == py.Process.Pid {
			foundPy = true
		}
	}
	if !foundPy {
		t.Fatalf("python3 进程应被前缀+词边界认出来: %v", scanCmdline("python"))
	}
	if got := scanCmdline("nodejs"); len(got) == 0 {
		t.Fatal("nodejs 全名仍应能扫到")
	}
	// 真的 nodejs（本机上就是 node 二进制）仍应被 exe 锚定认出来：
	// 修的是 argv0 前缀误认，不是把 exe 这一路也砍掉。
	if nodeBin, err := exec.LookPath("nodejs"); err == nil {
		real := exec.Command(nodeBin, "-e", `"node"; setTimeout(()=>{}, 300000)`)
		if err := real.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = real.Process.Kill()
			_ = real.Wait()
		})
		time.Sleep(300 * time.Millisecond)
		foundReal := false
		for _, pid := range scanCmdline("node") {
			if pid == real.Process.Pid {
				foundReal = true
			}
		}
		if !foundReal {
			t.Fatal("真的 node 进程应被 exe 锚定认出来")
		}
	}
}

// A-P2-4：停失败恢复快照时只留预算字段，Starting/Pending 必须清掉，
// 否则 tryRestart 以为重启还在进行中、跳过下一轮重试。
func TestStopFailureSnapshotClearsStarting(t *testing.T) {
	d := newTestDaemon(t)
	prev := &restartInfo{Count: 3, Starting: true, Pending: true, NextTry: time.Now().Add(time.Hour)}
	d.restoreStopSnapshot("zz", prev, "旧告警", true)
	d.mu.Lock()
	ri := d.rst["zz"]
	alert := d.alerts["zz"]
	d.mu.Unlock()
	if ri == nil || ri.Starting || ri.Pending || ri.Count != 3 {
		t.Fatalf("停失败恢复应只留预算字段、清掉 Starting/Pending: %+v", ri)
	}
	if alert != "旧告警" {
		t.Fatalf("告警应恢复，得到 %q", alert)
	}
}

// A-P2-5：StartCmd 服务 Dir 为空时，启动/停止命令默认在配置根目录跑。
func TestStartCmdDefaultsDirToRoot(t *testing.T) {
	d := newTestDaemon(t)
	dir := t.TempDir()
	startOut := filepath.Join(dir, "start-pwd.txt")
	stopOut := filepath.Join(dir, "stop-pwd.txt")
	svc := Service{
		ID: "cmdsvc", Name: "命令服务",
		StartCmd: "pwd > " + shellQuote(startOut) + "; sleep 30",
		StopCmd:  "pwd > " + shellQuote(stopOut),
		Restart:  false,
	}
	if r := d.cmdAddProgram(Request{Data: mustJSON(t, svc)}); !r.OK {
		t.Fatalf("添加 StartCmd 服务失败: %s", r.Msg)
	}
	if _, err := lockedStart(d, "cmdsvc"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = lockedStop(d, "cmdsvc") })
	waitFor(t, "启动命令写出 pwd", 5*time.Second, func() bool {
		_, err := os.Stat(startOut)
		return err == nil
	})
	b, err := os.ReadFile(startOut)
	if err != nil {
		t.Fatal(err)
	}
	// pwd 输出的是解析后的物理路径，与配置根目录的规范化形式比。
	if strings.TrimSpace(string(b)) != canonicalRoot(d.paths.Root) {
		t.Fatalf("StartCmd 默认工作目录应为配置根目录 %s，得到 %s", d.paths.Root, strings.TrimSpace(string(b)))
	}
	if _, err := lockedStop(d, "cmdsvc"); err != nil {
		t.Fatal(err)
	}
	b, err = os.ReadFile(stopOut)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(b)) != canonicalRoot(d.paths.Root) {
		t.Fatalf("StopCmd 默认工作目录应为配置根目录 %s，得到 %s", d.paths.Root, strings.TrimSpace(string(b)))
	}
}

// A-P2-6：svc.add 的环境变量复用 svc.tune 同一段 KEY=VALUE 校验。
func TestAddProgramRejectsBadEnv(t *testing.T) {
	d := newTestDaemon(t)
	sleepBin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("系统里没有 sleep 命令")
	}
	for _, env := range [][]string{{"NOEQUALS"}, {"=x"}, {"A B=1"}} {
		if r := d.cmdAddProgram(Request{Data: mustJSON(t, Service{ID: "badenv", Name: "坏", Exe: sleepBin, Env: env})}); r.OK {
			t.Fatalf("环境变量 %q 应被拒绝", env)
		}
	}
	if r := d.cmdAddProgram(Request{Data: mustJSON(t, Service{ID: "goodenv", Name: "好", Exe: sleepBin, Env: []string{"A=1", "B="}})}); !r.OK {
		t.Fatalf("合法环境变量应通过: %s", r.Msg)
	}
}

// A-P2-7：Match 全空白或含 NUL 应被拒绝。
func TestAddProgramRejectsBlankOrNulMatch(t *testing.T) {
	d := newTestDaemon(t)
	sleepBin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("系统里没有 sleep 命令")
	}
	for _, m := range []string{"   ", "a\x00b"} {
		if r := d.cmdAddProgram(Request{Data: mustJSON(t, Service{ID: "badmatch", Name: "坏", Exe: sleepBin, Match: m})}); r.OK {
			t.Fatalf("Match %q 应被拒绝", m)
		}
	}
	if r := d.cmdAddProgram(Request{Data: mustJSON(t, Service{ID: "goodmatch", Name: "好", Exe: sleepBin, Match: "sleep 300"})}); !r.OK {
		t.Fatalf("合法 Match 应通过: %s", r.Msg)
	}
}

// A-P2-8：Exe 为空的旧核心登记在加载时直接删除，不留一个既跑不
// 起来、又没法编辑的死条目。
func TestLegacyCoreWithoutExeDeleted(t *testing.T) {
	p := Paths{Root: t.TempDir()}
	if err := p.ensure(); err != nil {
		t.Fatal(err)
	}
	raw := `{
  "version": 1,
  "check_sec": 60,
  "services": [
    {"id": "dead", "name": "Dead", "kind": "singbox", "dir": "/tmp", "exe": "", "cfg": "x.json", "default_cfg": "d.json", "auto": true, "restart": true},
    {"id": "plain", "name": "Plain", "kind": "program", "exe": "/bin/true", "auto": false, "restart": false}
  ],
  "tasks": []
}`
	path := filepath.Join(p.ConfDir(), "ayu.json")
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	d, err := newDaemon(p)
	if err != nil {
		t.Fatal(err)
	}
	defer d.closeManagerLog()
	if _, found := d.svcByID("dead"); found {
		t.Fatal("Exe 为空的旧核心应被删除")
	}
	if _, found := d.svcByID("plain"); !found {
		t.Fatal("普通服务不应被删")
	}
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(saved), "dead") {
		t.Fatalf("删除应落盘: %s", saved)
	}
}

// A-P2-9：askInt 输入非法时循环重问，而不是丢掉整张表单。
func TestAskIntRetriesOnBadInput(t *testing.T) {
	u := &UI{in: bufio.NewReader(strings.NewReader("abc\n\n5\n"))}
	if got := u.askInt("超时秒数:", 10, 0, 100); got != 5 {
		t.Fatalf("askInt 非法输入后应重问，得到 %d", got)
	}
	u2 := &UI{in: bufio.NewReader(strings.NewReader("999\n\n7\n"))}
	if got := u2.askInt("超时秒数:", 10, 0, 100); got != 7 {
		t.Fatalf("askInt 越界后应重问，得到 %d", got)
	}
}

// recordingClient 是 fixtureClient 的记账版：记下收到的每个请求，
// 供表单测试断言“到底发没发 task.add/svc.add”。
func recordingClient(t *testing.T, rep Report, mu *sync.Mutex, got *[]Request) *Client {
	t.Helper()
	addr := fmt.Sprintf("@ayu-rec-%d-%d", os.Getpid(), time.Now().UnixNano())
	ln, err := net.Listen("unix", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				var req Request
				if json.NewDecoder(c).Decode(&req) != nil {
					return
				}
				mu.Lock()
				*got = append(*got, req)
				mu.Unlock()
				resp := okMsg("已保存")
				if req.Cmd == "status" {
					resp = okData("", rep)
				}
				_ = json.NewEncoder(c).Encode(resp)
			}()
		}
	}()
	return &Client{sock: addr}
}

// A-P2-9：taskForm 里命令留空时循环重问，0 返回；空命令绝不提交。
func TestTaskFormEmptyCmdReprompts(t *testing.T) {
	t.Setenv("COLUMNS", "72")
	rep := panelFixture()
	var mu sync.Mutex
	var got []Request
	client := recordingClient(t, rep, &mu, &got)
	// 名称、触发方式选每天、时间、命令留空（重问）、0 返回。
	input := "测试任务\n1\n08:30\n\n\n0\n"
	u := &UI{rep: rep, c: client, p: Paths{Root: rep.Root}, in: bufio.NewReader(strings.NewReader(input))}
	captureUniversalOutput(t, func() { u.taskForm(nil) })
	mu.Lock()
	defer mu.Unlock()
	for _, r := range got {
		if r.Cmd == "task.add" {
			t.Fatalf("空命令不应提交 task.add: %+v", r)
		}
	}
}

// A-P2-9：taskForm 正常填完应提交，且命令原样送出。
func TestTaskFormSubmitsFilledCmd(t *testing.T) {
	t.Setenv("COLUMNS", "72")
	rep := panelFixture()
	var mu sync.Mutex
	var got []Request
	client := recordingClient(t, rep, &mu, &got)
	input := "测试任务\n1\n08:30\necho hi\n\n\ntestjob\n\n"
	u := &UI{rep: rep, c: client, p: Paths{Root: rep.Root}, in: bufio.NewReader(strings.NewReader(input))}
	captureUniversalOutput(t, func() { u.taskForm(nil) })
	mu.Lock()
	defer mu.Unlock()
	var submitted *Request
	for i := range got {
		if got[i].Cmd == "task.add" {
			submitted = &got[i]
		}
	}
	if submitted == nil {
		t.Fatalf("填好的表单应提交 task.add，收到: %+v", got)
	}
	var tk Task
	if err := json.Unmarshal(submitted.Data, &tk); err != nil {
		t.Fatal(err)
	}
	if tk.Cmd != "echo hi" || tk.Trigger != "daily@08:30" {
		t.Fatalf("提交的任务不对: %+v", tk)
	}
}

// A-P2-9：programForm 工作目录填 "-" 时回到默认（exe 所在目录），
// 而不是把 "-" 当成字面目录发给 svc.add。
func TestProgramFormDashDirDefaultsToExeDir(t *testing.T) {
	t.Setenv("COLUMNS", "72")
	rep := panelFixture()
	var mu sync.Mutex
	var got []Request
	client := recordingClient(t, rep, &mu, &got)
	// 程序路径、标识回车、名称回车、参数回车、目录填 -、端口回车、
	// 重启回车、日志回车、网址回车、不启动、回车返回。
	input := "/bin/sleep\n\n\n\n-\n\n\n\n\nn\n\n"
	u := &UI{rep: rep, c: client, p: Paths{Root: rep.Root}, in: bufio.NewReader(strings.NewReader(input))}
	captureUniversalOutput(t, func() { u.programForm(nil) })
	mu.Lock()
	defer mu.Unlock()
	var submitted *Request
	for i := range got {
		if got[i].Cmd == "svc.add" {
			submitted = &got[i]
		}
	}
	if submitted == nil {
		t.Fatalf("表单应提交 svc.add，收到: %+v", got)
	}
	var s Service
	if err := json.Unmarshal(submitted.Data, &s); err != nil {
		t.Fatal(err)
	}
	if s.Dir != "/bin" {
		t.Fatalf("工作目录填 - 应默认 exe 所在目录 /bin，得到 %q", s.Dir)
	}
}

// A-P2-10：logs.set 与统一存放冲突时，应在建目录之前就拒绝，
// 被拒的请求不应留下一个空目录。
func TestSetLogRootRejectedBeforeMkdir(t *testing.T) {
	d := logsTestDaemon(t)
	logsRPC(t, d, "storage.set", filepath.Join(t.TempDir(), "store"))
	target := filepath.Join(t.TempDir(), "logs")
	if r := d.dispatch(Request{Cmd: "logs.set", Args: []string{target}}); r.OK {
		t.Fatal("logs.set 应被拒（已统一存放）")
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatal("被拒的 logs.set 不应先建目录")
	}
}

// A-P2-13：RC==-1 的任务（无论是否被打断）重启后一律按“未完成”
// 展示，不再折算成失败的 255。
func TestUnfinishedTaskKeepsRcMinusOne(t *testing.T) {
	d := newTestDaemon(t)
	task := Task{ID: "job", Name: "job", Trigger: "every@1h", Cmd: "true", Enabled: true}
	if r := d.cmdAddTask(Request{Data: mustJSON(t, task)}); !r.OK {
		t.Fatal(r.Msg)
	}
	d.mu.Lock()
	d.tstate["job"] = TaskState{LastUnix: time.Now().Unix(), Day: "2026-12-01", HM: "08:30", RC: -1}
	d.mu.Unlock()
	d.saveState()
	next, err := newDaemon(d.paths)
	if err != nil {
		t.Fatal(err)
	}
	defer next.closeManagerLog()
	st := next.taskStatus(task)
	if st.LastRC != -1 {
		t.Fatalf("未完成的任务重启后 RC 应保持 -1，得到 %d", st.LastRC)
	}
	if got := lastText(st); !strings.Contains(got, "未完成") {
		t.Fatalf("未完成的任务应展示为“未完成”，得到 %q", got)
	}
}

// 确认守护进程版本已升到 2.1.67（1.0.205）。
func TestDaemonVersion2145(t *testing.T) {
	if version != "2.1.67" {
		t.Fatalf("守护进程版本应为 2.1.67，得到 %s", version)
	}
}
