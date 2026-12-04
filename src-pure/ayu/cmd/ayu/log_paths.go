package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// categorizedLogDirName 是分类布局下日志目录在存储目录里的名字
// （1.0.152 起由“日志”改名“运行日志”，与“运行状态”对仗；
// 只改目录名，不改布局结构、文件命名与任何 UI 文案）。
const categorizedLogDirName = "运行日志"

// Empty configuration retains the legacy, per-root log layout.
func effectiveLogRoot(p Paths, c Config) string {
	if c.StorageDir != "" {
		if c.StorageLayout == categorizedLayout {
			return filepath.Join(c.StorageDir, categorizedLogDirName)
		}
		return c.StorageDir
	}
	if c.LogDir != "" {
		return c.LogDir
	}
	return p.Root
}

func managerLogDir(p Paths, c Config) string {
	if c.StorageLayout == categorizedLayout && c.StorageDir != "" {
		return filepath.Join(c.StorageDir, categorizedLogDirName, "管理器")
	}
	if c.StorageDir != "" {
		return c.StorageDir
	}
	return filepath.Join(effectiveLogRoot(p, c), "开机")
}

func serviceLogPath(p Paths, c Config, s Service) string {
	// 1.0.118：服务自己填的日志目录优先（高于统一存放目录），
	// 否则统一存放目录会把所有日志都收走，自定义路径等于白填。
	// 1.0.119：填的值以 .log 结尾就当成完整文件路径原样用（比如
	// start.sh 自己写的 run.log），否则按目录拼 <目录>/<标识>.log。
	if s.LogDir != "" {
		if strings.HasSuffix(strings.ToLower(s.LogDir), ".log") {
			// A8-P2-3：值若已存在且是个目录（比如 1.0.119 之前被
			// logs.service 误建出来的 run.log 目录），按目录语义走；
			// 不存在或为普通文件时原样返回。
			if fi, err := os.Stat(s.LogDir); err == nil && fi.IsDir() {
				return filepath.Join(s.LogDir, s.ID+".log")
			}
			return s.LogDir
		}
		return filepath.Join(s.LogDir, s.ID+".log")
	}
	if c.StorageLayout == categorizedLayout && c.StorageDir != "" {
		return filepath.Join(c.StorageDir, categorizedLogDirName, "服务", s.ID+".log")
	}
	if c.StorageDir != "" {
		return filepath.Join(c.StorageDir, "service-"+s.ID+".log")
	}
	if c.LogDir != "" {
		return filepath.Join(c.LogDir, "自定义程序", s.ID+".log")
	}
	if s.Kind == "program" || s.Kind == "script" {
		return filepath.Join(p.ProgLogDir(), s.ID+".log")
	}
	// app 服务 Dir=="" 时旧逻辑返回相对路径 run.log，日志会落到
	// 守护进程当前工作目录：没目录就进默认程序日志目录。
	if s.Dir == "" {
		return filepath.Join(p.ProgLogDir(), s.ID+".log")
	}
	return filepath.Join(s.Dir, "run.log")
}

func taskLogPath(p Paths, c Config, id string) string {
	if c.StorageLayout == categorizedLayout && c.StorageDir != "" {
		return filepath.Join(c.StorageDir, categorizedLogDirName, "任务", id+".log")
	}
	if c.StorageDir != "" {
		return filepath.Join(c.StorageDir, "task-"+id+".log")
	}
	return filepath.Join(effectiveLogRoot(p, c), "定时任务", id+".log")
}

// Probe the directory rather than relying on permission bits (ACLs and mounts
// can override them). Never touch any existing log file during validation.
func validateLogDir(dir string) (string, error) {
	if dir == "" || dir == "-" {
		return "", nil
	}
	if !filepath.IsAbs(dir) {
		return "", fmt.Errorf("日志目录必须是绝对路径；填写完整路径或用 - 恢复默认目录")
	}
	dir = filepath.Clean(dir)
	if dir == "/" {
		return "", fmt.Errorf("日志目录不能是根目录 /，请换一个目录")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("无法创建日志目录 %s，请检查路径、挂载状态和写入权限: %w", dir, err)
	}
	f, err := os.CreateTemp(dir, ".ayu-write-test-*")
	if err != nil {
		return "", fmt.Errorf("日志目录 %s 不可写，请检查目录权限、只读挂载及剩余空间: %w", dir, err)
	}
	name := f.Name()
	defer os.Remove(name)
	_, writeErr := f.WriteString("ayu\n")
	closeErr := f.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		return "", fmt.Errorf("无法写入日志目录 %s，请检查权限及剩余空间: %w", dir, err)
	}
	return dir, nil
}

func prepareLogRoot(p Paths, c Config) error {
	if c.StorageDir != "" && c.StorageLayout == categorizedLayout {
		for _, dir := range []string{filepath.Join(c.StorageDir, "配置"), managerLogDir(p, c), filepath.Join(c.StorageDir, categorizedLogDirName, "服务"), filepath.Join(c.StorageDir, categorizedLogDirName, "任务"), filepath.Join(c.StorageDir, "运行状态")} {
			if _, err := validateLogDir(dir); err != nil {
				return err
			}
		}
		return nil
	}
	if c.StorageDir != "" {
		_, err := validateLogDir(c.StorageDir)
		return err
	}
	for _, dir := range []string{managerLogDir(p, c), filepath.Join(effectiveLogRoot(p, c), "自定义程序"), filepath.Join(effectiveLogRoot(p, c), "定时任务")} {
		if _, err := validateLogDir(dir); err != nil {
			return err
		}
	}
	return nil
}

func openLogFile(path string) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("无法创建日志目录 %s: %w", filepath.Dir(path), err)
	}
	trimLog(path)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, fmt.Errorf("无法打开日志 %s，请检查写入权限及剩余空间: %w", path, err)
	}
	return f, nil
}

