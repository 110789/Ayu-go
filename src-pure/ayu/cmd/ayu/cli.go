package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func usage() {
	fmt.Print(`Ayu-go ` + version + ` —— 通用服务与定时任务管理器

所有服务由使用者自行添加；没有预置核心、节点或控制接口。
用法:
  Ayu-go                              首次询问配置与日志目录，无预设目录
  Ayu-go --dir /自己选择的目录         指定共同目录后打开终端界面
  Ayu-go --dir /自己选择的目录 <命令>  对该目录对应的管理实例执行命令
  Ayu-go daemon | up | quit           运行 / 拉起 / 关闭守护进程
  Ayu-go ipc <单行 JSON>             以当前身份向守护进程转发一次 IPC（供 App 的 root 桥用，不拉起守护进程）
  Ayu-go status                       查看所有服务状态
  Ayu-go start|stop|restart <标识>    管理指定服务（必须填写标识）
  Ayu-go startall | stopall           按添加顺序启动 / 反序停止
  Ayu-go auto <标识> on|off          设置服务自启
  Ayu-go svc add -id X -exe /绝对路径 [-name N] [-args "..."] [-dir D]
                [-port P] [-url U] [-auto] [-restart=false] [-log=false]
                [-start-cmd "..."] [-stop-cmd "..."]
  Ayu-go svc del|hide|show <标识>     删除登记 / 隐藏 / 恢复
  Ayu-go svc tune <标识> [-restart=false] [-max N] [-backoff-max S] [-stable S]
                [-stop-timeout S] [-stop-signal TERM|INT|HUP|QUIT]
                [-start-delay S] [-env KEY=VALUE ...]
  Ayu-go task list
  Ayu-go task add -id X -when daily@08:30 -cmd "..." [-name N] [-dir D] [-timeout 1800]
  Ayu-go task on|off|del|run <标识>
  Ayu-go task interval [秒]           查看 / 设置后台检查间隔
  Ayu-go storage                      查看配置和日志文件路径
  Ayu-go storage set <目录|->          将配置和日志一起存放到指定目录
  Ayu-go logs                         查看日志路径（兼容命令）
  Ayu-go config-reload                重新读取使用者配置
  Ayu-go import-legacy                手动导入自己已有的旧配置
  Ayu-go install                      安装到 PREFIX/bin 或 ~/.local/bin
  Ayu-go version

触发写法: daily@08:30 | week@1,3,5@09:00 | month@1@09:00 | every@6h | boot@3m
`)
}

func show(msg string, err error) int {
	if err != nil {
		if msg == "" {
			msg = err.Error()
		}
		fmt.Fprintln(os.Stderr, msg)
		return 1
	}
	if msg != "" {
		fmt.Println(msg)
	}
	return 0
}

func runCLI(p Paths, args []string) int {
	if len(args) == 0 {
		if err := ensureDaemon(p); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		runTUI(&Client{sock: p.Sock()}, p)
		return 0
	}
	cmd, rest := args[0], args[1:]
	if cmd == "daemon" {
		if err := runDaemon(p); err != nil {
			fmt.Fprintln(os.Stderr, "守护进程:", err)
			return 1
		}
		return 0
	}
	if cmd == "install" {
		return cmdInstall()
	}
	if cmd == "ipc" {
		// 内部桥命令：App 本身不是 root，连不上 root 守护进程
		// （守护进程只接受同 UID 的连接，见 proc_linux.go peerAllowed），
		// 所以 App 用 su 以 root 身份跑这个命令，由它代发一次 IPC。
		// 不拉起守护进程、不走 ensureDaemon；任何失败都以单行 JSON
		// 印到 stdout 并返回 0，让调用方能读到真实原因。
		return runIpcBridge(&Client{sock: p.Sock()}, rest)
	}
	if cmd == "quit" {
		qc := &Client{sock: p.Sock()}
		if _, err := qc.run("ping"); err != nil {
			// G-P2-7：ping 被拒（root 守护进程 + 非 root CLI）与
			// “没在运行”是两回事，别误报；与 main.go ensureDaemon
			// 同款提示（A7-P2-10）。
			if strings.Contains(err.Error(), peerRefusedMsg) {
				fmt.Printf("守护进程拒绝连接：它只允许所属用户连接（当前 UID %d）；请用 root 运行，或设置 AYU_AUTO_ELEVATE=1 让命令自动提权\n", os.Geteuid())
				return 0
			}
			fmt.Println("守护进程没在运行")
			return 0
		}
		return show(qc.run("quit"))
	}
	if err := ensureDaemon(p); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if cmd == "up" {
		fmt.Println("守护进程在运行")
		return 0
	}
	return runCommand(&Client{sock: p.Sock()}, cmd, rest)
}

