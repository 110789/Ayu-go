package main

import (
	"strings"
	"time"
)

// cleanupRemovedRunning 清掉 reload 已删除、进程现已退出的
// 服务残留登记：删除时进程还在跑而保留的 procs/desired/
// phase 等，进程死后不清的话重建同 ID 会继承旧登记、state
// 里也一直留着。进程还在跑的继续保留（重建同 ID 不重复
// 拉起）；同 ID 已重建进配置的只删待清理记录、不动登记。
func (d *Daemon) cleanupRemovedRunning() {
	d.mu.Lock()
	if len(d.removedSvc) == 0 {
		d.mu.Unlock()
		return
	}
	removed := make(map[string]Service, len(d.removedSvc))
	for id, svc := range d.removedSvc {
		removed[id] = svc
	}
	d.mu.Unlock()
	changed := false
	for id, svc := range removed {
		if _, found := d.svcByID(id); found {
			d.mu.Lock()
			delete(d.removedSvc, id)
			d.mu.Unlock()
			continue
		}
		d.invalidatePidsNeg(id)
		if len(d.pidsOf(svc)) > 0 {
			continue
		}
		d.mu.Lock()
		delete(d.removedSvc, id)
		delete(d.desired, id)
		delete(d.rst, id)
		delete(d.procs, id)
		delete(d.discovered, id)
		delete(d.exits, id)
		delete(d.alerts, id)
		delete(d.portOwn, id)
		delete(d.children, id)
		delete(d.bootDone, id)
		delete(d.booting, id)
		delete(d.pidsNeg, id)
		d.forgetServiceFeatureStateLocked(id)
		d.mu.Unlock()
		changed = true
	}
	if changed {
		d.saveState()
	}
}

func (d *Daemon) superviseOnce() time.Time {
	d.cleanupRemovedRunning()
	cfg := d.snapshot()
	// 组展开一轮只算一次（2.1.33）：各服务的 pidsOf 共用这份缓存，
	// 与 report() 的 O-1 同款；死子进程服务每轮省一次全组扫描。
	groups := groupCache{}
	// 包名扫描一轮只扫一次：只收集本轮真要观察/守护的应用
	// 服务（及它们依赖的应用服务），闲置应用服务不扫 /proc。
	var appPkgs []string
	d.mu.Lock()
	for _, s := range cfg.Services {
		if s.Hidden || d.booting[s.ID] || (d.coldStart && s.Auto && !d.bootDone[s.ID]) {
			continue
		}
		want := d.desired[s.ID]
		phase := svcPhase("")
		if d.feat != nil {
			phase = d.feat.phase[s.ID]
		}
		observe := want || phase == phaseStarted || phase == phaseWaiting || phase == phaseSuppressed || s.hasConditions()
		if s.Kind == "app" && (observe || (s.Restart && want)) {
			if pkg := appPkgOf(s); pkg != "" {
				appPkgs = append(appPkgs, pkg)
			}
		}
		if want && s.Restart && s.DependsOn != "" {
			if dep := cfg.service(s.DependsOn); dep != nil && dep.Kind == "app" {
				if pkg := appPkgOf(*dep); pkg != "" {
					appPkgs = append(appPkgs, pkg)
				}
			}
		}
	}
	d.mu.Unlock()
	appFound := scanAppPackages(appPkgs)
	topFn := lazyTopLookup()
	for _, s := range cfg.Services {
		d.mu.Lock()
		want := d.desired[s.ID]
		// 冷启动期间只跳过“接管旧进程”的恢复：bootSequence 已处理过的
		// 服务（成功拉起或 3 次失败均算）立即进入正常监督，不必等整条
		// 开机序列跑完；还没轮到的自启服务仍由 bootSequence 负责拉起，
		// 这里不提前恢复，以免绕过它的 StartDelay 门。
		booted := d.bootDone[s.ID]
		cold := d.coldStart
		// 正在由开机/重载路径拉起的服务也跳过：desired 已记、进程
		// 还没登记的窗口里它看着像“死了”，监督一碰就排重启、撞
		// 上刚拉起来的进程（1.0.159）。booting 由 bootStartWithRetry
		// 置位、markBootDone 清掉，覆盖 bootSequence 延迟门、
		// addedAuto（配置导入后拉起，coldStart 早已解除）与后台重试。
		booting := d.booting[s.ID]
		phase := svcPhase("")
		if d.feat != nil {
			phase = d.feat.phase[s.ID]
		}
		d.mu.Unlock()
		if cold && s.Auto && !booted {
			continue
		}
		if booting {
			continue
		}
		if s.Hidden {
			// 隐藏服务不监督（与 featureTick/boot/startAll
			// 同口径）：desired 保留，恢复显示后继续监督。
			continue
		}
		if s.Kind == "app" {
			observe := want || phase == phaseStarted || phase == phaseWaiting || phase == phaseSuppressed || s.hasConditions()
			if !observe && !(s.Restart && want) {
				continue // 闲置应用服务不扫进程
			}
			// 应用服务没开崩溃守护也要观察进程存活变化记来源
			// 日志（1.0.195），但绝不拉起：观察完直接下一项，
			// 不进 gateBlocked/tryRestart，划卡杀掉不复活。
			pids := d.pidsOfWithApp(s, groups, appFound)
			if observe {
				d.observeAppProcess(s, pids)
				d.maybeSuppressAppTop(s, pids, topFn)
			}
			if !s.Restart {
				continue
			}
			if !want {
				continue
			}
			if len(pids) > 0 {
				if d.noteStable(s) {
					d.saveState()
				}
				continue
			}
			if ok, reason := d.startGateWithApp(s, appFound); !ok {
				d.gateBlocked(s, reason)
				continue
			}
			d.tryRestart(s)
			continue
		}
		if !want {
			continue
		}
		if len(d.pidsOfWithApp(s, groups, appFound)) > 0 {
			if d.noteStable(s) {
				d.saveState()
			}
			continue
		}
		if ok, reason := d.startGateWithApp(s, appFound); !ok {
			d.gateBlocked(s, reason)
			continue
		}
		d.tryRestart(s)
	}
	// 1.0.144：日志自动清理搭在监督循环里顺带做，每天最多一次，
	// 不到点时只是一次时间比较，零开销。
	d.maybeCleanupLogs(cfg)
	return d.nextRetry()
}

