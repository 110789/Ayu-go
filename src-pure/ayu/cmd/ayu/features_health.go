package main

// 1.0.182 五项新功能的守护进程侧：健康探活、解锁后启动、依赖服务、
// 条件运行（应用模板只在 App 表单里生成命令，守护进程不参与）。
//
// 状态逻辑顺序（各机制叠加时以此为准）：
//   手动停止 > 手动启动 > 条件门（充电/WiFi/定时）> 解锁门 >
//   依赖门 > 启动延迟 > 真正启动。
//   - 手动停止优先级最高：停后探活/条件/依赖/崩溃守护都不拉起，
//     直到手动启动、改条件值重新保存，或下次开机自启。手动停
//     同时禁用条件规则（CondDisabled），条件翻转本身不解除抑制。
//   - 手动启动只表达运行意图，不绕任何门（1.0.188 起硬门，
//     1.0.189 收口到 startSvc）：条件/解锁/依赖任一未满足就进入
//     等待状态，状态里显示等什么，门开后自动启动。
//   - 任一门未满足时服务处于等待（phase=waiting），不假装已启动，
//     等待原因只在变化时记日志，不反复重试刷日志。
//   - 探活只对运行中且期望运行（或被期望运行的下级依赖）的服务
//     做；探活判定假死后杀进程，由崩溃守护按同一套退避/上限计数
//     重启，不双重计数；重启期间进程不在，探活自然跳过。
//   - 条件翻转防抖（事件确认最小驻留）：新状态候选出现后
//     2 秒采样确认，两次已知读数一致且跨度满 condDwell
//     （2 秒）才动作；事件到达→首次新鲜读数约 0-1 秒，
//     总驻留约 3 秒。未知读数不翻转、不计数、不取消候选；
//     读数抖回旧状态立即取消候选。条件停止走正常停止命令
//     与超时（stopSvc）。
//   - 依赖链按拓扑序启动；依赖崩溃/被手动停不连带停下级，
//     下级状态提示依赖已停。
//   - 任务：到点先看执行条件，满足执行、不满足按用户选的
//     跳过/补跑；补跑只补一次不积压；执行中条件翻转不中断任务。
//
// 共同原则：
//   - 全部默认关，旧配置行为不变；新字段 omitempty。
//   - 全部启动路径统一过 startGate（手动/开机/监督/探活重启/
//     条件与依赖拉起），没有哪条路能绕门。
//   - 不拿唤醒锁、不设唤醒闹钟：主循环定时器息屏挂起时自然停，
//     探活/条件检查只在 CPU 本来醒着时跑，不新增唤醒。
//   - 读不到状态（充电/WiFi 解析失败）按“未知”处理、保持现状，
//     绝不因为读不到就误停服务。

import (
	"strings"
	"time"
)

// healthKillTargets 返回 left 与 targets 的交集：探活延迟强杀
// 只认判假死时那批 PID，等待期间新起的进程不在交集里、不误杀。
func healthKillTargets(left, targets []int) []int {
	set := make(map[int]bool, len(targets))
	for _, p := range targets {
		set[p] = true
	}
	var out []int
	for _, p := range left {
		if set[p] {
			out = append(out, p)
		}
	}
	return out
}

