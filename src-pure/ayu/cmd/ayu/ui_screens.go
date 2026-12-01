package main

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"ayu/internal/spec"
)

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func portDefault(p int) string {
	if p <= 0 {
		return ""
	}
	return strconv.Itoa(p)
}

func (u *UI) askBool(label string, def bool) bool {
	hint := "y/N"
	if def {
		hint = "Y/n"
	}
	for {
		value := strings.ToLower(u.ask(label+" ["+hint+"]:", ""))
		switch value {
		case "":
			return def
		case "y", "yes", "是", "1":
			return true
		case "n", "no", "否", "0":
			return false
		}
		u.say("请输入 y 或 n", fmt.Errorf("invalid boolean"))
	}
}

func appURL(s SvcStatus) (string, error) {
	if s.URL != "" {
		return s.URL, nil
	}
	if s.Port <= 0 {
		return "", fmt.Errorf("此服务未设置网页端口")
	}
	return "http://127.0.0.1:" + strconv.Itoa(s.Port), nil
}

func (u *UI) servicesScreen() {
	for {
		if !u.refresh() {
			return
		}
		var list []SvcStatus
		for _, s := range u.rep.Services {
			if s.Hidden {
				continue
			}
			list = append(list, s)
		}
		u.header("服务列表")
		u.serviceRows(list, true)
		if len(list) == 0 {
			fmt.Printf("  %s没有服务%s\n", cDim, cReset)
		}
		fmt.Println()
		u.menuOne(menuItem{"a", "添加服务"})
		u.menuFooter()
		u.rule("─")
		in := strings.ToLower(u.prompt())
		switch in {
		case "", "0":
			return
		case "a":
			u.programForm(nil)
		default:
			n, err := strconv.Atoi(in)
			if err != nil || n < 1 || n > len(list) {
				u.invalid()
				continue
			}
			u.serviceDetail(list[n-1].ID)
		}
	}
}

func (u *UI) serviceLog(s SvcStatus) {
	fmt.Println()
	u.showTail(serviceReportedLogPath(u.rep, s), 25)
	u.pause()
}

