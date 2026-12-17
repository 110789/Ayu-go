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
	"time"
)

// earliestCandidateAtLocked 服务条件/事件任务候选里最早的
// 首次出现时刻。调用方须持有 d.mu。候选确认时点由它决定：
// 旧版只看服务候选，wifi@ 任务候选没有采样唤醒，事件驱动
// 下第二票要等 5 分钟兜底轮询才确认，任务触发同样慢。
func earliestCandidateAtLocked(f *featureState) (time.Time, bool) {
	var earliest time.Time
	for _, at := range f.condCandAt {
		if earliest.IsZero() || at.Before(earliest) {
			earliest = at
		}
	}
	for _, at := range f.taskEventCandAt {
		if earliest.IsZero() || at.Before(earliest) {
			earliest = at
		}
	}
	return earliest, !earliest.IsZero()
}

// condCandidateMaxAge 候选存活上限：读数长期未知（WiFi 一直
// 扫描/漫游、充电读不到）时，候选不能无限滞留把主循环拖在
// 1-2 秒采样上反复 fork cmd wifi status。超过上限丢弃候选、
// 保持上次确认状态，之后靠事件/兜底评估重新发现翻转。
const condCandidateMaxAge = 2 * time.Minute

// candidateSampleInterval 候选确认采样间隔随候选年龄退避：
// 刚出现时 2 秒确认（正常翻转约 3 秒动作不变），未知读数让
// 候选滞留越久采样越疏，不长期 1-2 秒 fork。
func candidateSampleInterval(age time.Duration) time.Duration {
	switch {
	case age < 10*time.Second:
		return condSampleEvery
	case age < 30*time.Second:
		return 5 * time.Second
	case age < time.Minute:
		return 15 * time.Second
	default:
		return 30 * time.Second
	}
}

// candidateConfirmWait 距候选确认采样还要等多久：采样间隔
// （随年龄退避）剩余与驻留终点（候选+condDwell）剩余取小者。
// 驻留已满但距上次评估不足 1 秒时等满 1 秒——WiFi 读数有
// 1 秒缓存，太早采样会拿缓存里的旧值当确认票；候选已滞留
// 进入退避档后不再套这条 1 秒下限。
func candidateConfirmWait(now, lastTick, candAt time.Time) time.Duration {
	interval := candidateSampleInterval(now.Sub(candAt))
	wait := interval - now.Sub(lastTick)
	// 驻留终点只在还没到时才提前唤醒；已过终点但采样间隔退避
	// 还没到时按采样间隔等，别返回负数让主循环 200ms 空转（1.0.221）。
	dwellWait := candAt.Add(condDwell).Sub(now)
	if dwellWait > 0 && dwellWait < wait {
		wait = dwellWait
	}
	if dwellWait <= 0 && interval <= condSampleEvery {
		// 驻留已满、候选还年轻：等读数缓存过期（距上次评估满 1 秒）。
		if fresh := time.Second - now.Sub(lastTick); fresh > wait || wait > time.Second {
			wait = fresh
		}
	}
	return wait
}

// condSampleDue 候选确认采样是否到点：距上次评估满采样
// 间隔（随候选年龄退避），或驻留已满且距上次评估至少 1 秒
// （缓存已过期、读数新鲜；仅候选刚出现那档）。后者保证事件
// 串把 lastCondTick 推后时确认仍落在候选+2 秒附近，不被
// 采样间隔再拖一轮。
func condSampleDue(now, lastTick, candAt time.Time, hasCandidate bool) bool {
	if !hasCandidate {
		return false
	}
	if now.Sub(lastTick) >= candidateSampleInterval(now.Sub(candAt)) {
		return true
	}
	return now.Sub(candAt) < 10*time.Second &&
		!now.Before(candAt.Add(condDwell)) && now.Sub(lastTick) >= time.Second
}

// condNeeds 本轮真正需要评估的条件类别：决定兜底节奏与
// 是否值得跑一轮条件评估。规则已禁用（CondDisabled）/隐藏
// 服务不算；等补跑任务与应用压制观察也算（事件到达要处理）。
type condNeeds struct {
	wifi, charging, unlock, timeWin bool
	any                             bool // 有任一条件/事件任务/等补跑/压制观察要评估
}