// runHealthProbePIDs 做一次探活并处理连续失败：达阈值时杀进程，
// 交给现有监督/退避机制重启（desired 保持 true，重启预算照常计）。
// pids 是调用方本轮已解析的进程集合，不再重复扫进程。
func (d *Daemon) runHealthProbePIDs(s Service, now time.Time, pids []int) {
	// 启动宽限：进程刚起来端口可能还没监听，宽限取探活间隔
	// 与 30 秒的较小值。首探不推迟：立即探，通了依赖下级
	// 马上就绪；宽限内探失败不计数（慢启动不误判假死），
	// 记 healthOK=false 并在宽限内短周期复探。
	grace := s.healthInterval()
	if grace > 30*time.Second {
		grace = 30 * time.Second
	}
	var up time.Duration
	for _, pid := range pids {
		if u := procUptime(pid); u > up {
			up = u
		}
	}
	if len(pids) == 0 {
		// 没在跑不探：崩溃重启归监督器，探活只管假死。旧探活
		// 结论一并清掉：留着的话服务下次起来、还没探过时，
		// dependencyReady 会拿上一轮的 healthOK 放行下级。
		f := d.features()
		d.mu.Lock()
		f.healthNext[s.ID] = now.Add(s.healthInterval())
		f.healthFails[s.ID] = 0
		delete(f.healthSeen, s.ID)
		delete(f.healthOK, s.ID)
		delete(f.healthAlerted, s.ID)
		d.mu.Unlock()
		return
	}
	ok := probeHealth(s)
	if !ok && up > 0 && up < grace {
		f := d.features()
		next := grace - up
		if next > 5*time.Second {
			next = 5 * time.Second
		}
		d.mu.Lock()
		f.healthNext[s.ID] = now.Add(next)
		f.healthSeen[s.ID] = true
		f.healthOK[s.ID] = false
		f.healthFails[s.ID] = 0
		d.mu.Unlock()
		return
	}
	f := d.features()
	d.mu.Lock()
	f.healthNext[s.ID] = now.Add(s.healthInterval())
	f.healthSeen[s.ID] = true
	f.healthOK[s.ID] = ok
	if ok {
		f.healthFails[s.ID] = 0
		delete(f.healthAlerted, s.ID)
		d.mu.Unlock()
		return
	}
	f.healthFails[s.ID]++
	fails := f.healthFails[s.ID]
	d.mu.Unlock()
	// 单次探活失败不记日志，达阈值才记结果行。
	if fails < s.healthFailLimit() {
		return
	}
	// 达阈值：清计数。kill 只对 desired=true 的服务：仅被下级
	// 依赖才探的外部进程（dep-only）不杀，只记 healthOK=false
	// 让下级继续等，通知限频（本轮失败只发一次，探活恢复清）；
	// desired 但没开崩溃守护的同样不杀、不重复通知。
	d.mu.Lock()
	f.healthFails[s.ID] = 0
	f.healthOK[s.ID] = false
	want := d.desired[s.ID]
	alerted := f.healthAlerted[s.ID]
	if !want || !s.Restart {
		f.healthAlerted[s.ID] = true
	}
	d.mu.Unlock()
	if !want {
		if !alerted {
			d.svcLog(s, "%s 探活失败（仅被依赖，未期望运行，不重启）", s.Name)
			d.notifyApp("svc_"+s.ID, "服务异常："+s.Name+" 探活失败", "依赖它的服务在等待它恢复")
		}
		return
	}
	if !s.Restart {
		if !alerted {
			d.svcLog(s, "%s 探活失败，未开崩溃守护", s.Name)
			d.notifyApp("svc_"+s.ID, "服务异常："+s.Name+" 探活失败", "未开崩溃守护，等待手动处理")
		}
		return
	}
	d.svcLog(s, "%s 探活失败，重启", s.Name)
	d.notifyApp("svc_"+s.ID, "服务异常："+s.Name+" 探活失败", "守护进程正在重新启动…")
	killPids := healthKillTargets(d.pidsOf(s), pids) // 只杀被探的那批，新进程不误杀
	if len(killPids) > 0 {
		d.opMu.Lock()
		d.killSvc(s.ID, killPids, s.stopSig())
		d.opMu.Unlock()
		// 给进程一点退出时间还没退就强杀，避免假死进程占着端口
		// 让监督器拉起的新进程撞端口守卫。只强杀这次判假死的
		// 那批 PID：3 秒里用户可能已手动停掉又重新启动，pidsOf
		// 查到的是新进程，照单全杀会把刚起来的服务杀掉。
		// 纳入 opsWG，守护进程退出时能等它收敛。
		if d.opsAdd() {
			go func(targets []int) {
				defer d.opsWG.Done()
				time.Sleep(3 * time.Second)
				left := healthKillTargets(d.pidsOf(s), targets)
				if len(left) == 0 {
					return
				}
				d.mu.Lock()
				want := d.desired[s.ID]
				d.mu.Unlock()
				if want {
					d.opMu.Lock()
					d.killSvc(s.ID, left, 9)
					d.opMu.Unlock()
				}
			}(killPids)
		}
	}
	d.requestSupervision()
}