func (u *UI) serviceDetail(id string) {
	for {
		if !u.refresh() {
			return
		}
		s, found := u.rep.service(id)
		if !found {
			return
		}
		u.header(s.Name)
		state := "未运行"
		color := cRed
		if s.Running {
			state = "运行中"
			color = cGreen + cBold
		}
		rows := []detailField{{"状态", state, color}, {"标识", s.ID, ""}}
		if s.Running {
			rows = append(rows, detailField{"PID", joinInts(s.PIDs), ""}, detailField{"运行时长", fmtDuration(time.Duration(s.Uptime) * time.Second), ""})
		}
		rows = append(rows, detailField{"程序", s.Exe, ""}, detailField{"启动参数", s.Args, ""}, detailField{"工作目录", s.Dir, ""}, detailField{"日志文件", serviceReportedLogPath(u.rep, s), ""})
		if s.Port > 0 {
			st := "未监听"
			if s.PortUp {
				st = "已监听"
			}
			rows = append(rows, detailField{"监听端口", fmt.Sprintf("%d %s", s.Port, st), ""})
		}
		auto := "关闭"
		if s.Auto {
			auto = "开启"
		}
		rows = append(rows, detailField{"开机自启", auto, ""})
		for _, line := range tuneLines(s) {
			rows = append(rows, detailField{"守护", line, ""})
		}
		if s.LastExit != "" && !s.Running {
			rows = append(rows, detailField{"上次退出", s.LastExit, ""})
		}
		u.fields(rows...)
		fmt.Println()
		u.menu(menuItem{"1", "启动"}, menuItem{"2", "停止"}, menuItem{"3", "重启"}, menuItem{"4", "查看日志"}, menuItem{"5", "自启开关"}, menuItem{"r", "崩溃重启开关"})
		if s.isUserService() {
			u.menuOne(menuItem{"6", "编辑服务"})
		}
		if s.URL != "" || s.Port > 0 {
			u.menuOne(menuItem{"7", "打开网页"})
		}
		label := "隐藏服务"
		if s.isUserService() {
			label = "删除服务"
		}
		u.menu(menuItem{"8", "守护设置"}, menuItem{"9", label})
		u.menuOne(menuItem{"l", "更换服务日志目录"})
		u.menuFooter()
		switch strings.ToLower(u.prompt()) {
		case "1":
			u.run("start", id)
		case "2":
			u.run("stop", id)
		case "3":
			u.run("restart", id)
		case "4":
			u.serviceLog(s)
		case "5":
			v := "on"
			if s.Auto {
				v = "off"
			}
			if msg, err := u.c.run("auto", id, v); err != nil {
				fmt.Println()
				u.say(msg, err)
				u.pause()
			}
		case "6":
			if s.isUserService() {
				u.programForm(&s)
			} else {
				u.invalid()
			}
		case "8":
			u.tuneForm(s)
		case "l":
			// 按服务的日志目录表单（G-P2-40）：以前这里名为“更换配置目录”，
			// 实际跳到全局屏、传进来的 id 根本没用。走现成的 logs.service。
			dir := u.ask("服务日志目录（绝对路径，- 恢复默认，0 返回）:", s.LogDir)
			if dir == "" || dir == "0" {
				continue
			}
			fmt.Println()
			msg, err := u.c.run("logs.service", id, dir)
			u.say(msg, err)
			u.pause()
		case "r":
			t := tuneOf(s)
			t.Restart = boolPtr(!s.Restart)
			if msg, err := u.c.runData("svc.tune", t, id); err != nil {
				fmt.Println()
				u.say(msg, err)
				u.pause()
			}
		case "7":
			if s.URL != "" || s.Port > 0 {
				fmt.Println()
				if target, err := appURL(s); err != nil {
					u.say("", err)
				} else if oerr := openURL(target); oerr != nil {
					u.say("打开失败: "+oerr.Error(), oerr)
				} else {
					u.say("已调起浏览器: "+target, nil)
				}
				u.pause()
			} else {
				u.invalid()
			}
		case "9":
			question := "确认从面板移除 " + s.Name + "？会先停止它，文件不删，主菜单按 r 可恢复"
			cmd := "svc.hide"
			if s.isUserService() {
				question = "确认删除 " + s.Name + " 的登记？会先停止它，程序文件不会被删"
				cmd = "svc.del"
			}
			if u.confirm(question) {
				fmt.Println()
				msg, err := u.c.run(cmd, id)
				u.say(msg, err)
				u.pause()
				if err == nil {
					return
				}
			}
		case "", "0":
			return
		default:
			u.invalid()
		}
	}
}

func (u *UI) run(cmd, id string) {
	fmt.Println()
	msg, err := u.c.run(cmd, id)
	u.say(msg, err)
	u.pause()
}

