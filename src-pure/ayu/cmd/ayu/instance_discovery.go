package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"ayu/internal/store"
)

type directorySelection struct {
	Root string `json:"root"`
}
type daemonProcess struct {
	PID              int
	Start, Root, Exe string
}

func canonicalRoot(root string) string {
	root = filepath.Clean(root)
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		return resolved
	}
	return root
}
func selectionFile(exe string, uid int) string {
	return exe + ".last-dir." + strconv.Itoa(uid) + ".json"
}

// storageBackupFile 是存储定位文件的异地备份路径：与 .last-dir 同目录
// （二进制旁），文件名里带 Root 的哈希、一个 Root 一份备份，免得
// A 目录的备份把 B 目录的定位恢复回来。定位文件每次写入都同步这份
// 备份，定位缺失/损坏时优先用它恢复，恢复不了才 fail-closed。
func storageBackupFile(exe string, uid int, root string) string {
	sum := sha256.Sum256([]byte(canonicalRoot(root)))
	return exe + ".storage-backup." + strconv.Itoa(uid) + "." + hex.EncodeToString(sum[:6]) + ".json"
}

func currentStorageBackupFile(p Paths) (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return storageBackupFile(exe, os.Geteuid(), p.Root), nil
}

// customStorageMarkerFile 是“曾经设过自定义存储目录”的标记文件路径
// （1.0.109 起，audit #5 A-P1-1 的残留边界）：与定位备份同款位置
// （二进制旁）、同款命名（带 UID 与 Root 哈希，一个 Root 一份），
// 内容记着是哪个 Root、自定义目录是哪个。定位文件与备份都在 Root
// 里，丢了就都没了；这份标记在二进制旁，独立于它俩——定位+备份
// 全丢时，靠它判断 Root 下那份旧配置是真正的老用户配置，还是
// 迁移后留下的残留。
//
// 边界（A6-P2-19）：标记与定位备份住在同一个目录、同生同死——
// App 重装/二进制重解到新路径、二进制旁目录被清理时，两者一起没；
// 标记真正多出来的保护只有一个窄窗口：定位丢失、且备份单独损坏/
// 指向已删目录、但标记完好。第二副本必须换位置才有独立意义（放回
// Root 内等于把“独立信号”放回它要防的那个目录，同样不是独立），
// 本次不做第二副本。
func customStorageMarkerFile(exe string, uid int, root string) string {
	sum := sha256.Sum256([]byte(canonicalRoot(root)))
	return exe + ".custom-storage." + strconv.Itoa(uid) + "." + hex.EncodeToString(sum[:6]) + ".json"
}

func currentCustomStorageMarkerFile(p Paths) (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return customStorageMarkerFile(exe, os.Geteuid(), p.Root), nil
}

// customStorageMarker 是标记文件的内容。
type customStorageMarker struct {
	Root       string `json:"root"`
	StorageDir string `json:"storage_dir"`
}

// writeCustomStorageMarker 写“设过自定义目录”标记：storage set
// 迁到自定义目录时调。写失败只返回错误，由调用方决定是记一笔
// 还是报错——定位本身不受影响。
func writeCustomStorageMarker(p Paths, dir string) error {
	path, err := currentCustomStorageMarkerFile(p)
	if err != nil {
		return err
	}
	return store.WriteJSON(path, customStorageMarker{Root: canonicalRoot(p.Root), StorageDir: dir})
}

// writeCustomStorageMarkerTmp 预写自定义目录标记的临时文件（A7-P2-5）：
// 与 writeCustomStorageMarker 同内容，调用方在提交段内只做改名。
func writeCustomStorageMarkerTmp(p Paths, dir string) (string, error) {
	path, err := currentCustomStorageMarkerFile(p)
	if err != nil {
		return "", err
	}
	data, err := json.MarshalIndent(customStorageMarker{Root: canonicalRoot(p.Root), StorageDir: dir}, "", "  ")
	if err != nil {
		return "", err
	}
	return store.WriteTempFile(filepath.Dir(path), data)
}

