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
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// condDwell 条件翻转最小驻留（事件确认最小值）：候选新状态
// 首次读到后 2 秒采样确认，两次已知读数一致且跨度满 2 秒
// 才确认动作。事件到达→唤醒→首次新鲜读数（环境事件会失效
// WiFi 缓存，见 envKick）约 0-1 秒，加上 2 秒确认采样，
// 事件到动作总驻留约 3 秒。
//
// 旧版驻留 min(2×条件间隔, 30 秒)（默认间隔 15 秒时为
// 30 秒）是 WiFi 触发慢的主因：事件即使即时到达也要再等
// 30 秒才启停。抗抖不靠长驻留、靠三条保留规则：①必须两次
// 已知读数一致且跨满 2 秒，单次抖动读数不动作；②未知读数
// （扫描/漫游/连接中）不翻转、不计数、不取消候选，中间态
// 不冒充断开；③确认采样读数抖回旧状态立即取消候选，本轮
// 不动作，下次真翻转重新计时。
//
// 驻留与旧条件检查间隔无关：候选出现后一律按
// condSampleEvery 采样确认，不会被旧配置拖慢。
const condDwell = 2 * time.Second

// ---- 探活 ----

// probeHealth 做一次探活。端口=本机 TCP 连接；网址=HTTP GET，
// 状态码 <500 算通（4xx 说明服务在应答），5xx 与连接失败算不通。
// 超时短（3 秒），不跟随重定向到外网的长链（最多 3 跳）。
func probeHealth(s Service) bool {
	switch s.HealthKind {
	case "port":
		n, err := strconv.Atoi(strings.TrimSpace(s.HealthTarget))
		if err != nil {
			return false
		}
		// 双栈拨号与 portUp 一致，只绑 [::1] 的服务不误判假死。
		return portUp(n)
	case "url":
		client := &http.Client{
			Timeout: 3 * time.Second,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 3 {
					return http.ErrUseLastResponse
				}
				return nil
			},
		}
		resp, err := client.Get(strings.TrimSpace(s.HealthTarget))
		if err != nil {
			return false
		}
		io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		return resp.StatusCode < 500
	}
	return true
}

// condSampleEvery 防抖驻留期内的采样间隔：候选出现后
// 2 秒采样确认（与 condDwell 同值，确认采样即驻留终点），
// 抖动回到旧状态立刻取消候选。服务条件与事件触发任务
// 共用同一采样节奏，候选存在时 nextFeatureWait 把主循环
// 唤醒提前到确认时点，不等条件间隔/兜底间隔。
const condSampleEvery = 2 * time.Second

// svcPhase 是每服务唯一的触发阶段（1.0.193 最小状态机，参考
// Tasker/Automate profile：开关=启用(desired)，条件=运行许可）。
// 旧四张标记表 condManaged/pendingGate/cycleStarted/condSuppress
// 合并为这一个枚举，同一时刻只能处于一个阶段，不再互相残留：
//   - ""（idle）：未启用或本轮已结束，无自动动作。
//   - waiting：已启用、门未开，等门开自动启动。
//   - started：本轮条件周期已启动过；进程消失时没开崩溃守护
//     不复活（外杀语义），条件变不满足时回到 idle（新周期）。
//   - suppressed：手动停；手动启动或改条件值重新保存才解除
//     （手动停同时禁用条件规则，条件翻转不解除）。
//
// 状态转移表见 README「触发机制」。
type svcPhase string

const (
	phaseWaiting    svcPhase = "waiting"
	phaseStarted    svcPhase = "started"
	phaseSuppressed svcPhase = "suppressed"
)