func (u *UI) programForm(ex *SvcStatus) {
	var cur SvcStatus
	title := "添加服务"
	if ex != nil {
		cur = *ex
		title = "编辑 " + ex.Name
	} else {
		cur.Restart = true
		cur.Log = true
	}
	u.header(title)
	u.coloredText("回车保留当前值，- 清空可选项；程序路径填 0 返回", cDim)
	fmt.Println()
	exe := u.ask("程序路径:", cur.Exe)
	if exe == "" || exe == "0" || exe == "-" {
		// 程序路径是必填项，"-" 在这里没有“清空”的意思：按返回处理，
		// 别把它当成路径 "-" 发给 svc.add（G-P2-36）。
		return
	}
	id := cur.ID
	if ex == nil {
		base := strings.TrimSuffix(filepath.Base(exe), filepath.Ext(exe))
		suggested := sanitizeID(base)
		if suggested == "" {
			suggested = "service"
		}
		for n := 2; ; n++ {
			if _, found := u.rep.service(suggested); !found {
				break
			}
			suggested = sanitizeID(base) + "-" + strconv.Itoa(n)
		}
		for {
			id = u.ask("标识（英文，0 返回）:", suggested)
			if id == "0" {
				return
			}
			if !validID(id) {
				u.say("标识使用小写字母、数字、- 或 _", fmt.Errorf("invalid id"))
				continue
			}
			if _, found := u.rep.service(id); found {
				u.say("标识已存在，请换一个", fmt.Errorf("duplicate id"))
				continue
			}
			break
		}
	}
	name := u.ask("显示名称:", firstNonEmpty(cur.Name, filepath.Base(exe)))
	args, err := splitArgs(u.askEditable("启动参数（- 清空）:", cur.Args))
	if err != nil {
		fmt.Println()
		u.say("参数格式不对: "+err.Error(), err)
		u.pause()
		return
	}
	// 工作目录走 askEditable："-" 回到默认（exe 所在目录），留空
	// 沿用当前值；不要再用 ask（"-" 会被当成字面目录发给 svc.add）。
	dir := u.askEditable("工作目录（- 默认 exe 所在目录）:", cur.Dir)
	if dir == "" {
		dir = filepath.Dir(exe)
	}
	port := 0
	if ps := u.askEditable("监听端口（可空，- 清空）:", portDefault(cur.Port)); ps != "" {
		n, perr := strconv.Atoi(ps)
		if perr != nil || n < 0 || n > 65535 {
			fmt.Println()
			u.say("端口只能是 0-65535 的数字", fmt.Errorf("bad port"))
			u.pause()
			return
		}
		port = n
	}
	restart := u.askBool("崩溃后自动重启", cur.Restart)
	logOn := u.askBool("保存运行日志", cur.Log)
	webURL := u.ask("网页地址(可空，填 - 清空):", cur.URL)
	if webURL == "-" {
		webURL = ""
	}
	s := Service{ID: id, Name: name, Exe: exe, Args: args, Dir: dir, Port: port, URL: webURL, Restart: restart, Log: logOn, Auto: cur.Auto}
	fmt.Println()
	msg, rerr := u.c.runData("svc.add", s)
	u.say(msg, rerr)
	if rerr == nil && ex != nil && ex.Running {
		u.coloredText("设置已保存，重启服务后生效", cDim)
	}
	if rerr == nil && ex == nil && u.confirm("现在启动？") {
		fmt.Println()
		m2, e2 := u.c.run("start", id)
		u.say(m2, e2)
	}
	u.pause()
}

func (u *UI) autostartScreen() {
	type row struct {
		id   string
		name string
		on   bool
	}
	for {
		if !u.refresh() {
			return
		}
		var rows []row
		for _, s := range u.rep.Services {
			if s.Hidden {
				continue
			}
			rows = append(rows, row{s.ID, s.Name, s.Auto})
		}
		u.header("开机自启设置")

		if len(rows) == 0 {
			fmt.Printf("  %s还没有服务，请先添加%s\n\n", cDim, cReset)
		}
		for i, r := range rows {
			state := cRed + "不自启" + cReset
			if r.on {
				state = cGreen + "自启" + cReset
			}
			u.text(fmt.Sprintf("%2d  %s  %s", i+1, padRight(fitText(r.name, min(20, contentWidth()-14)), min(20, contentWidth()-14)), stripTerminal(state)))
		}
		fmt.Println()
		u.coloredText("输入序号切换自启", cDim)
		u.menuOne(menuItem{"0", "返回"})
		u.rule("─")
		in := u.prompt()
		if in == "" || in == "0" {
			return
		}
		n, err := strconv.Atoi(in)
		if err != nil || n < 1 || n > len(rows) {
			u.invalid()
			continue
		}
		v := "on"
		if rows[n-1].on {
			v = "off"
		}
		if msg, rerr := u.c.run("auto", rows[n-1].id, v); rerr != nil {
			fmt.Println()
			u.say(msg, rerr)
			u.pause()
		}
	}
}

