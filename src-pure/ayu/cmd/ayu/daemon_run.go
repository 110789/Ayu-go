package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

func runDaemon(p Paths) error {
	// 先补 PATH：经 su/开机脚本拉起时没有 PREFIX，不补服务就找不到
	// node 这类 Termux 里的命令（exit status 127）。
	ensureBinPath()
	// 启动自检（1.0.147）：App 数据目录已经没了 = App 已卸载，
	// 在建任何东西（监听、启动目录、mainLoop、bootSequence）之前
	// 直接走清理并 return，不拉服务。
	if isAppDataDirGone() {
		return runStartupUninstall(p)
	}
	// 1.0.153：DE 迁移（默认 Root /tmp → App 设备加密区），在建
	// 监听/读配置/开日志之前跑一次；best-effort，失败不拦启动。
	// 必须在 migrateLayout152 与 net.Listen 之前：Root 变了，
	// 布局迁移与 socket 名（由 Root 算）都要跟新 Root 走。
	migrateDE153(&p)
	// 1.0.156：删掉旧版留下的 <Root>/备份 目录（备份功能已移除，
	// 改成配置导出与导入）；只删 Root 里那个确切目录，别的不动。
	removeLegacyConfigBackups(p)
	// 1.0.152：布局迁移（日志目录改名 + 边车文件进运行状态），
	// 在建监听/读配置/开日志之前跑一次；best-effort，失败不拦启动。
	migrateLayout152(p)
	listener, err := net.Listen("unix", p.Sock())
	if err != nil {
		return fmt.Errorf("已有管理实例或管理端口不可用，未启动服务: %w", err)
	}
	defer listener.Close()
	if err := prepareStartupDirectory(p); err != nil {
		return err
	}
	if err := p.ensure(); err != nil {
		return err
	}
	lock, err := os.OpenFile(p.LockFile(), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return errors.New("守护进程已经在运行")
	}
	// 同一份配置只能有一个守护进程：直接跑 `Ayu-go daemon` 绕过了
	// ensureDaemon 的去重，不同 Root 经定位文件指向同一份配置时
	// 在这里再清一次（自己除外，当前进程的 cmdline 就是 daemon）。
	if err := retireDuplicateDaemons(p, os.Getpid()); err != nil {
		return err
	}
	_ = os.Remove(p.LegacySock())
	d, err := newDaemon(p)
	if err != nil {
		// 启动失败不只打 stderr：写进默认管理器日志，App/用户在
		// daemon.log 里能看到原因（此时 IPC 还没起来，读不到状态）。
		appendStartupFailure(p, err)
		return err
	}
	defer d.closeManagerLog()
	// 竞态补查：自检与建 Daemon 之间 App 刚被卸载时，watch 还没建、
	// 不会再有事件；这里再 stat 一次，命中就地清理后 return。
	if isAppDataDirGone() {
		d.performUninstallCleanup("startup")
		return nil
	}
	// 卸载看门（1.0.147）：盯 /data/data，事件驱动、零稳态开销。
	// 建不起来（没 /data/data、fd 失败）只记 warning，守护进程主
	// 功能照常跑，卸载清理退回“下次启动自检”兜底。
	watcher, werr := newUninstallWatcher(uninstallAppDataParentDir, d.uninstallCh)
	if werr != nil {
		d.lg.Printf("卸载看门启动失败（App 卸载后需手动清理）: %v", werr)
	} else {
		d.mu.Lock()
		d.uninstallWatcher = watcher
		d.mu.Unlock()
		defer func() {
			d.mu.Lock()
			w := d.uninstallWatcher
			d.mu.Unlock()
			if w != nil {
				w.Close()
			}
		}()
	}
	// Upgrade known flat unified instances under the exclusive instance lock.
	if cfg := d.snapshot(); cfg.StorageDir != "" && cfg.StorageLayout == "" {
		if response := d.cmdSetStorage(Request{Cmd: "storage.set", Args: []string{cfg.StorageDir}}); !response.OK {
			d.lg.Printf("保留原目录布局：%s", response.Msg)
		}
	}
	// SIGHUP 直接忽略：经 Termux 手动跑时关掉终端不应杀死守护进程。
	signal.Ignore(syscall.SIGHUP)
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer cancel()
	d.quit = cancel
	d.ctx = ctx
	if err := rememberDirectory(p); err != nil {
		d.lg.Printf("目录记录保存失败: %v", err)
	}
	// 1.0.152：选择文件等边车已搬进 Root/运行状态/，顺手删掉二进制旁的旧版
	// 遗留文件（best-effort；卸载清理还会再收一遍）。
	removeLegacySideFiles(p)
	// 唤醒锁探测必须在 mainLoop/bootSequence 启动之前做：探测走引用
	// 计数的 acquire/release，若在任务执行期间探测、直接写
	// wake_unlock，会把任务正持有的同名内核锁解掉。
	// 日志只留结果行（1.0.203）：启动成功不记，唤醒锁/冻结
	// 只在不可用（失败）时记一句。
	if !wakeLockSupported() {
		d.lg.Printf("唤醒锁不可用：息屏任务可能被系统再次挂起")
	}
	if fs := freezerState(); strings.HasPrefix(fs, "frozen") {
		d.lg.Printf("守护进程被冻结，定时任务无法执行")
	}
	// 1.0.157：启动认领（adoption bug）——冷启动时 procs 记录为空，
	// 监督器认不出已在运行的自启服务，会反复重拉并撞端口守卫。
	// 先于 mainLoop/bootSequence 认领已在运行的实例（只进
	// discovered 缓存），bootSequence 的 startSvc 随后会看到
	// “已在运行”而不重复拉起。
	d.adoptRunningAtStartup()
	d.opsWG.Add(1)
	go func() {
		defer d.opsWG.Done()
		d.mainLoop(ctx)
	}()
	d.opsWG.Add(1)
	go func() {
		defer d.opsWG.Done()
		d.bootSequence()
	}()
	err = d.serveListener(ctx, listener)
	// 退出已开始：此后 dispatch 入口不再接新的 start/stop/reload，
	// 在途的等下面两步收敛。标志必须在 waitInFlightOps 之前立起来：
	// serveListener 返回后、Wait 开始前的窗口里，一个并发进来的
	// start 仍可能往已归零的 WaitGroup 上 Add，直接 panic
	//（虽被连接的 recover 接住，但操作丢失）；立了标志再 Wait，
	// 通过检查的操作一定在 Wait 开始前完成了 Add。
	d.stopAcceptingOps()
	// quit 不保证任务完成：在途任务最多再等 10 秒，超时仍在跑的
	// 记一笔“被守护退出打断”，下次启动标为“上次未完成”而不是 RC 255；
	// 任务子进程是 Setsid 的，守护退出后它继续跑，但 finishTask 不会
	// 再执行，下个触发点可能再起一份。
	d.waitRunningTasks(10 * time.Second)
	// 再等在途的启动/停止/重启与开机序列收敛（最多 10 秒）：不等的话
	// os.Exit 会截断 startSvc/stopSvc 中间的登记与 saveState，服务
	// 状态与实际进程脱节（重复拉起 / 停了又起）。超时则先 saveState
	// 再退出，未完成的登记已尽量落盘。
	d.waitInFlightOps(10 * time.Second)
	if d.isUninstalling() {
		// 卸载清理已在主循环里同步做完、文件已删：这里绝不能再
		// saveState，否则状态文件会把刚删掉的配置根重建出来。
		d.lg.Printf("守护进程已退出")
		return err
	}
	d.saveState()
	d.lg.Printf("守护进程已退出")
	return err
}