// featureState 是新功能的运行时状态，全部由 d.mu 保护。
type featureState struct {
	healthFails      map[string]int          // 连续探活失败次数
	healthNext       map[string]time.Time    // 下次探活时刻
	healthOK         map[string]bool         // 最近一次探活结果（依赖判定用）
	healthAlerted    map[string]bool         // 本轮探活失败已通知（dep-only/未开守护不重复通知，探活恢复清）
	healthSeen       map[string]bool         // 是否探过（没探过时依赖判定按未就绪）
	phase            map[string]svcPhase     // 每服务唯一触发阶段（见 svcPhase 状态机）
	appSeen          map[string]bool         // 应用服务进程存活是否已建立观察基线（1.0.195 来源日志）
	appAlive         map[string]bool         // 应用服务上次确认的进程存活状态（消失须连续 2 次观察才确认，1.0.197）
	appGoneMisses    map[string]int          // 应用进程连续未扫到的次数，满 2 才记退出/置压制（1.0.197）
	appGoneAt        map[string]time.Time    // 第一次未扫到的时刻：第二次须与它隔开 appGoneConfirmGap 才计数
	appAyuPIDs       map[string]map[int]bool // Ayu-go 拉起时认到的应用进程 PID（区分外部进程）
	appLaunchAt      map[string]time.Time    // Ayu-go 最近一次拉起应用服务的时刻（慢启动宽限）
	appSuppress      map[string]bool         // 本轮外杀/手动停后无界面复活要压制（1.0.196 通用压制）
	appUserOpened    map[string]bool         // 本代进程是用户手动打开界面放行的，不压制
	appSuppressing   map[string]bool         // 压制 force-stop 在途，防重复执行
	suppressLogAt    map[string]time.Time    // 上次压制日志时刻（60 秒内去重，只去日志不去压制）
	gateLogged       map[string]string       // 上次记的等待原因，避免刷日志
	condPrev         map[string]bool         // 上次条件评估是否满足
	condKnown        map[string]bool         // 上次评估是否可知
	condFailKind     map[string]string       // 上次确认不满足的是哪个条件（等待原因用）
	startInFlight    map[string]bool         // 条件/等门触发的启动在途，防重复拉起堆积
	startFailCount   map[string]int          // 条件/等门启动连续失败次数（退避重试用）
	startRetryAt     map[string]time.Time    // 条件/等门启动失败后下次重试时刻
	stopInFlight     map[string]bool         // 条件触发的停止在途，防停止命令并发重跑
	taskEventPrev    map[string]bool         // 事件触发任务上次状态（防重复）
	taskEventKnown   map[string]bool         // 事件状态是否已建立基线
	condCandidate    map[string]bool         // 条件防抖：待确认的新状态
	condCandCount    map[string]int          // 条件防抖：新状态连续出现次数
	condCandAt       map[string]time.Time    // 防抖候选首次出现时刻（驻留计时起点）
	taskEventCand    map[string]bool         // 事件防抖：待确认的新状态
	taskEventCandN   map[string]int          // 事件防抖：连续次数
	taskEventCandAt  map[string]time.Time    // 事件防抖候选首次出现时刻（驻留计时/采样唤醒）
	lastCondTick     time.Time               // 上次条件评估时刻（事件驱动为主，间隔为兜底）
	lastWaitingAt    time.Time               // 上次等门复核时刻（非条件轮限频，见 featureTick）
	lastSuppressAt   time.Time               // 上次压制观察时刻（短周期观察，见 featureTick）
	waitingRecheckAt time.Time               // 等门复核被 1 秒限频跳过时的一次性补唤醒时刻（不轮询）
	wifiCacheAt      time.Time
	wifiCacheList    []string
	wifiKnown        bool
}

func (d *Daemon) features() *featureState {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.ensureFeatLocked()
}

// ensureFeatLocked 调用方须已持有 d.mu。
func (d *Daemon) ensureFeatLocked() *featureState {
	if d.feat == nil {
		d.feat = &featureState{
			healthFails:     map[string]int{},
			healthNext:      map[string]time.Time{},
			healthOK:        map[string]bool{},
			healthAlerted:   map[string]bool{},
			healthSeen:      map[string]bool{},
			phase:           map[string]svcPhase{},
			appSeen:         map[string]bool{},
			appAlive:        map[string]bool{},
			appGoneMisses:   map[string]int{},
			appGoneAt:       map[string]time.Time{},
			appAyuPIDs:      map[string]map[int]bool{},
			appLaunchAt:     map[string]time.Time{},
			appSuppress:     map[string]bool{},
			appUserOpened:   map[string]bool{},
			appSuppressing:  map[string]bool{},
			suppressLogAt:   map[string]time.Time{},
			gateLogged:      map[string]string{},
			condPrev:        map[string]bool{},
			condKnown:       map[string]bool{},
			condFailKind:    map[string]string{},
			startInFlight:   map[string]bool{},
			startFailCount:  map[string]int{},
			startRetryAt:    map[string]time.Time{},
			stopInFlight:    map[string]bool{},
			taskEventPrev:   map[string]bool{},
			taskEventKnown:  map[string]bool{},
			condCandidate:   map[string]bool{},
			condCandCount:   map[string]int{},
			condCandAt:      map[string]time.Time{},
			taskEventCand:   map[string]bool{},
			taskEventCandN:  map[string]int{},
			taskEventCandAt: map[string]time.Time{},
		}
	}
	return d.feat
}

