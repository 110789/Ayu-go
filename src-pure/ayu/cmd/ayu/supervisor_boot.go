package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// topoOrderIDs 按依赖拓扑排序：被依赖的排前面（A 依赖 B、B 依赖 C
// 时顺序 C、B、A）。依赖不在集合里（非自启/已删）不影响排序，
// 门控仍会等它就绪。环已被保存校验与 sanitize 拦掉，这里再兜底
// 防死循环：排不完的按原序补在后面。
func (d *Daemon) topoOrderIDs(ids []string) []string {
	cfg := d.snapshot()
	inSet := map[string]bool{}
	for _, id := range ids {
		inSet[id] = true
	}
	var out []string
	done := map[string]bool{}
	for len(out) < len(ids) {
		progressed := false
		for _, id := range ids {
			if done[id] {
				continue
			}
			dep := ""
			if s := cfg.service(id); s != nil {
				dep = s.DependsOn
			}
			if dep == "" || !inSet[dep] || done[dep] {
				out = append(out, id)
				done[id] = true
				progressed = true
			}
		}
		if !progressed {
			for _, id := range ids {
				if !done[id] {
					out = append(out, id)
					done[id] = true
				}
			}
		}
	}
	return out
}

func (d *Daemon) orderIDs(onlyAuto bool) []string {
	cfg := d.snapshot()
	var ids []string
	for _, s := range cfg.Services {
		if s.Hidden {
			continue
		}
		if !onlyAuto || s.Auto {
			ids = append(ids, s.ID)
		}
	}
	return ids
}

func (d *Daemon) startAll() string {
	// 并发拉起、再汇总结果：串行等每个 waitReady 会让 App 侧 15 秒
	// 超时先到、守护进程还在继续启动，结果与显示脱节。
	ids := d.orderIDs(false)
	out := make([]string, len(ids))
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Add(1)
		go func(i int, id string) {
			defer wg.Done()
			if sv, found := d.svcByID(id); found {
				d.noteManualStart(id)
				if reason := d.manualStartGate(sv); reason != "" && reason != manualAlreadyRunning {
					out[i] = sv.Name + " " + reason + "，就绪后自动启动"
					return
				}
			}
			msg, err := d.startSvc(id, true)
			if err != nil {
				msg = "失败: " + err.Error()
			}
			// 成功后不再补 noteManualStart：它会清掉 startSvc
			// 刚记的 phase=started，防外杀复活的标记就没了。
			out[i] = msg
		}(i, id)
	}
	wg.Wait()
	return strings.Join(out, "\n")
}

func (d *Daemon) stopAll() string {
	ids := d.orderIDs(false)
	for i, j := 0, len(ids)-1; i < j; i, j = i+1, j-1 {
		ids[i], ids[j] = ids[j], ids[i]
	}
	out := make([]string, len(ids))
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Add(1)
		go func(i int, id string) {
			defer wg.Done()
			// 先记手动停再停：stopSvc 等待期间条件翻转的
			// featureTick 不看 desired、看 phase，
			// 停完才记抑制会留一个把刚停的服务又拉起的窗口。
			d.noteManualStop(id)
			msg, err := d.stopSvc(id)
			if err != nil {
				msg = "失败: " + err.Error()
			}
			out[i] = msg
		}(i, id)
	}
	wg.Wait()
	return strings.Join(out, "\n")
}

// bootLogSvc：开机流程里带服务名的行（A8-P2-5）。boot.log 照写；
// 往 daemon.log 的镜像按该服务的 Log 开关走，与 svcLog 同规则——
// 没勾选“保存运行日志”的服务，开机启动失败也不往 daemon.log 写。
// 服务查不到时照常镜像（无法判断开关）。
func (d *Daemon) bootLogSvc(id string, format string, a ...any) {
	line := fmt.Sprintf(format, a...)
	d.writeBootLog(line)
	if s, found := d.svcByID(id); found && !s.Log {
		return
	}
	d.lg.Print(line)
}

var bootLogMu sync.Mutex

func (d *Daemon) writeBootLog(line string) {
	bootLogMu.Lock()
	defer bootLogMu.Unlock()
	path := filepath.Join(managerLogDir(d.paths, d.snapshot()), "boot.log")
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	trimLog(path)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "[%s] %s\n", time.Now().Format("2006-01-02 15:04:05"), line)
}

