package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"time"
)

// runIpcBridge 以当前进程身份向守护进程转发一次 IPC 请求并把响应原样印到 stdout。
// 请求 JSON 来自第一个参数，没有参数时从 stdin 读。始终返回 0（除非连 stdout 都写不出去），
// 失败也以 {"ok":false,"msg":...} 的形式报告，这样经 su 调用的 App 才能看到真实原因，
// 而不是只拿到一个空的退出码。
// readIpcRequest reads one IPC request from r, capped at 1MB and
// abandoned after timeout, so a stuck pipe cannot hang the bridge forever.
func readIpcRequest(r io.Reader, timeout time.Duration) ([]byte, error) {
	type result struct {
		b   []byte
		err error
	}
	ch := make(chan result, 1)
	go func() {
		b, err := io.ReadAll(io.LimitReader(r, 1<<20+1))
		ch <- result{b, err}
	}()
	select {
	case res := <-ch:
		if res.err != nil {
			return nil, res.err
		}
		if len(res.b) > 1<<20 {
			return nil, errors.New("请求过大，单行上限 1MB")
		}
		return res.b, nil
	case <-time.After(timeout):
		return nil, errors.New("读 IPC 请求超时")
	}
}

func runIpcBridge(c *Client, args []string) int {
	printResp := func(resp Response) int {
		b, err := json.Marshal(resp)
		if err != nil {
			fmt.Println(`{"ok":false,"msg":"响应序列化失败"}`)
			return 0
		}
		fmt.Println(string(b))
		return 0
	}
	var raw []byte
	if len(args) > 0 {
		if len(args[0]) > 1<<20 {
			return printResp(Response{Msg: "请求过大，单行上限 1MB"})
		}
		raw = []byte(args[0])
	} else {
		b, err := readIpcRequest(os.Stdin, 10*time.Second)
		if err != nil {
			return printResp(Response{Msg: "读 IPC 请求失败: " + err.Error()})
		}
		raw = b
	}
	var req Request
	if err := json.Unmarshal(raw, &req); err != nil {
		return printResp(Response{Msg: "IPC 请求不是合法 JSON: " + err.Error()})
	}
	if req.Cmd == "" {
		return printResp(Response{Msg: "IPC 请求缺少 cmd"})
	}
	resp, err := c.call(req)
	if err != nil {
		return printResp(Response{Msg: "连不上守护进程: " + err.Error()})
	}
	return printResp(resp)
}

type Request struct {
	Cmd  string          `json:"cmd"`
	Args []string        `json:"args,omitempty"`
	Data json.RawMessage `json:"data,omitempty"`
}

type Response struct {
	OK   bool            `json:"ok"`
	Msg  string          `json:"msg,omitempty"`
	Data json.RawMessage `json:"data,omitempty"`
}