// forgetServiceFeatureStateLocked 清掉一个服务的全部新功能运行时
// 标记。调用方须已持有 d.mu。服务被删除（svc.del / reload 删掉）
// 时必须走这里：标记留着的话，重建同 ID 的服务会继承旧的
// phase（抑制/等待/已启动）、压制代际与探活计数，行为全错。
func (d *Daemon) forgetServiceFeatureStateLocked(id string) {
	if d.feat == nil {
		return
	}
	f := d.feat
	delete(f.healthFails, id)
	delete(f.healthNext, id)
	delete(f.healthOK, id)
	delete(f.healthAlerted, id)
	delete(f.healthSeen, id)
	delete(f.phase, id)
	delete(f.appSeen, id)
	delete(f.appAlive, id)
	delete(f.appGoneMisses, id)
	delete(f.appGoneAt, id)
	delete(f.appAyuPIDs, id)
	delete(f.appLaunchAt, id)
	delete(f.appSuppress, id)
	delete(f.appUserOpened, id)
	delete(f.appSuppressing, id)
	delete(f.suppressLogAt, id)
	delete(f.gateLogged, id)
	delete(f.condPrev, id)
	delete(f.condKnown, id)
	delete(f.condFailKind, id)
	delete(f.startInFlight, id)
	delete(f.startFailCount, id)
	delete(f.startRetryAt, id)
	delete(f.stopInFlight, id)
	delete(f.condCandidate, id)
	delete(f.condCandCount, id)
	delete(f.condCandAt, id)
}

// forgetTaskFeatureStateLocked 清掉一个任务的事件触发基线与防抖
// 标记。调用方须已持有 d.mu。任务被删除、改触发方式或重新启用
// 时走这里：旧基线留着的话，重建/改触发/重新启用后第一次观察
// 就可能被误判成“刚翻转”而立刻执行，或把真翻转吞掉。
func (d *Daemon) forgetTaskFeatureStateLocked(id string) {
	if d.feat == nil {
		return
	}
	f := d.feat
	delete(f.taskEventPrev, id)
	delete(f.taskEventKnown, id)
	delete(f.taskEventCand, id)
	delete(f.taskEventCandN, id)
	delete(f.taskEventCandAt, id)
}

// resetTaskFeatureStateOnEdit 任务被编辑后按改动清标记，与
// cmdAddTask 同口径，供 reload/import（手改配置）共用：旧版
// reload 只清已删任务，改了触发/条件/启用的任务留着旧事件
// 基线与待补跑，第一次观察就可能误触发或补跑过期执行。
// 调用方不持锁。
func (d *Daemon) resetTaskFeatureStateOnEdit(old, next Task) {
	triggerChanged := old.Trigger != next.Trigger
	condChanged := old.CondCharging != next.CondCharging ||
		old.CondWifiSSID != next.CondWifiSSID ||
		old.CondUnlock != next.CondUnlock
	disabledNow := old.Enabled && !next.Enabled
	if !triggerChanged && !condChanged && !disabledNow {
		return
	}
	d.mu.Lock()
	if triggerChanged || condChanged {
		d.forgetTaskFeatureStateLocked(next.ID)
	}
	if ts, ok := d.tstate[next.ID]; ok {
		if triggerChanged {
			ts.SchedDay = ""
			ts.PendingCond = false
		}
		if disabledNow {
			ts.PendingCond = false
		}
		d.tstate[next.ID] = ts
	}
	d.mu.Unlock()
	d.saveState()
}