// waitRunningTasks 等在途任务跑完，最多等 grace；超时仍在跑的任务
// 在状态里记 Interrupted（下次启动标“上次未完成”）。
func (d *Daemon) waitRunningTasks(grace time.Duration) {
	deadline := time.Now().Add(grace)
	for {
		d.mu.Lock()
		n := len(d.running)
		d.mu.Unlock()
		if n == 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for id := range d.running {
		if ts, ok := d.tstate[id]; ok {
			ts.Running = false
			ts.Interrupted = true
			d.tstate[id] = ts
			d.lg.Printf("任务 %s 被守护进程退出打断（上次未完成）", id)
		}
		delete(d.running, id)
	}
}

// opsAdd 在在途操作计数里加一。退出已开始时拒绝（返回 false），
// 调用方直接报错、不再 Add。Add 与“退出开始”标志的读写共用
// opsMu 串行化：通过检查的操作一定在 Wait 开始前完成了 Add，
// Wait 开始后不再有新的 Add，WaitGroup misuse panic 不可能发生。
// mainLoop/bootSequence 启动时的两次 Add 在监听开始前做，不走这里。
func (d *Daemon) opsAdd() bool {
	d.opsMu.Lock()
	defer d.opsMu.Unlock()
	if d.opsQuitting {
		return false
	}
	d.opsWG.Add(1)
	return true
}

// stopAcceptingOps 标记退出已开始：此后 dispatch 入口的
// start/stop/reload 不再接新操作。runDaemon 在 serveListener 返回
// 后、等在途操作之前调它。
func (d *Daemon) stopAcceptingOps() {
	d.opsMu.Lock()
	d.opsQuitting = true
	d.opsMu.Unlock()
}

// waitInFlightOps 等在途的启动/停止/重启与开机序列完成，最多等 grace；
// 超时只记一笔就返回，调用方随后 saveState 再退出。
func (d *Daemon) waitInFlightOps(grace time.Duration) {
	done := make(chan struct{})
	go func() {
		d.opsWG.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(grace):
		d.lg.Printf("退出等待超时：仍有进行中的启动/停止/重启操作未完成，已先保存状态再退出")
	}
}

// appendStartupFailure 把启动失败的原因追加进默认管理器日志
// （managerLogDir 的 daemon.log），不只打 stderr。
func appendStartupFailure(p Paths, err error) {
	path := filepath.Join(managerLogDir(p, Config{}), "daemon.log")
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	trimLog(path)
	f, ferr := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if ferr != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "[%s] 守护进程启动失败: %v\n", time.Now().Format("2006-01-02 15:04:05"), err)
}

