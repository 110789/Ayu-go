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

// defaultRoot 是默认管理目录（与 Java 的 DaemonManager.FIXED_ROOT
// 同值）：边车文件一律写进“守护进程所管的 Root”；无 --dir 启动时
// 的发现流程只认默认 Root 里的选择文件当锚点。var 不是 const，
// 供测试覆盖（测试里指到临时目录，不碰真机路径）。
// 1.0.153：默认 Root 搬进 App 设备加密区（/data/user_de/0/...），
// 解锁前就能读、卸载时系统自动删，/data/local/tmp 里不再有
// Ayu-go 自己的东西。旧的 /tmp 默认 Root 见 legacyDefaultRoot，
// 只在 1.0.153 的迁移与发现回退里认它。
var defaultRoot = "/data/user_de/0/com.ayugo.manager/Ayu-go-app"

// legacyDefaultRoot 是 1.0.152 及之前的默认管理目录
// （/data/local/tmp/Ayu-go-app）：只在 1.0.153 的 DE 迁移与
// 发现回退里认它，新代码一律用 defaultRoot。
var legacyDefaultRoot = "/data/local/tmp/Ayu-go-app"

// legacyBootBinaryPath 是 1.0.152 及之前的开机二进制
// （/data/local/tmp/Ayu-go）：DE 迁移成功后删掉它（见
// migrate_de_153.go；开机脚本还指着它时先留着，等 App
// 重写脚本后再由 App 删）。新代码一律用 DE 二进制路径。
var legacyBootBinaryPath = "/data/local/tmp/Ayu-go"

// sidecarDir 是边车文件在 Root 里的目录（1.0.152 起：
// <Root>/运行状态/，与 state.json / storage.json 同目录；
// 1.0.151 时这些文件直接放在 Root 下，迁移见 migrate_layout_152.go）。
func sidecarDir(root string) string {
	return filepath.Join(root, "运行状态")
}

// legacySelectionFilePath 是 1.0.151 版选择文件在 Root 下的旧路径
// （直接放在 Root 里）：只在 1.0.152 的迁移与过渡读取里用，
// 新代码一律写 sidecarDir 里的新路径。
func legacySelectionFilePath(root string, uid int) string {
	return filepath.Join(root, "Ayu-go.last-dir."+strconv.Itoa(uid)+".json")
}

// legacyStorageBackupFilePath 是 1.0.151 版定位备份在 Root 下的旧路径
// （直接放在 Root 里）：只在 1.0.152 的过渡读取里用，
// 新代码一律写 sidecarDir 里的新路径。
func legacyStorageBackupFilePath(root string, uid int) string {
	sum := sha256.Sum256([]byte(canonicalRoot(root)))
	return filepath.Join(root, "Ayu-go.storage-backup."+strconv.Itoa(uid)+"."+hex.EncodeToString(sum[:6])+".json")
}

// legacyCustomStorageMarkerPath 是 1.0.151 版自定义目录标记在 Root 下的
// 旧路径（直接放在 Root 里）：只在 1.0.152 的过渡读取里用，
// 新代码一律写 sidecarDir 里的新路径。
func legacyCustomStorageMarkerPath(root string, uid int) string {
	sum := sha256.Sum256([]byte(canonicalRoot(root)))
	return filepath.Join(root, "Ayu-go.custom-storage."+strconv.Itoa(uid)+"."+hex.EncodeToString(sum[:6])+".json")
}

// selectionFilePath 是选择文件在 Root 里的完整路径（1.0.152：
// 放在 Root/运行状态/ 里；1.0.151 时直接放在 Root 下）：
// 文件名与旧的 <二进制>.last-dir.<uid>.json 同名，内容格式不变 {"root": ...}。
func selectionFilePath(root string, uid int) string {
	return filepath.Join(sidecarDir(root), "Ayu-go.last-dir."+strconv.Itoa(uid)+".json")
}

// storageBackupFilePath 是存储定位文件的备份路径（1.0.152：
// 放在 Root/运行状态/ 里；1.0.151 时直接放在 Root 下）：
// 文件名仍带 Root 哈希、一个 Root 一份，免得 A 目录的备份把
// B 目录的定位恢复回来。
// 取舍（1.0.151 明确记录）：备份与定位文件现在同目录，备份只防
// 定位文件本身损坏/丢失（文件级），不再防 Root 级删除——Root
// 整个被删时备份也一起没了，自定义存储目录还在也恢复不了，只能
// fail-closed 走 storage set 指引。定位文件每次写入仍同步这份备份。
func storageBackupFilePath(root string, uid int) string {
	sum := sha256.Sum256([]byte(canonicalRoot(root)))
	return filepath.Join(sidecarDir(root), "Ayu-go.storage-backup."+strconv.Itoa(uid)+"."+hex.EncodeToString(sum[:6])+".json")
}