// removeCustomStorageMarker 删标记：迁回默认布局时调——配置又
// 回到 <Root>/配置/ayu.json，旧配置认领分支该恢复正常；标记
// 留着会把当前配置误判成残留。
func removeCustomStorageMarker(p Paths) error {
	path, err := currentCustomStorageMarkerFile(p)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// readCustomStorageMarker 读标记：与定位备份同款安全检查（不是
// 普通文件、属主不对、Root 对不上都不信）。文件不存在返回
// （空标记，nil）；内容无效返回错误。调用方必须用
// lookupCustomStorageMarker 区分“不存在”与“存在但损坏”——
// 后者是 fail-closed 信号，绝不能按“没有标记”处理（A6-P1-5）。
func readCustomStorageMarker(p Paths) (customStorageMarker, error) {
	path, err := currentCustomStorageMarkerFile(p)
	if err != nil {
		return customStorageMarker{}, err
	}
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return customStorageMarker{}, nil
	}
	if err != nil {
		return customStorageMarker{}, err
	}
	if !fi.Mode().IsRegular() {
		return customStorageMarker{}, fmt.Errorf("自定义目录标记不是普通文件: %s", path)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); !ok || st.Uid != uint32(os.Geteuid()) {
		return customStorageMarker{}, fmt.Errorf("自定义目录标记所属用户不匹配: %s", path)
	}
	var m customStorageMarker
	if err := store.ReadJSON(path, &m); err != nil {
		return customStorageMarker{}, fmt.Errorf("自定义目录标记读取失败: %w", err)
	}
	if m.Root != "" && m.Root != canonicalRoot(p.Root) {
		return customStorageMarker{}, fmt.Errorf("自定义目录标记属于别的目录 %s", m.Root)
	}
	return m, nil
}

// customMarkerState 是标记文件的三种状态（A6-P1-5）：缺失与损坏必须
// 分开——标记是 fail-closed 安全信号，“文件存在但读不出来”时安全
// 默认是“当作有标记、拒绝认领”，绝不能像 1.0.109 那样吞掉当成没标记。
type customMarkerState int

const (
	markerAbsent  customMarkerState = iota // 标记文件根本不存在：确实没设过自定义目录
	markerPresent                          // 标记存在且内容有效
	markerBad                              // 标记文件存在但不可读/内容无效：fail-closed
)

// lookupCustomStorageMarker 区分“没有标记”与“标记存在但损坏”：
// absent 时返回空标记与 nil 错误；present 时返回标记内容；bad 时
// 返回的 error 里带标记文件路径与损坏原因，供调用方 fail-closed
// 报错（指明标记路径与 storage set 指引）或自愈重写。
func lookupCustomStorageMarker(p Paths) (customStorageMarker, customMarkerState, error) {
	path, err := currentCustomStorageMarkerFile(p)
	if err != nil {
		return customStorageMarker{}, markerBad, err
	}
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return customStorageMarker{}, markerAbsent, nil
	} else if err != nil {
		return customStorageMarker{}, markerBad, fmt.Errorf("自定义目录标记不可用 %s: %w", path, err)
	}
	m, err := readCustomStorageMarker(p)
	if err != nil {
		return customStorageMarker{}, markerBad, fmt.Errorf("自定义目录标记已损坏/不可读 %s: %w", path, err)
	}
	if m.StorageDir == "" {
		return customStorageMarker{}, markerBad, fmt.Errorf("自定义目录标记已损坏/不可读 %s：内容里没有自定义目录", path)
	}
	return m, markerPresent, nil
}

// storageLocatorBackup 是备份文件的内容：定位本身 + 它属于哪个 Root，
// 读备份时双重核对（文件名已按 Root 区分，这里再验一次）。
type storageLocatorBackup struct {
	StorageDir string `json:"storage_dir"`
	Layout     string `json:"layout,omitempty"`
	Root       string `json:"root"`
}

// writeStorageLocatorBackup 把定位备份写到二进制旁。调用方在定位
// 文件本身落盘成功后调它；备份写失败只返回错误，由调用方决定是
// 记一笔还是报错——定位本身不受影响。
func writeStorageLocatorBackup(p Paths, loc storageLocator) error {
	path, err := currentStorageBackupFile(p)
	if err != nil {
		return err
	}
	return store.WriteJSON(path, storageLocatorBackup{StorageDir: loc.StorageDir, Layout: loc.Layout, Root: canonicalRoot(p.Root)})
}

