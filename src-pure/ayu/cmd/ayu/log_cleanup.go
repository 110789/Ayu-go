package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"ayu/internal/store"
)

// 日志自动清理与配置备份恢复（1.0.144 起）。
//
// 清理为什么放守护进程：App 平时是关着的，只有守护进程一直在跑，
// 每天定时清只能搭在监督循环里顺带做，不另设闹钟、不额外唤醒。
// 备份恢复放守护进程：恢复时先校验备份合法再替换、再走 reload 重载，
// 校验 + 替换 + 重载在同一进程里做，比 App 拷文件再发命令更稳。

const (
	// managerLogMaxSize：daemon.log / boot.log 超过 1MB 就截断。
	managerLogMaxSize = 1 << 20
	// managerLogKeepSize：截断后保留最后 200KB（按行边界截）。
	managerLogKeepSize = 200 << 10
	// maxConfigBackups：配置备份最多留几份，多的删最旧的。
	maxConfigBackups = 10
	// logCleanupInterval：自动清理最短间隔（每天最多一次）。
	logCleanupInterval = 24 * time.Hour
)

// LogCleanupResult 是一次日志清理的结果（IPC data 与日志行共用）。
type LogCleanupResult struct {
	Deleted   int   `json:"deleted"`
	Freed     int64 `json:"freed_bytes"`
	Truncated int   `json:"truncated"`
}

// ConfigBackup 是一份配置备份（IPC data 共用）。
type ConfigBackup struct {
	Name string `json:"name"`
	Time int64  `json:"time"`
	Size int64  `json:"size"`
}

// logCleanupSetting 是 logs.cleanup.set 的 data：指针字段表示“这次没给”，
// 只应用非 nil 字段（与 Tune 同款做法，免得“没发”与“发了 false/0”混在一起）。
type logCleanupSetting struct {
	Enabled *bool `json:"enabled,omitempty"`
	Days    *int  `json:"days,omitempty"`
}

// logSweepDirs 是清理要扫的统一日志目录：管理器日志目录 + 服务/任务
// 统一存放目录。服务自定义 LogDir 不扫——那里只认 serviceLogPath()
// 解析出的那一个文件，别把服务自己写的别的 .log 一并清掉。
func (d *Daemon) logSweepDirs(cfg Config) []string {
	dirs := []string{managerLogDir(d.paths, cfg)}
	if cfg.StorageDir != "" && cfg.StorageLayout == categorizedLayout {
		dirs = append(dirs,
			filepath.Join(cfg.StorageDir, "日志", "服务"),
			filepath.Join(cfg.StorageDir, "日志", "任务"))
	} else if cfg.LogDir != "" {
		dirs = append(dirs,
			filepath.Join(cfg.LogDir, "自定义程序"),
			filepath.Join(cfg.LogDir, "定时任务"))
	}
	// 没设 StorageDir/LogDir 时服务日志落到 <Root>/自定义程序（ProgLogDir），
	// 也扫一遍，覆盖已删服务留下的孤儿日志。
	dirs = append(dirs, d.paths.ProgLogDir())
	return dirs
}

// deleteExpiredLog 删掉一个过期日志文件：只认 .log 普通文件，
// 修改时间在 cutoff 之前才删；目录、不存在、没过期、删失败都返回 false。
func deleteExpiredLog(path string, cutoff time.Time) (freed int64, deleted bool) {
	if path == "" || !strings.HasSuffix(strings.ToLower(path), ".log") {
		return 0, false
	}
	fi, err := os.Stat(path)
	if err != nil || fi.IsDir() {
		return 0, false
	}
	if !fi.ModTime().Before(cutoff) {
		return 0, false
	}
	if err := os.Remove(path); err != nil {
		return 0, false
	}
	return fi.Size(), true
}

// lastBytesLineAligned 取 data 最后 keep 字节，从第一个换行后截断，
// 免得截出来的第一行是半截。
func lastBytesLineAligned(data []byte, keep int64) []byte {
	if int64(len(data)) <= keep {
		return data
	}
	tail := data[int64(len(data))-keep:]
	if i := bytes.IndexByte(tail, '\n'); i >= 0 {
		tail = tail[i+1:]
	}
	return tail
}

