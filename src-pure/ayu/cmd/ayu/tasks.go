package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"ayu/internal/spec"
)

// taskHardCap 是“不限时”（TimeoutSec=0）任务的硬上限：
// 不设上限时一个挂住的任务会永久锁死该任务调度（Running 永远 true，
// schedStep 永远跳过）。到时杀掉旧进程、记告警、清 Running 让下次触发能跑。
var taskHardCap = 24 * time.Hour

func (d *Daemon) lastOf(id string) spec.Last {
	d.mu.Lock()
	defer d.mu.Unlock()
	ts, found := d.tstate[id]
	if !found || ts.LastUnix == 0 {
		return spec.Last{}
	}
	// 旧记录迁移：只有 Day、没有 SchedDay 的记录，把 Day 认作上次定时
	// 触发日（G-P2-30）。只认过去的日期：当天的 Day 可能是手动跑出来
	// 的，认了会吃掉今天那次定时；过去的日期认作 SchedDay 不影响今天。
	if ts.SchedDay == "" && ts.Day != "" && ts.Day != spec.DayKey(time.Now()) {
		ts.SchedDay = ts.Day
		d.tstate[id] = ts
	}
	return spec.Last{At: time.Unix(ts.LastUnix, 0), Day: ts.Day, SchedDay: ts.SchedDay}
}

// beginTask 记一次执行开始。manual=true 是手动 task.run：只更新展示
// 用的 Day/HM，不更新用于调度的 LastUnix 与 SchedDay——手动跑一次
// 不能把 every@ 的下次触发整体推后、也不能吃掉本次开机内待触发的
// boot@（G-P1-9）；改触发时间后 SchedDay 由 cmdAddTask 清掉，当天新时间能跑。
func (d *Daemon) beginTask(t Task, manual bool) bool {
	d.mu.Lock()
	// 卸载清理期间不再起新任务（schedStep 与 cmdRunTask 都走这里）。
	if d.uninstalling {
		d.mu.Unlock()
		return false
	}
	if d.cfg.task(t.ID) == nil {
		// 快照与执行之间任务已被删除：不执行已删任务（G-P2-24）。
		// cmdRunTask 与 schedStep 拿的都是快照，这里是最后一道防线。
		d.mu.Unlock()
		return false
	}
	if d.running[t.ID] {
		d.mu.Unlock()
		return false
	}
	d.running[t.ID] = true
	now := time.Now()
	prev := d.tstate[t.ID]
	ts := TaskState{LastUnix: now.Unix(), Day: spec.DayKey(now), HM: now.Format("15:04"), RC: -1, Running: true, LogPath: taskLogPath(d.paths, d.cfg, t.ID), StartedUnix: now.Unix()}
	if manual {
		ts.LastUnix = prev.LastUnix
		ts.SchedDay = prev.SchedDay
	} else {
		ts.SchedDay = spec.DayKey(now)
	}
	d.tstate[t.ID] = ts
	d.mu.Unlock()
	d.saveState()
	return true
}

func (d *Daemon) finishTask(id string, rc int) {
	d.mu.Lock()
	// 任务在执行期间已被删除：不把已删任务的 state 条目写回来复活。
	if d.cfg.task(id) == nil {
		delete(d.running, id)
		delete(d.tstate, id)
		d.mu.Unlock()
		d.saveState()
		d.kick()
		return
	}
	ts := d.tstate[id]
	ts.RC = rc
	ts.Running = false
	ts.Interrupted = false
	d.tstate[id] = ts
	delete(d.running, id)
	d.mu.Unlock()
	d.saveState()
	d.kick()
}

// schedParseLogged 记每个任务上次记过的触发格式错误：schedStep 每轮都跑，
// 格式坏掉的任务若每轮都记日志会刷屏，只在报错内容变化时记一次（G-P2-29）。
var (
	schedParseLoggedMu sync.Mutex
	schedParseLogged   = map[string]string{}
)