func runCommand(c *Client, cmd string, rest []string) int {
	switch cmd {
	case "status":
		return cmdStatus(c)
	case "start", "stop", "restart":
		if len(rest) != 1 || strings.TrimSpace(rest[0]) == "" {
			fmt.Fprintln(os.Stderr, "用法: Ayu-go", cmd, "<服务标识>")
			return 2
		}
		return show(c.run(cmd, rest[0]))
	case "startall", "stopall":
		return show(c.run(cmd))
	case "config-reload":
		return show(c.run("reload"))
	case "import-legacy":
		return show(c.run("legacy.import"))
	case "auto":
		if len(rest) < 2 || (rest[1] != "on" && rest[1] != "off") {
			fmt.Fprintln(os.Stderr, "用法: Ayu-go auto <标识> on|off")
			return 2
		}
		return show(c.run("auto", rest[0], rest[1]))
	case "storage":
		return cmdStorage(c, rest)
	case "logs":
		return cmdLogs(c, rest)
	case "svc":
		return cmdSvc(c, rest)
	case "task":
		return cmdTask(c, rest)
	}
	fmt.Fprintln(os.Stderr, "不认识的命令:", cmd)
	usage()
	return 2
}

func cmdStatus(c *Client) int {
	rep, err := c.report()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	for _, s := range rep.Services {
		if s.Hidden {
			continue
		}
		state := "未运行"
		if s.Running {
			state = fmt.Sprintf("运行中 PID %s 时长 %s", joinInts(s.PIDs), fmtDuration(time.Duration(s.Uptime)*time.Second))
		}
		line := fmt.Sprintf("  %-14s %s", s.Name, state)
		if s.Port > 0 {
			line += fmt.Sprintf("  端口 %d", s.Port)
		}
		if s.Restarts > 0 {
			line += fmt.Sprintf("  崩溃重启 %d 次", s.Restarts)
		}
		fmt.Println(line)
	}
	for _, t := range rep.Tasks {
		on := "启用"
		if !t.Enabled {
			on = "停用"
		}
		fmt.Printf("任务 %-12s %s  %s  %s\n", t.Name, t.Text, on, lastText(t))
	}
	return 0
}

func newFlags(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	return fs
}