// condNeedsLocked 调用方须持有 d.mu（读 phase/tstate/appSuppress）。
func (d *Daemon) condNeedsLocked(cfg Config, f *featureState) condNeeds {
	var n condNeeds
	for _, s := range cfg.Services {
		if s.Hidden {
			continue
		}
		if s.hasConditions() && !s.CondDisabled {
			n.any = true
			n.wifi = n.wifi || s.CondWifiSSID != ""
			n.charging = n.charging || s.CondCharging
			n.timeWin = n.timeWin || s.CondTimeStart != ""
		}
		if f.phase[s.ID] == phaseWaiting && s.StartAfterUnlock {
			n.any, n.unlock = true, true
		}
		if f.appSuppress[s.ID] {
			n.any = true
		}
	}
	for _, tk := range cfg.Tasks {
		if !tk.Enabled {
			continue
		}
		if tk.hasConditions() || isEventTrigger(tk.Trigger) || d.tstate[tk.ID].PendingCond {
			n.any = true
			n.wifi = n.wifi || tk.CondWifiSSID != "" || len(tk.Trigger) > 5 && tk.Trigger[:5] == "wifi@"
			n.charging = n.charging || tk.CondCharging || tk.Trigger == "charging@"
			n.unlock = n.unlock || tk.CondUnlock || tk.Trigger == "unlock@"
		}
	}
	return n
}

// condFallbackLocked 条件评估兜底间隔（调用方持 mu）：需要的
// 事件源都活着时 5 分钟漏报兜底；缺哪类源，哪类条件沿用
// 15 秒兜底评估（功能不丢）。无条件要评估返回 0。
func (d *Daemon) condFallbackLocked(n condNeeds) time.Duration {
	if !n.any {
		return 0
	}
	if n.wifi && !d.envWifiOn || n.charging && !d.envChargeOn || n.unlock && !d.envUnlockOn {
		return condFallbackEvery
	}
	return 5 * time.Minute
}

// timeWindowBoundaries 一个定时窗口在某天的起止时刻。
func timeWindowBoundaries(s Service, day time.Time) []time.Time {
	var out []time.Time
	for _, hm := range []string{s.CondTimeStart, s.CondTimeEnd} {
		if mins, ok := parseHHMM(hm); ok {
			out = append(out, time.Date(day.Year(), day.Month(), day.Day(), mins/60, mins%60, 0, 0, day.Location()))
		}
	}
	return out
}

// nextTimeBoundary 下一个定时窗口起止时刻：时间条件没有环境
// 事件，靠主循环在边界醒来评估，不靠轮询。无时间条件返回零。
func nextTimeBoundary(cfg Config, now time.Time) (time.Time, bool) {
	var next time.Time
	for _, s := range cfg.Services {
		if s.Hidden || s.CondDisabled || s.CondTimeStart == "" {
			continue
		}
		for _, day := range []time.Time{now, now.AddDate(0, 0, 1)} {
			for _, b := range timeWindowBoundaries(s, day) {
				if b.After(now) && (next.IsZero() || b.Before(next)) {
					next = b
				}
			}
		}
	}
	return next, !next.IsZero()
}

// timeBoundaryCrossed 上次评估后是否跨过定时窗口边界：跨过
// 就评估（主循环在边界被唤醒时不被兜底限频挡住）。
func timeBoundaryCrossed(cfg Config, last, now time.Time) bool {
	if last.IsZero() {
		return false
	}
	for _, s := range cfg.Services {
		if s.Hidden || s.CondDisabled || s.CondTimeStart == "" {
			continue
		}
		for _, day := range []time.Time{last, now} {
			for _, b := range timeWindowBoundaries(s, day) {
				if b.After(last) && !b.After(now) {
					return true
				}
			}
		}
	}
	return false
}

// suppressObserveEvery 压制观察短周期：已置压制/手动停抑制/
// 条件已确认不满足的应用服务，外部无界面复活要在数秒内被
// 压制，不能等条件兜底（事件源活着时 5 分钟）或监督间隔。
const suppressObserveEvery = 2 * time.Second

// needsSuppressObserveLocked 是否有应用服务需要短周期压制
// 观察。调用方须持有 d.mu。只认已进入压制语义的服务
// （appSuppress/抑制/条件不满足/消失待确认），普通运行中
// 的应用服务不因此被 2 秒一扫。
func (d *Daemon) needsSuppressObserveLocked(cfg Config, f *featureState) bool {
	for _, s := range cfg.Services {
		if s.Hidden || s.Kind != "app" || appPkgOf(s) == "" {
			continue
		}
		if f.appSuppress[s.ID] || f.phase[s.ID] == phaseSuppressed || f.appGoneMisses[s.ID] > 0 {
			return true
		}
		if s.hasConditions() && !s.CondDisabled && f.condKnown[s.ID] && !f.condPrev[s.ID] {
			return true
		}
	}
	return false
}