// startRetryDelay 条件/等门启动失败退避：5 秒起翻倍，60 秒封顶。
func startRetryDelay(failCount int) time.Duration {
	if failCount < 1 {
		failCount = 1
	}
	shift := failCount - 1
	if shift > 4 {
		shift = 4
	}
	delay := time.Duration(5<<uint(shift)) * time.Second
	if delay > 60*time.Second {
		delay = 60 * time.Second
	}
	return delay
}

// goStartFeature / goStopFeature 把条件/等门触发的启停放 goroutine，
// 纳入 opsWG，退出时能等收敛。同服务已有同类操作在途时不重复
// 派发：条件停止失败后每轮都会重试，停止命令不能并发重跑；
// 启动 waitReady 最长约 10 秒，期间等门/监督再派发只会堆积。
func (d *Daemon) goStartFeature(s Service) bool {
	f := d.features()
	d.mu.Lock()
	if f.startInFlight[s.ID] {
		d.mu.Unlock()
		return false
	}
	f.startInFlight[s.ID] = true
	d.mu.Unlock()
	if !d.opsAdd() {
		d.mu.Lock()
		delete(f.startInFlight, s.ID)
		d.mu.Unlock()
		return false
	}
	go func() {
		defer d.opsWG.Done()
		defer func() {
			d.mu.Lock()
			delete(f.startInFlight, s.ID)
			d.mu.Unlock()
		}()
		if msg, err := d.startSvc(s.ID, false); err != nil {
			d.svcLog(s, "%s 启动失败: %v", s.Name, err)
			// 条件/等门启动失败回置 waiting 带退避重试：不回置
			// 的话 phase 已被消费、desired 还在，没开崩溃守护
			// 的服务就此没人再拉。手动停抑制/已取消 desired
			// 的不复活。退避 5 秒起翻倍、60 秒封顶，
			// nextFeatureWait 纳入重试时点。
			running := false
			if cur, found := d.svcByID(s.ID); found {
				running = len(d.pidsOf(cur)) > 0
			}
			d.mu.Lock()
			want := d.desired[s.ID]
			suppressed := f.phase[s.ID] == phaseSuppressed
			if want && !suppressed && !running {
				f.startFailCount[s.ID]++
				f.startRetryAt[s.ID] = time.Now().Add(startRetryDelay(f.startFailCount[s.ID]))
				f.phase[s.ID] = phaseWaiting
			}
			d.mu.Unlock()
			want = want && !running
			if want && !suppressed {
				d.saveState()
				d.kick()
			}
		} else {
			d.mu.Lock()
			delete(f.startFailCount, s.ID)
			delete(f.startRetryAt, s.ID)
			d.mu.Unlock()
			if !strings.Contains(msg, "等待") {
				// 等待消息已由 gateBlocked 记过一句，不重复。
				d.svcLog(s, "%s", msg)
			}
			// 启动期间条件翻到不满足：立即重评补停止，
			// 不等下一次兜底评估（1.0.221）。
			d.mu.Lock()
			unsat := f.condKnown[s.ID] && !f.condPrev[s.ID]
			d.mu.Unlock()
			if unsat {
				if cur, found := d.svcByID(s.ID); found && cur.hasConditions() && !cur.CondDisabled {
					d.condKick()
				}
			}
		}
	}()
	return true
}

func (d *Daemon) goStopFeature(s Service) bool {
	f := d.features()
	d.mu.Lock()
	if f.stopInFlight[s.ID] {
		d.mu.Unlock()
		return false
	}
	f.stopInFlight[s.ID] = true
	d.mu.Unlock()
	if !d.opsAdd() {
		d.mu.Lock()
		delete(f.stopInFlight, s.ID)
		d.mu.Unlock()
		return false
	}
	go func() {
		defer d.opsWG.Done()
		defer func() {
			d.mu.Lock()
			delete(f.stopInFlight, s.ID)
			d.mu.Unlock()
		}()
		if _, err := d.stopSvcMode(s.ID, true); err != nil {
			d.svcLog(s, "%s 停止失败: %v", s.Name, err)
		} else {
			// 条件停止成功且条件仍不满足：本轮周期结束，phase
			// 回 idle。停止失败时保留 started，下一轮靠它重试；
			// 停止期间条件已翻转满足时不清除 started。
			d.mu.Lock()
			flipBack := f.condKnown[s.ID] && f.condPrev[s.ID] && d.desired[s.ID] && f.phase[s.ID] != phaseSuppressed
			if f.phase[s.ID] == phaseStarted && f.condKnown[s.ID] && !f.condPrev[s.ID] {
				delete(f.phase, s.ID)
			}
			if flipBack {
				// 停止期间条件翻回满足、翻转已被消费：清基线
				// 立即重评补启动，不等下一次翻转（1.0.221）。
				delete(f.condPrev, s.ID)
				delete(f.condKnown, s.ID)
				if f.phase[s.ID] == phaseStarted {
					delete(f.phase, s.ID)
				}
			}
			d.mu.Unlock()
			d.saveState()
			if flipBack {
				d.condKick()
			}
		}
	}()
	return true
}