// readLogTail 只读文件最后 keepSize + 4KB 字节（行边界在调用方对齐）：
// daemon.log 可能在两次重启之间长到几十 MB，整文件读进内存是浪费。
func readLogTail(path string, keepSize int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	start := fi.Size() - keepSize - 4096
	if start < 0 {
		start = 0
	}
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return nil, err
	}
	return io.ReadAll(f)
}

// truncateLogFile 把超过上限的普通日志文件截断到最后 200KB（按行边界）。
// 文件不存在或未超限返回 false，不报错。
func truncateLogFile(path string) (bool, error) {
	fi, err := os.Stat(path)
	if err != nil || fi.Size() <= managerLogMaxSize {
		return false, nil
	}
	data, err := readLogTail(path, managerLogKeepSize)
	if err != nil {
		return false, err
	}
	// 读尾部期间文件可能已被别处截过：按当前实际大小再判一次，
	// 不能拿读到的尾部长度当文件大小（尾部最多只有 200KB+4KB）。
	if fi, err := os.Stat(path); err != nil || fi.Size() <= managerLogMaxSize {
		return false, nil
	}
	if err := os.WriteFile(path, lastBytesLineAligned(data, managerLogKeepSize), 0o644); err != nil {
		return false, err
	}
	return true, nil
}

// truncateManagerLog 截断 daemon.log（守护进程正写着的那份）：
// 先读尾部、原子重命名换新文件、再重开句柄换回来，全程持 logMu，
// 与 reloadConfigFromDisk 的换日志路径互斥。重命名与换句柄之间有
// 个毫秒级窗口，期间守护进程的日志写进已删的旧 inode 会丢一两行——
// 诊断日志，窗口极小，可接受；换句柄失败时往 stderr 补一句，别静默。
func (d *Daemon) truncateManagerLog(path string) (bool, error) {
	fi, err := os.Stat(path)
	if err != nil || fi.Size() <= managerLogMaxSize {
		return false, nil
	}
	d.logMu.Lock()
	defer d.logMu.Unlock()
	if fi, err := os.Stat(path); err != nil || fi.Size() <= managerLogMaxSize {
		return false, nil
	}
	data, err := readLogTail(path, managerLogKeepSize)
	if err != nil {
		return false, err
	}
	// 读尾部期间文件可能已被别处截过：按当前实际大小再判一次，
	// 不能拿读到的尾部长度当文件大小（尾部最多只有 200KB+4KB）。
	if fi, err := os.Stat(path); err != nil || fi.Size() <= managerLogMaxSize {
		return false, nil
	}
	tmp := path + ".trim"
	if err := os.WriteFile(tmp, lastBytesLineAligned(data, managerLogKeepSize), 0o644); err != nil {
		return false, err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return false, err
	}
	f, err := openLogFile(path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "管理器日志截断后重开失败（后续日志可能丢失）: %v\n", err)
		return false, err
	}
	d.installManagerLog(f)
	return true, nil
}

// cleanupLogs 跑一次日志清理（每天那次调用；调用方须已确认开关打开）。
// 立即清理不走这里，走 truncateAllLogs（全部截断，不看天数）。
// 只删 .log 文件：各服务/任务解析出的日志文件 + 统一目录下残留的 *.log
// （覆盖已删服务/任务的孤儿日志）；daemon.log 与 boot.log 不走删除，
// 只走截断（守护进程一直在写，按天数删不掉）。ayu.json、运行状态、
// 非 .log 文件、服务工作目录里的其他文件一律不动。
func (d *Daemon) cleanupLogs(cfg Config) LogCleanupResult {
	d.cleanupMu.Lock()
	defer d.cleanupMu.Unlock()
	var res LogCleanupResult
	// 天数再钳一次（防御性）：内存里的配置正常恒为 1–365，
	// 但万一哪天是 0，cutoff 就是现在，全部日志会被误删——绝不能发生。
	days := cfg.LogCleanupDays
	if days < 1 || days > 365 {
		days = 30
	}
	cutoff := time.Now().AddDate(0, 0, -days)
	seen := map[string]bool{}
	consider := func(path string) {
		if path == "" || seen[path] {
			return
		}
		seen[path] = true
		if freed, ok := deleteExpiredLog(path, cutoff); ok {
			res.Deleted++
			res.Freed += freed
		}
	}
	for _, s := range cfg.Services {
		consider(serviceLogPath(d.paths, cfg, s))
	}
	for _, t := range cfg.Tasks {
		consider(taskLogPath(d.paths, cfg, t.ID))
	}
	mgrDir := managerLogDir(d.paths, cfg)
	for _, dir := range d.logSweepDirs(cfg) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			name := e.Name()
			if !strings.HasSuffix(strings.ToLower(name), ".log") {
				continue
			}
			// daemon.log / boot.log 只截断不删除。
			if name == "daemon.log" || name == "boot.log" {
				continue
			}
			consider(filepath.Join(dir, name))
		}
	}
	if ok, err := d.truncateManagerLog(filepath.Join(mgrDir, "daemon.log")); err != nil {
		d.lg.Printf("截断 daemon.log 失败: %v", err)
	} else if ok {
		res.Truncated++
	}
	if ok, err := truncateLogFile(filepath.Join(mgrDir, "boot.log")); err != nil {
		d.lg.Printf("截断 boot.log 失败: %v", err)
	} else if ok {
		res.Truncated++
	}
	return res
}

