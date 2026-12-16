package main

import (
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

func splitArgs(s string) ([]string, error) {
	var out []string
	var cur strings.Builder
	inWord := false
	var quote rune
	esc := false
	// escDQuote 标记上一个反斜杠在双引号里：shell 语义下双引号内
	// 只有 \$、\`、\"、\\、换行才吃掉反斜杠，其余保留反斜杠原样
	//（"\n" 不加引号时反斜杠转义任意字符，单引号内反斜杠永远原样）。
	escDQuote := false
	for _, r := range s {
		switch {
		case esc:
			if escDQuote {
				switch r {
				case '$', '`', '"', '\\':
					cur.WriteRune(r)
				case '\n':
					// 双引号内反斜杠+换行是续行：两者都去掉。
				default:
					cur.WriteRune('\\')
					cur.WriteRune(r)
				}
			} else {
				cur.WriteRune(r)
			}
			esc = false
			escDQuote = false
			inWord = true
		case quote != 0:
			if r == quote {
				quote = 0
			} else if r == '\\' && quote == '"' {
				esc = true
				escDQuote = true
			} else {
				cur.WriteRune(r)
			}
		case r == '\\':
			esc = true
			inWord = true
		case r == '\'' || r == '"':
			quote = r
			inWord = true
		case r == ' ' || r == '\t' || r == '\n':
			if inWord {
				out = append(out, cur.String())
				cur.Reset()
				inWord = false
			}
		default:
			cur.WriteRune(r)
			inWord = true
		}
	}
	if quote != 0 {
		return nil, errors.New("引号没有闭合")
	}
	if esc {
		return nil, errors.New("末尾有多余的反斜杠")
	}
	if inWord {
		out = append(out, cur.String())
	}
	return out, nil
}

func quoteArgs(args []string) string {
	parts := make([]string, 0, len(args))
	for _, a := range args {
		if a == "" || strings.ContainsAny(a, " \t\n'\"\\") {
			parts = append(parts, strconv.Quote(a))
		} else {
			parts = append(parts, a)
		}
	}
	return strings.Join(parts, " ")
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

const logRotateSize = 1 << 20

// trimLogMu 串行化 trimLog：两个 goroutine 同时对同一份日志做
// Stat→Remove(.1)→Rename 会互相踩（TOCTOU），轮换可能丢文件。
var trimLogMu sync.Mutex

func trimLog(path string) {
	trimLogMu.Lock()
	defer trimLogMu.Unlock()
	fi, err := os.Stat(path)
	if err != nil || fi.Size() <= logRotateSize {
		return
	}
	_ = os.Remove(path + ".1")
	_ = os.Rename(path, path+".1")
}

type tailBuf struct {
	// mu 保护 b：任务超时且进程卡 D-state 时，主 goroutine 会在
	// exec 拷贝 goroutine 还在写的同时读 String()，无锁是竞态。
	mu  sync.Mutex
	b   []byte
	max int
}

func (t *tailBuf) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if len(t.b) > t.max {
		keep := t.b[len(t.b)-t.max:]
		if cap(t.b) > 2*t.max {
			// Copy the tail into a fresh buffer so a long-lived task does
			// not pin the whole accumulated backing array in memory.
			fresh := make([]byte, len(keep))
			copy(fresh, keep)
			t.b = fresh
		} else {
			t.b = keep
		}
	}
	return len(p), nil
}

func (t *tailBuf) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.b)
}

// Termux 的标准安装路径。App/开机脚本经 su 拉起守护进程时环境里没有
// PREFIX，旧逻辑直接返回空，服务子进程的 PATH 里就没有 Termux 的 bin，
// node/python 这类命令全部找不到（exit status 127），而用户在 Termux 里
// 用脚本启停是好的——因为 Termux 自带 PREFIX。直接探测标准路径补上。
var termuxBinCandidates = []string{"/data/data/com.termux/files/usr/bin"}

func preferredBinPath() string {
	if prefix := os.Getenv("PREFIX"); prefix != "" {
		candidate := filepath.Join(prefix, "bin")
		if fi, err := os.Stat(candidate); err == nil && fi.IsDir() {
			return candidate
		}
	}
	for _, candidate := range termuxBinCandidates {
		if fi, err := os.Stat(candidate); err == nil && fi.IsDir() {
			return candidate
		}
	}
	return ""
}