func currentStorageBackupFile(p Paths) (string, error) {
	return storageBackupFilePath(p.Root, os.Geteuid()), nil
}

// storageBackupFileForRead 是定位备份的读路径：新路径（运行状态/）
// 优先，没有再认 1.0.151 的 Root 直放旧路径（过渡读取，见
// readStorageLocatorBackup）；新旧都没有时返回新路径，调用方按
// “不存在”处理。写路径一律用 currentStorageBackupFile（新路径）。
func storageBackupFileForRead(p Paths) (string, error) {
	path, err := currentStorageBackupFile(p)
	if err != nil {
		return "", err
	}
	if _, err := os.Lstat(path); err == nil {
		return path, nil
	}
	if legacy := legacyStorageBackupFilePath(p.Root, os.Geteuid()); legacy != path {
		if _, err := os.Lstat(legacy); err == nil {
			return legacy, nil
		}
	}
	return path, nil
}

// customStorageMarkerPath 是“曾经设过自定义存储目录”的标记文件路径
// （1.0.152：放在 Root/运行状态/ 里；1.0.151 时直接放在 Root 下）：
// 文件名带 UID 与 Root 哈希，一个 Root 一份，内容记着是哪个 Root、
// 自定义目录是哪个。
// 定位文件与备份都在 Root 里，丢了就都没了；这份标记现在也进了
// Root——取舍（1.0.151 明确记录）：标记的独立信号只剩文件级
// （定位+备份单独损坏/丢失时标记还在，能判断残留）；Root 整个被
// 删时标记也一起没了，但那时 Root 下的旧配置也没了，没什么可误判
// 的。二进制旁目录被清理/重装/重解时标记不再跟着丢（1.0.151 前的
// 窄窗口问题反而修了）。定位+备份全丢时，仍靠它判断 Root 下那份
// 旧配置是真正的老用户配置，还是迁移后留下的残留。
func customStorageMarkerPath(root string, uid int) string {
	sum := sha256.Sum256([]byte(canonicalRoot(root)))
	return filepath.Join(sidecarDir(root), "Ayu-go.custom-storage."+strconv.Itoa(uid)+"."+hex.EncodeToString(sum[:6])+".json")
}

func currentCustomStorageMarkerFile(p Paths) (string, error) {
	return customStorageMarkerPath(p.Root, os.Geteuid()), nil
}