// truncateOneLog 把一个普通日志文件截断到 0 字节：只认 .log 普通文件，
// 不存在、是目录、已经是空文件都返回 false（不计入结果）。
// 截断到 0 不删文件——跑着的服务正拿着 O_APPEND 句柄当 stdout/stderr，
// 删文件腾不出空间（子进程继续往已删的 inode 写），截断才真腾空间，
// 且 O_APPEND 写每次都定位到文件尾，截断后继续写是安全的。
// 截断失败返回 error，调用方记日志后继续清别的。
func truncateOneLog(path string) (freed int64, truncated bool, err error) {
	if path == "" || !strings.HasSuffix(strings.ToLower(path), ".log") {
		return 0, false, nil
	}
	fi, err := os.Stat(path)
	if err != nil || fi.IsDir() || fi.Size() == 0 {
		return 0, false, nil
	}
	if err := os.Truncate(path, 0); err != nil {
		return 0, false, err
	}
	return fi.Size(), true, nil
}

// truncateManagerLogToZero 把 daemon.log 截断到 0 字节：持 logMu，
// 与换日志路径互斥；句柄是 O_APPEND，截断后继续写落在文件头。
func (d *Daemon) truncateManagerLogToZero(path string) (freed int64, truncated bool, err error) {
	d.logMu.Lock()
	defer d.logMu.Unlock()
	fi, err := os.Stat(path)
	if err != nil || fi.IsDir() || fi.Size() == 0 {
		return 0, false, nil
	}
	if err := os.Truncate(path, 0); err != nil {
		return 0, false, err
	}
	return fi.Size(), true, nil
}

// truncateAllLogs 是“立即清理一次”：把清理范围内的全部日志文件立刻
// 截断到 0 字节，不看天数、不看大小。文件仍在、内容清零。
// 只截断 .log 文件：各服务/任务解析出的日志文件 + 统一目录下残留的
// *.log（覆盖已删服务/任务的孤儿日志）+ daemon.log / boot.log。
// ayu.json、运行状态、非 .log 文件、服务工作目录里的其他文件一律不动。
// 自动清理（cleanupLogs）不走这里，仍按天数删过期日志。
func (d *Daemon) truncateAllLogs(cfg Config) LogCleanupResult {
	d.cleanupMu.Lock()
	defer d.cleanupMu.Unlock()
	var res LogCleanupResult
	seen := map[string]bool{}
	mgrDir := managerLogDir(d.paths, cfg)
	daemonLog := filepath.Join(mgrDir, "daemon.log")
	consider := func(path string) {
		if path == "" || seen[path] {
			return
		}
		seen[path] = true
		if path == daemonLog {
			freed, ok, err := d.truncateManagerLogToZero(path)
			if err != nil {
				d.lg.Printf("截断日志失败 %s: %v", path, err)
			} else if ok {
				res.Truncated++
				res.Freed += freed
			}
			return
		}
		freed, ok, err := truncateOneLog(path)
		if err != nil {
			d.lg.Printf("截断日志失败 %s: %v", path, err)
		} else if ok {
			res.Truncated++
			res.Freed += freed
		}
	}
	for _, s := range cfg.Services {
		consider(serviceLogPath(d.paths, cfg, s))
	}
	for _, t := range cfg.Tasks {
		consider(taskLogPath(d.paths, cfg, t.ID))
	}
	for _, dir := range d.logSweepDirs(cfg) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			name := e.Name()
			if !strings.HasSuffix(strings.ToLower(name), ".log") {
				continue
			}
			consider(filepath.Join(dir, name))
		}
	}
	return res
}