// adoptApps 把外部启动的 app 进程认领为 desired。只在非冷启动时由
// newDaemon 调用：冷启动下 desired 为空，停机期间用户手动起的同名
// 应用会被误认领；管理器重启时 desired 已从 state 恢复，已停的服务
// 因 desired 已知而不会被认领。
// 1.0.110（A6-P2-11，audit #4 G-P2-16 从未修）：只认领 Auto=true
// 的服务——没有 desired 记录的 Auto=false 服务（停机期间手改配置
// 加进去的、或 state.json 里恰好没有它那条）之前会被误认领并纳入
// 崩溃重启，用户从没让守护进程管它。
func (d *Daemon) adoptApps() {
	cfg := d.snapshot()
	for _, s := range cfg.Services {
		if (s.Kind == "app") && s.Auto && s.Restart && len(d.pidsOf(s)) > 0 {
			if ok, _ := d.startGate(s); !ok {
				// 条件未满足不接管为期望运行：记本轮已启动，
				// 交 featureTick 自动停，不被监督复活。手动停
				// 抑制不覆盖（与 adoptRunningAtStartup 同口径）。
				f := d.features()
				d.mu.Lock()
				if f.phase[s.ID] != phaseSuppressed {
					f.phase[s.ID] = phaseStarted
				}
				d.mu.Unlock()
				continue
			}
			d.mu.Lock()
			if _, known := d.desired[s.ID]; !known {
				d.desired[s.ID] = true
			}
			d.mu.Unlock()
		}
	}
}

func (d *Daemon) nextRetry() time.Time {
	d.mu.Lock()
	defer d.mu.Unlock()
	var next time.Time
	for id, ri := range d.rst {
		service := d.cfg.service(id)
		if service == nil || !service.Restart || service.Hidden || ri.GaveUp || !d.desired[id] {
			continue
		}
		// 只算 Pending（等退避到期）：Starting 的 NextTry 已到期，
		// 算进去主循环在 waitReady 期间每 200ms 空转全量扫描。
		if !ri.Pending {
			continue
		}
		if ri.NextTry.IsZero() {
			continue
		}
		if next.IsZero() || ri.NextTry.Before(next) {
			next = ri.NextTry
		}
	}
	return next
}

// Original scheduler cadence is retained. Direct child exits are delivered
// by Wait; adopted PIDs use pidfd events; this interval is fallback only.
// checkInterval reads only CheckSec under the lock instead of deep-cloning
// the whole config (services, tasks and every string slice) on each tick.
func (d *Daemon) checkInterval() time.Duration {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.cfg.checkEvery()
}