// customStorageMarkerFileForRead 是自定义目录标记的读路径：新路径
// （运行状态/）优先，没有再认 1.0.151 的 Root 直放旧路径（过渡读取，
// 见 storageBackupFileForRead）；新旧都没有时返回新路径，调用方按
// “不存在”处理。写/删一律用 currentCustomStorageMarkerFile（新路径）。
func customStorageMarkerFileForRead(p Paths) (string, error) {
	path, err := currentCustomStorageMarkerFile(p)
	if err != nil {
		return "", err
	}
	if _, err := os.Lstat(path); err == nil {
		return path, nil
	}
	if legacy := legacyCustomStorageMarkerPath(p.Root, os.Geteuid()); legacy != path {
		if _, err := os.Lstat(legacy); err == nil {
			return legacy, nil
		}
	}
	return path, nil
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
	path, err := customStorageMarkerFileForRead(p)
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
	path, err := customStorageMarkerFileForRead(p)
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

// writeStorageLocatorBackup 把定位备份写到 Root 里。调用方在定位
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

// removeStorageLocatorBackup 删掉 Root 里的定位备份：迁回默认布局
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

// readStorageLocatorBackup 读 Root 里的定位备份：文件类型/属主与
// .last-dir 同款安全检查（不是普通文件、属主不对都不信），内容里
// 的 Root 也要与当前 Root 一致。文件不存在返回 ("", nil)。
// 1.0.152 过渡读取：新路径（运行状态/）里没有时再认 1.0.151 的
// Root 直放旧路径——迁移在守护进程启动时才跑，迁移前的启动窗口
// 里旧备份仍是唯一的恢复依据；写一律走新路径。
func readStorageLocatorBackup(p Paths) (storageLocator, error) {
	path, err := storageBackupFileForRead(p)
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

// writeSelectionFile 把“所管 Root 是 root”写进 dir 里的选择文件
// （1.0.152：文件在 Root/运行状态/ 里，不在 Root 下，也不在二进制旁）：
// 已是同一份就跳过；损坏的先隔离备份再重写；属主/类型问题直接报错。
// dir 不存在就建出来（含运行状态/子目录）。
func writeSelectionFile(dir, root string) error {
	path := selectionFilePath(dir, os.Geteuid())
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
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
	if old, err := readSelection(path); err == nil && old == root {
		return nil
	}
	if err := store.WriteJSON(path, directorySelection{Root: root}); err != nil {
		return err
	}
	return os.Chmod(path, 0o600)
}

func rememberDirectory(p Paths) error {
	root := canonicalRoot(p.Root)
	if err := writeSelectionFile(root, root); err != nil {
		return err
	}
	// 锚点（1.0.151 起在 Root 里，1.0.152 起在 Root/运行状态/ 里）：
	// 无 --dir 启动时 discoverSelectedRoot 只认默认 Root 里的选择文件；
	// 所管 Root 不是默认 Root 时，把同一份内容再写一份到默认 Root
	// 当锚点。锚点写失败不影响主记录（启动仍能用所管 Root 里的那份），只记一笔。
	if root != canonicalRoot(defaultRoot) {
		if err := writeSelectionFile(defaultRoot, root); err != nil {
			fmt.Fprintf(os.Stderr, "目录记录锚点写入失败（主记录已保存）: %v\n", err)
		}
	}
	return nil
}

// legacySideSuffixes 是 1.0.151 之前写在二进制旁的边车文件的后缀
// （二进制路径 + 后缀 = 完整路径）：升级后守护进程不再读写它们。
func legacySideSuffixes(uid int, root string) []string {
	sum := sha256.Sum256([]byte(canonicalRoot(root)))
	hash := hex.EncodeToString(sum[:6])
	return []string{
		".last-dir." + strconv.Itoa(uid) + ".json",
		".storage-backup." + strconv.Itoa(uid) + "." + hash + ".json",
		".custom-storage." + strconv.Itoa(uid) + "." + hash + ".json",
		".notify-token",
		".notify-token.lock",
	}
}

// removeLegacySideFiles 删掉当前二进制与开机二进制旁的旧版边车文件
// （best-effort，1.0.151 升级后才需要；新版只写 Root/运行状态/ 里）：只删
// 确切的文件名，不 glob、不碰别的 UID 的文件；删失败一律忽略，
// 卸载清理还会再收一遍。runDaemon 启动时调一次。
func removeLegacySideFiles(p Paths) {
	exe, err := os.Executable()
	if err != nil {
		return
	}
	exe = strings.TrimSuffix(exe, " (deleted)")
	uid := os.Geteuid()
	seen := map[string]bool{}
	for _, bin := range []string{exe, legacyBootBinaryPath} {
		if bin == "" || seen[bin] {
			continue
		}
		seen[bin] = true
		for _, suffix := range legacySideSuffixes(uid, p.Root) {
			_ = os.Remove(bin + suffix)
		}
	}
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
	// 锚点（1.0.151）：选择文件搬进 Root 后，无 --dir 启动时只认
	// 默认 Root 里的那份；所管 Root 是自定义目录时，rememberDirectory
	// 已把同一份内容写进默认 Root 当锚点。
	// 1.0.152：锚点搬进默认 Root/运行状态/；新路径里没有时再认
	// 1.0.151 的 Root 直放旧路径——迁移在守护进程启动时才跑，
	// 迁移前无 --dir 启动的发现流程仍要靠旧锚点找到目录。
	saved, readErr := readSelection(selectionFilePath(defaultRoot, os.Geteuid()))
	if errors.Is(readErr, errSelectionCorrupt) {
		// 损坏的记录直接粘住启动：隔离备份后当作无记录，
		// 备份失败才报错（fail-closed，但说清文件路径）。
		if qerr := quarantineSelection(selectionFilePath(defaultRoot, os.Geteuid())); qerr != nil {
			return "", qerr
		}
		saved, readErr = "", nil
	}
	if saved == "" && readErr == nil {
		saved, readErr = readSelection(legacySelectionFilePath(defaultRoot, os.Geteuid()))
		if errors.Is(readErr, errSelectionCorrupt) {
			if qerr := quarantineSelection(legacySelectionFilePath(defaultRoot, os.Geteuid())); qerr != nil {
				return "", qerr
			}
			saved, readErr = "", nil
		}
	}
	// 1.0.153：旧默认 Root（/tmp）里的锚点也认——刚从 1.0.152 升上来、
	// DE 迁移还没跑时，选择文件还在旧 Root 里；认到它才能找到旧目录
	// 去迁移，找不到就当无记录（新目录流程）。只读锚点，不写。
	if saved == "" && readErr == nil {
		saved, readErr = readSelection(selectionFilePath(legacyDefaultRoot, os.Geteuid()))
		if errors.Is(readErr, errSelectionCorrupt) {
			if qerr := quarantineSelection(selectionFilePath(legacyDefaultRoot, os.Geteuid())); qerr != nil {
				return "", qerr
			}
			saved, readErr = "", nil
		}
	}
	if saved == "" && readErr == nil {
		saved, readErr = readSelection(legacySelectionFilePath(legacyDefaultRoot, os.Geteuid()))
		if errors.Is(readErr, errSelectionCorrupt) {
			if qerr := quarantineSelection(legacySelectionFilePath(legacyDefaultRoot, os.Geteuid())); qerr != nil {
				return "", qerr
			}
			saved, readErr = "", nil
		}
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