func cmdSvc(c *Client, rest []string) int {
	if len(rest) == 0 {
		fmt.Fprintln(os.Stderr, "用法: Ayu-go svc add|del|hide|show ...")
		return 2
	}
	switch rest[0] {
	case "add":
		fs := newFlags("svc add")
		id := fs.String("id", "", "标识")
		name := fs.String("name", "", "显示名称")
		exe := fs.String("exe", "", "程序绝对路径")
		argStr := fs.String("args", "", "启动参数")
		dir := fs.String("dir", "", "工作目录")
		port := fs.Int("port", 0, "监听端口")
		webURL := fs.String("url", "", "网页地址（可选）")
		auto := fs.Bool("auto", false, "开机自启")
		restart := fs.Bool("restart", true, "崩溃后自动重启")
		logOn := fs.Bool("log", true, "保存运行日志")
		startCmd := fs.String("start-cmd", "", "自定义启动命令，填了就用它启动，不用程序路径/参数")
		stopCmd := fs.String("stop-cmd", "", "自定义停止命令，停止时先跑这条命令")
		if err := fs.Parse(rest[1:]); err != nil {
			return 2
		}
		args, err := splitArgs(*argStr)
		if err != nil {
			fmt.Fprintln(os.Stderr, "参数格式不对:", err)
			return 2
		}
		// UPSERT 只改显式给出的字段：只发 Visit 到的 flag，不然 CLI
		// 的默认值（auto=false、restart=true、log=true…）会把已存在
		// 服务的未改字段静默重置。
		set := map[string]bool{}
		fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
		data := map[string]any{"id": *id}
		if set["name"] {
			data["name"] = *name
		}
		if set["exe"] {
			data["exe"] = *exe
		}
		if set["args"] {
			data["args"] = args
		}
		if set["dir"] {
			data["dir"] = *dir
		}
		if set["port"] {
			data["port"] = *port
		}
		if set["url"] {
			data["url"] = *webURL
		}
		if set["auto"] {
			data["auto"] = *auto
		}
		if set["restart"] {
			data["restart"] = *restart
		}
		if set["log"] {
			data["log"] = *logOn
		}
		if set["start-cmd"] {
			data["start_cmd"] = *startCmd
		}
		if set["stop-cmd"] {
			data["stop_cmd"] = *stopCmd
		}
		return show(c.runData("svc.add", data))
	case "tune":
		if len(rest) < 2 {
			fmt.Fprintln(os.Stderr, "用法: Ayu-go svc tune <标识> [选项]")
			return 2
		}
		return svcTune(c, rest[1], rest[2:])
	case "del", "hide", "show":
		if len(rest) < 2 {
			fmt.Fprintln(os.Stderr, "用法: Ayu-go svc", rest[0], "<标识>")
			return 2
		}
		return show(c.run("svc."+rest[0], rest[1]))
	}
	fmt.Fprintln(os.Stderr, "用法: Ayu-go svc add|del|hide|show ...")
	return 2
}

func cmdTask(c *Client, rest []string) int {
	if len(rest) == 0 {
		fmt.Fprintln(os.Stderr, "用法: Ayu-go task list|add|on|off|del|run|interval ...")
		return 2
	}
	switch rest[0] {
	case "list":
		rep, err := c.report()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		for _, t := range rep.Tasks {
			on := "启用"
			if !t.Enabled {
				on = "停用"
			}
			fmt.Printf("%-12s %-10s %-18s %s  %s\n", t.ID, t.Name, t.Text, on, lastText(t))
		}
		return 0
	case "add":
		fs := newFlags("task add")
		id := fs.String("id", "", "标识")
		name := fs.String("name", "", "名称")
		when := fs.String("when", "", "触发，如 daily@08:30")
		cmd := fs.String("cmd", "", "命令或脚本路径")
		dir := fs.String("dir", "", "工作目录")
		timeout := fs.Int("timeout", 1800, "超时秒数，0 表示不限")
		off := fs.Bool("disabled", false, "添加后先不启用")
		if err := fs.Parse(rest[1:]); err != nil {
			return 2
		}
		// 同 svc.add：只发 Visit 到的 flag，UPSERT 不重置未改字段。
		set := map[string]bool{}
		fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
		data := map[string]any{"id": *id}
		if set["name"] {
			data["name"] = *name
		}
		if set["when"] {
			data["trigger"] = *when
		}
		if set["cmd"] {
			data["cmd"] = strings.TrimSpace(*cmd)
		}
		if set["dir"] {
			data["dir"] = *dir
		}
		if set["timeout"] {
			data["timeout_sec"] = *timeout
		}
		if set["disabled"] {
			data["enabled"] = !*off
		}
		return show(c.runData("task.add", data))
	case "interval":
		return show(c.run("sched.check", rest[1:]...))
	case "on", "off", "del", "run":
		if len(rest) < 2 {
			fmt.Fprintln(os.Stderr, "用法: Ayu-go task", rest[0], "<标识>")
			return 2
		}
		return show(c.run("task."+rest[0], rest[1]))
	}
	fmt.Fprintln(os.Stderr, "用法: Ayu-go task list|add|on|off|del|run ...")
	return 2
}