// waitingNextAtLocked 等门服务下一次复核时刻：上次复核后
// 1 秒，启动失败退避中的等到退避到期。无等门服务返回零。
// 调用方须持有 d.mu。
func (d *Daemon) waitingNextAtLocked(f *featureState) time.Time {
	var next time.Time
	for _, s := range d.cfg.Services {
		if s.Hidden || f.phase[s.ID] != phaseWaiting || !d.desired[s.ID] {
			continue
		}
		// 只为依赖/解锁/启动退避/等启动的 waiting 设 1 秒
		// 复核：纯条件 waiting 靠环境事件与兜底评估，不必
		// 每秒醒来扫进程。
		if s.DependsOn == "" && !s.StartAfterUnlock && f.startRetryAt[s.ID].IsZero() &&
			f.gateLogged[s.ID] != "等待启动" {
			continue
		}
		at := f.lastWaitingAt.Add(time.Second)
		if f.lastWaitingAt.IsZero() {
			at = time.Now()
		}
		if retry := f.startRetryAt[s.ID]; retry.After(at) {
			at = retry
		}
		if next.IsZero() || at.Before(next) {
			next = at
		}
	}
	return next
}

// nextFeatureWait 主循环下一次需要醒来的间隔：候选确认、
// 定时窗口边界、条件兜底、等门复核（依赖就绪后约 1 秒
// 拉起）、压制观察、到点探活，取最早；
// 都没有返回 0（不影响原节奏）。定时器不拿唤醒锁，息屏
// 挂起时自然停。
func (d *Daemon) nextFeatureWait() time.Duration {
	// 主循环每轮都调：只在锁内读标量，不深拷贝整份配置
	// （snapshot 会克隆全部服务/任务与字符串切片）。
	f := d.features()
	now := time.Now()
	var wait time.Duration
	consider := func(t time.Duration) {
		if t < 200*time.Millisecond {
			t = 200 * time.Millisecond
		}
		if wait == 0 || t < wait {
			wait = t
		}
	}
	d.mu.Lock()
	lastTick := f.lastCondTick
	needs := d.condNeedsLocked(d.cfg, f)
	every := d.condFallbackLocked(needs)
	// 探活只为期望运行的服务、或被期望运行/等门下级依赖的
	// 服务唤醒：闲置服务的探活不该让主循环按探活间隔空醒。
	neededDeps := map[string]bool{}
	for _, s := range d.cfg.Services {
		if !s.Hidden && s.DependsOn != "" && (d.desired[s.ID] || f.phase[s.ID] == phaseWaiting) {
			neededDeps[s.DependsOn] = true
		}
	}
	var healthWaits []time.Duration
	for _, s := range d.cfg.Services {
		if s.Hidden || s.HealthKind == "" || !d.desired[s.ID] && !neededDeps[s.ID] {
			continue
		}
		if next, ok := f.healthNext[s.ID]; !ok {
			healthWaits = append(healthWaits, time.Second)
		} else if next.After(now) {
			healthWaits = append(healthWaits, time.Until(next))
		} else {
			healthWaits = append(healthWaits, 200*time.Millisecond)
		}
	}
	candAt, hasCandidate := earliestCandidateAtLocked(f)
	recheckAt := f.waitingRecheckAt
	waitingAt := d.waitingNextAtLocked(f)
	suppressObserve := d.needsSuppressObserveLocked(d.cfg, f)
	lastSuppressAt := f.lastSuppressAt
	boundary, hasBoundary := nextTimeBoundary(d.cfg, now)
	d.mu.Unlock()
	if every > 0 {
		// 条件等待按上次评估时刻算剩余，不是从现在起再等满
		// 一个间隔：主循环被别的事频繁唤醒时，满间隔等待会
		// 被反复推后（1.0.191 真机）。
		condWait := every
		if !lastTick.IsZero() {
			condWait = time.Until(lastTick.Add(every))
		}
		// 有候选待确认：唤醒提前到确认采样时点（候选+2 秒），
		// 不等兜底。按绝对时点算剩余，主循环被别的事频繁
		// 唤醒也不会把确认推后。
		if hasCandidate {
			if w := candidateConfirmWait(now, lastTick, candAt); w < condWait {
				condWait = w
			}
		}
		consider(condWait)
	}
	if hasBoundary {
		consider(time.Until(boundary))
	}
	if !recheckAt.IsZero() {
		consider(time.Until(recheckAt))
	}
	if !waitingAt.IsZero() {
		consider(time.Until(waitingAt))
	}
	if suppressObserve {
		if lastSuppressAt.IsZero() {
			consider(200 * time.Millisecond)
		} else {
			consider(time.Until(lastSuppressAt.Add(suppressObserveEvery)))
		}
	}
	for _, w := range healthWaits {
		consider(w)
	}
	return wait
}