// ensureBinPath 把 preferredBinPath 补进守护进程自己的 PATH（不存在才加，
// 不重复）。服务子进程一是继承这份 PATH（exec.Command 裸命令名靠它解析），
// 二是 childEnv 再补一遍，双保险；taskShell 找 bash 也走同一份。
func ensureBinPath() {
	bin := preferredBinPath()
	if bin == "" {
		return
	}
	path := os.Getenv("PATH")
	if strings.Contains(":"+path+":", ":"+bin+":") {
		return
	}
	if path == "" {
		os.Setenv("PATH", bin)
	} else {
		os.Setenv("PATH", bin+":"+path)
	}
}

func childEnv(extra []string) []string {
	values := make(map[string]string)
	order := make([]string, 0, len(os.Environ())+len(extra))
	for _, item := range os.Environ() {
		key, value, ok := strings.Cut(item, "=")
		if !ok || key == "" {
			continue
		}
		if _, exists := values[key]; !exists {
			order = append(order, key)
		}
		values[key] = value
	}
	if bin := preferredBinPath(); bin != "" {
		path := values["PATH"]
		if _, exists := values["PATH"]; !exists {
			order = append(order, "PATH")
		}
		if path == "" {
			values["PATH"] = bin
		} else if !strings.Contains(":"+path+":", ":"+bin+":") {
			values["PATH"] = bin + ":" + path
		}
	}
	for _, item := range extra {
		key, value, ok := strings.Cut(item, "=")
		if !ok || key == "" {
			continue
		}
		if _, exists := values[key]; !exists {
			order = append(order, key)
		}
		values[key] = value
	}
	env := make([]string, 0, len(order))
	for _, key := range order {
		env = append(env, key+"="+values[key])
	}
	return env
}

func installDir() (string, error) {
	if dir := os.Getenv("AYU_INSTALL_DIR"); dir != "" {
		return dir, nil
	}
	if bin := preferredBinPath(); bin != "" {
		return bin, nil
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "", errors.New("无法确定安装目录，请设置 AYU_INSTALL_DIR")
	}
	return filepath.Join(home, ".local", "bin"), nil
}

// portUp reports whether something is listening on port, on either the
// IPv4 or the IPv6 loopback. A service that binds only [::1] used to look
// perpetually "not ready" because only 127.0.0.1 was dialled.
// 两路并行拨：顺序拨时端口全挂要等 300ms×2，一份 status 有多个服务
// 就要等数秒。
func portUp(port int) bool {
	if port <= 0 {
		return false
	}
	// 每路都回传结果：任一通立即认通，两路都立即被拒也立即判
	// 不通。旧写法只在成功时发信号，端口关闭时必等满 350ms，
	// report/启动守卫/waitReady 每查一次就被拖一次。
	found := make(chan bool, 2)
	for _, host := range []string{"127.0.0.1", "::1"} {
		go func(host string) {
			c, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(port)), 300*time.Millisecond)
			if err == nil {
				c.Close()
				found <- true
				return
			}
			found <- false
		}(host)
	}
	timeout := time.NewTimer(350 * time.Millisecond)
	defer timeout.Stop()
	for i := 0; i < 2; i++ {
		select {
		case ok := <-found:
			if ok {
				return true
			}
		case <-timeout.C:
			return false
		}
	}
	return false
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		// 被信号杀死的进程按 shell 惯例折算成 128+信号号
		//（SIGTERM 是 143），别全算成 137。
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return 128 + int(ws.Signal())
		}
		c := ee.ExitCode()
		if c < 0 {
			return 137
		}
		return c
	}
	return 1
}

func isWide(r rune) bool {
	return r >= 0x1100 && r <= 0x115F ||
		r >= 0x2E80 && r <= 0xA4CF ||
		r >= 0xAC00 && r <= 0xD7A3 ||
		r >= 0xF900 && r <= 0xFAFF ||
		r >= 0xFE30 && r <= 0xFE6F ||
		r >= 0xFF00 && r <= 0xFF60 ||
		r >= 0xFFE0 && r <= 0xFFE6
}

func dispWidth(s string) int {
	n := 0
	for _, r := range stripTerminal(s) {
		n += runeColumns(r)
	}
	return n
}

func padRight(s string, w int) string {
	n := dispWidth(s)
	if n >= w {
		return s
	}
	return s + strings.Repeat(" ", w-n)
}

func fmtDuration(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	total := int(d.Seconds())
	h := total / 3600
	m := total % 3600 / 60
	s := total % 60
	if h >= 24 {
		return strconv.Itoa(h/24) + "天" + strconv.Itoa(h%24) + "时" + strconv.Itoa(m) + "分"
	}
	return pad2(h) + ":" + pad2(m) + ":" + pad2(s)
}

func pad2(n int) string {
	if n < 10 {
		return "0" + strconv.Itoa(n)
	}
	return strconv.Itoa(n)
}