// resetServiceFeatureStateOnEdit 在服务配置被编辑后，按改了什么
// 清掉对应的运行时标记（调用方不持锁）：条件/依赖/解锁改了，
// 旧的条件评估、防抖与 phase 都是按旧配置算的，留着会误启
// 误停；探活改了，旧探活结论不能再给依赖判定用；身份特征
// （kind/exe/match/port/start_cmd/app_package）改了，discovered
// 缓存、端口归属与应用代际认的是旧进程，一并清掉。清完落盘：
// 不落盘的话守护进程重启会把 state 里的旧 phase/condPrev
// 恢复回来，编辑重置等于没做。
func (d *Daemon) resetServiceFeatureStateOnEdit(old, next Service) {
	condChanged := old.CondCharging != next.CondCharging ||
		old.CondWifiSSID != next.CondWifiSSID ||
		old.CondTimeStart != next.CondTimeStart ||
		old.CondTimeEnd != next.CondTimeEnd ||
		old.CondDisabled != next.CondDisabled ||
		old.DependsOn != next.DependsOn ||
		old.StartAfterUnlock != next.StartAfterUnlock
	healthChanged := old.HealthKind != next.HealthKind ||
		old.HealthTarget != next.HealthTarget ||
		old.HealthIntervalSec != next.HealthIntervalSec ||
		old.HealthFailLimit != next.HealthFailLimit
	identityChanged := old.Kind != next.Kind || old.Exe != next.Exe ||
		old.Match != next.Match || old.Port != next.Port ||
		old.StartCmd != next.StartCmd || old.AppPackage != next.AppPackage
	if !condChanged && !healthChanged && !identityChanged {
		return
	}
	d.mu.Lock()
	if d.feat != nil {
		f := d.feat
		if condChanged {
			delete(f.condPrev, next.ID)
			delete(f.condKnown, next.ID)
			delete(f.condFailKind, next.ID)
			delete(f.condCandidate, next.ID)
			delete(f.condCandCount, next.ID)
			delete(f.condCandAt, next.ID)
			delete(f.phase, next.ID)
			delete(f.gateLogged, next.ID)
			delete(f.startFailCount, next.ID)
			delete(f.startRetryAt, next.ID)
		}
		if identityChanged {
			delete(f.appSeen, next.ID)
			delete(f.appAlive, next.ID)
			delete(f.appGoneMisses, next.ID)
			delete(f.appGoneAt, next.ID)
			delete(f.appAyuPIDs, next.ID)
			delete(f.appLaunchAt, next.ID)
			delete(f.appSuppress, next.ID)
			delete(f.appUserOpened, next.ID)
		}
		if healthChanged {
			delete(f.healthFails, next.ID)
			delete(f.healthNext, next.ID)
			delete(f.healthOK, next.ID)
			delete(f.healthSeen, next.ID)
			delete(f.healthAlerted, next.ID)
		}
	}
	if identityChanged {
		delete(d.discovered, next.ID)
		delete(d.portOwn, next.ID)
	}
	d.mu.Unlock()
	d.saveState()
}

// condReaders 一轮条件评估的读数快照：WiFi 走 1 秒单飞缓存，
// 充电/解锁本轮只读一次，全部服务/任务看到同一份读数。
func (d *Daemon) condReaders() (ssidFn func() (string, bool), chargingFn func() (bool, bool), unlockFn func() bool) {
	_, chargingFn, unlockFn = d.condReadersMulti()
	return d.cachedWifiSSID, chargingFn, unlockFn
}

// condReadersMulti 同 condReaders，WiFi 是候选集合（双 WiFi
// 任一命中），生产路径用它。
func (d *Daemon) condReadersMulti() (ssidsFn func() ([]string, bool), chargingFn func() (bool, bool), unlockFn func() bool) {
	chargingRead := false
	var chargingVal, chargingKnown bool
	chargingFn = func() (bool, bool) {
		if !chargingRead {
			chargingRead = true
			chargingVal, chargingKnown = chargingState()
		}
		return chargingVal, chargingKnown
	}
	unlockRead := false
	unlockVal := false
	unlockFn = func() bool {
		if !unlockRead {
			unlockRead = true
			unlockVal = deviceUnlocked()
		}
		return unlockVal
	}
	return d.cachedWifiSSIDs, chargingFn, unlockFn
}

