//go:build linux

package main

import (
	"net"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

// 2.1.33 端口归属缓存：缓存命中不扫、无缓存扫一次、进程号变了重扫、
// 外来进程占端口能认出来。归属判定本身（G-P1-2）不变。

func listenLoopback(t *testing.T) (net.Listener, int) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return ln, ln.Addr().(*net.TCPAddr).Port
}

func startSleep(t *testing.T) *exec.Cmd {
	t.Helper()
	sleepBin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("系统里没有 sleep 命令")
	}
	// Setsid 自成进程组，免得跟测试进程同组、组展开时互相算进去。
	cmd := exec.Command(sleepBin, "300")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	return cmd
}

// addPortService 往守护进程配置里加一个带端口服务，并把它登记为“在运行”
// （procs 记给定 PID）。不记 children，所以 servicePIDsFrom 不扩组，
// expanded 就是给定的 PID 集合，归属判定精确可控。
func addPortService(t *testing.T, d *Daemon, id string, port int, pid int) {
	t.Helper()
	if err := d.mutate(func(c *Config) error {
		c.Services = append(c.Services, Service{ID: id, Name: id, Port: port, Restart: true})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	start := procStartTime(pid)
	if start == "" {
		t.Fatalf("读不到 PID %d 的启动时间", pid)
	}
	d.mu.Lock()
	d.procs[id] = procInfo{PID: pid, Start: start}
	d.mu.Unlock()
}

func findSvcStatus(rep Report, id string) (SvcStatus, bool) {
	for _, st := range rep.Services {
		if st.ID == id {
			return st, true
		}
	}
	return SvcStatus{}, false
}

// 缓存命中：进程号集合与端口都没变，直接用缓存，不扫 fd。
// 用一个根本没在监听的端口做证明——如果它现场扫了，只会判不通；
// 返回缓存里的“通”，说明没扫。
func TestPortOwnCacheHit(t *testing.T) {
	d := newTestDaemon(t)
	me := os.Getpid()
	ln, port := listenLoopback(t)
	ln.Close() // 端口已关：现场扫一定判不通
	svc := Service{ID: "s1", Name: "s1", Port: port}
	d.mu.Lock()
	d.portOwn = map[string]portOwnEntry{
		"s1": {at: time.Now(), port: port, pids: []int{me}, held: true, anyListen: true},
	}
	d.mu.Unlock()
	up, ok := d.cachedPortUp(svc, []int{me})
	if !ok {
		t.Fatal("cache should hit: same pids and port")
	}
	if !up {
		t.Fatal("cache hit should return cached held=true, not a live scan")
	}
	// 缓存里记的是“外来进程占着”：同样直接返回，不扫。
	d.mu.Lock()
	d.portOwn["s1"] = portOwnEntry{at: time.Now(), port: port, pids: []int{me}, held: false, anyListen: true}
	d.mu.Unlock()
	up, ok = d.cachedPortUp(svc, []int{me})
	if !ok || up {
		t.Fatal("cache hit should return cached held=false (foreign holder)")
	}
}

// 无缓存、进程号变了、端口变了：都算未命中，调用方负责扫一次再定。
func TestPortOwnCacheMiss(t *testing.T) {
	d := newTestDaemon(t)
	me := os.Getpid()
	_, port := listenLoopback(t)
	svc := Service{ID: "s1", Name: "s1", Port: port}
	if _, ok := d.cachedPortUp(svc, []int{me}); ok {
		t.Fatal("no cache entry should miss")
	}
	d.mu.Lock()
	d.portOwn = map[string]portOwnEntry{
		"s1": {at: time.Now(), port: port, pids: []int{me}, held: true, anyListen: true},
	}
	d.mu.Unlock()
	// 进程号变了：未命中。
	if _, ok := d.cachedPortUp(svc, []int{me + 100000}); ok {
		t.Fatal("changed pids should miss")
	}
	// 端口变了：未命中。
	if _, ok := d.cachedPortUp(Service{ID: "s1", Name: "s1", Port: port + 1}, []int{me}); ok {
		t.Fatal("changed port should miss")
	}
	// 进程号集合顺序不同、内容相同：算命中（无序比较）。
	if up, ok := d.cachedPortUp(svc, []int{me}); !ok || !up {
		t.Fatal("same pid set in any order should hit")
	}
}

// 进程号变了要重扫：重扫后缓存按新的进程号集合更新，归属按新集合判定。
func TestPortOwnCachePIDChangeRescans(t *testing.T) {
	d := newTestDaemon(t)
	me := os.Getpid()
	ln, port := listenLoopback(t)
	defer ln.Close()
	svc := Service{ID: "s1", Name: "s1", Port: port}
	// 旧缓存：测试进程持有端口。
	d.mu.Lock()
	d.portOwn = map[string]portOwnEntry{
		"s1": {at: time.Now(), port: port, pids: []int{me}, held: true, anyListen: true},
	}
	d.mu.Unlock()
	// 服务换了进程（sleep）：缓存未命中。
	sleep := startSleep(t)
	other := sleep.Process.Pid
	if _, ok := d.cachedPortUp(svc, []int{other}); ok {
		t.Fatal("changed pids should miss")
	}
	// 重扫并写缓存：端口仍由测试进程（外来者）持有，服务判不通。
	r := scanPortHolders([]int{port})[port]
	if up := d.attributePort(svc, []int{other}, r); up {
		t.Fatal("port held by a foreign process should not count as up for this service")
	}
	d.mu.Lock()
	e := d.portOwn["s1"]
	d.mu.Unlock()
	if !samePIDSet(e.pids, []int{other}) || e.held {
		t.Fatalf("cache should be updated to new pids with held=false, got %+v", e)
	}
	// 再查一次：新缓存命中，直接返回不通，不扫。
	if up, ok := d.cachedPortUp(svc, []int{other}); !ok || up {
		t.Fatal("updated cache should hit and return held=false")
	}
}

// 外来进程占端口：能认出来。测试进程持有端口，服务进程是另一个进程。
func TestForeignPortHolderIdentified(t *testing.T) {
	me := os.Getpid()
	ln, port := listenLoopback(t)
	defer ln.Close()
	sleep := startSleep(t)
	other := sleep.Process.Pid
	// 单端口扫描：持有者是测试进程，/proc/net 显示在监听。
	holders, anyListen := listenPortHolders(port)
	if !anyListen {
		t.Fatal("anyListen should be true for a listening port")
	}
	found := false
	for _, h := range holders {
		if h == me {
			found = true
		}
	}
	if !found {
		t.Fatalf("holders %v should include the test process %d", holders, me)
	}
	// 服务进程不是持有者：判不通，且能点名外来持有者。
	if held, _ := portHeldByOwn(port, []int{other}); held {
		t.Fatal("portHeldByOwn should be false for a foreign holder")
	}
	if held, _ := portHeldByOwn(port, []int{me}); !held {
		t.Fatal("portHeldByOwn should be true for the real holder")
	}
	if pid, _, ok := portForeignHolder(port, []int{other}); !ok || pid != me {
		t.Fatalf("portForeignHolder should name the test process, got pid=%d ok=%v", pid, ok)
	}
	// 归属写缓存：服务进程集合不含持有者 → held=false。
	d := newTestDaemon(t)
	svc := Service{ID: "s1", Name: "s1", Port: port}
	r := scanPortHolders([]int{port})[port]
	if up := d.attributePort(svc, []int{other}, r); up {
		t.Fatal("attributePort should be false for a foreign holder")
	}
}

// 一次扫描覆盖多个端口：只调一次 scanPortHolders，
// 两个在监听的端口与一个已关的端口各得其所。
func TestScanPortHoldersMulti(t *testing.T) {
	me := os.Getpid()
	ln1, p1 := listenLoopback(t)
	defer ln1.Close()
	ln2, p2 := listenLoopback(t)
	defer ln2.Close()
	ln3, p3 := listenLoopback(t)
	ln3.Close()
	results := scanPortHolders([]int{p1, p2, p3})
	for _, p := range []int{p1, p2} {
		r := results[p]
		if !r.anyListen {
			t.Fatalf("port %d should show anyListen", p)
		}
		found := false
		for _, h := range r.holders {
			if h == me {
				found = true
			}
		}
		if !found {
			t.Fatalf("port %d holders %v should include the test process", p, r.holders)
		}
	}
	if r := results[p3]; r.anyListen || len(r.holders) != 0 {
		t.Fatalf("closed port %d should show no listener, got %+v", p3, r)
	}
}

// 报告级：冷报告一次共享扫描、热报告走缓存；进程号变了重扫。
func TestReportPortCache(t *testing.T) {
	d := newTestDaemon(t)
	me := os.Getpid()
	lnOwn, pOwn := listenLoopback(t)
	lnForeign, pForeign := listenLoopback(t)
	// own：端口由测试进程持有，服务进程就是测试进程 → 通。
	addPortService(t, d, "own", pOwn, me)
	// foreign：端口由测试进程持有，服务进程是另一个 sleep → 不通。
	sleep := startSleep(t)
	addPortService(t, d, "foreign", pForeign, sleep.Process.Pid)

	rep := d.report()
	st, ok := findSvcStatus(rep, "own")
	if !ok || !st.PortUp {
		t.Fatalf("cold report: own service should be PortUp, got %+v", st)
	}
	st, ok = findSvcStatus(rep, "foreign")
	if !ok || st.PortUp {
		t.Fatalf("cold report: foreign-held service should not be PortUp, got %+v", st)
	}
	d.mu.Lock()
	if len(d.portOwn) != 2 {
		t.Fatalf("cold report should populate cache for both services, got %d entries", len(d.portOwn))
	}
	d.mu.Unlock()

	// 关掉 own 的监听：热报告仍走缓存（不扫），PortUp 保持 true。
	// 这是有意的取舍：进程活着、归属没变时不重扫；监督不依赖 PortUp，
	// 进程一换（重启）就重扫纠正。
	lnOwn.Close()
	lnForeign.Close()
	rep = d.report()
	st, _ = findSvcStatus(rep, "own")
	if !st.PortUp {
		t.Fatal("warm report: cache hit should keep PortUp without rescanning")
	}
	st, _ = findSvcStatus(rep, "foreign")
	if st.PortUp {
		t.Fatal("warm report: cached foreign holder should stay not-up")
	}

	// own 换了进程：缓存失效，重扫——监听已关，无人持有 → 不通。
	sleep2 := startSleep(t)
	start := procStartTime(sleep2.Process.Pid)
	d.mu.Lock()
	d.procs["own"] = procInfo{PID: sleep2.Process.Pid, Start: start}
	d.mu.Unlock()
	rep = d.report()
	st, _ = findSvcStatus(rep, "own")
	if st.PortUp {
		t.Fatal("after pid change: rescan should find the closed port not-up")
	}
}