// configFileMtime 取配置文件的修改时间：没有 CreatedUnix 的旧 every@
// 任务用它当计时基线，而不是守护进程启动时间（G-P1-10）。
func configFileMtime(p Paths) (time.Time, bool) {
	fi, err := os.Stat(p.ConfigFile())
	if err != nil {
		return time.Time{}, false
	}
	return fi.ModTime(), true
}

// skipNewTaskCatchUp：当天触发时间之后新建的 daily/week/month 任务，
// 首次不参与 6 小时补跑——新建不是“守护进程宕机错过触发”，
// 明天才该跑（G-P2-28）。
func skipNewTaskCatchUp(t Task, tr spec.Trigger, last spec.Last, now time.Time) bool {
	switch tr.Kind {
	case spec.Daily, spec.Week, spec.Month:
	default:
		return false
	}
	if !last.At.IsZero() || t.CreatedUnix <= 0 {
		return false
	}
	target := time.Date(now.Year(), now.Month(), now.Day(), tr.Hour, tr.Min, 0, 0, now.Location())
	return time.Unix(t.CreatedUnix, 0).After(target)
}

// schedStep runs due tasks and returns two wake times: the next time the
// loop should look at anything (capped by the fallback check interval),
// and the earliest actual task deadline. Only the task deadline may be
// armed on the wake alarm, so Doze wakeups happen for tasks, not checks.
func (d *Daemon) schedStep(now time.Time) (time.Time, time.Time) {
	cfg := d.snapshot()
	next := now.Add(cfg.checkEvery())
	var taskNext time.Time
	// 同一轮多个到点任务共用一份条件读数快照，不各 fork
	// 一次 cmd wifi status。
	ssidsFn, chargingFn, unlockFn := d.condReadersMulti()
	// 1.0.221：busy/skip/刚触发分支也要算下一次并布唤醒闹钟，
	// 原来直接 continue 把闹钟解除，息屏到点不醒。
	considerNext := func(t Task, tr spec.Trigger, last spec.Last, base time.Time) {
		n, ok := tr.Next(now, last, base)
		if ok && !n.After(now) {
			switch tr.Kind {
			case spec.Daily, spec.Week, spec.Month:
				n, ok = tr.Next(now.Add(spec.CatchUp+time.Minute), spec.Last{SchedDay: spec.DayKey(now)}, base)
			case spec.Every:
				n, ok = now.Add(tr.Interval), true
			default:
				ok = false
			}
		}
		if !ok {
			return
		}
		if n.Before(next) {
			next = n
		}
		if !t.WakeOff && (taskNext.IsZero() || n.Before(taskNext)) {
			taskNext = n
		}
	}
	for _, t := range cfg.Tasks {
		if !t.Enabled {
			continue
		}
		tr, err := spec.Parse(t.Trigger)
		if err != nil {
			schedParseLoggedMu.Lock()
			prev, seen := schedParseLogged[t.ID]
			if !seen || prev != err.Error() {
				schedParseLogged[t.ID] = err.Error()
				schedParseLoggedMu.Unlock()
				d.lg.Printf("任务 %s 触发格式无效: %v", t.Name, err)
			} else {
				schedParseLoggedMu.Unlock()
			}
			continue
		}
		schedParseLoggedMu.Lock()
		delete(schedParseLogged, t.ID)
		schedParseLoggedMu.Unlock()
		last := d.lastOf(t.ID)
		// boot@ 任务以系统开机时间为基线（守护进程重启不算开机，
		// 不应重跑）；every@ 从未跑过时以任务创建时间（CreatedUnix）
		// 为基线，旧任务没有 CreatedUnix 时以配置文件 mtime 为基线，
		// 而不是守护进程启动时间，否则重启就从零重算；
		// 其他触发仍以守护进程启动时间为基线。
		base := d.boot
		if tr.Kind == spec.Boot {
			base = d.sysBoot
		} else if tr.Kind == spec.Every {
			if t.CreatedUnix > 0 {
				base = time.Unix(t.CreatedUnix, 0)
			} else if mtime, ok := configFileMtime(d.paths); ok {
				base = mtime
			}
		}
		if tr.IsEvent() {
			// 事件触发由 featureTick 按状态翻转判定，不走时刻表。
			continue
		}
		d.mu.Lock()
		busy := d.running[t.ID]
		d.mu.Unlock()
		if busy {
			considerNext(t, tr, last, base)
			continue
		}
		if tr.Due(now, last, base) {
			if skipNewTaskCatchUp(t, tr, last, now) {
				considerNext(t, tr, last, base)
				continue
			}
			d.fireTaskMulti(t, now, ssidsFn, chargingFn, unlockFn)
			considerNext(t, tr, d.lastOf(t.ID), base)
			continue
		}
		considerNext(t, tr, last, base)
	}
	return next, taskNext
}