func (d *Daemon) serveListener(ctx context.Context, ln net.Listener) error {
	defer ln.Close()
	go func() {
		<-ctx.Done()
		ln.Close()
	}()
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if errors.Is(err, net.ErrClosed) {
				return err
			}
			// 瞬时错误（fd 耗尽、信号中断等）不致命：记日志、
			// 退避后继续 Accept，不让一次资源紧张杀死整个守护进程。
			d.lg.Printf("接受连接失败（500ms 后重试）: %v", err)
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(500 * time.Millisecond):
			}
			continue
		}
		go d.handleConn(conn)
	}
}

// connSlots 限制并发 IPC 连接数：每连接一个 goroutine、无上限时
// 连接泄漏会耗尽 fd（再叠加 Accept 致命退出就是一次 fd 紧张杀死守护进程）。
var connSlots = make(chan struct{}, 32)

func (d *Daemon) handleConn(c net.Conn) {
	select {
	case connSlots <- struct{}{}:
		defer func() { <-connSlots }()
	default:
		_ = json.NewEncoder(c).Encode(Response{Msg: "连接数已满，请稍后重试"})
		c.Close()
		return
	}
	defer func() {
		// 任一连接的 panic 只记日志、不断整个守护进程。
		if r := recover(); r != nil {
			d.lg.Printf("处理连接时 panic（已恢复）: %v", r)
		}
	}()
	defer c.Close()
	if !peerAllowed(c) {
		_ = json.NewEncoder(c).Encode(Response{Msg: peerRefusedMsg})
		return
	}
	_ = c.SetDeadline(time.Now().Add(15 * time.Minute))
	sc := bufio.NewScanner(c)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	enc := json.NewEncoder(c)
	for sc.Scan() {
		// deadline 按请求刷新：15 分钟从每次请求算起，不是从连接
		// 建立时算起，长连接（如 TUI/桥复用）15 分钟后发请求不再超时失败。
		_ = c.SetDeadline(time.Now().Add(15 * time.Minute))
		var req Request
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			_ = enc.Encode(Response{Msg: "请求格式错误"})
			continue
		}
		if err := enc.Encode(d.dispatch(req)); err != nil {
			return
		}
	}
	// 扫描出错：单行超过 1MB 上限才回“请求过大”，连接重置/超时
	// 是另一回事，别一律误报。
	if err := sc.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			_ = enc.Encode(Response{Msg: "请求过大，单行上限 1MB"})
		} else {
			_ = enc.Encode(Response{Msg: "读取请求失败: " + err.Error()})
		}
	}
}