// waitingReasonWithApp 状态里显示服务在等什么：期望运行但没在跑
// 且门未开时给出原因；运行中但依赖已停时给出提示；其余为空。
func (d *Daemon) waitingReasonWithApp(s Service, running bool, appFound map[string][]int) string {
	if s.DependsOn != "" {
		if dep, found := d.svcByID(s.DependsOn); found && len(d.pidsOfWithApp(dep, nil, appFound)) == 0 {
			if running {
				return "依赖服务 " + dep.Name + " 已停止"
			}
		}
	}
	if running {
		return ""
	}
	d.mu.Lock()
	want := d.desired[s.ID]
	pending := d.feat != nil && d.feat.phase[s.ID] == phaseWaiting
	d.mu.Unlock()
	if !want && !pending {
		return ""
	}
	if ok, reason := d.startGateWithApp(s, appFound); !ok {
		return reason
	}
	if pending {
		return "等待启动"
	}
	return ""
}

// manualAlreadyRunning manualStartGate 的已在运行哨兵：调用方
// 见到它直接走 startSvc 报已在运行，不按等待处理。
const manualAlreadyRunning = "已在运行"

// manualStartGate 手动启动过全部硬门（条件/解锁/依赖）：已在
// 运行直接报已在运行（不记 waiting、不动 userOpened，条件
// 不满足也不把正在跑的服务记成等门）；门未开时记等待并返回
// 原因，门开后 featureTick 自动拉起；全开返回空串。
func (d *Daemon) manualStartGate(s Service) string {
	// 重取最新配置：调用方传的快照可能在 noteManualStart 清
	// CondDisabled 之前取的，拿旧快照判门会把条件门绕过去。
	if cur, found := d.svcByID(s.ID); found {
		s = cur
	}
	if len(d.pidsOf(s)) > 0 {
		return manualAlreadyRunning
	}
	if ok, reason := d.startGateMode(s, true); !ok {
		d.markDesired(s.ID, true)
		d.gateBlocked(s, reason)
		// desired+waiting 意图落盘：gateBlocked 只在阶段变化
		// 时落盘，阶段已是 waiting 时 desired 的变化也要存，
		// 否则守护进程重启后等待意图丢失。
		d.saveState()
		return reason
	}
	return ""
}

// noteManualStop 用户手动停止时调用：记抑制与压制、清等待
// 原因，并持久化禁用条件规则（手动开/重新保存才解除）。
func (d *Daemon) noteManualStop(id string) {
	f := d.features()
	d.mu.Lock()
	f.phase[id] = phaseSuppressed
	f.appSuppress[id] = true
	delete(f.appUserOpened, id)
	delete(f.appGoneMisses, id)
	delete(f.appGoneAt, id)
	delete(f.gateLogged, id)
	d.mu.Unlock()
	// 手动关开关 = 禁用条件规则，持久化跨冷启动（1.0.200）。
	// 值没变不写配置：每次手动停都 fsync 一遍 ayu.json 是白耗。
	if sv, found := d.svcByID(id); found && sv.hasConditions() && !sv.CondDisabled {
		if err := d.mutate(func(c *Config) error {
			if x := c.service(id); x != nil {
				x.CondDisabled = true
			}
			return nil
		}); err != nil {
			d.lg.Printf("%s 禁用条件规则保存失败: %v", sv.Name, err)
		}
	}
	d.saveState()
}