func taskShell() string {
	if bin := preferredBinPath(); bin != "" {
		candidate := filepath.Join(bin, "bash")
		if fi, err := os.Stat(candidate); err == nil && !fi.IsDir() {
			return candidate
		}
	}
	if shell, err := exec.LookPath("bash"); err == nil {
		return shell
	}
	if shell, err := exec.LookPath("sh"); err == nil {
		return shell
	}
	for _, shell := range []string{"/system/bin/sh", "/bin/sh"} {
		if executableFile(shell) {
			return shell
		}
	}
	return "sh"
}

// execTask 执行一条任务。notifyOnFail 只对定时触发的任务为真：
// 失败时发一条通知；手动点的任务用户就在 App 里看着结果，不用再通知。
func (d *Daemon) execTask(t Task, notifyOnFail bool) (rc int, out string) {
	// 任务结束时清掉自己的 PID 登记（只删与本轮一致的那条，
	// 下一轮已登记的新 PID 不能被上一轮误删，1.0.221）。
	taskPid, taskPidStart := 0, ""
	defer func() { d.clearTaskProcIf(t.ID, taskPid, taskPidStart) }()
	defer func() {
		// 任务执行里的 panic 只记日志、按失败收尾，不能把整个
		// 守护进程拖垮，也不能让任务永远卡在 Running。
		if r := recover(); r != nil {
			d.lg.Printf("任务 %s 失败: %v", t.Name, r)
			d.mu.Lock()
			running := d.running[t.ID]
			d.mu.Unlock()
			// 已收尾（finishTask 已跑过）的 panic 不再改写真实退出码、
			// 不再补发失败通知；只收真正还在跑的任务（G-P2-26）。
			if running {
				d.finishTask(t.ID, 1)
				if notifyOnFail {
					d.notifyTaskFailed(t, 1, false)
				}
				rc, out = 1, ""
			}
		}
	}()
	// Hold a kernel wakelock for the whole run: an alarm wakeup alone
	// does not keep Android out of suspend long enough to finish. A
	// failed hold is logged (throttled): the task still runs, but the
	// user can see why a run might have been cut short by suspend.
	if !wakeLockAcquire() {
		d.mu.Lock()
		due := time.Since(d.wakeErrLast) > 10*time.Minute
		if due {
			d.wakeErrLast = time.Now()
		}
		d.mu.Unlock()
		if due {
			d.lg.Printf("任务 %s 唤醒锁获取失败: %v", t.Name, wakeLockErr())
		}
	}
	defer func() {
		if err := wakeLockRelease(); err != nil {
			d.lg.Printf("任务 %s 唤醒锁释放失败: %v", t.Name, err)
		}
	}()
	d.mu.Lock()
	ts := d.tstate[t.ID]
	logPath := ts.LogPath
	if !d.running[t.ID] || logPath == "" {
		logPath = taskLogPath(d.paths, d.cfg, t.ID)
		ts.LogPath = logPath
		d.tstate[t.ID] = ts
	}
	d.mu.Unlock()
	tail := &tailBuf{max: 4096}
	var w io.Writer = tail
	logUnavailable := false
	if lf, err := openLogFile(logPath); err == nil {
		defer lf.Close()
		w = io.MultiWriter(lf, tail)
	} else {
		logUnavailable = true
		d.lg.Printf("打开任务日志失败: %v", err)
	}
	defer func() {
		// 日志文件打不开时，任务输出除最后 4KB 外本来会全丢、这 4KB
		// 也没人读：收尾时把尾部追加进 daemon.log，至少留一份可查的（G-P2-25）。
		if logUnavailable {
			d.lg.Printf("任务 %s 本次输出（任务日志不可用，仅保留尾部）:\n%s", t.Name, tail.String())
		}
	}()
	cmdline, resolveErr := taskCommand(t.Cmd, t.Dir, d.lg.Printf)
	if resolveErr != nil {
		fmt.Fprintf(w, "\n===== %s 开始 =====\n$ %s\n启动失败: %v\n退出码 127\n", time.Now().Format("2006-01-02 15:04:05"), t.Cmd, resolveErr)
		d.lg.Printf("任务 %s 失败: %v", t.Name, resolveErr)
		d.finishTask(t.ID, 127)
		if notifyOnFail {
			d.notifyTaskFailed(t, 127, false)
		}
		return 127, tail.String()
	}
	start := time.Now()
	fmt.Fprintf(w, "\n===== %s 开始 =====\n$ %s\n", start.Format("2006-01-02 15:04:05"), cmdline)

	ctx := context.Background()
	cancel := func() {}
	hardCapped := false
	if t.TimeoutSec > 0 {
		ctx, cancel = context.WithTimeout(ctx, time.Duration(t.TimeoutSec)*time.Second)
	} else {
		// 不限时任务也加硬上限（见 taskHardCap），免得挂住后永久锁死调度。
		ctx, cancel = context.WithTimeout(ctx, taskHardCap)
		hardCapped = true
	}
	defer cancel()

	cmd := exec.Command(taskShell(), "-c", cmdline)
	cmd.Dir = taskWorkingDirectory(cmdline, t.Dir, d.paths.Root)
	cmd.Env = taskExecutionEnv(cmdline, cmd.Dir, d.paths.Root)
	if !usableTaskHome(os.Getenv("HOME")) {
		for _, entry := range cmd.Env {
			if strings.HasPrefix(entry, "HOME=") {
				fmt.Fprintf(w, "环境 HOME=%s\n", strings.TrimPrefix(entry, "HOME="))
				break
			}
		}
	}
	cmd.Stdout = w
	cmd.Stderr = w
	// 后台孙进程继承 pipe 时 shell 退出后 Wait 不无限等 EOF（1.0.221）。
	cmd.WaitDelay = time.Second
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}

	rc = 0
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(w, "启动失败: %v\n", err)
		rc = 127
	} else {
		// 登记任务 shell 的 PID（Setsid 组首）：卸载清理按组杀它，
		// 不用等超时/硬上限。结束时由 defer 的 clearTaskProc 清掉。
		d.mu.Lock()
		if d.taskProcs == nil {
			d.taskProcs = map[string]int{}
		}
		if d.taskProcStarts == nil {
			d.taskProcStarts = map[string]string{}
		}
		taskPid = cmd.Process.Pid
		taskPidStart = procStartTime(cmd.Process.Pid)
		d.taskProcs[t.ID] = taskPid
		d.taskProcStarts[t.ID] = taskPidStart
		d.mu.Unlock()
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		select {
		case err := <-done:
			if errors.Is(err, exec.ErrWaitDelay) {
				rc = 0 // shell 已成功退出，只是后台孙进程占着 pipe
			} else {
				rc = exitCode(err)
			}
		case <-ctx.Done():
			// 超时与正常完成可能同时就绪：先非阻塞看一眼 done，
			// 进程若已在超时那一刻退出，按正常完成算，不误判 124。
			select {
			case err := <-done:
				rc = exitCode(err)
			default:
				killGroup(cmd.Process.Pid, syscall.SIGKILL)
				select {
				case <-done:
					rc = 124
				case <-time.After(10 * time.Second):
					// SIGKILL 后 10 秒还没退出（多半卡在 D-state），
					// 不再无限等：记 124 并收尾，免得任务永久卡在 running。
					d.lg.Printf("任务 %s 超时后进程仍未退出", t.Name)
					rc = 124
					// Wait 的结果不能没人收：留一个守候 goroutine，进程
					// 最终退出时收掉退出码、记一笔，免得僵尸一直挂着。
					// 但卡在 D-state 的进程可能永远不退：守候最多再留
					// 1 小时，之后记一笔退出（G-P2-27）。注意：1 小时后
					// goroutine 退出、cmd.Wait 没人调，若进程之后才退出
					// 会留一个僵尸条目直到守护进程退出——这是已知残留，
					// 换来的是不再为每个卡住的任务永久泄漏一个 goroutine。
					go func() {
						select {
						case err := <-done:
							if err != nil {
								d.lg.Printf("任务 %s 超时后进程终于退出: %v", t.Name, err)
							} else {
								d.lg.Printf("任务 %s 超时后进程终于退出", t.Name)
							}
						case <-time.After(time.Hour):
							d.lg.Printf("任务 %s 超时后进程 1 小时仍未退出，不再等候", t.Name)
						}
					}()
				}
				if hardCapped {
					// 不限时任务撞上硬上限：说清楚不是用户设的超时，是兜底。
					fmt.Fprintf(w, "已运行 %s（不限时任务硬上限），已强制结束\n", fmtDuration(taskHardCap))
					d.lg.Printf("任务 %s 超时已强制结束", t.Name)
				} else {
					fmt.Fprintf(w, "超时（%d 秒），已强制结束\n", t.TimeoutSec)
				}
			}
		}
	}
	fmt.Fprintf(w, "===== %s 结束 rc=%d 用时 %.1fs =====\n", time.Now().Format("2006-01-02 15:04:05"), rc, time.Since(start).Seconds())
	if rc == 0 {
		d.lg.Printf("任务 %s 已完成", t.Name)
	} else {
		d.lg.Printf("任务 %s 失败（退出码 %d）", t.Name, rc)
	}
	d.finishTask(t.ID, rc)
	if notifyOnFail && rc != 0 {
		d.notifyTaskFailed(t, rc, hardCapped)
	}
	return rc, tail.String()
}