func (u *UI) restoreScreen() {
	var hidden []SvcStatus
	var names []string
	for _, s := range u.rep.Services {
		if s.Hidden {
			hidden = append(hidden, s)
			names = append(names, s.Name)
		}
	}
	if len(hidden) == 0 {
		u.header("恢复已移除的服务")
		fmt.Printf("  %s没有已移除的服务%s\n", cDim, cReset)
		u.pause()
		return
	}
	idx := u.pick("恢复已移除的服务", names, "")
	if idx < 0 {
		return
	}
	u.run("svc.show", hidden[idx].ID)
}

func lastText(t TaskStatus) string {
	if t.LastUnix == 0 {
		return "尚未执行"
	}
	prefix := t.LastDay + " " + t.LastHM + " "
	if t.Running {
		return prefix + "执行中"
	}
	switch t.LastRC {
	case 0:
		return prefix + "成功"
	case 124:
		return prefix + "超时"
	case -1:
		return prefix + "未完成"
	}
	return prefix + fmt.Sprintf("失败(rc=%d)", t.LastRC)
}

func (u *UI) tasksScreen() {
	for {
		if !u.refresh() {
			return
		}
		u.header("定时任务")
		u.taskRows(u.rep.Tasks)
		if len(u.rep.Tasks) == 0 {
			fmt.Printf("  %s还没有任务%s\n", cDim, cReset)
		}
		fmt.Println()
		u.menuOne(menuItem{"a", "添加任务"})
		u.menuOne(menuItem{"t", fmt.Sprintf("检查间隔（%d 秒）", u.rep.CheckSec)})
		u.menuFooter()
		in := strings.ToLower(u.prompt())
		switch in {
		case "", "0":
			return
		case "a":
			u.taskForm(nil)
		case "t":
			u.coloredText("仅用于任务兜底校对；进程守护独立检查", cDim)
			v := u.ask("后台检查间隔(秒，10-3600):", strconv.Itoa(u.rep.CheckSec))
			fmt.Println()
			msg, err := u.c.run("sched.check", v)
			u.say(msg, err)
			u.pause()
		default:
			n, err := strconv.Atoi(in)
			if err != nil || n < 1 || n > len(u.rep.Tasks) {
				u.invalid()
				continue
			}
			u.taskDetail(u.rep.Tasks[n-1].ID)
		}
	}
}

func (u *UI) taskDetail(id string) {
	for {
		if !u.refresh() {
			return
		}
		t, found := u.rep.task(id)
		if !found {
			return
		}
		u.header(t.Name)
		mark, color := taskIndicator(t)
		state := "已停用"
		if t.Enabled {
			state = "已启用"
		}
		u.fields(detailField{"状态", mark + " " + state, color}, detailField{"触发方式", t.Text, ""}, detailField{"命令", t.Cmd, ""}, detailField{"工作目录", t.Dir, ""}, detailField{"上次执行", lastText(t), taskResultColor(t)}, detailField{"日志文件", taskReportedLogPath(u.rep, t), ""})
		fmt.Println()
		toggle := "启用任务"
		if t.Enabled {
			toggle = "停用任务"
		}
		u.menu(menuItem{"1", "立即执行"}, menuItem{"2", toggle}, menuItem{"3", "查看日志"}, menuItem{"4", "编辑任务"})
		u.menuOne(menuItem{"5", "删除任务"})
		u.menuFooter()
		switch strings.ToLower(u.prompt()) {
		case "1":
			// task.run 是异步立即返回：别写“执行中…”，用户会以为界面
			// 在等执行结果（G-P2-38）。
			fmt.Printf("\n  %s已开始执行，结果见任务状态/日志%s\n\n", cDim, cReset)
			msg, err := u.c.run("task.run", id)
			u.say(msg, err)
			u.pause()
		case "2":
			cmd := "task.on"
			if t.Enabled {
				cmd = "task.off"
			}
			if msg, err := u.c.run(cmd, id); err != nil {
				fmt.Println()
				u.say(msg, err)
				u.pause()
			}
		case "3":
			fmt.Println()
			u.showTail(taskReportedLogPath(u.rep, t), 30)
			u.pause()
		case "4":
			u.taskForm(&t)
		case "5":
			if u.confirm("确认删除任务 " + t.Name + "？") {
				fmt.Println()
				msg, err := u.c.run("task.del", id)
				u.say(msg, err)
				u.pause()
				if err == nil {
					return
				}
			}
		case "", "0":
			return
		default:
			u.invalid()
		}
	}
}