// cachedWifiSSID 带 1 秒缓存与单飞的 WiFi 读数（候选集合的
// 第一个）：cmd wifi status 是 fork 外部命令，同一轮多个
// 服务/任务、startAll 并发手动门共用一次读数，不各 fork
// 一次。缓存只活 1 秒，手动启动的新鲜判定最多吃 1 秒前的
// 读数（条件硬门不变，驻留防抖仍在）。
// 锁顺序 wifiMu → mu，调用方不得持 mu 调用。
func (d *Daemon) cachedWifiSSID() (string, bool) {
	list, known := d.cachedWifiSSIDs()
	if len(list) > 0 {
		return list[0], known
	}
	return "", known
}

// cachedWifiSSIDs 同 cachedWifiSSID，返回全部候选（双 WiFi）。
func (d *Daemon) cachedWifiSSIDs() ([]string, bool) {
	d.wifiMu.Lock()
	defer d.wifiMu.Unlock()
	f := d.features()
	d.mu.Lock()
	if !f.wifiCacheAt.IsZero() && time.Since(f.wifiCacheAt) < time.Second {
		v, k := append([]string(nil), f.wifiCacheList...), f.wifiKnown
		d.mu.Unlock()
		return v, k
	}
	d.mu.Unlock()
	var list []string
	var known bool
	if wifiSSIDStubbed() {
		v, k := wifiSSID()
		known = k
		if v != "" {
			list = []string{v}
		}
	} else {
		list, known = wifiSSIDsRaw()
	}
	d.mu.Lock()
	f.wifiCacheList, f.wifiKnown, f.wifiCacheAt = append([]string(nil), list...), known, time.Now()
	d.mu.Unlock()
	return list, known
}

// dependencyReadyWithApp 依赖服务是否就绪：运行中，且配了探活时
// 最近一次探活通过。没探过时把它的探活提前到现在，由
// featureTick 尽快探。appFound 是本轮包名扫描快照，依赖是
// 应用服务时不再单独全扫 /proc。
func (d *Daemon) dependencyReadyWithApp(depID string, appFound map[string][]int) bool {
	dep, found := d.svcByID(depID)
	if !found {
		return true // 配置已被清理过依赖，这里不拦
	}
	if len(d.pidsOfWithApp(dep, nil, appFound)) == 0 {
		return false
	}
	if dep.HealthKind == "" {
		return true
	}
	f := d.features()
	d.mu.Lock()
	seen, ok := f.healthSeen[depID], f.healthOK[depID]
	if !seen {
		f.healthNext[depID] = time.Now()
	}
	d.mu.Unlock()
	return seen && ok
}

// startGate 启动门控（1.0.188 起硬门）：手动启动只表达意图，
// 条件/解锁/依赖门统一判定，不再绕过。条件未满足返回具体原因，
// 服务进等待状态，条件满足后由 featureTick 自动拉起。
func (d *Daemon) startGate(s Service) (bool, string) {
	return d.startGateMode(s, false)
}

// startGateWithApp 同 startGate，依赖判定共用本轮包名快照。
func (d *Daemon) startGateWithApp(s Service, appFound map[string][]int) (bool, string) {
	return d.startGateModeApp(s, false, appFound)
}

// startGateMode 是 startGate 的实现。fresh=true（手动启动/重启）
// 时条件现评一次、不吃 condPrev 缓存：缓存最旧可达一个条件检查
// 间隔（用户可设到 3600 秒）再加 WiFi 缓存，拿它判手动启动会
// 在 WiFi 已断开时仍放行、启动后再被自动停，硬门形同虚设。
// 自动路径用缓存，保留防抖语义，不因一次抖动读数就启动。
func (d *Daemon) startGateMode(s Service, fresh bool) (bool, string) {
	return d.startGateModeApp(s, fresh, nil)
}

