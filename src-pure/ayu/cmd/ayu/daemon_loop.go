package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// envLoopExited 环境事件某一路 loop 退出（非主动 close）时
// 清对应 env 标志、记一行日志并唤醒主循环：标志不清的话
// condFallbackLocked 还按事件驱动给 5 分钟兜底，那类条件
// 实际已无事件源、翻转要等 5 分钟才被发现。清掉后兜底
// 降级为 15 秒评估生效。
func (d *Daemon) envLoopExited(kind string) {
	d.mu.Lock()
	changed := false
	switch kind {
	case "wifi":
		changed = d.envWifiOn
		d.envWifiOn = false
	case "charge":
		changed = d.envChargeOn
		d.envChargeOn = false
	case "unlock":
		changed = d.envUnlockOn
		d.envUnlockOn = false
	}
	d.mu.Unlock()
	if changed {
		d.lg.Printf("环境事件监听 %s 已退出，该类条件沿用兜底评估", kind)
	}
	d.condKick()
}

// rebuildUninstallWatcher 复核不通过后重建卸载看门：旧
// watcher 发信号后 loop 已退出，关掉换新的继续盯父目录。
func (d *Daemon) rebuildUninstallWatcher() error {
	d.mu.Lock()
	old := d.uninstallWatcher
	d.uninstallWatcher = nil
	d.mu.Unlock()
	if old != nil {
		old.Close()
	}
	w, err := newUninstallWatcher(uninstallAppDataParentDir, d.uninstallCh)
	if err != nil {
		return err
	}
	d.mu.Lock()
	d.uninstallWatcher = w
	d.mu.Unlock()
	return nil
}

// mainLoop 是 runMainLoop 的外壳：panic 后带退避重进，不让一次偶发
// panic（如 /proc 解析越界）把监督与调度静默全停；退避从 1 秒指数
// 涨到 30 秒封顶，避免热循环。ctx 取消时正常退出，不再重进。
func (d *Daemon) mainLoop(ctx context.Context) {
	backoff := time.Second
	for {
		func() {
			defer func() {
				if r := recover(); r != nil {
					d.lg.Printf("主循环 panic（已恢复，%s 后重进）: %v", backoff, r)
				}
			}()
			d.runMainLoop(ctx)
		}()
		if ctx.Err() != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < 30*time.Second {
			backoff *= 2
			if backoff > 30*time.Second {
				backoff = 30 * time.Second
			}
		}
	}
}