func (u *UI) taskForm(ex *TaskStatus) {
	cur := TaskStatus{TimeoutSec: 1800, Enabled: true}
	title := "添加定时任务"
	if ex != nil {
		cur = *ex
		title = "编辑 " + ex.Name
	}
	u.header(title)
	name := u.ask("任务名称（0 返回）:", cur.Name)
	if name == "" || name == "0" {
		return
	}
	trigger := cur.Trigger
	for {
		fmt.Printf("\n  %s触发方式%s\n", cDim, cReset)
		u.menu(menuItem{"1", "每天固定时间"}, menuItem{"2", "每周指定日期"}, menuItem{"3", "每月固定日期"}, menuItem{"4", "固定间隔"})
		u.menuOne(menuItem{"5", "开机延迟执行"})
		if cur.Text != "" {
			u.fields(detailField{"当前", cur.Text, ""})
		}
		switch u.ask("选择:", "") {
		case "1":
			trigger = "daily@" + u.ask("时间(HH:MM):", "08:30")
		case "2":
			wd := u.ask("星期(1=周一…7=周日，逗号分隔):", "1,2,3,4,5")
			trigger = "week@" + wd + "@" + u.ask("时间(HH:MM):", "08:30")
		case "3":
			dm := u.ask("每月几号(1-31):", "1")
			trigger = "month@" + dm + "@" + u.ask("时间(HH:MM):", "08:30")
		case "4":
			trigger = "every@" + u.ask("间隔(如 30m、6h、1d):", "6h")
		case "5":
			trigger = "boot@" + u.ask("开机后延迟(如 3m):", "3m")
		default:
			if trigger == "" {
				fmt.Println()
				u.say("没有选择触发方式", fmt.Errorf("no trigger"))
				u.pause()
				return
			}
		}
		// 触发输入里的空格（星期 "1, 2"、间隔 "6h "）守护进程不认：
		// 先去掉再预跑一次 spec.Parse，错了当场提示、留在表单里重选，
		// 不让整张表白填（G-P2-33）。
		trigger = strings.ReplaceAll(strings.TrimSpace(trigger), " ", "")
		if _, err := spec.Parse(trigger); err != nil {
			fmt.Println()
			u.say("触发方式不对: "+err.Error(), err)
			u.pause()
			trigger = cur.Trigger
			continue
		}
		break
	}
	u.coloredText("填写命令或脚本路径", cDim)
	// 命令是必填项：空命令提交了也是白填——守护进程会拒掉，
	// 前面填的触发方式全作废；这里循环重问，0 才返回。
	var cmd string
	for {
		cmd = u.ask("命令/脚本（0 返回）:", cur.Cmd)
		if cmd == "0" {
			return
		}
		if strings.TrimSpace(cmd) != "" {
			break
		}
		fmt.Println()
		u.say("命令不能为空，请填写命令或脚本路径", fmt.Errorf("empty cmd"))
		u.pause()
	}
	// 用与执行侧同一解析取首词：带空格的引号路径（"/sdcard/my dir/x.py"）
	// 用 Fields 切会断在半路，工作目录推不出来（G-P2-35）。
	first, _, _ := taskFirstWord(cmd)
	dir := cur.Dir
	if dir == "" && filepath.IsAbs(first) {
		dir = filepath.Dir(first)
	}
	dir = u.askEditable("工作目录(留空使用用户目录，- 默认):", dir)
	timeout := u.askInt("超时秒数(0=不限):", cur.TimeoutSec, 0, 86400)
	id := cur.ID
	if ex == nil {
		// 照抄 programForm 的做法：validID 校验 + 查重，重复时提示
		//（不静默覆盖已有任务；G-P1-12）。建议 ID 默认由脚本名派生，
		// 两个任务用同一个脚本添加时极易撞车，查重时自动加后缀。
		stem := sanitizeID(strings.TrimSuffix(filepath.Base(first), filepath.Ext(first)))
		if stem == "" {
			stem = "task"
		}
		suggested := stem
		for n := 2; ; n++ {
			if _, found := u.rep.task(suggested); !found {
				break
			}
			suggested = stem + "-" + strconv.Itoa(n)
		}
		for {
			id = u.ask("标识（英文，0 返回）:", suggested)
			if id == "0" {
				return
			}
			if !validID(id) {
				u.say("标识使用小写字母、数字、- 或 _", fmt.Errorf("invalid id"))
				continue
			}
			if _, found := u.rep.task(id); found {
				u.say("标识已存在，请换一个", fmt.Errorf("duplicate id"))
				continue
			}
			break
		}
	}
	t := Task{ID: id, Name: name, Trigger: trigger, Cmd: cmd, Dir: dir, TimeoutSec: timeout, Enabled: cur.Enabled}
	fmt.Println()
	msg, err := u.c.runData("task.add", t)
	u.say(msg, err)
	u.pause()
}