// bootSequence starts autostart services in list order. Each service's
// start delay counts down from boot CONCURRENTLY (one gate goroutine per
// delayed service), and each service starts in its OWN goroutine once its
// gate opens: a 600s delay on service 0 no longer blocks service 1 (delay
// 0) behind it. Order is only a list-order hint, not a dependency chain.
func (d *Daemon) bootSequence() {
	ids := d.topoOrderIDs(d.orderIDs(true))
	gates := make([]chan struct{}, len(ids))
	for i, id := range ids {
		gate := make(chan struct{})
		gates[i] = gate
		delay := 0
		if sv, found := d.svcByID(id); found {
			delay = sv.StartDelaySec
		}
		// 门 goroutine 听 ctx：守护进程退出时不再傻等满延迟，quit 才能
		// 不等 bootSequence 自己结束。
		var done <-chan struct{}
		if d.ctx != nil {
			done = d.ctx.Done()
		}
		if delay > 0 {
			go func() {
				select {
				case <-time.After(time.Duration(delay) * time.Second):
					close(gate)
				case <-done:
				}
			}()
		} else {
			close(gate)
		}
	}
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Add(1)
		go func(i int, id string) {
			defer wg.Done()
			var done <-chan struct{}
			if d.ctx != nil {
				done = d.ctx.Done()
			}
			select {
			case <-gates[i]:
				d.bootStartWithRetry(id)
			case <-done:
			}
		}(i, id)
	}
	wg.Wait()
	// 自启流程结束后，冷启动标记解除；此后 superviseOnce 才负责崩溃恢复。
	d.mu.Lock()
	d.coldStart = false
	d.mu.Unlock()
}

// bootStartWithRetry 在开机序列里拉起一个自启服务：第 1 次同步做，
// 还失败就把剩下的重试放到后台做，bootSequence 马上拉下一个服务，
// 不让一个服务的 3 次重试（最坏约 66 秒）拖住后面所有服务。
// 无论成功还是 3 次失败，都标记该服务已被开机序列处理过，
// superviseOnce 从此对它恢复正常监督；3 次失败后监督器按
// MaxRestarts/退避继续接管（desired 已记为 true）。
// goBootStartWithRetry 是 bootStartWithRetry 的 goroutine 版，
// 纳入 opsWG：quit 等待在途操作时能等到它。
func (d *Daemon) goBootStartWithRetry(id string) {
	// 卸载清理期间不开机自启：清理要的是全停，不是边停边拉。
	if d.isUninstalling() {
		d.markBootDone(id)
		return
	}
	// 退出已开始时不拉自启 goroutine（reload 的 addedAuto 路径也会
	// 走到这里）：守护进程正在退出，不再启动新服务。
	if !d.opsAdd() {
		// 1.0.117：这行也是该服务的生命周期日志，没勾选就不写。
		if s, found := d.svcByID(id); found {
			d.svcLog(s, "守护进程正在退出，跳过自启 %s", id)
		}
		return
	}
	go func() {
		defer d.opsWG.Done()
		d.bootStartWithRetry(id)
	}()
}