// Follow the original event-driven scheduler: Wait exits, pidfd notifications,
// restart deadlines and task deadlines wake a single loop. No one-second scan.
func (d *Daemon) runMainLoop(ctx context.Context) {
	events, err := newProcessEvents(d.requestSupervision)
	d.mu.Lock()
	d.events = events
	d.mu.Unlock()
	defer func() { d.mu.Lock(); d.events = nil; d.mu.Unlock() }()
	if err != nil {
		d.lg.Printf("退出事件监听不可用，沿用检查间隔兜底: %v", err)
	} else {
		defer events.close()
	}
	// 环境事件源按类记录；主循环 panic 重进时先清上一轮标记，
	// 本轮建不起来就不能再按事件驱动拉长兜底。
	d.mu.Lock()
	d.envWifiOn, d.envChargeOn, d.envUnlockOn = false, false, false
	d.mu.Unlock()
	envEv, envErr := newEnvEvents(d.envKick, d.envLoopExited)
	if envErr != nil {
		d.lg.Printf("环境事件监听不可用，条件沿用兜底评估: %v", envErr)
	} else {
		defer func() {
			envEv.close()
			d.mu.Lock()
			d.envWifiOn, d.envChargeOn, d.envUnlockOn = false, false, false
			d.mu.Unlock()
		}()
		d.mu.Lock()
		d.envWifiOn, d.envChargeOn, d.envUnlockOn = envEv.flags()
		d.mu.Unlock()
		if len(envEv.failed) > 0 {
			d.lg.Printf("环境事件监听部分不可用（%s），缺失类条件沿用兜底评估", envEv.describe())
		}
	}
	alarm, alarmErr := newWakeAlarm(d.onWakeAlarm)
	if alarmErr != nil {
		d.lg.Printf("定时任务在息屏时可能延迟到下次亮屏: %v", alarmErr)
		d.setAlarmDead(true)
	}
	// 闹钟的 close 由这里统一管：重建时旧闹钟（已死）先 close 掉再换
	// 新，避免 defer 只关最初那一个、重建的闹钟泄漏 fd。
	defer func() {
		if alarm != nil {
			alarm.close()
		}
	}()
	// tryRebuildAlarm 重建唤醒闹钟：成功返回新闹钟并清掉已死标记；
	// 失败返回 nil、记一笔、留给主循环 60 秒后重试（A7-P2-29）。
	tryRebuildAlarm := func() *wakeAlarm {
		na, aerr := newWakeAlarm(d.onWakeAlarm)
		if aerr != nil {
			d.lg.Printf("唤醒闹钟重建失败，息屏任务到点不再唤醒: %v", aerr)
			d.setAlarmDead(true)
			return nil
		}
		d.setAlarmDead(false)
		return na
	}
	// 闹钟死后/创建失败后每 60 秒重试一次重建。
	var alarmRetryAt time.Time
	if alarm == nil {
		alarmRetryAt = time.Now().Add(time.Minute)
	}
	nextSup := time.Now()
	for {
		now := time.Now()
		if alarm == nil && !alarmRetryAt.IsZero() && !now.Before(alarmRetryAt) {
			if alarm = tryRebuildAlarm(); alarm != nil {
				alarmRetryAt = time.Time{}
			} else {
				alarmRetryAt = now.Add(time.Minute)
			}
		}
		d.mu.Lock()
		req := d.supReq
		d.supReq = false
		d.mu.Unlock()
		if req || !now.Before(nextSup) {
			retry := d.superviseOnce()
			d.refreshProcessEvents(events)
			nextSup = d.nextSupervision(retry)
		}
		d.featureTick(now)
		next, taskNext := d.schedStep(now)
		if alarm != nil {
			// Wake the device for the next task only. Supervision and
			// restart retries deliberately stay off the alarm: the
			// services they watch are frozen while suspended anyway.
			// 布防失败要记一次（只在报错变化时记），不能悄悄吞掉：
			// 否则任务到点不唤醒、无从排查。
			var armErr error
			if taskNext.IsZero() {
				armErr = alarm.arm(0)
			} else {
				armErr = alarm.arm(time.Until(taskNext))
			}
			if armErr != nil {
				msg := armErr.Error()
				d.mu.Lock()
				changed := d.alarmErrLast != msg
				d.alarmErrLast = msg
				d.mu.Unlock()
				if changed {
					d.lg.Printf("唤醒闹钟布防失败: %v", armErr)
				}
			} else {
				d.mu.Lock()
				d.alarmErrLast = ""
				d.mu.Unlock()
			}
		}
		if nextSup.Before(next) {
			next = nextSup
		}
		// 新功能（探活/条件/等门）需要更勤的醒来节奏时缩短等待；
		// 定时器不拿唤醒锁，息屏挂起时自然停，不新增唤醒。
		if fw := d.nextFeatureWait(); fw > 0 {
			if ft := now.Add(fw); ft.Before(next) {
				next = ft
			}
		}
		wait := time.Until(next)
		if wait < 200*time.Millisecond {
			wait = 200 * time.Millisecond
		}
		// 闹钟 loop 退出时 done 关闭：nil 通道在 select 里永久阻塞，
		// 没有闹钟时这一路自然不触发。
		var alarmDone <-chan struct{}
		if alarm != nil {
			alarmDone = alarm.done
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-d.uninstallCh:
			timer.Stop()
			// 信号只是提示，清理前复核：DE 与 CE 数据目录都在
			// （如开机未解锁的瞬时状态）就不清理，继续监督。
			if !isAppDataDirGone() {
				// 复核不通过：旧 watcher 已因发信号退出
				// loop，不重建的话之后真卸载再无信号。
				d.lg.Printf("卸载看门信号复核未通过（App 数据目录还在），重建看门")
				if err := d.rebuildUninstallWatcher(); err != nil {
					d.lg.Printf("卸载看门重建失败（App 卸载后需手动清理）: %v", err)
					continue
				}
				if !isAppDataDirGone() {
					continue
				}
				// 重建窗口里真卸载了：落到下面清理。
			}
			// App 已卸载：清理在主循环里同步做（与 superviseOnce
			// 同一个 goroutine，不和监督抢跑；不新增唤醒、不改
			// 监督间隔）；清完取消 ctx、退出。清理本身会压住
			// saveState，runDaemon 尾部不再写状态。
			d.performUninstallCleanup("watch")
			if d.quit != nil {
				d.quit()
			}
			return
		case <-d.wake:
			timer.Stop()
		case <-timer.C:
		case <-alarmDone:
			timer.Stop()
			if ctx.Err() != nil {
				return
			}
			// 闹钟循环已死（连续 5 次等待失败退出）：立即重建，
			// 恢复息屏唤醒；重建失败则 60 秒后重试，期间 report()
			// 里暴露已死状态（A7-P2-29）。
			alarm.close()
			alarm = nil
			d.setAlarmDead(true)
			if alarm = tryRebuildAlarm(); alarm == nil {
				alarmRetryAt = time.Now().Add(time.Minute)
			}
		}
	}
}