func tuneOf(s SvcStatus) Tune {
	return Tune{
		Restart: boolPtr(s.Restart), MaxRestarts: intPtr(s.MaxRestarts), BackoffMaxSec: intPtr(s.BackoffMaxSec), StableSec: intPtr(s.StableSec),
		StopTimeoutSec: intPtr(s.StopTimeoutSec), StopSignal: strPtr(s.StopSignal), StartDelaySec: intPtr(s.StartDelaySec), Env: &s.Env,
	}
}

func boolPtr(v bool) *bool    { return &v }
func intPtr(v int) *int       { return &v }
func strPtr(v string) *string { return &v }

func orDefault(n, def int) int {
	if n <= 0 {
		return def
	}
	return n
}

func tuneLines(s SvcStatus) []string {
	restart := "关闭"
	if s.Restart {
		restart = "开启"
	}
	max := strconv.Itoa(orDefault(s.MaxRestarts, defaultMaxRestarts))
	if s.MaxRestarts < 0 {
		max = "不限"
	}
	sig := firstNonEmpty(s.StopSignal, "TERM")
	return []string{"崩溃重启 " + restart + " · 最大次数 " + max, fmt.Sprintf("退避 %d 秒 · 稳定判定 %d 秒", orDefault(s.BackoffMaxSec, 60), orDefault(s.StableSec, 30)), fmt.Sprintf("停止等待 %d 秒 · 信号 %s", orDefault(s.StopTimeoutSec, 5), sig), fmt.Sprintf("自启延迟 %d 秒 · 环境变量 %d 项", s.StartDelaySec, len(s.Env))}
}

// askInt 循环重问直到拿到合法整数（回车取默认值）：以前失败
// 就 return，整张表单白填；现在只在表单里原地重问。
func (u *UI) askInt(label string, def, lo, hi int) int {
	for {
		n, err := strconv.Atoi(u.ask(label, strconv.Itoa(def)))
		if err == nil && n >= lo && n <= hi {
			return n
		}
		fmt.Println()
		u.say(fmt.Sprintf("%s 只能是 %d 到 %d 的整数", label, lo, hi), fmt.Errorf("range"))
		u.pause()
	}
}