func (d *Daemon) startGateModeApp(s Service, fresh bool, appFound map[string][]int) (bool, string) {
	// 顺序与状态逻辑一致：条件门 > 解锁门 > 依赖门，等待原因
	// 报最先没过的那道门。CondDisabled（手动关禁用规则）时
	// 条件不作门：规则已关，启动与否只看 desired/Auto/手动，
	// 条件翻转也不再自动启停（见 featureTick）。
	if s.hasConditions() && !s.CondDisabled {
		f := d.features()
		d.mu.Lock()
		known, sat, failKind := f.condKnown[s.ID], f.condPrev[s.ID], f.condFailKind[s.ID]
		d.mu.Unlock()
		if fresh || !known {
			// 还没评估过（手动启动赶在首轮条件检查前）或手动
			// 启动要求新鲜读数：现评一次，结果记回缓存，避免
			// 没连 WiFi 也先启动再被停。
			sat2, known2, _, kind2 := evalCondSetKindMulti(serviceCondSet(s), time.Now(), chargingState, d.cachedWifiSSIDs, deviceUnlocked)
			if !known && known2 {
				// 还没有确认基线：现评结果作基线。已有基线时
				// 单次新鲜读数只判本次手动启动，不覆盖已确认
				// 状态——抖动读数写回 condPrev 会绕过驻留防抖
				// 制造假翻转（1.0.196）。
				d.mu.Lock()
				f.condPrev[s.ID], f.condKnown[s.ID], f.condFailKind[s.ID] = sat2, true, kind2
				d.mu.Unlock()
			}
			known, sat, failKind = known2, sat2, kind2
		}
		if !known || !sat {
			return false, condWaitReasonKind(s, failKind)
		}
	}
	if s.StartAfterUnlock && !deviceUnlocked() {
		return false, "等待解锁"
	}
	if s.DependsOn != "" && !d.dependencyReadyWithApp(s.DependsOn, appFound) {
		dep, _ := d.svcByID(s.DependsOn)
		return false, "等待依赖服务 " + dep.Name + " 就绪"
	}
	return true, ""
}

// condWaitReason 条件未满足时给具体等待原因，状态里直接显示。
// kind 是实际不满足的那个条件；未知（读不到/旧状态无记录）
// 时退回按配置顺序猜一个。
func condWaitReasonKind(s Service, kind string) string {
	switch kind {
	case "wifi":
		return "等待 WiFi " + s.CondWifiSSID
	case "charging":
		return "等待充电"
	case "time":
		return "等待定时窗口 " + s.CondTimeStart + "-" + s.CondTimeEnd
	}
	if s.CondWifiSSID != "" {
		return "等待 WiFi " + s.CondWifiSSID
	}
	if s.CondCharging {
		return "等待充电"
	}
	if s.CondTimeStart != "" {
		return "等待定时窗口 " + s.CondTimeStart + "-" + s.CondTimeEnd
	}
	return "运行条件未满足"
}

// gateBlocked 记录一次被门控挡住的启动：记 phase=waiting 等门
// 开后由 featureTick 拉起，等待原因只在变化时记日志。已启动
// （started）与手动停抑制（suppressed）不覆盖：抑制被等门
// 覆盖的话，停失败恢复 desired 后门一开就会把手动停的服务
// 又拉起来。阶段变化落盘，守护进程重启不丢等待意图。
func (d *Daemon) gateBlocked(s Service, reason string) {
	f := d.features()
	d.mu.Lock()
	if f.phase[s.ID] == phaseSuppressed {
		// 手动停抑制中：不记等待、不记日志，门开也不拉起，
		// 直到手动启动或改条件值重新保存解除抑制。
		d.mu.Unlock()
		return
	}
	phaseChanged := false
	if f.phase[s.ID] != phaseStarted && f.phase[s.ID] != phaseWaiting {
		f.phase[s.ID] = phaseWaiting
		phaseChanged = true
	}
	changed := f.gateLogged[s.ID] != reason
	f.gateLogged[s.ID] = reason
	d.mu.Unlock()
	if changed {
		d.svcLog(s, "%s %s", s.Name, reason)
	}
	if phaseChanged {
		d.saveState()
	}
}