// Caller holds logMu. SetOutput waits for in-flight Print calls to finish, so
// the previous file can be closed safely without taking the configuration lock.
func (d *Daemon) installManagerLog(f *os.File) {
	var w io.Writer = f
	if fi, err := os.Stderr.Stat(); err == nil && fi.Mode()&os.ModeCharDevice != 0 {
		w = io.MultiWriter(os.Stderr, f)
	}
	d.lg.SetOutput(w)
	old := d.logFile
	d.logFile = f
	if old != nil {
		_ = old.Close()
	}
}

func (d *Daemon) closeManagerLog() {
	d.logMu.Lock()
	defer d.logMu.Unlock()
	d.lg.SetOutput(os.Stderr)
	if d.logFile != nil {
		_ = d.logFile.Close()
		d.logFile = nil
	}
}

func (d *Daemon) cmdSetLogRoot(r Request) Response {
	if len(r.Args) != 1 {
		return Response{Msg: "用法: logs.set <绝对目录|->"}
	}
	// 前置快筛：冲突请求别先走 validateLogDir 建目录（与
	// cmdSetServiceLogDir 同款 G-P2-43），权威检查仍在下面的
	// mutate 闭包里。validateLogDir 会创建目录：先建目录再发现
	// StorageDir 冲突，被拒的请求也会留下一个空目录。
	if d.snapshot().StorageDir != "" {
		return Response{Msg: "当前配置与日志共同存放，请使用主菜单 8 或 storage set 修改统一目录"}
	}
	dir, err := validateLogDir(r.Args[0])
	if err != nil {
		return result("", err)
	}
	// 慢 I/O（建目录、写探测文件、开日志）先在锁外做完，再持锁
	// 只做“保存配置 + 切换日志”，免得慢 I/O 堵住全部 IPC。
	c := d.snapshot()
	if c.StorageDir != "" {
		return Response{Msg: "当前配置与日志共同存放，请使用主菜单 8 或 storage set 修改统一目录"}
	}
	c.LogDir = dir
	if err := prepareLogRoot(d.paths, c); err != nil {
		return result("", err)
	}
	f, err := openLogFile(filepath.Join(managerLogDir(d.paths, c), "daemon.log"))
	if err != nil {
		return result("", err)
	}
	d.logMu.Lock()
	defer d.logMu.Unlock()
	// StorageDir 检查放进 mutate 闭包才是权威的：快照检查与提交之间
	// 若有并发的 storage.set，仍会在这里拦住，不会造出 StorageDir
	// + LogDir 并存的配置（G-P2-42）。上面的快照检查只是前置快筛，
	// 避免冲突请求白白走一轮建目录、开日志的慢 I/O。
	if err := d.mutate(func(c *Config) error {
		if c.StorageDir != "" {
			return fmt.Errorf("当前配置与日志共同存放，请使用主菜单 8 或 storage set 修改统一目录")
		}
		c.LogDir = dir
		return nil
	}); err != nil {
		_ = f.Close()
		return result("保存日志目录失败", err)
	}
	d.installManagerLog(f)
	d.lg.Printf("日志根目录已切换为 %s", effectiveLogRoot(d.paths, c))
	return okMsg("已保存日志根目录；管理器日志立即切换，运行中的服务在下次启动时切换，daemon.out 在守护进程重启后切换；旧日志保留")
}

func (d *Daemon) cmdSetServiceLogDir(r Request) Response {
	if len(r.Args) != 2 {
		return Response{Msg: "用法: logs.service <服务标识> <绝对目录|->"}
	}
	id := d.resolveID(r.Args[0])
	if _, found := d.svcByID(id); !found {
		return Response{Msg: "没有这个服务: " + id}
	}
	// 1.0.121（A8-P1-1）：值以 .log 结尾是完整文件路径，只校验其
	// 父目录、不建目录——以前无条件 validateLogDir 会把 run.log
	// 建成目录，服务随后启动失败（openLogFile 对目录报 is a directory）。
	// 以 / 结尾仍按目录处理（后缀检查本身就不命中）。父目录是 / 时
	// 不用校验（根目录本来就在，不建也不写探测文件）。
	// A8-P2-1：删掉这里的 StorageDir 守卫（前置快筛与 mutate 闭包
	// 里的检查都删），与 svc.add 和 serviceLogPath 的 LogDir 优先
	// 设计一致；全局 logs.set（cmdSetLogRoot）的同款守卫保留。
	v := r.Args[1]
	dir := v
	if v != "" && v != "-" && strings.HasSuffix(strings.ToLower(v), ".log") {
		if parent := filepath.Dir(v); parent != "/" {
			if _, err := validateLogDir(parent); err != nil {
				return result("", err)
			}
		}
		dir = filepath.Clean(v)
	} else if d, err := validateLogDir(v); err != nil {
		return result("", err)
	} else {
		dir = d
	}
	err := d.mutate(func(c *Config) error {
		s := c.service(id)
		if s == nil {
			return fmt.Errorf("没有这个服务: %s", id)
		}
		s.LogDir = dir
		return nil
	})
	return result("已保存服务日志路径；运行中的服务在下次启动时切换，旧日志保留", err)
}

// Used before spawning the daemon so daemon.out follows the persisted root,
// even when no manager is currently running.
func configuredLogs(p Paths) (Config, error) {
	c, _, err := readConfigAtPaths(p)
	if errors.Is(err, os.ErrNotExist) {
		storage, locErr := p.StorageDirStrict()
		if locErr == nil && storage == "" {
			return Config{}, nil
		}
	}
	if err != nil {
		return c, fmt.Errorf("读取配置与日志目录失败: %w", err)
	}
	return c, nil
}
