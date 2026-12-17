package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

func hasControlRune(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f })
}

// checkStringList 限条数与单条长度。
func checkStringList(label string, list []string, maxItems, maxLen int) error {
	if len(list) > maxItems {
		return fmt.Errorf("%s条数太多（不超过 %d 条）", label, maxItems)
	}
	for _, s := range list {
		if len([]rune(s)) > maxLen {
			return fmt.Errorf("%s单条太长（不超过 %d 个字符）", label, maxLen)
		}
	}
	return nil
}

func validTune(t Tune) error {
	// 只校验非 nil 字段：nil 是“没给”，不是 0。
	if t.MaxRestarts != nil && (*t.MaxRestarts < -1 || *t.MaxRestarts > 1000) {
		return errors.New("最大重启次数只能是 -1（不限）或 0-1000（0 表示默认 8 次）")
	}
	if t.BackoffMaxSec != nil && (*t.BackoffMaxSec < 0 || *t.BackoffMaxSec > 3600) {
		return errors.New("退避上限只能是 0-3600 秒（0 表示默认 60 秒）")
	}
	if t.StableSec != nil && (*t.StableSec < 0 || *t.StableSec > 3600) {
		return errors.New("稳定判定只能是 0-3600 秒（0 表示默认 30 秒）")
	}
	if t.StopTimeoutSec != nil && (*t.StopTimeoutSec < 0 || *t.StopTimeoutSec > 300) {
		return errors.New("停止等待只能是 0-300 秒（0 表示默认 5 秒）")
	}
	if t.StartDelaySec != nil && (*t.StartDelaySec < 0 || *t.StartDelaySec > 600) {
		return errors.New("开机延迟只能是 0-600 秒")
	}
	if t.StopSignal != nil {
		switch strings.ToUpper(*t.StopSignal) {
		case "", "TERM", "INT", "HUP", "QUIT":
		default:
			return errors.New("停止信号只能是 TERM、INT、HUP、QUIT")
		}
	}
	if t.Env != nil {
		for _, e := range *t.Env {
			if err := checkEnvEntry(e); err != nil {
				return err
			}
		}
	}
	return nil
}

// checkEnvEntry 是环境变量 KEY=VALUE 的同一段校验，svc.add 与
// svc.tune 共用：没 "="、键为空、键里带空白都拒绝。
func checkEnvEntry(e string) error {
	k, _, ok := strings.Cut(e, "=")
	if !ok || k == "" || strings.ContainsAny(k, " \t") {
		return fmt.Errorf("环境变量要写成 KEY=VALUE: %q", e)
	}
	return nil
}

func (d *Daemon) cmdTune(r Request) Response {
	id := d.arg(r, 0)
	var t Tune
	if err := json.Unmarshal(r.Data, &t); err != nil {
		return Response{Msg: "参数格式错误"}
	}
	if err := validTune(t); err != nil {
		return Response{Msg: err.Error()}
	}
	found := false
	previous, existed := d.svcByID(id)
	if !existed {
		return Response{Msg: "没有这个服务: " + id}
	}
	err := d.mutate(func(c *Config) error {
		s := c.service(id)
		if s == nil {
			return nil
		}
		found = true
		// 只应用非 nil 字段：缺字段的 JSON 不再把其余项重置为默认。
		if t.Restart != nil {
			s.Restart = *t.Restart
		}
		if t.MaxRestarts != nil {
			s.MaxRestarts = *t.MaxRestarts
		}
		if t.BackoffMaxSec != nil {
			s.BackoffMaxSec = *t.BackoffMaxSec
		}
		if t.StableSec != nil {
			s.StableSec = *t.StableSec
		}
		if t.StopTimeoutSec != nil {
			s.StopTimeoutSec = *t.StopTimeoutSec
		}
		if t.StopSignal != nil {
			s.StopSignal = strings.ToUpper(*t.StopSignal)
		}
		if t.StartDelaySec != nil {
			s.StartDelaySec = *t.StartDelaySec
		}
		if t.Env != nil {
			s.Env = *t.Env
		}
		return nil
	})
	if err != nil {
		return Response{Msg: err.Error()}
	}
	if !found {
		return Response{Msg: "没有这个服务: " + id}
	}
	// Enabling the guard on an already running service also repairs stale run
	// intent without implicitly starting a manually stopped service.
	runningNow := false
	if current, ok := d.svcByID(id); ok {
		runningNow = len(d.pidsOf(current)) > 0
	}
	// 没给 Restart 时按旧值算：局部更新不应改变守护开关的语义。
	effectiveRestart := previous.Restart
	if t.Restart != nil {
		effectiveRestart = *t.Restart
	}
	// 只改 desired/rst 的这几行持 opMu：mutate（fsync 写盘）与 pidsOf
	//（app 全机扫描）不再堵住 start/stop。
	d.opMu.Lock()
	d.mu.Lock()
	if effectiveRestart && runningNow {
		d.desired[id] = true
	}
	if !effectiveRestart || !previous.Restart {
		delete(d.rst, id)
		if !effectiveRestart {
			delete(d.alerts, id)
		}
	} else if ri := d.rst[id]; ri != nil {
		current := d.cfg.service(id)
		if ri.GaveUp && ri.Count < current.maxRestarts() {
			ri.GaveUp = false
			ri.Pending = true
			ri.NextTry = time.Now()
			delete(d.alerts, id)
		}
		if limit := time.Now().Add(current.backoffMax()); ri.NextTry.After(limit) {
			ri.NextTry = limit
		}
	}
	d.supReq = true
	d.mu.Unlock()
	d.opMu.Unlock()
	d.saveState()
	d.kick()
	return okMsg("守护设置已保存并生效；环境变量在服务下次启动时生效")
}

func (d *Daemon) cmdCheckEvery(r Request) Response {
	arg := d.arg(r, 0)
	if arg == "" {
		return okMsg(fmt.Sprintf("后台检查间隔 %d 秒", int(d.checkInterval().Seconds())))
	}
	n, err := strconv.Atoi(arg)
	if err != nil || n < 10 || n > 3600 {
		return Response{Msg: "后台检查间隔只能是 10-3600 秒"}
	}
	merr := d.mutate(func(c *Config) error {
		c.CheckSec = n
		return nil
	})
	d.kick()
	return result(fmt.Sprintf("后台检查间隔已设为 %d 秒（任务仍然是到点就执行，这只是兜底校对的最长间隔）", n), merr)
}

// cmdCondCheckEvery 旧条件检查间隔命令（兼容保留）：1.0.201
// 事件驱动后条件评估由环境事件触发、固定兜底节奏，不再可调；
// 旧客户端发来只回说明，不写配置。
func (d *Daemon) cmdCondCheckEvery(r Request) Response {
	return okMsg("条件评估已改事件触发，不再设置检查间隔")
}