func (d *Daemon) nextSupervision(retry time.Time) time.Time {
	now := time.Now()
	next := now.Add(d.checkInterval())
	if !retry.IsZero() && retry.Before(next) {
		next = retry
	}
	d.mu.Lock()
	for id, ri := range d.rst {
		service := d.cfg.service(id)
		if service == nil || service.Hidden || !service.Restart || !d.desired[id] || ri.Starting {
			continue
		}
		pi, tracked := d.procs[id]
		base := ri.LastLaunch
		if tracked && time.Unix(pi.At, 0).After(base) {
			base = time.Unix(pi.At, 0)
		}
		if !base.IsZero() {
			deadline := base.Add(service.stableAfter())
			if deadline.After(now) && deadline.Before(next) {
				next = deadline
			}
		}
	}
	d.mu.Unlock()
	if next.Before(now.Add(200 * time.Millisecond)) {
		next = now.Add(200 * time.Millisecond)
	}
	return next
}

// Return true only when state changed so the stable-reset budget is persisted
// once rather than rewriting state every monitoring tick.
func (d *Daemon) noteStable(s Service) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	pi, tracked := d.procs[s.ID]
	ri := d.rst[s.ID]
	if ri == nil {
		return false
	}
	base := ri.LastLaunch
	if tracked {
		if t := time.Unix(pi.At, 0); t.After(base) {
			base = t
		}
	}
	if !base.IsZero() && time.Since(base) >= s.stableAfter() {
		delete(d.rst, s.ID)
		return true
	}
	return false
}