// setAlarmDead 记录唤醒闹钟是否已死，供 report() 暴露（A7-P2-29）。
func (d *Daemon) setAlarmDead(dead bool) {
	d.mu.Lock()
	d.alarmDead = dead
	d.mu.Unlock()
}

// portOwnEntry 是端口归属缓存的一项：上次认领时该服务的进程号集合
// （无序比较）与该端口的归属结论。进程号集合与端口都没变，归属结论
// 就不会变（端口只能由当时持有它的进程继续持有，换进程才可能易主），
// 报告时直接用缓存，不扫 fd；只有没缓存、换了端口或进程号变了才重扫。
type portOwnEntry struct {
	at        time.Time
	port      int
	pids      []int // 展开后的进程号集合（servicePIDsFrom 的结果）
	held      bool  // 上次认领时，该端口的 LISTEN socket 是否由 pids 里的进程持有
	anyListen bool  // 上次认领时，/proc/net 是否显示该端口有 LISTEN socket
}

// samePIDSet 比较两组进程号是否相同（无序、多重集）。
func samePIDSet(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	n := make(map[int]int, len(a))
	for _, x := range a {
		n[x]++
	}
	for _, x := range b {
		if n[x] == 0 {
			return false
		}
		n[x]--
	}
	return true
}

// cachedPortUp 用归属缓存判定端口是否“为该服务而通”。命中时返回
// (结论, true)，不扫 fd；没命中返回 (false, false)，调用方负责扫一次
// 再定。/proc/net 里看不到 LISTEN（监听者在别的网络命名空间）时回落
// 到拨号。
func (d *Daemon) cachedPortUp(s Service, expanded []int) (bool, bool) {
	d.mu.Lock()
	e, ok := d.portOwn[s.ID]
	d.mu.Unlock()
	if !ok || e.port != s.Port || !samePIDSet(e.pids, expanded) || time.Since(e.at) > 30*time.Second {
		return false, false
	}
	if e.anyListen {
		return e.held, true
	}
	return portUp(s.Port), true
}