// noteManualStart 用户手动启动时调用：解除手动停抑制。条件仍是
// 硬门，手动拉起的服务条件不满足时照样自动停。
func (d *Daemon) noteManualStart(id string) {
	f := d.features()
	// 已在运行（用户手动打开界面放行的本代进程）时不清
	// appUserOpened：清掉的话条件不满足的下一轮会把用户正
	// 在用的应用自动停掉。
	running := false
	if sv, found := d.svcByID(id); found {
		running = len(d.pidsOf(sv)) > 0
	}
	d.mu.Lock()
	delete(f.phase, id)
	delete(f.appSuppress, id)
	if !running {
		delete(f.appUserOpened, id)
	}
	delete(f.appGoneMisses, id)
	delete(f.appGoneAt, id)
	d.mu.Unlock()
	if sv, found := d.svcByID(id); found && sv.CondDisabled {
		if err := d.mutate(func(c *Config) error {
			if x := c.service(id); x != nil {
				x.CondDisabled = false
			}
			return nil
		}); err != nil {
			d.lg.Printf("%s 启用条件规则保存失败: %v", sv.Name, err)
		}
	}
	d.saveState()
}

// ---- 定时任务事件触发与执行条件（1.0.182）----

func isEventTrigger(trigger string) bool {
	return strings.HasPrefix(trigger, "charging@") ||
		strings.HasPrefix(trigger, "wifi@") ||
		strings.HasPrefix(trigger, "unlock@")
}

// consumeTaskOccurrence 把本次到点记为已处理：跳过或转入等条件
// 补跑后，同一时刻不再反复判定到点。daily 类记 SchedDay，
// every 类以 LastUnix 为新基线。
func (d *Daemon) consumeTaskOccurrence(t Task, now time.Time, pending bool) {
	d.mu.Lock()
	ts := d.tstate[t.ID]
	ts.SchedDay = now.Format("2006-01-02")
	ts.LastUnix = now.Unix()
	ts.PendingCond = pending
	d.tstate[t.ID] = ts
	d.mu.Unlock()
	d.saveState()
}

// fireTask 任务到点/事件触发后过执行条件门：
//   - 条件满足：立即执行，清掉等补跑标记。
//   - 条件读不到（未知）：转等补跑，不跳过、不误跑。
//   - 条件不满足：CondMiss=skip 跳过本次；否则等条件满足补跑
//     （PendingCond 持久化，守护进程重启后继续等，条件满足即跑，
//     不设过期——用户选了补跑就是要跑到为止，禁用/删除任务可取消）。
func (d *Daemon) fireTask(t Task, now time.Time, ssidFn func() (string, bool), chargingFn func() (bool, bool), unlockFn func() bool) {
	d.fireTaskMulti(t, now, func() ([]string, bool) {
		v, known := ssidFn()
		if v == "" {
			return nil, known
		}
		return []string{v}, known
	}, chargingFn, unlockFn)
}

// fireTaskMulti 同 fireTask，WiFi 候选集合任一命中。
func (d *Daemon) fireTaskMulti(t Task, now time.Time, ssidsFn func() ([]string, bool), chargingFn func() (bool, bool), unlockFn func() bool) {
	if t.hasConditions() {
		sat, known, _, _ := evalCondSetKindMulti(taskCondSet(t), now, chargingFn, ssidsFn, unlockFn)
		if !known {
			d.lg.Printf("任务 %s 等待执行条件", t.Name)
			d.consumeTaskOccurrence(t, now, true)
			return
		}
		if !sat {
			if t.CondMiss == "skip" {
				d.lg.Printf("任务 %s 已跳过（执行条件不满足）", t.Name)
				d.consumeTaskOccurrence(t, now, false)
			} else {
				d.lg.Printf("任务 %s 等待执行条件", t.Name)
				d.consumeTaskOccurrence(t, now, true)
			}
			return
		}
	}
	d.mu.Lock()
	clearedPending := false
	if ts, ok := d.tstate[t.ID]; ok && ts.PendingCond {
		ts.PendingCond = false
		d.tstate[t.ID] = ts
		clearedPending = true
	}
	d.mu.Unlock()
	if d.beginTask(t, false) {
		// 结果行由 execTask 完成时记（已完成/失败），这里不记触发。
		go d.execTask(t, !t.NotifyFailOff)
	} else if clearedPending {
		// beginTask 没起来（已在执行/已删）时它不会落盘，
		// 待补跑清除要自己存，否则重启后又补跑一次。
		d.saveState()
	}
}