func (d *Daemon) tryRestart(s Service) {
	defer d.saveState()
	d.mu.Lock()
	current := d.cfg.service(s.ID)
	if current == nil || !d.desired[s.ID] || current.Hidden || !current.Restart ||
		d.feat != nil && d.feat.phase[s.ID] == phaseSuppressed {
		d.mu.Unlock()
		return
	}
	s = *current
	ri := d.rst[s.ID]
	if ri == nil {
		ri = &restartInfo{}
		d.rst[s.ID] = ri
	}
	if ri.GaveUp || ri.Starting {
		d.mu.Unlock()
		return
	}
	if time.Now().Before(ri.NextTry) {
		ri.Pending = true
		d.mu.Unlock()
		return
	}
	if ri.Count >= s.maxRestarts() {
		ri.GaveUp = true
		ri.Pending = false
		d.mu.Unlock()
		d.recordGaveUp(s)
		d.svcLog(s, "%s 重启失败：已达上限 %d 次", s.Name, s.maxRestarts())
		return
	}
	ri.Pending = false
	ri.Count++
	n := ri.Count
	shift := n - 1
	if shift > 20 {
		shift = 20
	}
	delay := time.Duration(1<<uint(shift)) * time.Second
	if limit := s.backoffMax(); delay > limit {
		delay = limit
	}
	ri.NextTry = time.Now().Add(delay)
	ri.LastLaunch = time.Now()
	ri.Starting = true
	d.mu.Unlock()
	// 重启尝试不记日志，成功/失败才记结果行。
	// 每轮崩溃只发一次通知（n==1）：后续重试不再重复发，拉起来或
	// 放弃时用同一个 tag 更新这条通知，不会刷屏。
	if n == 1 {
		d.notifySvcCrash(s)
	}
	// 退出已开始时不拉重启 goroutine：Starting 打回去，别让
	// superviseOnce 以为重启还在进行中。
	if !d.opsAdd() {
		d.mu.Lock()
		if d.rst[s.ID] == ri {
			ri.Starting = false
		}
		d.mu.Unlock()
		return
	}
	go func() {
		defer d.opsWG.Done()
		defer func() {
			// 重启 goroutine 的 panic 只记日志：不能把整个守护进程拖垮。
			// A8-P2-4：这行是守护进程诊断，不走 svcLog 门控。
			if r := recover(); r != nil {
				d.lg.Printf("%s 重启时 panic（已恢复）: %v", s.Name, r)
				d.mu.Lock()
				if d.rst[s.ID] == ri {
					ri.Starting = false
				}
				d.mu.Unlock()
			}
		}()
		defer d.saveState()
		// 先等退避 delay 再拉起：到期前每 200ms 复核一次运行意图，
		// 手动停止或守护进程退出（ctx 取消）都能打断等待，不再
		// 像以前那样算出 delay 却立即拉起、几秒内连拉 8 次。
		timer := time.NewTimer(delay)
		defer timer.Stop()
		ticker := time.NewTicker(200 * time.Millisecond)
		defer ticker.Stop()
		var done <-chan struct{}
		if d.ctx != nil {
			done = d.ctx.Done()
		}
		for {
			select {
			case <-done:
				d.mu.Lock()
				if d.rst[s.ID] == ri {
					ri.Starting = false
				}
				d.mu.Unlock()
				return
			case <-ticker.C:
				d.mu.Lock()
				want := d.desired[s.ID]
				d.mu.Unlock()
				if !want {
					d.mu.Lock()
					if d.rst[s.ID] == ri {
						ri.Starting = false
						ri.Pending = false
					}
					d.mu.Unlock()
					return
				}
			case <-timer.C:
				goto start
			}
		}
	start:
		// 只在复核“是否仍应重启”这一刻持 opMu；真正拉起不在锁里，
		// 免得 waitReady 的等待堵住其他变更 IPC。手动停止可能在排队
		// 期间取消这次重启，复核时必须拦住，绝不复活已停的服务。
		d.opMu.Lock()
		d.mu.Lock()
		latest := d.cfg.service(s.ID)
		allowed := latest != nil && !latest.Hidden && latest.Restart && d.desired[s.ID] && d.rst[s.ID] == ri &&
			!(d.feat != nil && d.feat.phase[s.ID] == phaseSuppressed) &&
			(d.ctx == nil || d.ctx.Err() == nil)
		if !allowed {
			if d.rst[s.ID] == ri {
				ri.Starting = false
				ri.Pending = false
			}
			d.mu.Unlock()
			d.opMu.Unlock()
			return
		}
		d.mu.Unlock()
		// 退避等待期间服务可能已被开机/重载路径拉起来：先复核存活，
		// 再决定删不删 procs 登记。登记一删，pidsOf 就认不出刚拉
		// 起来的活进程，端口守卫会把它当外来进程拦下、再排一轮
		// 重启，无限循环（1.0.159：18:07 日志里 Ayu 8080 就是这么
		// 撞上的）。复核时只持 opMu（pidsOf 自己取 d.mu），不与
		// 别的 start/stop 抢跑。
		if p := d.pidsOf(*latest); len(p) > 0 {
			// 服务已在运行（别的路径在退避期间拉起来的）：不删登记、
			// 不拉副本，按“已恢复”收尾；重启预算留给 noteStable
			// 在稳定后清掉。
			d.mu.Lock()
			if d.rst[s.ID] == ri {
				ri.Starting = false
				ri.Pending = false
			}
			d.mu.Unlock()
			d.opMu.Unlock()
			d.clearGaveUp(s.ID)
			d.notifySvcRecovered(*latest)
			d.mu.Lock()
			d.supReq = true
			d.mu.Unlock()
			d.kick()
			return
		}
		// 确认死了才删登记：startSvc 随后会重建它。失败时留一条
		// 旧登记也无害（pidsOf 按 PID+启动时间验活，死了就走认领）。
		d.mu.Lock()
		delete(d.procs, s.ID)
		d.mu.Unlock()
		d.opMu.Unlock()
		// 退避期间门控可能关上（依赖死了/条件不满足）：不拉起，
		// 记等门，门开后由 featureTick 拉。重启预算已计这一次。
		if ok, reason := d.startGate(*latest); !ok {
			d.gateBlocked(*latest, reason)
			d.mu.Lock()
			if d.rst[s.ID] == ri {
				ri.Starting = false
				ri.Pending = false
			}
			d.mu.Unlock()
			return
		}
		if msg, err := d.startSvc(s.ID, false); err != nil {
			// A8-P2-4：重启失败是守护进程诊断，不走 svcLog 门控。
			d.lg.Printf("%s 启动失败: %v", s.Name, err)
			// 疑似守护化（直系子进程退了、同组还有活进程）：再拉只会
			// 多留副本，直接放弃，不进下一轮退避。
			if strings.Contains(err.Error(), "疑似已守护化") {
				d.mu.Lock()
				if d.rst[s.ID] == ri {
					ri.GaveUp = true
					ri.Starting = false
					ri.Pending = false
				}
				d.mu.Unlock()
				d.recordGaveUp(s)
			}
		} else {
			d.svcLog(s, "%s", msg)
			d.clearGaveUp(s.ID)
			// 用同一个 tag 更新那条“服务异常”通知，变成“已恢复”。
			d.notifySvcRecovered(s)
		}
		d.mu.Lock()
		if d.rst[s.ID] == ri {
			ri.Starting = false
		}
		d.supReq = true
		d.mu.Unlock()
		d.kick()
	}()
}