type SvcStatus struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`
	Dir      string `json:"dir,omitempty"`
	Exe      string `json:"exe,omitempty"`
	Args     string `json:"args,omitempty"`
	StartCmd string `json:"start_cmd,omitempty"`
	StopCmd  string `json:"stop_cmd,omitempty"`
	Icon     string `json:"icon,omitempty"`  // 1.0.74：服务图标名，原样从 Service 带过来
	Group    string `json:"group,omitempty"` // 1.0.205：服务页分组名，原样透传
	Running  bool   `json:"running"`
	PIDs     []int  `json:"pids,omitempty"`
	Uptime   int64  `json:"uptime,omitempty"`
	MemKB    int64  `json:"mem_kb,omitempty"`
	URL      string `json:"url,omitempty"`
	Match    string `json:"match,omitempty"`
	Port     int    `json:"port,omitempty"`
	PortUp   bool   `json:"port_up,omitempty"`
	Auto     bool   `json:"auto"`
	Hidden   bool   `json:"hidden,omitempty"`
	Restart  bool   `json:"restart"`
	Log      bool   `json:"log"`
	LogDir   string `json:"log_dir,omitempty"`
	LogPath  string `json:"log_path"`

	MaxRestarts       int      `json:"max_restarts,omitempty"`
	BackoffMaxSec     int      `json:"backoff_max_sec,omitempty"`
	StableSec         int      `json:"stable_sec,omitempty"`
	StopTimeoutSec    int      `json:"stop_timeout_sec,omitempty"`
	StopSignal        string   `json:"stop_signal,omitempty"`
	StartDelaySec     int      `json:"start_delay_sec,omitempty"`
	Env               []string `json:"env,omitempty"`
	AppPackage        string   `json:"app_package,omitempty"`
	AppBackground     bool     `json:"app_background,omitempty"`
	AppBgMode         string   `json:"app_bg_mode,omitempty"`
	AppServiceClass   string   `json:"app_service_class,omitempty"`
	HealthKind        string   `json:"health_kind,omitempty"`
	HealthTarget      string   `json:"health_target,omitempty"`
	HealthIntervalSec int      `json:"health_interval_sec,omitempty"`
	HealthFailLimit   int      `json:"health_fail_limit,omitempty"`
	StartAfterUnlock  bool     `json:"start_after_unlock,omitempty"`
	DependsOn         string   `json:"depends_on,omitempty"`
	CondCharging      bool     `json:"cond_charging,omitempty"`
	CondWifiSSID      string   `json:"cond_wifi_ssid,omitempty"`
	CondTimeStart     string   `json:"cond_time_start,omitempty"`
	CondTimeEnd       string   `json:"cond_time_end,omitempty"`
	CondDisabled      bool     `json:"cond_disabled,omitempty"` // 手动关禁用条件规则（开关显示用）
	Waiting           string   `json:"waiting,omitempty"`       // 等待原因（等解锁/依赖/条件），运行中依赖已停也提示
	GuardMode         string   `json:"guard_mode,omitempty"`
	Desired           bool     `json:"desired"`
	Restarting        bool     `json:"restarting"`
	NextRetry         int64    `json:"next_retry,omitempty"`
	Restarts          int      `json:"restarts,omitempty"`
	GaveUp            bool     `json:"gave_up,omitempty"`
	LastExit          string   `json:"last_exit,omitempty"`
}

type Tune struct {
	// 指针字段：nil 表示“这次没给”，只应用非 nil 字段；值类型会把
	// “没发”与“发了 0”混在一起，导致局部更新把其余项全重置为默认。
	// App 的 TuneActivity 每次发完整 Tune，JSON 数字解到 *int 是通的。
	Restart        *bool     `json:"restart,omitempty"`
	MaxRestarts    *int      `json:"max_restarts,omitempty"`
	BackoffMaxSec  *int      `json:"backoff_max_sec,omitempty"`
	StableSec      *int      `json:"stable_sec,omitempty"`
	StopTimeoutSec *int      `json:"stop_timeout_sec,omitempty"`
	StopSignal     *string   `json:"stop_signal,omitempty"`
	StartDelaySec  *int      `json:"start_delay_sec,omitempty"`
	Env            *[]string `json:"env,omitempty"`
}

type TaskStatus struct {
	LogPath       string `json:"log_path"`
	ID            string `json:"id"`
	Name          string `json:"name"`
	Trigger       string `json:"trigger"`
	Text          string `json:"text"`
	Cmd           string `json:"cmd"`
	Dir           string `json:"dir"`
	TimeoutSec    int    `json:"timeout_sec"`
	Enabled       bool   `json:"enabled"`
	Icon          string `json:"icon,omitempty"` // 1.0.130：任务图标名，原样从 Task 带过来
	CondCharging  bool   `json:"cond_charging,omitempty"`
	CondWifiSSID  string `json:"cond_wifi_ssid,omitempty"`
	CondUnlock    bool   `json:"cond_unlock,omitempty"`
	CondMiss      string `json:"cond_miss,omitempty"`
	NotifyFailOff bool   `json:"notify_fail_off,omitempty"`
	WakeOff       bool   `json:"wake_off,omitempty"`
	LastUnix      int64  `json:"last_unix"`
	LastDay       string `json:"last_day"`
	LastHM        string `json:"last_hm"`
	LastRC        int    `json:"last_rc"`
	Running       bool   `json:"running"`
	RunningSec    int64  `json:"running_sec,omitempty"`
	// Interrupted 表示上次执行是被守护进程退出打断的（未完成，非失败）。
	Interrupted bool `json:"interrupted,omitempty"`
}

type Report struct {
	Version       string       `json:"daemon_version,omitempty"`
	StorageLayout string       `json:"storage_layout"`
	RuntimeDir    string       `json:"runtime_dir"`
	StorageDir    string       `json:"storage_dir"`
	ConfigPath    string       `json:"config_path"`
	LogDir        string       `json:"log_dir"`
	LogRoot       string       `json:"log_root"`
	Root          string       `json:"root"`
	CheckSec      int          `json:"check_sec"`
	CondCheckSec  int          `json:"cond_check_sec"`
	Services      []SvcStatus  `json:"services"`
	Tasks         []TaskStatus `json:"tasks"`
	// DaemonPid / DaemonMemKB 是守护进程自身的 PID 与常驻内存（1.0.73 起，顶栏副标题要显示它）。
	DaemonPid   int   `json:"daemon_pid,omitempty"`
	DaemonMemKB int64 `json:"daemon_mem_kb,omitempty"`
	// Alerts 是 GaveUp 持久告警（state 文件里留着的那批），置顶给 App 看。
	Alerts []string `json:"alerts,omitempty"`
	// AlarmDead 表示唤醒闹钟已死（loop 连续 5 次失败退出，或创建/重建
	// 失败）：息屏任务到点不再唤醒，主循环会定期重试重建（A7-P2-29）。
	AlarmDead bool `json:"alarm_dead,omitempty"`
	// LogCleanupEnabled / LogCleanupDays 是日志自动清理设定，
	// LastLogCleanup 是上次清理时间（秒，1.0.144 起）：设置页弹窗预填用。
	// 注意：这三个字段绝不能加 omitempty——Enabled=false 时一旦省略，
	// App 的 optBoolean(..., true) 会把“关掉”误读成“开启”。
	LogCleanupEnabled bool  `json:"log_cleanup_enabled"`
	LogCleanupDays    int   `json:"log_cleanup_days"`
	LastLogCleanup    int64 `json:"last_log_cleanup_unix"`
}

func (r Report) service(id string) (SvcStatus, bool) {
	for _, s := range r.Services {
		if s.ID == id {
			return s, true
		}
	}
	return SvcStatus{}, false
}

func (r Report) task(id string) (TaskStatus, bool) {
	for _, t := range r.Tasks {
		if t.ID == id {
			return t, true
		}
	}
	return TaskStatus{}, false
}

func okMsg(msg string) Response {
	return Response{OK: true, Msg: msg}
}

func okData(msg string, v any) Response {
	b, err := json.Marshal(v)
	if err != nil {
		return Response{Msg: "编码失败: " + err.Error()}
	}
	return Response{OK: true, Msg: msg, Data: b}
}

func result(msg string, err error) Response {
	if err != nil {
		if msg == "" {
			return Response{Msg: err.Error()}
		}
		return Response{Msg: msg + "\n" + err.Error()}
	}
	return Response{OK: true, Msg: msg}
}

type Client struct {
	sock string
}

func (c *Client) call(req Request) (Response, error) {
	return c.callTimeout(req, 0)
}

// callTimeout 发一次 IPC 请求。timeout<=0 时按命令取默认 deadline：
// ping/daemon.version 这类探针与 quit/auto/task.on|off/svc.hide|show
// 这类轻命令只等 3 秒，长操作（start/stop/restart/status 等）保留
// 15 分钟；探针被 wedged 的守护进程拖死快路径就没了。
func (c *Client) callTimeout(req Request, timeout time.Duration) (Response, error) {
	conn, err := net.DialTimeout("unix", c.sock, 2*time.Second)
	if err != nil {
		return Response{}, err
	}
	defer conn.Close()
	if timeout <= 0 {
		switch req.Cmd {
		case "ping", "daemon.version", "quit", "auto", "task.on", "task.off", "svc.hide", "svc.show":
			timeout = 3 * time.Second
		default:
			timeout = 15 * time.Minute
		}
	}
	_ = conn.SetDeadline(time.Now().Add(timeout))
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return Response{}, err
	}
	var resp Response
	// 单次响应封顶 16MB：无上限的 Decode 会被超大响应顶爆内存。
	if err := json.NewDecoder(io.LimitReader(bufio.NewReader(conn), 16<<20)).Decode(&resp); err != nil {
		return Response{}, err
	}
	return resp, nil
}

// runQuick 用 3 秒短超时跑一条探针命令（ping/daemon.version）。
func (c *Client) runQuick(cmd string, args ...string) (string, error) {
	resp, err := c.callTimeout(Request{Cmd: cmd, Args: args}, 3*time.Second)
	if err != nil {
		return "", err
	}
	if !resp.OK {
		return resp.Msg, errors.New(firstLine(resp.Msg))
	}
	return resp.Msg, nil
}

func (c *Client) run(cmd string, args ...string) (string, error) {
	resp, err := c.call(Request{Cmd: cmd, Args: args})
	if err != nil {
		return "", err
	}
	if !resp.OK {
		return resp.Msg, errors.New(firstLine(resp.Msg))
	}
	return resp.Msg, nil
}

func (c *Client) runData(cmd string, data any, args ...string) (string, error) {
	b, err := json.Marshal(data)
	if err != nil {
		return "", err
	}
	resp, err := c.call(Request{Cmd: cmd, Args: args, Data: b})
	if err != nil {
		return "", err
	}
	if !resp.OK {
		return resp.Msg, errors.New(firstLine(resp.Msg))
	}
	return resp.Msg, nil
}

func (c *Client) report() (Report, error) {
	resp, err := c.call(Request{Cmd: "status"})
	if err != nil {
		return Report{}, err
	}
	if !resp.OK {
		return Report{}, errors.New(resp.Msg)
	}
	var rep Report
	if err := json.Unmarshal(resp.Data, &rep); err != nil {
		return Report{}, fmt.Errorf("解析状态失败: %w", err)
	}
	return rep, nil
}

func firstLine(s string) string {
	for i, r := range s {
		if r == '\n' {
			return s[:i]
		}
	}
	return s
}