// maybeCleanupLogs 是监督循环里的每天清理门：开关关着不跑；
// 上次清理不到 24 小时不跑；从没清过或超过 24 小时就跑一次。
// 只做一次时间比较，不到点时零开销；跑完把时间记进 state，
// 守护进程重启后接着算，不重复清。
func (d *Daemon) maybeCleanupLogs(cfg Config) {
	if !cfg.LogCleanupEnabled {
		return
	}
	d.mu.Lock()
	last := d.lastLogCleanupUnix
	d.mu.Unlock()
	if last != 0 && time.Since(time.Unix(last, 0)) < logCleanupInterval {
		return
	}
	res := d.cleanupLogs(cfg)
	d.mu.Lock()
	d.lastLogCleanupUnix = time.Now().Unix()
	d.mu.Unlock()
	d.saveState()
	if res.Deleted > 0 || res.Freed > 0 || res.Truncated > 0 {
		d.lg.Printf("日志自动清理：删 %d 个过期日志，释放 %d 字节，截断 %d 个管理器日志", res.Deleted, res.Freed, res.Truncated)
	}
}

// cmdCleanupLogsNow 是“立即清理一次”：不看开关、不看天数，
// 把清理范围内的全部日志立刻截断到 0 字节（文件仍在）。
// 清完把时间记下来，每天那次顺延。
func (d *Daemon) cmdCleanupLogsNow(_ Request) Response {
	res := d.truncateAllLogs(d.snapshot())
	d.mu.Lock()
	d.lastLogCleanupUnix = time.Now().Unix()
	d.mu.Unlock()
	d.saveState()
	if res.Truncated > 0 {
		d.lg.Printf("手动清理日志：截断 %d 个日志，释放 %d 字节", res.Truncated, res.Freed)
	}
	return okData("已清理", res)
}

func (d *Daemon) cmdSetLogCleanup(r Request) Response {
	var s logCleanupSetting
	if len(r.Data) > 0 {
		if err := json.Unmarshal(r.Data, &s); err != nil {
			return Response{Msg: "清理设定格式错误: " + err.Error()}
		}
	}
	if s.Days != nil && (*s.Days < 1 || *s.Days > 365) {
		return Response{Msg: "保留天数只能是 1-365 天"}
	}
	err := d.mutate(func(c *Config) error {
		if s.Enabled != nil {
			c.LogCleanupEnabled = *s.Enabled
		}
		if s.Days != nil {
			c.LogCleanupDays = *s.Days
		}
		return nil
	})
	if err != nil {
		return result("保存清理设定失败", err)
	}
	return okMsg("已保存")
}

// configBackupDir 是配置备份目录：<Root>/备份（配置的同级目录）。
func (d *Daemon) configBackupDir() string {
	return filepath.Join(d.paths.Root, "备份")
}

// validBackupName 校验备份名：只认本目录下的 ayu-*.json，
// 拒绝一切带路径分隔符的名字，免得 restore/delete 被带到别的目录。
func validBackupName(name string) error {
	if name == "" || strings.ContainsAny(name, "/\\") || name == "." || name == ".." ||
		!strings.HasPrefix(name, "ayu-") || !strings.HasSuffix(name, ".json") {
		return fmt.Errorf("备份名不合法: %s", name)
	}
	return nil
}

func (d *Daemon) listConfigBackups() ([]ConfigBackup, error) {
	entries, err := os.ReadDir(d.configBackupDir())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []ConfigBackup{}, nil
		}
		return nil, err
	}
	out := []ConfigBackup{}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if err := validBackupName(name); err != nil {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		out = append(out, ConfigBackup{Name: name, Time: info.ModTime().Unix(), Size: info.Size()})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Time != out[j].Time {
			return out[i].Time > out[j].Time
		}
		return out[i].Name > out[j].Name
	})
	return out, nil
}

