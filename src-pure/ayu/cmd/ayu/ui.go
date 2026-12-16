package main

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

const (
	cReset  = "\x1b[0m"
	cBold   = "\x1b[1m"
	cRed    = "\x1b[31m"
	cGreen  = "\x1b[32m"
	cYellow = "\x1b[33m"
	cCyan   = "\x1b[36m"
	cDim    = "\x1b[38;5;251m"
)

type UI struct {
	c   *Client
	p   Paths
	in  *bufio.Reader
	rep Report
}

func runTUI(c *Client, p Paths) {
	u := &UI{c: c, p: p, in: bufio.NewReader(os.Stdin)}
	u.mainLoop()
}

func (u *UI) readLine() string {
	s, err := u.in.ReadString('\n')
	if err != nil && s == "" {
		fmt.Println()
		os.Exit(0)
	}
	return strings.TrimSpace(s)
}

func (u *UI) prompt() string {
	fmt.Printf("  %s»%s ", cCyan, cReset)
	return u.readLine()
}

func (u *UI) ask(label, def string) string {
	u.text(label)
	if def != "" {
		u.fields(detailField{"当前", def, ""})
	}
	fmt.Print("  > ")
	s := u.readLine()
	if s == "" {
		return def
	}
	return s
}

func (u *UI) confirm(msg string) bool {
	fmt.Println()
	u.coloredText(msg, cYellow)
	fmt.Printf("  确认 [y/N] > ")
	s := strings.ToLower(u.readLine())
	return s == "y" || s == "yes" || s == "是"
}

func (u *UI) pause() {
	fmt.Printf("\n  %s按回车返回…%s ", cDim, cReset)
	u.readLine()
}

func (u *UI) clear() {
	fmt.Print("\x1b[H\x1b[2J\x1b[3J")
}

func (u *UI) rule(ch string) {
	fmt.Printf("  %s%s%s\n", cCyan, strings.Repeat(ch, termWidth()-4), cReset)
}

func (u *UI) header(title string) {
	u.clear()
	fmt.Println()
	u.rule("═")
	title = fitText(title, contentWidth())
	pad := (termWidth() - dispWidth(title)) / 2
	if pad < 2 {
		pad = 2
	}
	fmt.Printf("%s%s%s%s%s\n", strings.Repeat(" ", pad), cCyan, cBold, title, cReset)
	u.rule("═")
	fmt.Println()
}

func (u *UI) say(msg string, err error) {
	color := cGreen
	if err != nil {
		color = cRed
	}
	text := strings.TrimRight(msg, "\n")
	if text == "" && err != nil {
		text = err.Error()
	}
	u.coloredText(text, color)
}

func (u *UI) invalid() {
	fmt.Printf("\n  %s无效选项%s\n", cRed, cReset)
	time.Sleep(400 * time.Millisecond)
}

func (u *UI) refresh() bool {
	rep, err := u.c.report()
	if err != nil {
		fmt.Printf("\n  %s无法获取状态: %v%s\n", cRed, err, cReset)
		return false
	}
	u.rep = rep
	return true
}

func stateText(running bool) string {
	if running {
		return cGreen + cBold + "运行中" + cReset
	}
	return cRed + cBold + "未运行" + cReset
}

func joinInts(v []int) string {
	parts := make([]string, 0, len(v))
	for _, n := range v {
		parts = append(parts, strconv.Itoa(n))
	}
	return strings.Join(parts, ",")
}

func cell(key, text string, w int) string {
	return cCyan + key + cReset + "  " + padRight(text, w)
}

func (u *UI) hiddenCount() int {
	n := 0
	for _, s := range u.rep.Services {
		if s.Hidden {
			n++
		}
	}
	return n
}

func (u *UI) drawMain() {
	rep := u.rep
	u.header("Ayu面板")
	u.fields(detailField{"配置文件", reportConfigPath(rep, u.p), ""})
	fmt.Println()
	list := visibleServices(rep)
	var active []SvcStatus
	for _, s := range list {
		if s.Running {
			active = append(active, s)
		}
	}
	if len(active) > 0 {
		u.serviceRows(active, false)
	} else {
		u.coloredText("暂无运行中的服务", cDim)
	}
	fmt.Println()
	u.coloredText(fmt.Sprintf("服务 %d  ·  运行 %d  ·  任务 %d", len(list), len(active), len(rep.Tasks)), cDim)
	fmt.Println()
	u.menu(menuItem{"1", "添加服务"}, menuItem{"2", "服务列表"}, menuItem{"3", "全部状态"}, menuItem{"4", "自启设置"}, menuItem{"5", "全部启动"}, menuItem{"6", "全部停止"})
	u.menu(menuItem{"7", "定时任务"}, menuItem{"8", "更换配置目录"})
	if u.hiddenCount() > 0 {
		u.menuOne(menuItem{"r", "恢复隐藏服务"})
	}
	u.menuOne(menuItem{"k", "关闭守护进程（服务保持运行）"})
	fmt.Println()
	u.menuOne(menuItem{"0", "退出"})
	u.rule("─")
}