func (d *Daemon) taskStatus(t Task) TaskStatus {
	d.mu.Lock()
	ts := d.tstate[t.ID]
	running := d.running[t.ID]
	d.mu.Unlock()
	text := t.Trigger
	if tr, err := spec.Parse(t.Trigger); err == nil {
		text = tr.Text()
	}
	logPath := ts.LogPath
	if logPath == "" {
		logPath = taskLogPath(d.paths, d.snapshot(), t.ID)
	}
	var runningSec int64
	// 本次开始时间用 StartedUnix：LastUnix 是调度基线，手动执行不更新
	// 它，不能再拿它算已运行秒数（G-P1-9）。旧状态文件没有 StartedUnix
	// 时回退到 LastUnix。
	start := ts.StartedUnix
	if start == 0 {
		start = ts.LastUnix
	}
	if running && start > 0 {
		runningSec = time.Now().Unix() - start
		if runningSec < 0 {
			runningSec = 0
		}
	}
	return TaskStatus{
		LogPath: logPath,
		ID:      t.ID, Name: t.Name, Trigger: t.Trigger, Text: text, Cmd: t.Cmd, Dir: t.Dir,
		TimeoutSec: t.TimeoutSec, Enabled: t.Enabled, Icon: t.Icon,
		CondCharging: t.CondCharging, CondWifiSSID: t.CondWifiSSID, CondUnlock: t.CondUnlock,
		CondMiss: t.CondMiss, NotifyFailOff: t.NotifyFailOff, WakeOff: t.WakeOff,
		LastUnix: ts.LastUnix, LastDay: ts.Day, LastHM: ts.HM, LastRC: ts.RC, Running: running, RunningSec: runningSec,
		Interrupted: ts.Interrupted,
	}
}