// taskEventState 读事件触发的当前状态：(是否满足, 是否可知)。
func taskEventState(t Task, ssidsFn func() ([]string, bool), chargingFn func() (bool, bool), unlockFn func() bool) (bool, bool) {
	switch {
	case strings.HasPrefix(t.Trigger, "charging@"):
		return chargingFn()
	case strings.HasPrefix(t.Trigger, "unlock@"):
		return unlockFn(), true
	case strings.HasPrefix(t.Trigger, "wifi@"):
		want := strings.TrimPrefix(t.Trigger, "wifi@")
		curs, known := ssidsFn()
		for _, cur := range curs {
			if cur == want {
				return known, known
			}
		}
		return false, known
	}
	return false, false
}

// featureTickTasks 事件触发与等补跑任务的检查（搭 featureTick
// 条件轮，事件触发为主、兜底为辅，不拿唤醒锁）。事件只在状态由不满足翻转到满足时跑一次；
// 首次观察只建立基线不触发（守护进程启动时已插电/已解锁不算新事件，
// 开机未解锁时基线为未解锁，解锁翻转会正常触发）。
func (d *Daemon) featureTickTasksMulti(now time.Time, ssidsFn func() ([]string, bool), chargingFn func() (bool, bool), unlockFn func() bool) {
	cfg := d.snapshot()
	f := d.features()
	for _, t := range cfg.Tasks {
		if !t.Enabled {
			continue
		}
		d.mu.Lock()
		busy := d.running[t.ID]
		pending := d.tstate[t.ID].PendingCond
		d.mu.Unlock()
		if busy {
			continue
		}
		if isEventTrigger(t.Trigger) {
			sat, known := taskEventState(t, ssidsFn, chargingFn, unlockFn)
			if known {
				// 防抖同服务条件（事件确认最小驻留）：候选出现后
				// 2 秒采样确认，两次已知读数一致且跨满 condDwell
				// 才确认，WiFi/充电抖动不重复触发；未知不计数不
				// 取消，抖回旧状态取消候选。基线首次直接确认。
				// 候选时刻入 taskEventCandAt，nextFeatureWait 据此
				// 把确认采样唤醒提前到候选+2 秒，不等兜底轮询。
				d.mu.Lock()
				prev, hadPrev := f.taskEventPrev[t.ID], f.taskEventKnown[t.ID]
				confirmed := true
				if hadPrev && sat != prev {
					if f.taskEventCand[t.ID] == sat && f.taskEventCandN[t.ID] > 0 {
						f.taskEventCandN[t.ID]++
					} else {
						f.taskEventCand[t.ID] = sat
						f.taskEventCandN[t.ID] = 1
						f.taskEventCandAt[t.ID] = now
					}
					if f.taskEventCandN[t.ID] < 2 || now.Sub(f.taskEventCandAt[t.ID]) < condDwell {
						confirmed = false
					} else {
						f.taskEventCandN[t.ID] = 0
						delete(f.taskEventCandAt, t.ID)
					}
				} else {
					f.taskEventCandN[t.ID] = 0
					delete(f.taskEventCandAt, t.ID)
				}
				if confirmed {
					f.taskEventPrev[t.ID], f.taskEventKnown[t.ID] = sat, true
				}
				d.mu.Unlock()
				if confirmed && hadPrev && !prev && sat {
					d.fireTaskMulti(t, now, ssidsFn, chargingFn, unlockFn)
					continue
				}
			} else {
				// 未知读数让事件候选长期滞留：按存活上限
				// 丢弃，采样退避见 candidateSampleInterval。
				d.mu.Lock()
				if at, has := f.taskEventCandAt[t.ID]; has && now.Sub(at) > condCandidateMaxAge {
					f.taskEventCandN[t.ID] = 0
					delete(f.taskEventCandAt, t.ID)
				}
				d.mu.Unlock()
			}
		}
		if pending {
			// 等补跑：条件满足才跑；fireTask 里会再过一遍门，
			// 这里先粗判避免每轮都记日志。
			sat, known, _, _ := evalCondSetKindMulti(taskCondSet(t), now, chargingFn, ssidsFn, unlockFn)
			if known && sat {
				d.fireTaskMulti(t, now, ssidsFn, chargingFn, unlockFn)
			}
		}
	}
}
