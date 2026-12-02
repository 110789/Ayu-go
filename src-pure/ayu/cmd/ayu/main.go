package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata"
)

const appName = "Ayu-go"

var version = "2.1.32"

func main() {
	args := os.Args[1:]
	p, resolved, err := resolveStartupPaths(args, os.Stdin, os.Stdout)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	args = resolved
	if len(args) > 0 {
		switch args[0] {
		case "version", "-v", "--version":
			fmt.Println(appName, version)
			return
		case "help", "-h", "--help":
			usage()
			return
		}
	}
	if os.Getenv("AYU_AUTO_ELEVATE") == "1" {
		if p.Root != "" {
			elevate(append([]string{"--dir", p.Root}, args...))
		} else {
			elevate(args)
		}
	}
	initTimezone()
	code := runCLI(p, args)
	if code == 0 && p.Root != "" {
		if _, _, err := readConfigAtPaths(p); err == nil {
			if err := rememberDirectory(p); err != nil {
				fmt.Fprintln(os.Stderr, "目录记录保存失败（现有服务继续运行）:", err)
			}
		}
	}
	os.Exit(code)
}

func androidProp(key string) string {
	for _, bin := range []string{"/system/bin/getprop", "getprop"} {
		if out, err := exec.Command(bin, key).Output(); err == nil {
			return strings.TrimSpace(string(out))
		}
	}
	return ""
}

func initTimezone() {
	if os.Getenv("TZ") != "" {
		return
	}
	if name := androidProp("persist.sys.timezone"); name != "" {
		if loc, err := time.LoadLocation(name); err == nil {
			time.Local = loc
			return
		}
	}
	out, err := exec.Command("date", "+%z").Output()
	if err != nil {
		return
	}
	z := strings.TrimSpace(string(out))
	if len(z) != 5 {
		return
	}
	h, err1 := strconv.Atoi(z[1:3])
	m, err2 := strconv.Atoi(z[3:5])
	if err1 != nil || err2 != nil {
		return
	}
	off := h*3600 + m*60
	if z[0] == '-' {
		off = -off
	}
	time.Local = time.FixedZone("local", off)
}

func elevate(args []string) {
	if os.Geteuid() == 0 || os.Getenv("AYU_ELEVATED") != "" || os.Getenv("AYU_NO_ELEVATE") != "" {
		return
	}
	su, err := exec.LookPath("su")
	if err != nil {
		// 提权失败不再继续以非 root 身份运行：守护进程以普通用户
		// 身份起来后服务拉起会因权限失败、行为与“已提权”完全不同，
		// 却只留一句 stderr，直接退出并说清楚。
		fmt.Fprintln(os.Stderr, "自动提权失败：找不到 su，请用 root 运行")
		os.Exit(1)
	}
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, "自动提权失败：找不到自身程序路径:", err)
		os.Exit(1)
	}
	vars := []string{"AYU_ELEVATED=1"}
	for _, k := range []string{"TERM", "AYU_ROOT", "PREFIX", "PATH", "HOME", "TMPDIR", "XDG_CONFIG_HOME", "AYU_INSTALL_DIR", "TZ"} {
		if v := os.Getenv(k); v != "" {
			vars = append(vars, k+"="+shellQuote(v))
		}
	}
	parts := []string{"export " + strings.Join(vars, " ") + "; exec", shellQuote(self)}
	for _, a := range args {
		parts = append(parts, shellQuote(a))
	}
	// 先探测 su -mm：普通 su 拉起的守护进程落在 App 的挂载命名空间里，
	// /data/data/com.termux/... 这类其他 App 私有目录下的文件根本不
	// 可见，服务报 127；su -mm 进全局命名空间就能看见。不支持再
	// 回退普通 su（与 Java DaemonManager.runDaemonSu 的做法一致）。
	suArgs := []string{"su", "-c", strings.Join(parts, " ")}
	if exec.Command(su, "-mm", "-c", "true").Run() == nil {
		suArgs = []string{"su", "-mm", "-c", strings.Join(parts, " ")}
	}
	err = syscall.Exec(su, suArgs, os.Environ())
	fmt.Fprintln(os.Stderr, "自动提权失败，请用 root 运行:", err)
	os.Exit(1)
}

func ensureDaemon(p Paths) error {
	guard, err := acquireLaunchGuard(p)
	if err != nil {
		return err
	}
	defer guard.Close()
	c := &Client{sock: p.Sock()}
	// 探针走 3 秒短超时：守护进程一旦接受连接却不回包（锁住/忙长
	// 操作），一次 ping 不能卡 15 分钟拖死快路径。
	if _, err := c.runQuick("ping"); err == nil {
		if v, err := c.runQuick("daemon.version"); err == nil && v == version {
			owner, err := socketOwnerPID(p.Sock())
			if err != nil {
				return err
			}
			if err := retireDuplicateDaemons(p, owner); err != nil {
				return err
			}
			if err := rememberDirectory(p); err != nil {
				fmt.Fprintln(os.Stderr, "目录记录保存失败:", err)
			}
			return nil
		}
		// Replace only the manager; quit keeps all registered services running.
		if _, err := c.run("quit"); err != nil {
			return err
		}
		stopped := false
		for i := 0; i < 50; i++ {
			time.Sleep(100 * time.Millisecond)
			if _, err := c.runQuick("ping"); err != nil {
				stopped = true
				break
			}
		}
		if !stopped {
			return fmt.Errorf("旧守护进程仍在退出，请稍后重试")
		}
	} else if strings.Contains(err.Error(), peerRefusedMsg) {
		// ping 被拒（而非连不上）：已有守护进程在跑，但它只接受
		// 所属用户的连接——通常是 root 守护进程 + 非 root 直接跑
		// CLI。别静默起第二个分 UID 的影子实例（A7-P2-10），明确
		// 报错、让用户用 root 或 AYU_AUTO_ELEVATE=1 运行。
		return fmt.Errorf("守护进程拒绝连接：它只允许所属用户连接（当前 UID %d）；请用 root 运行，或设置 AYU_AUTO_ELEVATE=1 让命令自动提权", os.Geteuid())
	}
	if err := retireDuplicateDaemons(p, 0); err != nil {
		return err
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if err := prepareStartupDirectory(p); err != nil {
		return err
	}
	if err := p.ensure(); err != nil {
		return err
	}
	cfg, err := configuredLogs(p)
	if err != nil {
		return err
	}
	outPath := filepath.Join(managerLogDir(p, cfg), "daemon.out")
	out, err := openLogFile(outPath)
	if err != nil {
		return err
	}
	defer out.Close()
	cmd := exec.Command(self, "--dir", p.Root, "daemon")
	cmd.Stdout = out
	cmd.Stderr = out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("拉起守护进程失败: %w", err)
	}
	_ = cmd.Process.Release()
	// 拉起后等 20 秒：冷启动可能走 storage.set 迁移（拷日志/搬 state），
	// 慢设备上 5 秒不够，误报“守护进程没有起来”。
	for i := 0; i < 200; i++ {
		time.Sleep(100 * time.Millisecond)
		if _, err := c.runQuick("ping"); err == nil {
			if err := rememberDirectory(p); err != nil {
				fmt.Fprintln(os.Stderr, "目录记录保存失败:", err)
			}
			return nil
		}
	}
	return fmt.Errorf("守护进程没有起来，看日志 %s", outPath)
}