func guardStatus(s SvcStatus) string {
	if !s.Restart {
		return "已关闭"
	}
	if s.GaveUp {
		return "已达重启上限"
	}
	if s.Restarting {
		return "正在重启"
	}
	if s.NextRetry > 0 {
		left := s.NextRetry - time.Now().Unix()
		if left < 0 {
			left = 0
		}
		return fmt.Sprintf("等待重试（%d 秒）", left)
	}
	if s.Running {
		return "监控中"
	}
	if s.Desired {
		return "等待恢复"
	}
	return "待启动（手动停止不拉起）"
}

func (u *UI) tuneForm(s SvcStatus) {
	for {
		if !u.refresh() {
			return
		}
		current, found := u.rep.service(s.ID)
		if !found {
			return
		}
		s = current
		u.header("守护设置 · " + s.Name)
		max := strconv.Itoa(orDefault(s.MaxRestarts, defaultMaxRestarts))
		if s.MaxRestarts < 0 {
			max = "不限"
		}
		u.fields(detailField{"守护状态", guardStatus(s), ""}, detailField{"检测方式", s.GuardMode, ""}, detailField{"已重试", fmt.Sprint(s.Restarts), ""}, detailField{"最大次数", max, ""}, detailField{"退避上限", fmt.Sprintf("%d 秒", orDefault(s.BackoffMaxSec, 60)), ""}, detailField{"稳定判定", fmt.Sprintf("%d 秒", orDefault(s.StableSec, 30)), ""}, detailField{"停止等待", fmt.Sprintf("%d 秒", orDefault(s.StopTimeoutSec, 5)), ""}, detailField{"停止信号", firstNonEmpty(s.StopSignal, "TERM"), ""}, detailField{"自启延迟", fmt.Sprintf("%d 秒", s.StartDelaySec), ""}, detailField{"环境变量", fmt.Sprintf("%d 项", len(s.Env)), ""})
		fmt.Println()
		toggle := "开启自动重启"
		if s.Restart {
			toggle = "关闭自动重启"
		}
		u.menuOne(menuItem{"1", toggle})
		u.menuOne(menuItem{"2", "修改重启策略"})
		u.menuOne(menuItem{"3", "修改停止策略"})
		u.menuOne(menuItem{"4", "修改自启延迟"})
		u.menuOne(menuItem{"5", "修改环境变量"})
		u.menuOne(menuItem{"6", "清零计数并立即重启"})
		u.menuFooter()
		t := tuneOf(s)
		switch strings.ToLower(u.prompt()) {
		case "", "0":
			return
		case "1":
			t.Restart = boolPtr(!s.Restart)
		case "2":
			t.MaxRestarts = intPtr(u.askInt("最大连续重启次数（-1 不限，0 默认8）:", s.MaxRestarts, -1, 1000))
			t.BackoffMaxSec = intPtr(u.askInt("退避上限秒数（0 默认60）:", s.BackoffMaxSec, 0, 3600))
			t.StableSec = intPtr(u.askInt("稳定判定秒数（0 默认30）:", s.StableSec, 0, 3600))
		case "3":
			t.StopTimeoutSec = intPtr(u.askInt("停止等待秒数（0 默认5）:", s.StopTimeoutSec, 0, 300))
			t.StopSignal = strPtr(strings.ToUpper(u.ask("停止信号（TERM/INT/HUP/QUIT）:", firstNonEmpty(s.StopSignal, "TERM"))))
		case "4":
			t.StartDelaySec = intPtr(u.askInt("自启延迟秒数:", s.StartDelaySec, 0, 600))
		case "5":
			raw := u.askEditable("环境变量（KEY=VALUE，空格分隔，- 清空）:", quoteArgs(s.Env))
			env, err := splitArgs(raw)
			if err != nil {
				u.say("环境变量格式错误", err)
				u.pause()
				continue
			}
			t.Env = &env
		case "6":
			if u.confirm("确认重启 " + s.Name + "？") {
				u.run("restart", s.ID)
			}
			continue
		default:
			u.invalid()
			continue
		}
		msg, err := u.c.runData("svc.tune", t, s.ID)
		if err != nil {
			u.say(msg, err)
			u.pause()
		}
	}
}