// validateTaskFieldValues 任务字段级校验（task.add 与
// config.import 共用）：只验字段值，不验 Dir 在本机是否存在
// （导入配置可能来自别的设备）。返回归一化后的 Trigger。
// TimeoutSec 超限直接拒绝，绝不钳成 0=不限时。
func validateTaskFieldValues(t Task, checkCreated bool) (string, error) {
	if t.CondMiss != "" && t.CondMiss != "wait" && t.CondMiss != "skip" {
		return "", errors.New("条件不满足时只能选等条件满足补跑或跳过本次")
	}
	if len([]rune(t.CondWifiSSID)) > 64 || hasControlRune(t.CondWifiSSID) {
		return "", errors.New("WiFi 名称太长或含控制字符")
	}
	if !validIcon(t.Icon) {
		return "", errors.New("不认识的图标: " + t.Icon)
	}
	tr, err := spec.Parse(t.Trigger)
	if err != nil {
		return "", err
	}
	trigger := tr.Spec()
	if strings.HasPrefix(trigger, "wifi@") && t.CondWifiSSID != "" &&
		strings.TrimPrefix(trigger, "wifi@") != t.CondWifiSSID {
		return "", errors.New("WiFi 触发与 WiFi 执行条件填的不是同一个网络，任务永远不会执行")
	}
	if strings.TrimSpace(t.Cmd) == "" {
		return "", errors.New("命令不能为空")
	}
	if hasControlRune(t.Name) || len([]rune(t.Name)) > 128 {
		return "", errors.New("任务名不能含控制字符、长度不超过 128 个字符")
	}
	if len([]rune(t.Cmd)) > 65536 {
		return "", errors.New("命令太长（不超过 65536 个字符）")
	}
	if t.Dir != "" && !filepath.IsAbs(t.Dir) {
		return "", errors.New("工作目录要写绝对路径")
	}
	if t.TimeoutSec < 0 {
		return "", errors.New("超时秒数不能是负数")
	}
	if t.TimeoutSec > 86400 {
		return "", errors.New("超时秒数不能超过 86400（24 小时）")
	}
	if checkCreated && t.CreatedUnix > time.Now().Unix()+86400 {
		return "", errors.New("任务创建时间不能在未来")
	}
	return trigger, nil
}