// attributePort 用一次扫描的结果给服务定归属并写缓存。r 是
// scanPortHolders 对该端口的结果（G-P1-2）。
func (d *Daemon) attributePort(s Service, expanded []int, r portHoldersResult) bool {
	held := false
	if r.anyListen {
		set := make(map[int]bool, len(expanded))
		for _, p := range expanded {
			set[p] = true
		}
		for _, h := range r.holders {
			if set[h] {
				held = true
				break
			}
		}
	}
	d.mu.Lock()
	if d.portOwn == nil {
		d.portOwn = map[string]portOwnEntry{}
	}
	d.portOwn[s.ID] = portOwnEntry{at: time.Now(), port: s.Port, pids: append([]int(nil), expanded...), held: held, anyListen: r.anyListen}
	d.mu.Unlock()
	if r.anyListen {
		return held
	}
	return portUp(s.Port)
}

func (d *Daemon) report() Report {
	cfg := d.snapshot()
	rep := Report{Version: version, StorageLayout: cfg.StorageLayout, RuntimeDir: filepath.Dir(d.paths.StateFile()), StorageDir: cfg.StorageDir, ConfigPath: d.paths.ConfigFile(), Root: d.paths.Root, LogDir: cfg.LogDir, LogRoot: effectiveLogRoot(d.paths, cfg), CheckSec: int(cfg.checkEvery().Seconds()), CondCheckSec: int(condFallbackEvery.Seconds())}
	// 守护进程自身的 PID 与常驻内存（1.0.73 起，顶栏副标题要显示它；读不到就留 0）。
	rep.DaemonPid = os.Getpid()
	if rss, ok := readProcRSS(os.Getpid()); ok {
		rep.DaemonMemKB = rss
	}
	// ids 与文案一次持锁取完：两段加锁中间被删会追加空字符串。
	d.mu.Lock()
	rep.AlarmDead = d.alarmDead
	rep.LogCleanupEnabled = cfg.LogCleanupEnabled
	rep.LogCleanupDays = cfg.LogCleanupDays
	rep.LastLogCleanup = d.lastLogCleanupUnix
	ids := make([]string, 0, len(d.alerts))
	for id := range d.alerts {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		rep.Alerts = append(rep.Alerts, d.alerts[id])
	}
	d.mu.Unlock()
	// 组展开每份报告只算一次（G-P2-6/O-1）：各服务的 pidsOf 与
	// servicePIDsFrom 共用这份按 PID 记忆化的 pidsInGroup 结果。
	groups := groupCache{}
	// 包名扫描每份报告只扫一次：全部应用服务共用一份快照，
	// 不再每个应用服务（及依赖判定）各全扫一遍 /proc。
	var appPkgs []string
	for _, s := range cfg.Services {
		if s.Kind == "app" {
			if pkg := appPkgOf(s); pkg != "" {
				appPkgs = append(appPkgs, pkg)
			}
		}
	}
	appFound := scanAppPackages(appPkgs)
	// 待（重）认领端口的服务：下标 + 服务 + 展开后的进程号集合。
	// 循环里只做缓存命中判定，缺失的统一记下来、循环外一次扫完再填，
	// 不再一个端口扫一次（2.1.33）。
	type pendingPort struct {
		idx      int
		svc      Service
		expanded []int
	}
	var pending []pendingPort
	for _, s := range cfg.Services {
		st := SvcStatus{
			ID: s.ID, Name: s.Name, Kind: s.Kind, Dir: s.Dir, Exe: s.Exe, Args: quoteArgs(s.Args),
			StartCmd: s.StartCmd, StopCmd: s.StopCmd, Icon: s.Icon, Group: s.Group,
			LogDir: s.LogDir, LogPath: serviceLogPath(d.paths, cfg, s),
			URL: s.URL, Match: s.Match,
			Port: s.Port, Auto: s.Auto, Hidden: s.Hidden, Restart: s.Restart, Log: s.Log,
			MaxRestarts: s.MaxRestarts, BackoffMaxSec: s.BackoffMaxSec, StableSec: s.StableSec, StopTimeoutSec: s.StopTimeoutSec,
			StopSignal: s.StopSignal, StartDelaySec: s.StartDelaySec, Env: s.Env,
			AppPackage: s.AppPackage, AppBackground: s.AppBackground, AppBgMode: s.AppBgMode, AppServiceClass: s.AppServiceClass,
			HealthKind: s.HealthKind, HealthTarget: s.HealthTarget,
			HealthIntervalSec: s.HealthIntervalSec, HealthFailLimit: s.HealthFailLimit,
			StartAfterUnlock: s.StartAfterUnlock, DependsOn: s.DependsOn,
			CondCharging: s.CondCharging, CondWifiSSID: s.CondWifiSSID,
			CondTimeStart: s.CondTimeStart, CondTimeEnd: s.CondTimeEnd, CondDisabled: s.CondDisabled,
		}
		pids := d.pidsOfWithApp(s, groups, appFound)
		st.Running = len(pids) > 0
		st.Waiting = d.waitingReasonWithApp(s, st.Running, appFound)
		st.PIDs = pids
		if st.Running {
			// app 多进程时 pids 顺序是 /proc 遍历顺序：取多个 PID 里
			// 最大的运行时长（最早启动的进程），免得显示跳变。
			var up time.Duration
			for _, pid := range pids {
				if u := procUptime(pid); u > up {
					up = u
				}
			}
			st.Uptime = int64(up.Seconds())
			// 展开后的进程集合（组内子进程也算）同时用于内存统计
			// 与端口归属：监听子进程是组里的一员，端口才算自己的。
			expanded := d.servicePIDsFrom(s, pids, groups)
			if s.Port > 0 {
				if up, ok := d.cachedPortUp(s, expanded); ok {
					st.PortUp = up
				} else {
					// 没缓存或进程号变了：先记下来，循环外一次扫完再填。
					pending = append(pending, pendingPort{idx: len(rep.Services), svc: s, expanded: expanded})
				}
			}
			st.MemKB = d.memFor(s, expanded)
		}
		d.mu.Lock()
		st.Desired = d.desired[s.ID]
		if ri := d.rst[s.ID]; ri != nil {
			st.Restarts = ri.Count
			st.GaveUp = ri.GaveUp
			st.Restarting = ri.Starting
			if ri.Pending && !ri.NextTry.IsZero() {
				st.NextRetry = ri.NextTry.Unix()
			}
		}
		// 上次退出原因：reap() 对所有 kind 都记，app 也不例外
		//（G-P2-3，旧的 kind != "app" 守卫没有注释、直接去掉）。
		st.LastExit = d.exits[s.ID]
		events := d.events
		child, ownChild := d.children[s.ID]
		pi, tracked := d.procs[s.ID]
		d.mu.Unlock()
		if !s.Restart {
			st.GuardMode = "未启用"
		} else if st.Running {
			if ownChild && tracked && sameProcess(child, pi) {
				st.GuardMode = "退出通知（Wait）"
			} else if events != nil {
				st.GuardMode = events.mode(s.ID, int(cfg.checkEvery().Seconds()))
			} else {
				st.GuardMode = fmt.Sprintf("间隔兜底（%d 秒）", int(cfg.checkEvery().Seconds()))
			}
		} else {
			st.GuardMode = "待启动"
		}
		rep.Services = append(rep.Services, st)
	}
	// 一次 fd 扫描，分发给本份报告里所有待（重）认领的服务。
	if len(pending) > 0 {
		ports := make([]int, 0, len(pending))
		for _, p := range pending {
			ports = append(ports, p.svc.Port)
		}
		results := scanPortHolders(ports)
		for _, p := range pending {
			rep.Services[p.idx].PortUp = d.attributePort(p.svc, p.expanded, results[p.svc.Port])
		}
	}
	for _, t := range cfg.Tasks {
		rep.Tasks = append(rep.Tasks, d.taskStatus(t))
	}
	return rep
}