func cmdInstall() int {
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	dir, err := installDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fmt.Fprintln(os.Stderr, "创建安装目录失败:", err)
		return 1
	}
	data, err := os.ReadFile(self)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	dst := filepath.Join(dir, appName)
	// 目标正在作为守护进程运行就拒绝：重命名正在运行的二进制
	// 会让旧守护进程与新文件脱节，且安装后版本仍是旧的。
	if len(ownDaemonProcesses(dst)) > 0 {
		fmt.Fprintln(os.Stderr, "目标正在运行，请先退出守护进程再安装:", dst)
		return 1
	}
	tmp := dst + ".new"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		fmt.Fprintln(os.Stderr, "写入失败:", err)
		return 1
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		fmt.Fprintln(os.Stderr, "写入失败:", err)
		return 1
	}
	// 落盘前 fsync：只 Rename 不 fsync，断电可能丢新二进制。
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		fmt.Fprintln(os.Stderr, "写入失败:", err)
		return 1
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		fmt.Fprintln(os.Stderr, "写入失败:", err)
		return 1
	}
	if err := os.Chmod(tmp, 0o755); err != nil {
		_ = os.Remove(tmp)
		fmt.Fprintln(os.Stderr, "设置执行权限失败:", err)
		return 1
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		fmt.Fprintln(os.Stderr, "写入失败:", err)
		return 1
	}
	// 改名也要刷目录项落盘：只 Rename 不 fsync 目录，断电可能丢改名、
	// 表现为“提示已安装，实际还是旧二进制”（G-P2-19）。
	syncDir(dir)
	fmt.Println("已安装到", dst, "；请确保该目录已加入 PATH")
	return 0
}

type listFlag []string

func (l *listFlag) String() string {
	return strings.Join(*l, " ")
}

func (l *listFlag) Set(v string) error {
	*l = append(*l, v)
	return nil
}

func svcTune(c *Client, id string, args []string) int {
	rep, err := c.report()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	cur, found := rep.service(id)
	if !found {
		fmt.Fprintln(os.Stderr, "没有这个服务:", id)
		return 1
	}
	fs := newFlags("svc tune")
	restart := fs.Bool("restart", cur.Restart, "崩溃后自动重启")
	maxR := fs.Int("max", cur.MaxRestarts, "最大连续重启次数，-1 不限，0 默认 8")
	backoff := fs.Int("backoff-max", cur.BackoffMaxSec, "重启退避上限秒数，0 默认 60")
	stable := fs.Int("stable", cur.StableSec, "稳定运行多少秒后清零重启计数，0 默认 30")
	stopTO := fs.Int("stop-timeout", cur.StopTimeoutSec, "停止时等待秒数，0 默认 5")
	sig := fs.String("stop-signal", cur.StopSignal, "停止信号 TERM|INT|HUP|QUIT")
	delay := fs.Int("start-delay", cur.StartDelaySec, "开机自启前先等待的秒数")
	var env listFlag
	fs.Var(&env, "env", "环境变量 KEY=VALUE，可重复；写 -env - 表示清空")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	t := Tune{
		Restart: boolPtr(*restart), MaxRestarts: intPtr(*maxR), BackoffMaxSec: intPtr(*backoff), StableSec: intPtr(*stable),
		StopTimeoutSec: intPtr(*stopTO), StopSignal: strPtr(*sig), StartDelaySec: intPtr(*delay), Env: &cur.Env,
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	if set["env"] {
		if len(env) == 1 && env[0] == "-" {
			t.Env = &[]string{}
		} else {
			e := []string(env)
			t.Env = &e
		}
	}
	return show(c.runData("svc.tune", t, id))
}