// featureTick 主循环周期调用：条件评估、探活、等门服务拉起。
// 阻塞操作（探活网络、WiFi 命令）都在这里做；探活一轮最多
// 一个（单次最坏约 3 秒），其余到点的下一轮（200ms 后）再探，
// 不让 N 个探活串行堵住主循环 N×3 秒。真正的启动/停止放
// goroutine，不堵主循环。一轮内的 WiFi/充电/解锁读数与包名
// 扫描各只做一次，全部服务/任务共用同一份快照。
func (d *Daemon) featureTick(now time.Time) {
	cfg := d.snapshot()
	f := d.features()
	// 条件评估事件触发为主：环境事件/规则变更（condForce）、
	// 候选确认采样、定时窗口边界、兜底到期才评估。主循环因
	// 监督/任务/探活醒来不顺带重评条件（那是隐藏轮询，每次
	// 都 fork cmd wifi status）。探活走自己的间隔（假死只能
	// 主动探）。等门复核限频 1 秒，被限频跳过时记一次性补
	// 唤醒时刻（waitingRecheckAt），依赖刚起来的拉起最多晚
	// 1 秒且不轮询。
	d.mu.Lock()
	if d.condWifiFresh.Swap(false) {
		// 环境事件刚到：失效 WiFi 1 秒缓存，本轮现读。否则事件
		// 唤醒的评估可能吃到事件前的旧 SSID、不产生候选，之后
		// 又没有新事件，翻转要等兜底才被发现。
		f.wifiCacheAt = time.Time{}
	}
	needs := d.condNeedsLocked(cfg, f)
	every := d.condFallbackLocked(needs)
	doCond := needs.any && (d.condForce.Swap(false) || f.lastCondTick.IsZero() ||
		every > 0 && now.Sub(f.lastCondTick) >= every ||
		timeBoundaryCrossed(cfg, f.lastCondTick, now))
	if !needs.any {
		d.condForce.Store(false)
	}
	if !doCond && needs.any {
		candAt, hasCandidate := earliestCandidateAtLocked(f)
		if condSampleDue(now, f.lastCondTick, candAt, hasCandidate) {
			// 防抖驻留采样：候选出现后 2 秒确认采样，读数抖回
			// 旧状态取消候选，未知不翻转（见 condDwell）。
			doCond = true
		}
	}
	if doCond {
		f.lastCondTick = now
	}
	hasWaiting := false
	for _, ph := range f.phase {
		if ph == phaseWaiting {
			hasWaiting = true
			break
		}
	}
	// 压制观察短周期：已进入压制语义的应用服务每 2 秒观察
	// 一次，外部复活不等条件兜底/监督间隔（nextFeatureWait
	// 同步纳入这个时点）。
	doSuppress := d.needsSuppressObserveLocked(cfg, f) &&
		(f.lastSuppressAt.IsZero() || now.Sub(f.lastSuppressAt) >= suppressObserveEvery)
	if doSuppress {
		f.lastSuppressAt = now
	}
	doWaiting := hasWaiting && (f.lastWaitingAt.IsZero() || now.Sub(f.lastWaitingAt) >= time.Second)
	if doWaiting {
		f.lastWaitingAt = now
		f.waitingRecheckAt = time.Time{}
	} else if hasWaiting {
		f.waitingRecheckAt = f.lastWaitingAt.Add(time.Second)
	} else {
		f.waitingRecheckAt = time.Time{}
	}
	// 本轮要扫的包名：观察对象、等门服务、到点探活的应用
	// 服务，以及等门/期望运行服务的依赖应用服务。
	var appPkgs []string
	neededDeps := map[string]bool{}
	for _, s := range cfg.Services {
		if s.Hidden {
			continue
		}
		if s.DependsOn != "" && (d.desired[s.ID] || f.phase[s.ID] == phaseWaiting) {
			neededDeps[s.DependsOn] = true
		}
	}
	for _, s := range cfg.Services {
		if s.Hidden || s.Kind != "app" {
			continue
		}
		pkg := appPkgOf(s)
		if pkg == "" {
			continue
		}
		ph := f.phase[s.ID]
		observe := (doCond || doSuppress) && (d.desired[s.ID] || ph == phaseStarted || ph == phaseWaiting || ph == phaseSuppressed || s.hasConditions() && !s.CondDisabled)
		healthDue := false
		if s.HealthKind != "" && (d.desired[s.ID] || neededDeps[s.ID]) {
			// 首探立即探：还没排过探活时刻的依赖服务不能先
			// 推迟一个间隔，下级等就绪等的是它。
			if next, scheduled := f.healthNext[s.ID]; !scheduled || !now.Before(next) {
				healthDue = true
			}
		}
		if observe || (doWaiting && ph == phaseWaiting) || healthDue || neededDeps[s.ID] {
			appPkgs = append(appPkgs, pkg)
		}
	}
	d.mu.Unlock()
	appFound := scanAppPackages(appPkgs)
	resolved := map[string][]int{}
	resolve := func(s Service) []int {
		if pids, ok := resolved[s.ID]; ok {
			return pids
		}
		pids := d.pidsOfWithApp(s, nil, appFound)
		resolved[s.ID] = pids
		return pids
	}
	topFn := lazyTopLookup()

	ssidsFn, chargingFn, unlockFn := d.condReadersMulti()

	healthProbed := false
	for _, s := range cfg.Services {
		if s.Hidden {
			continue
		}
		// 应用服务通用压制观察（1.0.196）：条件轮或压制短
		// 周期观察轮下观察
		// 包名进程，外部无界面复活及时压制，不等监督间隔
		// （用户监督可设 360 秒）。只观察本轮已启动/等门/抑制
		// 或带条件的应用服务，不扫无关应用。
		if (doCond || doSuppress) && s.Kind == "app" && appPkgOf(s) != "" {
			d.mu.Lock()
			ph := f.phase[s.ID]
			wantObs := d.desired[s.ID]
			d.mu.Unlock()
			if wantObs || ph == phaseStarted || ph == phaseWaiting || ph == phaseSuppressed || s.hasConditions() && !s.CondDisabled {
				pids := resolve(s)
				d.observeAppProcess(s, pids)
				d.maybeSuppressAppTop(s, pids, topFn)
			}
		}

		// 条件评估与启停。规则已禁用（手动关）时整段跳过：
		// 条件翻转不再自动启停，直到手动开/重新保存规则。
		if s.hasConditions() && !s.CondDisabled && doCond {
			sat, known, _, failKind := evalCondSetKindMulti(serviceCondSet(s), now, chargingFn, ssidsFn, unlockFn)
			if known {
				// 防抖驻留（事件确认最小值，见 condDwell）：候选
				// 出现后 2 秒采样确认，两次已知读数一致且跨满
				// 驻留才确认翻转；驻留期内读数回到旧状态取消
				// 候选。首次评估直接确认（开机时条件状态就是
				// 基线，不等驻留）。
				d.mu.Lock()
				prevSat, hadKnown := f.condPrev[s.ID], f.condKnown[s.ID]
				if hadKnown && sat != prevSat {
					if f.condCandidate[s.ID] == sat && f.condCandCount[s.ID] > 0 {
						f.condCandCount[s.ID]++
					} else {
						f.condCandidate[s.ID] = sat
						f.condCandCount[s.ID] = 1
						f.condCandAt[s.ID] = now
					}
					if now.Sub(f.condCandAt[s.ID]) < condDwell || f.condCandCount[s.ID] < 2 {
						known = false // 驻留未满，本轮不动作
					} else {
						f.condCandCount[s.ID] = 0
						delete(f.condCandAt, s.ID)
					}
				} else {
					f.condCandCount[s.ID] = 0
					delete(f.condCandAt, s.ID)
				}
				d.mu.Unlock()
				// 候选出现/取消不记日志（1.0.203 只留结果行）。
			}
			if !known {
				// 未知读数让候选长期滞留时按存活上限丢弃：
				// 保持上次确认状态，采样退避见
				// candidateSampleInterval，不长期 fork。
				d.mu.Lock()
				if at, has := f.condCandAt[s.ID]; has && now.Sub(at) > condCandidateMaxAge {
					f.condCandCount[s.ID] = 0
					delete(f.condCandAt, s.ID)
				}
				d.mu.Unlock()
			}
			// 未知读数：保持上次确认状态，候选驻留不计数不取消
			// （存活上限内），下次已知读数继续判定（1.0.196）。
			if known {
				d.mu.Lock()
				prev, prevKnown := f.condPrev[s.ID], f.condKnown[s.ID]
				f.condPrev[s.ID], f.condKnown[s.ID], f.condFailKind[s.ID] = sat, true, failKind
				phase := f.phase[s.ID]
				suppressed := phase == phaseSuppressed
				d.mu.Unlock()
				transition := sat && (!prevKnown || !prev)
				if prevKnown && sat != prev && sat {
					// 真实持续翻转到满足是新一轮周期：外杀压制
					// 解除，条件拉起照常（手动杀语义③）。
					d.mu.Lock()
					delete(f.appSuppress, s.ID)
					d.mu.Unlock()
				}
				// suppressed 不靠条件翻转解除：手动停同时禁用
				// 条件规则，本段在 CondDisabled 时整段跳过，
				// 翻转解除不可达；解除只走手动启动/改条件重存。
				running := len(resolve(s)) > 0
				if transition && prevKnown && !prev && !running && phase == phaseStarted {
					// 上一轮条件周期已确认结束（prev=false）且进程
					// 不在跑：started 是上一轮的残留，清掉再判本轮
					// 拉起。否则没开崩溃守护的服务会被 started 守卫
					// 挡住、条件翻转回来也不启动。进程还在跑（停止
					// 失败/手动打开）时保留 started。
					d.mu.Lock()
					if f.phase[s.ID] == phaseStarted {
						delete(f.phase, s.ID)
					}
					d.mu.Unlock()
					phase = ""
				}
				if !prevKnown && running && s.Auto && phase != phaseSuppressed {
					// 首次评估时已在跑的自启条件服务（开机序列拉起的）：
					// 记本轮已启动，条件不满足时自动停。
					d.mu.Lock()
					f.phase[s.ID] = phaseStarted
					phase = phaseStarted
					d.mu.Unlock()
				}
				// 只在条件跃迁到满足时拉起：条件持续满足期间服务
				// 崩溃归崩溃守护管，没开守护的不被条件反复复活。
				// 本轮已启动过（phase=started）且没开崩溃守护时，
				// 即使是首轮评估的假翻转（condPrev 缺失）也不拉起：
				// 划卡杀掉的应用只能等条件真翻转一轮或手动启动
				// （1.0.195）。
				if transition && !running && !suppressed && !(phase == phaseStarted && !s.Restart) {
					d.mu.Lock()
					booting := d.booting[s.ID]
					d.mu.Unlock()
					// 规则启用（有条件且未手动禁用）本身就是运行
					// 意图：保存即启用、冷启动条件满足自动启动，
					// 不看 Auto/desired。手动关禁用后整段不评估。
					d.markDesired(s.ID, true)
					if ok, reason := d.startGateWithApp(s, appFound); !ok {
						d.gateBlocked(s, reason)
					} else if booting {
						// 开机拉起在途时条件翻转：记 waiting，
						// 开机流程结束（booting 清掉）后等门
						// 复核拉起，本次翻转不丢。
						d.gateBlocked(s, "等待启动")
					} else if !d.goStartFeature(s) {
						// 上一次启动还在途（waitReady 最长
						// 约 10 秒）：本次翻转不能就此丢掉，
						// 记 waiting 等在途启动收敛后重试。
						d.gateBlocked(s, "等待启动")
					}
				}
				d.mu.Lock()
				wantRun := d.desired[s.ID]
				userOpened := f.appUserOpened[s.ID]
				d.mu.Unlock()
				if !sat && running && (wantRun || phase == phaseStarted) && !userOpened {
					// 条件不满足自动停。phase=started 保留到进程
					// 真正消失才清：停止失败时下一轮靠它重试，
					// 旧版先清 phase、desired 又为假（认领的服务）
					// 时停失败就再也不重试，服务顶着不满足的
					// 条件一直跑。
					// 结果行由 goStopFeature 停成功后记“已停止”，
					// 失败记失败原因，这里不预记。
					d.goStopFeature(s)
				} else if !sat && !running && phase == phaseStarted {
					// 条件周期结束：回到 idle，下个周期翻转重新拉起。
					d.mu.Lock()
					if f.phase[s.ID] == phaseStarted {
						delete(f.phase, s.ID)
					}
					d.mu.Unlock()
				}
			}
		}

		// 健康探活：探 desired 的、被期望运行下级依赖的（依赖
		// 外部在跑但没人探的话，healthSeen 永远为假，下级永远
		// 等不到就绪）；手动停的不探不拉。一轮最多探一个。
		if s.HealthKind != "" {
			d.mu.Lock()
			want := d.desired[s.ID] || neededDeps[s.ID]
			next, scheduled := f.healthNext[s.ID]
			d.mu.Unlock()
			if !scheduled && want {
				// 首探立即探，不先推迟一个间隔：依赖下级
				// 等就绪、desired 服务假死判定都等这一探。
				next, scheduled = now, true
				d.mu.Lock()
				f.healthNext[s.ID] = now
				d.mu.Unlock()
			}
			if scheduled && !now.Before(next) {
				if want && !healthProbed {
					healthProbed = true
					d.runHealthProbePIDs(s, now, resolve(s))
				} else if !want {
					d.mu.Lock()
					f.healthNext[s.ID] = now.Add(s.healthInterval())
					d.mu.Unlock()
				}
				// want 但本轮已探过一个：healthNext 留在过去，
				// nextFeatureWait 200ms 后唤醒再探这一个。
			}
		}
	}

	if doCond {
		d.featureTickTasksMulti(now, ssidsFn, chargingFn, unlockFn)
	}

	// 等门的服务：门开了就拉起。
	if doWaiting {
		d.mu.Lock()
		pendingIDs := make([]string, 0)
		for id, ph := range f.phase {
			if ph == phaseWaiting {
				pendingIDs = append(pendingIDs, id)
			}
		}
		d.mu.Unlock()
		for _, id := range pendingIDs {
			s, found := d.svcByID(id)
			clearWaiting := func() {
				d.mu.Lock()
				if f.phase[id] == phaseWaiting {
					delete(f.phase, id)
				}
				delete(f.gateLogged, id)
				d.mu.Unlock()
			}
			if !found || s.Hidden {
				clearWaiting()
				continue
			}
			d.mu.Lock()
			want := d.desired[id]
			booting := d.booting[id]
			stillWaiting := f.phase[id] == phaseWaiting
			retryAt := f.startRetryAt[id]
			d.mu.Unlock()
			if !stillWaiting {
				continue
			}
			if !want {
				clearWaiting()
				continue
			}
			if pids := resolve(s); len(pids) > 0 {
				// 等门期间进程已在跑（门开前被外部拉起，或 Ayu-go
				// 刚拉起还没来得及消费等门标记）：转 phaseStarted
				// 不删阶段。删掉的话阶段丢失，之后划卡杀掉进程，
				// 开机/条件等路径会把它当新周期误拉起（1.0.195）。
				d.observeAppProcess(s, pids)
				d.mu.Lock()
				if f.phase[id] == phaseWaiting {
					f.phase[id] = phaseStarted
				}
				delete(f.gateLogged, id)
				delete(f.startFailCount, id)
				delete(f.startRetryAt, id)
				d.mu.Unlock()
				d.saveState()
				continue
			}
			if booting {
				continue
			}
			if now.Before(retryAt) {
				// 上次条件/等门启动失败的退避未到期：保留
				// waiting，到期由 nextFeatureWait 唤醒重试。
				continue
			}
			if ok, reason := d.startGateWithApp(s, appFound); ok {
				// 派发后不先清 waiting：启动成功由 startSvc
				// 记 phaseStarted，失败由 goStartFeature 回置
				// waiting 带退避重试，先清会把失败丢掉。
				d.goStartFeature(s)
			} else {
				d.gateBlocked(s, reason)
			}
		}
	}
	if doCond {
		// 条件标记落盘（saveState 对相同内容去重）：守护进程被
		// 重启后靠它恢复，不把首轮评估当翻转复活外杀服务。
		d.saveState()
	}
}