func (d *Daemon) arg(r Request, i int) string {
	if i < len(r.Args) {
		return r.Args[i]
	}
	return ""
}

func (d *Daemon) dispatch(r Request) Response {
	switch r.Cmd {
	case "ping":
		return okMsg("pong")
	case "daemon.version":
		return okMsg(version)
	case "status":
		return okData("", d.report())
	case "start", "stop", "restart":
		id := d.arg(r, 0)
		if id == "" {
			return Response{Msg: "缺少服务标识"}
		}
		// startSvc/stopSvc 自己在改状态的那几行持 opMu，不再整段包住，
		// 免得一次停止等 5 秒时堵住其他变更 IPC。
		switch r.Cmd {
		case "start":
			// 手动启动只表达意图：条件/解锁/依赖硬门未开时
			// 进入等待状态，门开后自动启动。
			if sv, found := d.svcByID(id); found {
				d.noteManualStart(id)
				if reason := d.manualStartGate(sv); reason != "" && reason != manualAlreadyRunning {
					return okMsg(sv.Name + " " + reason + "，就绪后自动启动")
				}
			}
			msg, err := d.startSvc(id, true)
			if err == nil {
				// 不再补 noteManualStart：会清掉 startSvc 刚记的
				// phase=started（防外杀复活标记）。
				d.resetBackoff(id)
				d.logStartMsg(id, msg)
			}
			return result(msg, err)
		case "stop":
			// 先记手动停抑制再停：stopSvc 等待期间条件翻转的
			// featureTick 不看 desired、看 phase，
			// 停完才记会留一个把刚停的服务又拉起的窗口。停失败
			// 时抑制保留也对：用户已表达停止意图，之后外杀不
			// 应被条件复活，直到条件翻转或手动启动。
			if _, found := d.svcByID(id); found {
				d.noteManualStop(id)
			}
			msg, err := d.stopSvc(id)
			return result(msg, err)
		default:
			// restart：停失败直接返回；启动失败时把 desired 恢复成
			// 调用前的值（服务仍在跑就该继续被守护，别永久失守）。
			// 停之前先快照重启预算与告警（A7-P2-8）：stopSvc 入口
			// 即 resetBackoff 清掉预算，启动失败时不恢复的话，一次
			// 失败的 restart 就让长期崩溃的服务白拿一套新的 8 次预算。
			d.mu.Lock()
			prevDesired := d.desired[id]
			var prevRst *restartInfo
			if ri := d.rst[id]; ri != nil {
				cp := *ri
				prevRst = &cp
			}
			prevAlert, hadAlert := d.alerts[id]
			d.mu.Unlock()
			m1, err := d.stopSvc(id)
			if err != nil {
				return result(m1, err)
			}
			d.noteManualStart(id)
			// restart 与 start 同款手动门（新鲜条件评估）：门未开
			// 进等待、门开自动启动，不吃 condPrev 旧缓存放行。
			if sv, found := d.svcByID(id); found {
				if reason := d.manualStartGate(sv); reason != "" && reason != manualAlreadyRunning {
					d.resetBackoff(id)
					return okMsg(m1 + "\n" + sv.Name + " " + reason + "，就绪后自动启动")
				}
			}
			m2, err := d.startSvc(id, true)
			if err != nil {
				if prevDesired {
					d.markDesired(id, true)
				}
				d.restoreStopSnapshot(id, prevRst, prevAlert, hadAlert)
			}
			if err == nil {
				d.resetBackoff(id)
				d.logStartMsg(id, m2)
			}
			return result(m1+"\n"+m2, err)
		}
	case "startall":
		return okMsg(d.startAll())
	case "stopall":
		return okMsg(d.stopAll())
	case "storage.set":
		return d.cmdSetStorage(r)
	case "logs.set":
		return d.cmdSetLogRoot(r)
	case "logs.service":
		return d.cmdSetServiceLogDir(r)
	case "svc.add":
		return d.cmdAddProgram(r)
	case "svc.del":
		return d.cmdDelService(d.arg(r, 0))
	case "svc.reorder":
		return d.cmdReorderServices(r)
	case "svc.hide", "svc.show":
		return d.cmdHide(d.arg(r, 0), r.Cmd == "svc.hide")
	case "auto":
		if d.arg(r, 1) != "on" && d.arg(r, 1) != "off" {
			return Response{Msg: "用法: auto <服务标识> on|off"}
		}
		return d.cmdAuto(d.arg(r, 0), d.arg(r, 1) == "on")
	case "task.add":
		return d.cmdAddTask(r)
	case "task.del":
		return d.cmdDelTask(d.arg(r, 0))
	case "task.on", "task.off":
		return d.cmdTaskEnable(d.arg(r, 0), r.Cmd == "task.on")
	case "task.run":
		return d.cmdRunTask(d.arg(r, 0))
	case "quit":
		if d.quit != nil {
			go func() {
				time.Sleep(300 * time.Millisecond)
				d.quit()
			}()
		}
		// quit 不保证任务完成：在途任务最多再等 10 秒，超时将被打断，
		// 下次启动标为“上次未完成”而不是失败。
		return okMsg("守护进程即将退出（受管的服务继续运行；在途任务最多再等 10 秒，超时将被打断）")
	case "svc.tune":
		return d.cmdTune(r)
	case "sched.check":
		return d.cmdCheckEvery(r)
	case "cond.check":
		return d.cmdCondCheckEvery(r)
	case "logs.cleanup":
		return d.cmdCleanupLogsNow(r)
	case "logs.cleanup.set":
		return d.cmdSetLogCleanup(r)
	case "config.import":
		return d.cmdConfigImport(r)
	case "config.export":
		return d.cmdConfigExport(r)
	case "legacy.import":
		err := d.mutate(func(c *Config) error {
			importLegacy(d.paths, c, d.lg)
			// 旧版配置同样绕过 svc.add/svc.tune 的校验：导入后按
			// loadConfig 同款钳制一遍，超限记日志按默认处理。
			d.clampConfigRanges(c)
			return nil
		})
		if err != nil {
			return result("", err)
		}
		d.mu.Lock()
		for _, task := range d.cfg.Tasks {
			if _, exists := d.tstate[task.ID]; !exists {
				if state, ok := legacyTaskState(d.paths, task.ID); ok {
					d.tstate[task.ID] = state
				}
			}
		}
		d.mu.Unlock()
		d.saveState()
		d.condKick()
		return okMsg("已按请求导入旧版配置（未自动启动服务）")
	case "reload":
		if err := d.reloadConfigFromDisk(); err != nil {
			return Response{Msg: err.Error()}
		}
		d.condKick()
		return okMsg("已重新读取配置")
	}
	cmd := r.Cmd
	if len([]rune(cmd)) > 64 {
		cmd = string([]rune(cmd)[:64]) + "…"
	}
	return Response{Msg: "未知命令: " + cmd}
}