func (d *Daemon) bootStartWithRetry(id string) {
	// 卸载清理期间不开机自启（与 goBootStartWithRetry 同款门）。
	if d.isUninstalling() {
		d.markBootDone(id)
		return
	}
	// 退出时不再拉起：quit 的等待要能收敛，门已开但 ctx 已取消的
	// 服务不再启动。
	if d.ctx != nil && d.ctx.Err() != nil {
		d.markBootDone(id)
		return
	}
	// 排队期间服务已被删：不记 desired/booting 残留，也不重试。
	if _, found := d.svcByID(id); !found {
		d.markBootDone(id)
		return
	}
	// 自启服务本来就该跑：先把运行意图记下来，再以“非用户操作”拉起，
	// 失败时不再把 desired 清掉。正在拉起的标记（booting）与
	// markBootDone 对称：监督器在拉起/后台重试期间跳过这个服务，
	// 免得 desired 已记、进程还没登记的窗口里把它当崩溃排重启
	// （1.0.159：配置导入后 addedAuto 拉起时 coldStart 早已解除，
	// 冷启动门拦不住，监督与拉起会抢跑、撞端口守卫）。
	// 守护进程重启（非冷启动）重跑开机序列时，被外杀且没开
	// 崩溃守护、或手动停抑制中的自启服务不复活：打开 App
	// 触发守护进程升级重启绝不拉起它们（1.0.191 真机）。
	// 冷启动是新一轮开机周期，照常自启。
	if sv, found := d.svcByID(id); found && len(d.pidsOf(sv)) == 0 {
		d.mu.Lock()
		cold := d.coldStart
		suppressed := d.feat != nil && d.feat.phase[id] == phaseSuppressed
		started := d.feat != nil && d.feat.phase[id] == phaseStarted
		d.mu.Unlock()
		// suppressed 无条件挡：冷启动不恢复 phase，抑制只可能
		// 是本次开机内用户手动停的（开机延迟期间按了停止），
		// 不能被开机序列又拉起来。
		if suppressed || !cold && started && !sv.Restart {
			d.markBootDone(id)
			return
		}
	}
	d.mu.Lock()
	if d.booting == nil {
		d.booting = map[string]bool{}
	}
	d.booting[id] = true
	d.mu.Unlock()
	d.markDesired(id, true)
	if sv, found := d.svcByID(id); found {
		if ok, reason := d.startGate(sv); !ok {
			d.gateBlocked(sv, reason)
			d.bootLogSvc(id, "%s %s", sv.Name, reason)
			d.markBootDone(id)
			return
		}
	}
	msg, err := d.bootStartOnce(id)
	if err == nil {
		if !strings.Contains(msg, "等待") {
			d.bootLogSvc(id, "%s", msg)
		}
		d.markBootDone(id)
		return
	}
	d.bootLogSvc(id, "%s 启动失败: %v", id, err)
	// 退出已开始时不再排第 2、3 次重试：开机序列已标记该服务处理过，
	// 免得 waitInFlightOps 永远等不到收敛。
	if !d.opsAdd() {
		d.markBootDone(id)
		return
	}
	go func() {
		defer d.opsWG.Done()
		d.bootRetryInBackground(id)
	}()
}

// bootStartOnce 是开机拉起的单次尝试（测试可注入 bootStartFn）。
func (d *Daemon) bootStartOnce(id string) (string, error) {
	if d.bootStartFn != nil {
		return d.bootStartFn(id)
	}
	return d.startSvc(id, false)
}

func (d *Daemon) markBootDone(id string) {
	d.mu.Lock()
	if d.bootDone == nil {
		d.bootDone = map[string]bool{}
	}
	d.bootDone[id] = true
	// 开机/重载拉起结束，监督器从此接管：正在拉起的标记与 bootDone
	// 对称清掉，否则监督器永远跳过这个服务、崩了也不重启。
	delete(d.booting, id)
	d.mu.Unlock()
}

// bootRetryInBackground 做第 2、3 次重试。监督器在冷启动结束后也会
// 接管这个服务（desired 已记为 true），两边都经 startSvc 的 opMu
// 串行，不会重复拉起；先跑起来的那一方胜出，另一方看到已在运行就收手。
func (d *Daemon) bootRetryInBackground(id string) {
	defer d.markBootDone(id)
	wait := d.bootRetryWait
	if wait <= 0 {
		wait = 20 * time.Second
	}
	for i := 2; i <= 3; i++ {
		var done <-chan struct{}
		if d.ctx != nil {
			done = d.ctx.Done()
		}
		select {
		case <-time.After(wait):
		case <-done:
			return
		}
		d.mu.Lock()
		suppressed := d.feat != nil && d.feat.phase[id] == phaseSuppressed
		want := d.desired[id]
		d.mu.Unlock()
		if suppressed || !want {
			return
		}
		msg, err := d.bootStartOnce(id)
		if err == nil {
			if !strings.Contains(msg, "等待") {
				d.bootLogSvc(id, "%s", msg)
			}
			return
		}
		d.bootLogSvc(id, "%s 启动失败: %v", id, err)
	}
}