// createConfigBackup 把当前 ayu.json 存一份（精确字节拷贝），
// 只保留最新 10 份，多的删最旧的。磁盘上的配置若已损坏（解析不过），
// 拒绝备份——备份一份坏配置没有意义，守护进程内存里的配置仍是好的。
func (d *Daemon) createConfigBackup() ([]ConfigBackup, error) {
	dir := d.configBackupDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	src, err := d.paths.ConfigFileStrict()
	if err != nil {
		return nil, fmt.Errorf("定位配置文件失败: %w", err)
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return nil, fmt.Errorf("读当前配置失败: %w", err)
	}
	var c Config
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("当前配置文件已损坏，先修复再备份: %w", err)
	}
	name := "ayu-" + time.Now().Format("20060102-150405") + ".json"
	// 同秒连点两次会撞名，顺延 -2、-3… 后缀。Stat 出“不存在”以外的
	// 错误（比如目录突然不可读）时直接报错，别死循环一直试新名字。
	for i := 2; ; i++ {
		_, err := os.Stat(filepath.Join(dir, name))
		if err == nil {
			name = fmt.Sprintf("ayu-%s-%d.json", time.Now().Format("20060102-150405"), i)
			continue
		}
		if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("检查备份名失败: %w", err)
		}
		break
	}
	if err := store.WriteBytes(filepath.Join(dir, name), data); err != nil {
		return nil, err
	}
	list, err := d.listConfigBackups()
	if err != nil {
		return nil, err
	}
	if len(list) > maxConfigBackups {
		for _, b := range list[maxConfigBackups:] {
			_ = os.Remove(filepath.Join(dir, b.Name))
		}
	}
	return d.listConfigBackups()
}

// restoreConfigBackup 恢复一份备份：先解析成合法配置（解析不过就拒绝），
// 再写回配置路径、走 reload 重载。写盘与重载之间若有并发的配置写入，
// 以 reload 读到的为准——恢复是用户主动点的罕见操作，不另加锁。
func (d *Daemon) restoreConfigBackup(name string) error {
	if err := validBackupName(name); err != nil {
		return err
	}
	data, err := os.ReadFile(filepath.Join(d.configBackupDir(), name))
	if err != nil {
		return fmt.Errorf("读不到这份备份: %w", err)
	}
	var c Config
	if err := json.Unmarshal(data, &c); err != nil {
		return fmt.Errorf("这份备份已损坏（不是合法配置），拒绝恢复: %w", err)
	}
	cfgPath, err := d.paths.ConfigFileStrict()
	if err != nil {
		return err
	}
	if err := store.WriteBytes(cfgPath, data); err != nil {
		return err
	}
	if err := d.reloadConfigFromDisk(); err != nil {
		return fmt.Errorf("已写回备份，但重载配置失败: %w", err)
	}
	d.kick()
	return nil
}

func (d *Daemon) deleteConfigBackup(name string) error {
	if err := validBackupName(name); err != nil {
		return err
	}
	return os.Remove(filepath.Join(d.configBackupDir(), name))
}

func (d *Daemon) cmdConfigBackup(_ Request) Response {
	list, err := d.createConfigBackup()
	if err != nil {
		return result("备份失败", err)
	}
	return okData("已备份", list)
}

func (d *Daemon) cmdConfigBackups(_ Request) Response {
	list, err := d.listConfigBackups()
	if err != nil {
		return result("读备份列表失败", err)
	}
	return okData("", list)
}

func (d *Daemon) cmdConfigRestore(r Request) Response {
	name := d.arg(r, 0)
	if name == "" {
		return Response{Msg: "缺少备份名"}
	}
	if err := d.restoreConfigBackup(name); err != nil {
		return Response{Msg: err.Error()}
	}
	return okMsg("已恢复配置")
}

func (d *Daemon) cmdConfigBackupDel(r Request) Response {
	name := d.arg(r, 0)
	if name == "" {
		return Response{Msg: "缺少备份名"}
	}
	if err := d.deleteConfigBackup(name); err != nil {
		return Response{Msg: err.Error()}
	}
	return okMsg("已删除备份")
}