// writeStorageLocatorBackupTmp 预写定位备份的临时文件（A7-P2-5）：
// 内容与 writeStorageLocatorBackup 相同，返回临时文件路径；调用方
// 在提交段内只做改名，不再调 WriteJSON（建临时文件 + fsync + 改名
// + 目录 fsync）冻住全部 IPC。临时文件与备份同目录，改名一定是
// 同文件系统原子操作。
func writeStorageLocatorBackupTmp(p Paths, loc storageLocator) (string, error) {
	path, err := currentStorageBackupFile(p)
	if err != nil {
		return "", err
	}
	data, err := json.MarshalIndent(storageLocatorBackup{StorageDir: loc.StorageDir, Layout: loc.Layout, Root: canonicalRoot(p.Root)}, "", "  ")
	if err != nil {
		return "", err
	}
	return store.WriteTempFile(filepath.Dir(path), data)
}

// removeStorageLocatorBackup 删掉二进制旁的定位备份：迁回默认布局
// （定位文件本身已删）时调它，免得下次定位缺失时把已废弃的旧目录
// 又恢复回来。
func removeStorageLocatorBackup(p Paths) error {
	path, err := currentStorageBackupFile(p)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// readStorageLocatorBackup 读二进制旁的定位备份：文件类型/属主与
// .last-dir 同款安全检查（不是普通文件、属主不对都不信），内容里
// 的 Root 也要与当前 Root 一致。文件不存在返回 ("", nil)。
func readStorageLocatorBackup(p Paths) (storageLocator, error) {
	path, err := currentStorageBackupFile(p)
	if err != nil {
		return storageLocator{}, err
	}
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return storageLocator{}, nil
	}
	if err != nil {
		return storageLocator{}, err
	}
	if !fi.Mode().IsRegular() {
		return storageLocator{}, fmt.Errorf("定位备份不是普通文件: %s", path)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); !ok || st.Uid != uint32(os.Geteuid()) {
		return storageLocator{}, fmt.Errorf("定位备份所属用户不匹配: %s", path)
	}
	var bak storageLocatorBackup
	if err := store.ReadJSON(path, &bak); err != nil {
		return storageLocator{}, fmt.Errorf("定位备份读取失败: %w", err)
	}
	if bak.Root != "" && bak.Root != canonicalRoot(p.Root) {
		return storageLocator{}, fmt.Errorf("定位备份属于别的目录 %s", bak.Root)
	}
	return storageLocator{StorageDir: bak.StorageDir, Layout: bak.Layout}, nil
}
func currentSelectionFile() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return selectionFile(exe, os.Geteuid()), nil
}
func readSelection(path string) (string, error) {
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("目录记录不是普通文件: %s", path)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); !ok || st.Uid != uint32(os.Geteuid()) {
		return "", fmt.Errorf("目录记录所属用户不匹配: %s", path)
	}
	var selection directorySelection
	if err := store.ReadJSON(path, &selection); err != nil {
		return "", fmt.Errorf("目录记录读取失败: %w: %w", err, errSelectionCorrupt)
	}
	if selection.Root == "" || !filepath.IsAbs(selection.Root) {
		return "", fmt.Errorf("目录记录无效: %s: %w", path, errSelectionCorrupt)
	}
	return canonicalRoot(selection.Root), nil
}

// errSelectionCorrupt 标记目录记录的内容损坏（JSON 坏了或 root 无效）。
// 这类损坏可以像 storage.json 一样改名备份后忽略；文件类型/属主问题
// 是安全项，不走这条路，仍要报错。
var errSelectionCorrupt = errors.New("目录记录内容损坏")

// quarantineSelection 把损坏的目录记录改名备份，免得它粘住启动目录解析。
func quarantineSelection(path string) error {
	backup, err := quarantineFile(path)
	if err != nil {
		return fmt.Errorf("目录记录已损坏 %s，且无法备份为 %s: %w", path, backup, err)
	}
	fmt.Fprintf(os.Stderr, "目录记录已损坏 %s，已备份为 %s，重新记录\n", path, backup)
	return nil
}