func (d *Daemon) cmdAddTask(r Request) Response {
	var t Task
	if err := json.Unmarshal(r.Data, &t); err != nil {
		return Response{Msg: "参数格式错误"}
	}
	var present map[string]json.RawMessage
	_ = json.Unmarshal(r.Data, &present)
	if !validID(t.ID) {
		return Response{Msg: "标识只能用小写字母、数字、- 和 _"}
	}
	if t.Name == "" {
		t.Name = t.ID
	}
	// 编辑时没给 trigger/cmd/icon 就沿用旧值：只校验合并后的值，免得
	// 部分更新被没给的字段挡住（与 cmdAddProgram 的 merged.Icon 同款做法）。
	snap := d.snapshot()
	oldTask := snap.task(t.ID)
	hasOld := oldTask != nil
	if hasOld {
		if _, ok := present["trigger"]; !ok {
			t.Trigger = oldTask.Trigger
		}
		if _, ok := present["cmd"]; !ok {
			t.Cmd = oldTask.Cmd
		}
		if _, ok := present["icon"]; !ok {
			t.Icon = oldTask.Icon
		}
		if _, ok := present["cond_charging"]; !ok {
			t.CondCharging = oldTask.CondCharging
		}
		if _, ok := present["cond_wifi_ssid"]; !ok {
			t.CondWifiSSID = oldTask.CondWifiSSID
		}
		if _, ok := present["cond_unlock"]; !ok {
			t.CondUnlock = oldTask.CondUnlock
		}
		if _, ok := present["cond_miss"]; !ok {
			t.CondMiss = oldTask.CondMiss
		}
		if _, ok := present["notify_fail_off"]; !ok {
			t.NotifyFailOff = oldTask.NotifyFailOff
		}
		if _, ok := present["wake_off"]; !ok {
			t.WakeOff = oldTask.WakeOff
		}
	}
	trigger, verr := validateTaskFieldValues(t, !hasOld)
	if verr != nil {
		return Response{Msg: verr.Error()}
	}
	tr, _ := spec.Parse(trigger)
	t.Trigger = trigger
	if t.Dir != "" {
		if fi, err := os.Stat(t.Dir); err != nil || !fi.IsDir() {
			return Response{Msg: "工作目录不存在: " + t.Dir}
		}
	}
	oldTrigger := ""
	if hasOld {
		oldTrigger = oldTask.Trigger
	}
	merr := d.mutate(func(c *Config) error {
		if old := c.task(t.ID); old != nil {
			// UPSERT 只改请求里显式给出的字段：CLI 默认 timeout 1800
			// 不再把已改过的超时重置，已停用的任务也不再被重新启用。
			// App 每次发全量字段，添加/编辑流程不受影响。
			applyTaskFields(old, t, present)
			return nil
		}
		if t.CreatedUnix == 0 {
			t.CreatedUnix = time.Now().Unix()
		}
		// 新任务：没给的字段按 CLI 文档默认值补（启用、超时 1800 秒）。
		if _, ok := present["enabled"]; !ok {
			t.Enabled = true
		}
		if _, ok := present["timeout_sec"]; !ok {
			t.TimeoutSec = 1800
		}
		c.Tasks = append(c.Tasks, t)
		return nil
	})
	// 改触发后清掉该任务当天的调度标记：新触发时间当天能跑，
	// 不被旧的 SchedDay 挡住。事件基线与待补跑一并清：旧触发
	// 的基线拿来判新触发会误触发/漏触发，旧 PendingCond 是按
	// 旧触发攒的补跑，改了触发不该再补。条件字段改了同样清
	// 事件基线（补跑保留：条件变了但补跑意图还在，新条件满足
	// 时补一次）。编辑成停用与 task.off 同款取消待补跑。
	if merr == nil && hasOld {
		triggerChanged := oldTrigger != t.Trigger
		condChanged := oldTask.CondCharging != t.CondCharging ||
			oldTask.CondWifiSSID != t.CondWifiSSID ||
			oldTask.CondUnlock != t.CondUnlock
		disabledNow := false
		if _, ok := present["enabled"]; ok && !t.Enabled {
			disabledNow = true
		}
		if triggerChanged || condChanged || disabledNow {
			d.mu.Lock()
			if triggerChanged || condChanged {
				d.forgetTaskFeatureStateLocked(t.ID)
			}
			if ts, ok := d.tstate[t.ID]; ok {
				if triggerChanged {
					ts.SchedDay = ""
					ts.PendingCond = false
				}
				if disabledNow {
					ts.PendingCond = false
				}
				d.tstate[t.ID] = ts
			}
			d.mu.Unlock()
			d.saveState()
		}
	}
	d.condKick()
	return result("已保存任务 "+t.Name+"（"+tr.Text()+"）", merr)
}