// isUserService reports whether the entry is managed through the generic
// add/edit form (a directly executed binary or an interpreted script).
func (s SvcStatus) isUserService() bool { return s.Kind == "program" || s.Kind == "script" }

func (u *UI) mainLoop() {
	for {
		if !u.refresh() {
			return
		}
		u.drawMain()
		switch strings.ToLower(u.prompt()) {
		case "1", "h":
			u.programForm(nil)
		case "2", "c":
			u.servicesScreen()
		case "3":
			u.statusScreen()
		case "4", "e":
			u.autostartScreen()
		case "5", "f":
			u.simpleCmd("startall")
		case "6", "g":
			if u.confirm("确认停止全部服务？代理等服务将全部断开") {
				u.simpleCmd("stopall")
			}
		case "7", "i":
			u.tasksScreen()
		case "8", "9", "l":
			u.logSettingsScreen()
		case "r":
			u.restoreScreen()
		case "k":
			if u.confirm("确认关闭守护进程？服务保持运行，自动重启和定时任务将暂停") {
				msg, err := u.c.run("quit")
				u.say(msg, err)
				if err == nil {
					return
				}
				u.pause()
			}
		case "0":
			u.clear()
			return
		case "":
		default:
			u.invalid()
		}
	}
}

func (u *UI) simpleCmd(cmd string, args ...string) {
	fmt.Println()
	msg, err := u.c.run(cmd, args...)
	u.say(msg, err)
	u.pause()
}

func (u *UI) statusScreen() {
	if !u.refresh() {
		return
	}
	u.header("全部状态")
	u.serviceRows(visibleServices(u.rep), false)
	for _, s := range visibleServices(u.rep) {
		if s.LastExit != "" && !s.Running {
			u.fields(detailField{s.Name + " 上次退出", s.LastExit, ""})
		}
	}
	u.pause()
}

func (u *UI) pick(title string, items []string, cur string) int {
	const size = 15
	page := 0
	for {
		u.header(title)
		start := page * size
		end := min(start+size, len(items))
		for i := start; i < end; i++ {
			mark := "  "
			if items[i] == cur {
				mark = cGreen + "●" + cReset + " "
			}
			u.text(fmt.Sprintf("%3d  %s%s", i+1, mark, items[i]))
		}
		pages := (len(items) + size - 1) / size
		if pages < 1 {
			pages = 1
		}
		fmt.Printf("\n  %s共 %d 项，第 %d/%d 页%s\n", cDim, len(items), page+1, pages, cReset)
		if pages > 1 {
			fmt.Printf("  %sn%s 下一页   %sp%s 上一页\n", cCyan, cReset, cCyan, cReset)
		}
		fmt.Printf("  %s0%s  返回\n", cRed, cReset)
		u.rule("─")
		s := strings.ToLower(u.prompt())
		switch s {
		case "", "0":
			return -1
		case "n":
			if end < len(items) {
				page++
			}
		case "p":
			if page > 0 {
				page--
			}
		default:
			if n, err := strconv.Atoi(s); err == nil && n >= 1 && n <= len(items) {
				return n - 1
			}
		}
	}
}

func tailFile(path string, lines int) []string {
	// 只读尾部：大日志不全量读进内存（readLogTail 按 seek 读）。
	b, err := readLogTail(path, 64*1024)
	if err != nil || len(b) == 0 {
		return nil
	}
	if len(b) > 64*1024 {
		b = b[len(b)-64*1024:]
	}
	all := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	if len(all) > lines {
		all = all[len(all)-lines:]
	}
	return all
}

func (u *UI) showTail(path string, lines int) {
	u.coloredText(path, cCyan)
	out := tailFile(path, lines)
	if len(out) == 0 {
		fmt.Printf("  %s暂无日志%s\n", cDim, cReset)
		return
	}
	for _, l := range out {
		u.text(l)
	}
}

func openURL(target string) error {
	if bin, err := exec.LookPath("xdg-open"); err == nil {
		out, err := exec.Command(bin, target).CombinedOutput()
		if err != nil {
			return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
		}
		return nil
	}
	bin := "/system/bin/am"
	if _, err := os.Stat(bin); err != nil {
		bin = "am"
	}
	out, err := exec.Command(bin, "start", "-a", "android.intent.action.VIEW", "-d", target).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func sanitizeID(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteRune('-')
		}
	}
	return strings.Trim(b.String(), "-")
}