func rememberDirectory(p Paths) error {
	path, err := currentSelectionFile()
	if err != nil {
		return err
	}
	if _, err := os.Lstat(path); err == nil {
		if _, err = readSelection(path); err != nil {
			if errors.Is(err, errSelectionCorrupt) {
				if qerr := quarantineSelection(path); qerr != nil {
					return qerr
				}
			} else {
				return err
			}
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	root := canonicalRoot(p.Root)
	if old, err := readSelection(path); err == nil && old == root {
		return nil
	}
	if err := store.WriteJSON(path, directorySelection{Root: root}); err != nil {
		return err
	}
	return os.Chmod(path, 0o600)
}

func parseDaemonRoot(pid int, args []string) string {
	var root string
	for i := 1; i < len(args); i++ {
		switch {
		case args[i] == "--dir" || args[i] == "-d":
			if i+1 >= len(args) {
				return ""
			}
			root = args[i+1]
			i++
		case strings.HasPrefix(args[i], "--dir="):
			root = strings.TrimPrefix(args[i], "--dir=")
		case args[i] == "daemon":
			if filepath.IsAbs(root) {
				return canonicalRoot(root)
			}
			// 无 --dir：经 AYU_ROOT 环境变量启动的守护进程
			// （model.go loadPaths 支持它），读该进程的 environ
			// 补认（A7-P2-7）。pid<=0 时不读 environ。
			if pid > 0 {
				if envRoot := daemonRootFromEnviron(pid); filepath.IsAbs(envRoot) {
					return canonicalRoot(envRoot)
				}
			}
			return ""
		default:
			return ""
		}
	}
	return ""
}

// daemonRootFromEnviron 从 /proc/<pid>/environ 读 AYU_ROOT：守护进程
// 也可经环境变量定 Root，无 --dir 时的发现兜底。读不到、或不是
// 绝对路径返回 ""。
func daemonRootFromEnviron(pid int) string {
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/environ")
	if err != nil {
		return ""
	}
	for _, kv := range strings.Split(string(raw), "\x00") {
		if v, ok := strings.CutPrefix(kv, "AYU_ROOT="); ok {
			return v
		}
	}
	return ""
}
func ownDaemonProcesses(exe string) []daemonProcess {
	exe = strings.TrimSuffix(exe, " (deleted)")
	var result []daemonProcess
	for _, pid := range listPIDs() {
		if pid == os.Getpid() {
			continue
		}
		prefix := "/proc/" + strconv.Itoa(pid)
		fi, err := os.Stat(prefix)
		if err != nil {
			continue
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok || st.Uid != uint32(os.Geteuid()) {
			continue
		}
		actual, err := os.Readlink(prefix + "/exe")
		if err != nil || strings.TrimSuffix(actual, " (deleted)") != exe {
			continue
		}
		raw, err := os.ReadFile(prefix + "/cmdline")
		if err != nil {
			continue
		}
		root := parseDaemonRoot(pid, strings.Split(strings.TrimRight(string(raw), "\x00"), "\x00"))
		if root == "" {
			continue
		}
		start := procStartTime(pid)
		if start == "" || !procAlive(pid, start) {
			continue
		}
		result = append(result, daemonProcess{PID: pid, Start: start, Root: root, Exe: exe})
	}
	sort.Slice(result, func(i, j int) bool { return result[i].PID < result[j].PID })
	return result
}
func discoverSelectedRoot() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	roots := map[string]bool{}
	for _, p := range ownDaemonProcesses(exe) {
		roots[p.Root] = true
	}
	saved, readErr := readSelection(selectionFile(exe, os.Geteuid()))
	if errors.Is(readErr, errSelectionCorrupt) {
		// 损坏的记录直接粘住启动：隔离备份后当作无记录，
		// 备份失败才报错（fail-closed，但说清文件路径）。
		if qerr := quarantineSelection(selectionFile(exe, os.Geteuid())); qerr != nil {
			return "", qerr
		}
		saved, readErr = "", nil
	}
	if len(roots) == 1 {
		for root := range roots {
			return root, nil
		}
	}
	if saved != "" && (len(roots) == 0 || roots[saved]) {
		return saved, nil
	}
	if len(roots) > 1 {
		return "", fmt.Errorf("发现多个不同目录的管理实例，请用 --dir 选择；未启动新守护进程")
	}
	return saved, readErr
}
func sameManagedDirectory(a, b string) bool {
	if canonicalRoot(a) == canonicalRoot(b) {
		return true
	}
	pa, pb := Paths{Root: a}, Paths{Root: b}
	ca, ea := pa.ConfigFileStrict()
	cb, eb := pb.ConfigFileStrict()
	if ea != nil || eb != nil {
		// 定位文件损坏等情况读不到配置：按“同一目录”保守处理，
		// 别把指向同一份配置的两个守护进程判成不同实例放过（G-P2-61）。
		return true
	}
	return canonicalRoot(ca) == canonicalRoot(cb)
}
func socketOwnerPID(sock string) (int, error) {
	conn, err := net.DialTimeout("unix", sock, 300*time.Millisecond)
	if err != nil {
		return 0, err
	}
	defer conn.Close()
	cred, err := unixPeerCred(conn)
	if err != nil {
		return 0, err
	}
	if cred.Uid != uint32(os.Geteuid()) {
		return 0, fmt.Errorf("管理进程所属用户不匹配")
	}
	return int(cred.Pid), nil
}
func retireDuplicateDaemons(p Paths, keepPID int) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	for _, candidate := range ownDaemonProcesses(exe) {
		if candidate.PID == keepPID || !sameManagedDirectory(p.Root, candidate.Root) {
			continue
		}
		// Revalidate identity and birth time immediately before a PID-only signal.
		if !procAlive(candidate.PID, candidate.Start) {
			continue
		}
		actual, e := os.Readlink("/proc/" + strconv.Itoa(candidate.PID) + "/exe")
		if e != nil || strings.TrimSuffix(actual, " (deleted)") != candidate.Exe {
			continue
		}
		if err := syscall.Kill(candidate.PID, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
			return fmt.Errorf("旧管理进程 %d 退出失败: %w", candidate.PID, err)
		}
		deadline := time.Now().Add(5 * time.Second)
		for procAlive(candidate.PID, candidate.Start) && time.Now().Before(deadline) {
			time.Sleep(50 * time.Millisecond)
		}
		// SIGTERM 5 秒还不退：补 SIGKILL 再等 2 秒，僵住的旧守护
		// 进程不能让新守护进程起不来。
		if procAlive(candidate.PID, candidate.Start) {
			_ = syscall.Kill(candidate.PID, syscall.SIGKILL)
			deadline = time.Now().Add(2 * time.Second)
			for procAlive(candidate.PID, candidate.Start) && time.Now().Before(deadline) {
				time.Sleep(50 * time.Millisecond)
			}
		}
		if procAlive(candidate.PID, candidate.Start) {
			return fmt.Errorf("旧管理进程 %d 尚未退出，未另起守护进程", candidate.PID)
		}
	}
	return nil
}
func acquireLaunchGuard(p Paths) (net.Listener, error) {
	address := p.Sock() + "-launch"
	// 30 秒：放得下一次完整启动——quit 等 5 秒 + 每个旧守护进程退避
	// 7 秒 + 拉起后等 pong 5 秒。12 秒时带一个僵住旧守护进程的
	// 正常冷启动就会被误判“已有启动操作进行中”。
	deadline := time.Now().Add(30 * time.Second)
	for {
		ln, err := listenLaunchGuardOnce(address)
		if err == nil {
			return ln, nil
		}
		if !errors.Is(err, errLaunchGuardBusy) {
			return nil, err
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("已有启动操作进行中，请稍后打开面板")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

var errLaunchGuardBusy = errors.New("launch guard busy")

// listenLaunchGuardOnce 抢一次启动守卫。文件系统 socket 的残留文件
// （上一任已死）拨不通就清掉重抢；抽象 socket（@ 开头，生产环境
// 的守卫就是这种）内核随监听关闭自动回收，不存在残留文件，
// EADDRINUSE 就是真有人在启动，直接判忙。
func listenLaunchGuardOnce(address string) (net.Listener, error) {
	ln, err := net.Listen("unix", address)
	if err == nil {
		return ln, nil
	}
	if !errors.Is(err, syscall.EADDRINUSE) {
		return nil, err
	}
	if strings.HasPrefix(address, "@") {
		return nil, errLaunchGuardBusy
	}
	if conn, derr := net.DialTimeout("unix", address, time.Second); derr == nil {
		_ = conn.Close()
		return nil, errLaunchGuardBusy
	}
	if rerr := os.Remove(address); rerr != nil {
		return nil, errLaunchGuardBusy
	}
	// 残留文件已清：立即再抢一次，抢到就返回，抢不到继续判忙。
	ln, err = net.Listen("unix", address)
	if err == nil {
		return ln, nil
	}
	if !errors.Is(err, syscall.EADDRINUSE) {
		return nil, err
	}
	return nil, errLaunchGuardBusy
}