// applyTaskFields 把请求里显式给出的字段写到旧任务上。
func applyTaskFields(old *Task, t Task, present map[string]json.RawMessage) {
	set := func(key string, fn func()) {
		if _, ok := present[key]; ok {
			fn()
		}
	}
	set("name", func() { old.Name = t.Name })
	set("trigger", func() { old.Trigger = t.Trigger })
	set("dir", func() { old.Dir = t.Dir })
	set("cmd", func() { old.Cmd = t.Cmd })
	set("timeout_sec", func() { old.TimeoutSec = t.TimeoutSec })
	set("enabled", func() { old.Enabled = t.Enabled })
	set("icon", func() { old.Icon = t.Icon })
	set("cond_charging", func() { old.CondCharging = t.CondCharging })
	set("cond_wifi_ssid", func() { old.CondWifiSSID = t.CondWifiSSID })
	set("cond_unlock", func() { old.CondUnlock = t.CondUnlock })
	set("cond_miss", func() { old.CondMiss = t.CondMiss })
	set("notify_fail_off", func() { old.NotifyFailOff = t.NotifyFailOff })
	set("wake_off", func() { old.WakeOff = t.WakeOff })
}

func (d *Daemon) cmdDelTask(id string) Response {
	// running 检查、配置删除、tstate 删除持同一把 mu 做成原子段：
	// 免得任务在“检查未运行→删除”之间启动，finishTask 再把已删
	// 任务的 state 条目写回来复活（finishTask 里也有一道防线）。
	d.mu.Lock()
	if d.running[id] {
		d.mu.Unlock()
		return Response{Msg: "任务正在执行，等它结束再删"}
	}
	logPath := d.tstate[id].LogPath
	if logPath == "" {
		logPath = taskLogPath(d.paths, d.cfg, id)
	}
	found := false
	err := d.mutateLocked(func(c *Config) error {
		out := c.Tasks[:0]
		for _, x := range c.Tasks {
			if x.ID == id {
				found = true
				continue
			}
			out = append(out, x)
		}
		c.Tasks = out
		return nil
	})
	if err == nil && found {
		delete(d.tstate, id)
		// 事件基线一并清：重建同 ID 事件任务不继承旧基线。
		d.forgetTaskFeatureStateLocked(id)
		// 日志删除放在持锁段内：解锁后若立即重建同 ID 任务并跑起来写
		// 日志，锁外的 Remove 会把新任务的日志误删（G-P2-23）。
		_ = os.Remove(logPath)
	}
	d.mu.Unlock()
	if err != nil {
		return Response{Msg: err.Error()}
	}
	if !found {
		return Response{Msg: "没有这个任务: " + id}
	}
	schedParseLoggedMu.Lock()
	delete(schedParseLogged, id)
	schedParseLoggedMu.Unlock()
	d.saveState()
	d.kick()
	return okMsg("已删除任务 " + id)
}

func (d *Daemon) cmdTaskEnable(id string, on bool) Response {
	found := false
	err := d.mutate(func(c *Config) error {
		if x := c.task(id); x != nil {
			x.Enabled = on
			found = true
		}
		return nil
	})
	if err != nil {
		return Response{Msg: err.Error()}
	}
	if !found {
		return Response{Msg: "没有这个任务: " + id}
	}
	// 停用取消待补跑（与 fireTask 注释“禁用可取消”一致）：不清
	// 的话重新启用后条件一满足就补跑一次早已过期的执行。启用
	// 清事件基线：停用期间状态翻转了几次都不知道，第一次观察
	// 只建基线，不能拿停用前的旧基线判成“刚翻转”立刻执行。
	d.mu.Lock()
	d.forgetTaskFeatureStateLocked(id)
	if !on {
		if ts, ok := d.tstate[id]; ok && ts.PendingCond {
			ts.PendingCond = false
			d.tstate[id] = ts
		}
	}
	d.mu.Unlock()
	if !on {
		d.saveState()
	}
	d.condKick()
	if on {
		return okMsg("已启用 " + id)
	}
	return okMsg("已停用 " + id)
}

func (d *Daemon) cmdRunTask(id string) Response {
	cfg := d.snapshot()
	t := cfg.task(id)
	if t == nil {
		return Response{Msg: "没有这个任务: " + id}
	}
	if !d.beginTask(*t, true) {
		// beginTask 失败有两种原因：任务已被删（快照与执行之间），
		// 或上一次还在执行。删了的要明说，别报“还在执行”误导人。
		if snap := d.snapshot(); snap.task(id) == nil {
			return Response{Msg: "任务已被删除: " + id}
		}
		return Response{Msg: t.Name + " 上一次还在执行，跳过"}
	}
	// 异步下发、立即返回：任务超时上限可达 3600 秒甚至不限时，
	// 同步等会让 App 侧 15 分钟 IPC 超时先断开。结果看任务状态/日志。
	// 手动触发不发通知（用户就在 App 里看着结果）。
	go d.execTask(*t, false)
	return okMsg("已开始执行 " + t.Name + "，执行结果见任务状态/日志")
}
