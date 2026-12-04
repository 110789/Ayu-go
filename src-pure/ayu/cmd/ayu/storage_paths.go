package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"time"

	"ayu/internal/store"
)

const categorizedLayout = "categorized-v1"

type storageLocator struct {
	StorageDir string `json:"storage_dir"`
	Layout     string `json:"layout,omitempty"`
}

func storageConfigPath(dir, layout string) string {
	if layout == categorizedLayout {
		return filepath.Join(dir, "配置", "ayu.json")
	}
	return filepath.Join(dir, "ayu.json")
}
func (p Paths) readStorageLocator() (storageLocator, error) {
	var loc storageLocator
	err := store.ReadJSON(p.StorageLocatorFile(), &loc)
	return loc, err
}

// quarantineFile 把损坏的文件改名备份（原路径 + ".corrupt-<纳秒>"），
// 返回备份路径（改名失败时也返回拟用的备份名，供报错文案使用）。
// daemon.go 的 loadState 里还有一处同款改名，其调用点由总协调统一处理，
// 这里只合并不属于 daemon.go 的两处（R-G5）。
func quarantineFile(path string) (string, error) {
	backup := path + ".corrupt-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	return backup, os.Rename(path, backup)
}

// writeStorageLocator 写定位文件，并同步在 Root 里留一份备份
// （与 .last-dir 同目录，按 Root 区分）。备份写失败只记 stderr，
// 不让定位本身失败：定位是权威，备份只是恢复手段。
func writeStorageLocator(p Paths, loc storageLocator) error {
	if err := store.WriteJSON(p.StorageLocatorFile(), loc); err != nil {
		return err
	}
	if err := writeStorageLocatorBackup(p, loc); err != nil {
		fmt.Fprintf(os.Stderr, "存储目录定位备份写入失败（定位本身已保存）: %v\n", err)
	}
	return nil
}

// ensureCustomStorageMarker 自愈：已有自定义存储目录但标记缺失时
// 补写（1.0.109 之前设的自定义目录没有标记，靠启动时这次补写；
// 只在缺失时写，已有就不动）。写失败只记一笔，不堵启动。
// 1.0.110：标记存在但内容与定位里的实际目录不一致（陈旧标记，
// A6-P2-14）或存在但损坏（A6-P1-5）时，按定位文件重写——定位
// 文件里有真实的自定义目录可作依据；不重写的话，以后真走到
// fail-closed 分支，报错文案指的会是错误的旧目录。
func ensureCustomStorageMarker(p Paths, dir string) {
	m, state, err := lookupCustomStorageMarker(p)
	switch state {
	case markerPresent:
		if canonicalRoot(m.StorageDir) == canonicalRoot(dir) {
			return
		}
		fmt.Fprintf(os.Stderr, "自定义目录标记内容陈旧（记着 %s，定位指着 %s），按定位文件重写\n", m.StorageDir, dir)
	case markerBad:
		fmt.Fprintf(os.Stderr, "自定义目录标记已损坏（%v），按定位文件重写\n", err)
	case markerAbsent:
	}
	if err := writeCustomStorageMarker(p, dir); err != nil {
		fmt.Fprintf(os.Stderr, "自定义目录标记补写失败（不影响本次启动）: %v\n", err)
	}
}

// restoreStorageLocatorFromBackup 用 Root 里的备份恢复定位文件：
// 备份不存在、读不出来、属主/Root 对不上、指向的目录已不存在，
// 都算“没有可用备份”，返回 false、不报错，由调用方决定是新建
// 还是 fail-closed。恢复成功返回 true。备份文件本身的写失败才
// 返回错误（定位恢复不了，调用方应直接报错而不是继续）。
func restoreStorageLocatorFromBackup(p Paths) (bool, error) {
	bak, err := readStorageLocatorBackup(p)
	if err != nil {
		fmt.Fprintf(os.Stderr, "定位备份不可用（%v），无法用备份恢复定位文件\n", err)
		return false, nil
	}
	if bak.StorageDir == "" {
		return false, nil
	}
	if bak.Layout != "" && bak.Layout != categorizedLayout {
		fmt.Fprintf(os.Stderr, "定位备份布局未知 %q，无法用备份恢复定位文件\n", bak.Layout)
		return false, nil
	}
	if !filepath.IsAbs(bak.StorageDir) || filepath.Clean(bak.StorageDir) != bak.StorageDir {
		fmt.Fprintf(os.Stderr, "定位备份目录无效 %q，无法用备份恢复定位文件\n", bak.StorageDir)
		return false, nil
	}
	fi, err := os.Stat(bak.StorageDir)
	if err != nil || !fi.IsDir() {
		fmt.Fprintf(os.Stderr, "定位备份指向的目录已不存在 %s，无法用备份恢复定位文件\n", bak.StorageDir)
		return false, nil
	}
	if err := store.WriteJSON(p.StorageLocatorFile(), bak); err != nil {
		return false, fmt.Errorf("用备份恢复定位文件失败 %s: %w", p.StorageLocatorFile(), err)
	}
	fmt.Fprintf(os.Stderr, "存储目录定位文件已丢失/损坏，已用 Root 里的备份恢复（存储目录 %s）\n", bak.StorageDir)
	return true, nil
}

// markerResidualError：标记证明以前设过自定义目录，Root 下那份旧配置
// 是迁移残留，不再自动认领。启动路径与 reload 路径共用同一文案
// （A6-P1-1/A6-P1-6）：报错里写清标记记录的自定义目录与 storage set 指引。
func markerResidualError(legacyPath, customDir string) error {
	return fmt.Errorf("旧配置文件 %s 是迁移后留下的残留（曾设过自定义存储目录 %s），不再自动认领；原配置未被删除，请用 `storage set <旧目录>` 指回原目录", legacyPath, customDir)
}

// markerBadError：标记文件存在但损坏/不可读，无法判断 Root 下的旧配置
// 是不是迁移残留——fail-closed，不再自动认领（A6-P1-5）。
func markerBadError(err error) error {
	return fmt.Errorf("自定义目录标记已损坏/不可读（%v），无法判断 Root 下的旧配置是不是迁移残留，不再自动认领；原配置未被删除，请用 `storage set <旧目录>` 指回原目录", err)
}

// recoverStorageLocator 在启动加载前处理定位文件：缺失时优先用
// Root 里的备份恢复，没有备份就放行（由调用方按 Root 是否全新
// 决定新建还是 fail-closed）；损坏/无效时先改名留档、再试备份恢复，
// 恢复不了就 fail-closed 报错退出——绝不再静默按默认目录重建空
// 配置、把原目录里的真实配置孤立。定位指向的目录已不存在时同样
// fail-closed（目录可能只是暂时没挂载）。修不好时返回明确指明
// 定位文件路径的错误。启动失败的原因由调用方写进 daemon.log
// （见 runDaemon）。
func recoverStorageLocator(p Paths) error {
	// 备份恢复定位成功后补标记（A7-P2-6）：A6-P2-13 的自愈只在
	// 启动路做，reload 走到这里时标记仍缺失，下次定位再丢时残留
	// 保护仍不存在。只在定位指着真·自定义目录时补（dir == Root
	// 不是自定义目录，与启动路同款守卫）。
	healMarker := func() {
		if loc, err := p.readStorageLocator(); err == nil && loc.StorageDir != "" && canonicalRoot(loc.StorageDir) != canonicalRoot(p.Root) {
			ensureCustomStorageMarker(p, loc.StorageDir)
		}
	}
	locPath := p.StorageLocatorFile()
	raw, err := os.ReadFile(locPath)
	if errors.Is(err, os.ErrNotExist) {
		restored, rerr := restoreStorageLocatorFromBackup(p)
		if rerr != nil {
			return rerr
		}
		if restored {
			healMarker()
			return nil
		}
		// A6-P1-6：定位缺失、备份也没恢复——这是 reload 的漏斗（也是
		// 所有认领行为的公共漏斗）：标记在就说明 Root 下那份旧配置
		// 是迁移残留，reload 绝不能把它读进来换掉运行中的配置。
		// 定位存在时（正常 reload）走不到这里，不受影响。
		// 报错文案与启动路径一致（storage set 指引）。
		if m, state, merr := lookupCustomStorageMarker(p); state == markerPresent {
			legacy := filepath.Join(p.ConfDir(), "ayu.json")
			if _, lerr := os.Lstat(legacy); os.IsNotExist(lerr) {
				legacy = filepath.Join(p.Root, "ayu.json")
			}
			return markerResidualError(legacy, m.StorageDir)
		} else if state == markerBad {
			return markerBadError(merr)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("读取存储目录定位文件失败 %s: %w", locPath, err)
	}
	var loc storageLocator
	if err := json.Unmarshal(raw, &loc); err != nil {
		backup, rerr := quarantineFile(locPath)
		if rerr != nil {
			return fmt.Errorf("存储目录定位文件已损坏 %s，且无法备份为 %s: %w；请用 `storage set <旧目录>` 指回原目录", locPath, backup, rerr)
		}
		if restored, rerr := restoreStorageLocatorFromBackup(p); rerr != nil {
			return rerr
		} else if restored {
			fmt.Fprintf(os.Stderr, "存储目录定位文件已损坏 %s，已备份为 %s\n", locPath, backup)
			healMarker()
			return nil
		}
		return fmt.Errorf("存储目录定位文件已损坏 %s，已备份为 %s，不再自动重建空配置；请用 `storage set <旧目录>` 指回原目录", locPath, backup)
	}
	if loc.StorageDir == "" || !filepath.IsAbs(loc.StorageDir) || filepath.Clean(loc.StorageDir) != loc.StorageDir {
		backup, rerr := quarantineFile(locPath)
		if rerr != nil {
			return fmt.Errorf("存储目录定位文件无效 %s，且无法备份为 %s: %w；请用 `storage set <旧目录>` 指回原目录", locPath, backup, rerr)
		}
		if restored, rerr := restoreStorageLocatorFromBackup(p); rerr != nil {
			return rerr
		} else if restored {
			fmt.Fprintf(os.Stderr, "存储目录定位文件无效 %s（目录 %q 不是规范化绝对路径），已备份为 %s\n", locPath, loc.StorageDir, backup)
			healMarker()
			return nil
		}
		return fmt.Errorf("存储目录定位文件无效 %s（目录 %q 不是规范化绝对路径），已备份为 %s，不再自动重建空配置；请用 `storage set <旧目录>` 指回原目录", locPath, loc.StorageDir, backup)
	}
	fi, err := os.Stat(loc.StorageDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			// 定位目标不存在时 fail-closed：目录可能只是暂时没挂载
			// （开机挂载未就绪、存储未挂载），删定位、按默认重建会把
			// 旧配置孤立、面板变空，还可能与之后的新配置分叉。
			// 报错退出，等存储就绪再启动；绝不删定位、不建新配置。
			return fmt.Errorf("存储目录 %s 已不存在（定位文件 %s）：请确认存储已挂载后再启动；不要删定位文件", loc.StorageDir, locPath)
		}
		return fmt.Errorf("存储目录定位目标不可用 %s（定位文件 %s）: %w", loc.StorageDir, locPath, err)
	}
	if !fi.IsDir() {
		return fmt.Errorf("存储定位目标不是目录 %s（定位文件 %s；请用 `storage set <旧目录>` 指回原目录）", loc.StorageDir, locPath)
	}
	return nil
}

// verifyStorageLocator 核对磁盘上的存储定位文件与内存配置的
// StorageDir 是否一致（G-P2-2）：定位文件运行中被删/被改后，
// ConfigFileStrict/StateFile 会静默回落到默认路径，配置与状态就
// 分叉了；对不上就拒绝写盘，绝不静默回落。只核对、不自愈——自愈
// （recoverStorageLocator）是启动/reload 路的职责。
func verifyStorageLocator(p Paths, storageDir string) error {
	dir, err := p.StorageDirStrict()
	if err != nil {
		return err
	}
	if dir != storageDir {
		switch {
		case dir == "":
			return fmt.Errorf("存储定位文件已缺失（内存配置的存储目录是 %s），拒绝写入默认路径；请用 `storage set <目录>` 重新定位", storageDir)
		case storageDir == "":
			return fmt.Errorf("存储定位文件指向 %s，但内存配置未设置自定义存储目录，拒绝写入；请用 `storage set <目录>` 重新定位", dir)
		default:
			return fmt.Errorf("存储定位文件指向 %s，与内存配置的存储目录 %s 不一致，拒绝写入；请用 `storage set <目录>` 重新定位", dir, storageDir)
		}
	}
	return nil
}

func (p Paths) StorageDirStrict() (string, error) {
	var loc storageLocator
	err := store.ReadJSON(p.StorageLocatorFile(), &loc)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("读取存储目录定位文件失败 %s: %w", p.StorageLocatorFile(), err)
	}
	if loc.Layout != "" && loc.Layout != categorizedLayout {
		return "", fmt.Errorf("未知存储布局 %q（定位文件 %s；请用 `storage set <旧目录>` 指回原目录）", loc.Layout, p.StorageLocatorFile())
	}
	if !filepath.IsAbs(loc.StorageDir) || filepath.Clean(loc.StorageDir) != loc.StorageDir {
		return "", fmt.Errorf("存储目录定位无效：需要规范化绝对路径（定位文件 %s；请用 `storage set <旧目录>` 指回原目录）", p.StorageLocatorFile())
	}
	fi, err := os.Stat(loc.StorageDir)
	if err != nil {
		return "", fmt.Errorf("存储目录定位目标不可用 %s（定位文件 %s）: %w", loc.StorageDir, p.StorageLocatorFile(), err)
	}
	if !fi.IsDir() {
		return "", fmt.Errorf("存储定位目标不是目录 %s（定位文件 %s；请用 `storage set <旧目录>` 指回原目录）", loc.StorageDir, p.StorageLocatorFile())
	}
	return loc.StorageDir, nil
}

func readConfigAtPaths(p Paths) (Config, string, error) {
	// 先处理定位文件（缺失时试备份恢复，损坏/无效且无备份时
	// fail-closed），再读配置；定位一坏就不再静默按默认目录重建。
	if err := recoverStorageLocator(p); err != nil {
		return Config{}, "", err
	}
	path, err := p.ConfigFileStrict()
	if err != nil {
		return Config{}, "", err
	}
	var c Config
	if err := store.ReadJSON(path, &c); err != nil {
		return c, path, err
	}
	// Read 路径绝不改写用户配置：定位文件缺失时配置里残留的
	// StorageDir/StorageLayout 绑定不再悄悄清掉写回（读操作带写
	// 副作用），留给下面的校验报错、由用户显式处理。
	dir, err := p.StorageDirStrict()
	if err != nil {
		return c, path, err
	}
	loc, locErr := p.readStorageLocator()
	if locErr != nil && !errors.Is(locErr, os.ErrNotExist) {
		return c, path, locErr
	}
	if c.StorageLayout != loc.Layout {
		return c, path, fmt.Errorf("配置与目录布局不一致")
	}
	if c.StorageDir != dir {
		return c, path, fmt.Errorf("配置中的 storage_dir 与存储定位不一致")
	}
	return c, path, nil
}

func copyLogNoReplace(source, target string) (bool, error) {
	if filepath.Clean(source) == filepath.Clean(target) {
		return false, nil
	}
	in, err := os.Open(source)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer in.Close()
	fi, err := in.Stat()
	if err != nil {
		return false, err
	}
	if !fi.Mode().IsRegular() {
		return false, fmt.Errorf("日志不是普通文件: %s", source)
	}
	if dst, err := os.Stat(target); err == nil && os.SameFile(fi, dst) {
		return false, nil
	}
	out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return false, fmt.Errorf("目标日志已存在或写入失败，原文件保留 %s: %w", target, err)
	}
	_, ce := io.CopyN(out, in, fi.Size())
	if errors.Is(ce, io.EOF) {
		ce = nil
	}
	err = errors.Join(ce, out.Sync(), out.Close())
	if err != nil {
		_ = os.Remove(target)
		return false, err
	}
	return true, nil
}

func (d *Daemon) migrationLogPairs(old, next Config, tstate map[string]TaskState) [][2]string {
	pairs := [][2]string{}
	for _, name := range []string{"daemon.log", "daemon.out", "boot.log"} {
		pairs = append(pairs, [2]string{filepath.Join(managerLogDir(d.paths, old), name), filepath.Join(managerLogDir(d.paths, next), name)})
	}
	for _, s := range old.Services {
		ns := next.service(s.ID)
		if ns == nil {
			continue
		}
		pairs = append(pairs, [2]string{serviceLogPath(d.paths, old, s), serviceLogPath(d.paths, next, *ns)})
	}
	for _, t := range old.Tasks {
		source := tstate[t.ID].LogPath
		if source == "" {
			source = taskLogPath(d.paths, old, t.ID)
		}
		pairs = append(pairs, [2]string{source, taskLogPath(d.paths, next, t.ID)})
	}
	return pairs
}

// Keep the daemon/socket/state identity stable. Only actual configuration and
// collected logs move; the small locator records where to reopen them.
//
// 迁移分两段：准备阶段不持锁（读配置、算目标、复制日志、开新日志文件——
// 文件复制是慢操作，不应占着三把锁堵住其他 IPC）；提交阶段持锁，只做
// “复核 + 切换指针 + 写定位文件”。提交时若配置已被改动，全部回滚。
func (d *Daemon) cmdSetStorage(r Request) Response {
	if len(r.Args) != 1 {
		return Response{Msg: "用法: storage.set <配置与日志共同存放的绝对目录|->"}
	}
	dir, err := validateLogDir(r.Args[0])
	if err != nil {
		return result("", err)
	}
	// ---- 准备阶段（不持锁）----
	current, err := d.paths.StorageDirStrict()
	if err != nil {
		return result("", err)
	}
	old := d.snapshot()
	// 同一目录换个写法（符号链接/别名）要认作“未改变”，别当成一次
	// 迁移、重复布局（G-P2-55）。空目录不参与规范化比较（Clean("")
	// 会得到 "."，消解后变成当前工作目录，是错的）。
	sameDir := current == dir
	if dir != "" && current != "" {
		sameDir = canonicalRoot(current) == canonicalRoot(dir)
	}
	if sameDir && (dir == "" || old.StorageLayout == categorizedLayout) {
		return okMsg("配置与日志统一目录未改变")
	}
	next := cloneConfig(old)
	next.StorageDir = dir
	next.StorageLayout = ""
	if dir != "" {
		next.StorageLayout = categorizedLayout
	}
	next.LogDir = ""
	// A8-P2-2：迁移会清掉全部 per-service LogDir（下面循环），先数
	// 一下，成功消息里告诉用户——否则自定义日志目录被静默清掉，
	// 服务下次启动改写统一目录的日志，用户还不知道。
	clearedLogDirs := 0
	for _, s := range old.Services {
		if s.LogDir != "" {
			clearedLogDirs++
		}
	}
	for i := range next.Services {
		next.Services[i].LogDir = ""
	}
	target := filepath.Join(d.paths.ConfDir(), "ayu.json")
	if dir != "" {
		target = storageConfigPath(dir, next.StorageLayout)
	}
	var prior []byte
	prior, err = os.ReadFile(target)
	existed := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return result("", err)
	}
	if fi, e := os.Lstat(target); e == nil && !fi.Mode().IsRegular() {
		return Response{Msg: "目标配置不是普通文件，原文件保留: " + target}
	}
	if existed && dir != "" {
		var cfg Config
		if err := store.ReadJSON(target, &cfg); err != nil {
			return result("目标配置读取失败，原文件保留", err)
		}
		// DeepEqual 会把 nil 切片与空切片当不同：先经 cloneConfig
		// 归一化（空切片统一成非 nil 空切片），免得语义相同的目标
		// 配置被误拒。
		if !reflect.DeepEqual(cloneConfig(cfg), cloneConfig(old)) && !reflect.DeepEqual(cloneConfig(cfg), cloneConfig(next)) {
			return Response{Msg: "目标配置已存在且内容不同，原文件保留: " + target}
		}
	}
	if err := prepareLogRoot(d.paths, next); err != nil {
		return result("", err)
	}
	created := []string{}
	activated := false
	defer func() {
		if !activated {
			for _, p := range created {
				_ = os.Remove(p)
			}
		}
	}()
	// 目标运行状态：先查，不存在才在提交时写；已存在且不是当前文件则拒绝。
	// 迁回默认（dir==""）时目标就是默认 RunDir/state.json：若已有旧的
	// 旧文件，提交时用当前状态覆盖它（当前状态才是最新的），而不是丢弃。
	// curStateFile 在定位文件改名之前取：提交阶段定位一换，
	// StateFile() 指的就已经是新目录了，不能再拿它当“当前”比。
	statePath := ""
	writeState := false
	curStateFile := d.paths.StateFile()
	if next.StorageLayout == categorizedLayout {
		statePath = filepath.Join(dir, "运行状态", "state.json")
		if _, e := os.Stat(statePath); e == nil {
			if filepath.Clean(statePath) != filepath.Clean(curStateFile) {
				return Response{Msg: "目标运行状态已存在，原文件保留: " + statePath}
			}
			// 已是当前状态文件，不用重写。
		} else if !os.IsNotExist(e) {
			return result("读取目标运行状态失败", e)
		} else {
			writeState = true
		}
	} else if dir == "" {
		statePath = filepath.Join(d.paths.RunDir(), "state.json")
		writeState = true
	}
	d.mu.Lock()
	tstateSnap := make(map[string]TaskState, len(d.tstate))
	for id, ts := range d.tstate {
		tstateSnap[id] = ts
	}
	var stateSnap stateFile
	if writeState {
		stateSnap = d.currentStateFile()
	}
	d.mu.Unlock()
	pairs := d.migrationLogPairs(old, next, tstateSnap)
	for _, pair := range pairs {
		if dir == "" {
			if _, e := os.Stat(pair[1]); e == nil {
				continue
			}
		}
		made, e := copyLogNoReplace(pair[0], pair[1])
		if e != nil {
			return result("日志复制未完成，当前配置与目录保持原样", e)
		}
		if made {
			created = append(created, pair[1])
			// 迁移复制不走 openLogFile 的轮换：超大日志原样搬过去，
			// 落盘后补一次 trimLog（超 1MB 轮换为 .1，G-P2-46）。
			// 轮换后回滚清理要删的是 .1 文件，不是已不存在的原路径。
			if fi, serr := os.Stat(pair[1]); serr == nil && fi.Size() > logRotateSize {
				trimLog(pair[1])
				created[len(created)-1] = pair[1] + ".1"
			}
		}
	}
	managerPath := filepath.Join(managerLogDir(d.paths, next), "daemon.log")
	_, statErr := os.Stat(managerPath)
	// Open without trimLog: migration preserves existing destination content.
	f, err := os.OpenFile(managerPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return result("", err)
	}
	defer func() {
		if !activated {
			_ = f.Close()
		}
	}()
	if errors.Is(statErr, os.ErrNotExist) {
		created = append(created, managerPath)
	}
	// ---- 预写提交文件（不持锁）----
	// 提交阶段持三把锁，只做改名 + 指针切换：Marshal 与写盘
	// （尤其 fsync）都在这里做完，免得一次迁移冻住全部 IPC。
	// 临时文件与目标同目录，改名一定是同文件系统原子操作。
	cfgData, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return result("", err)
	}
	cfgTmp, err := writeTmpFile(filepath.Dir(target), cfgData)
	if err != nil {
		return result("", err)
	}
	created = append(created, cfgTmp)
	locFile := d.paths.StorageLocatorFile()
	// 旧定位文件不再预写备份：定位改名是提交的最后一步、同一目录内
	// 原子改名，失败时旧文件纹丝不动，不需要回滚恢复（G-P2-45 重排
	// 后 rollbackLocator 随之取消）。读一次只是为了确认读它不报错。
	if _, rerr := os.ReadFile(locFile); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
		return result("", rerr)
	}
	var locTmp string
	if dir != "" {
		locData, err := json.MarshalIndent(storageLocator{StorageDir: dir, Layout: next.StorageLayout}, "", "  ")
		if err != nil {
			return result("", err)
		}
		locTmp, err = writeTmpFile(filepath.Dir(locFile), locData)
		if err != nil {
			return result("", err)
		}
		created = append(created, locTmp)
	}
	var stateTmp string
	if writeState {
		stateData, err := json.MarshalIndent(stateSnap, "", "  ")
		if err != nil {
			return result("", err)
		}
		stateTmp, err = writeTmpFile(filepath.Dir(statePath), stateData)
		if err != nil {
			return result("", err)
		}
		created = append(created, stateTmp)
	}
	// 迁回默认的备份：新备份在持锁前写好；旧备份的清理移到提交成功后
	//（见 activated = true 之后），提交前清掉的话、回滚时旧备份就没了（G-P2-44）。
	// 提交失败留下新备份也无害（内容仍是当前配置，下次迁移清掉）。
	backup := ""
	if dir == "" && existed {
		backup = target + fmt.Sprintf(".before-storage-%d", time.Now().UnixNano())
		if err := os.WriteFile(backup, prior, 0o600); err != nil {
			return result("备份默认配置失败", err)
		}
	}
	// 回滚用的配置旧内容也预写好：提交中途失败时改名恢复，不用现写。
	var bakTmp string
	if existed {
		bakTmp, err = writeTmpFile(filepath.Dir(target), prior)
		if err != nil {
			return result("", err)
		}
		created = append(created, bakTmp)
	}
	// 定位备份与自定义标记的临时文件也在持锁前预写好（A7-P2-5）：
	// 提交段内只做改名。预写失败不让迁移失败——旧行为里这两处写
	// 失败也只是记一笔（标记还多一句成功消息里的警告），错误先攒
	// 着，提交段内按旧行为处理。
	var backupTmp, backupPath string
	var backupPreErr error
	var markerTmp, markerPath string
	var markerPreErr error
	if dir != "" {
		backupTmp, backupPreErr = writeStorageLocatorBackupTmp(d.paths, storageLocator{StorageDir: dir, Layout: next.StorageLayout})
		if backupPreErr == nil {
			created = append(created, backupTmp)
			backupPath, _ = currentStorageBackupFile(d.paths)
		}
		if canonicalRoot(dir) != canonicalRoot(d.paths.Root) {
			markerTmp, markerPreErr = writeCustomStorageMarkerTmp(d.paths, dir)
			if markerPreErr == nil {
				created = append(created, markerTmp)
				markerPath, _ = currentCustomStorageMarkerFile(d.paths)
			}
		}
	}
	// ---- 提交阶段（持锁）：只做改名 + 指针切换 ----
	// 加锁顺序全局固定：logMu → stMu → mu（见 Daemon 结构体上
	// 的注释）。三把锁只包改名与内存切换，慢 I/O 已在准备阶段做完。
	// markerWarn：标记写失败时在成功消息里追加的警告句（A6-P2-15）。
	markerWarn := ""
	d.logMu.Lock()
	defer d.logMu.Unlock()
	d.stMu.Lock()
	defer d.stMu.Unlock()
	d.mu.Lock()
	defer d.mu.Unlock()
	// G-P2-1：提交检查也要像 :412 的目标存在检查那样两侧都经
	// cloneConfig 归一化——磁盘读入的手写极简配置里 Services/Tasks
	// 是 nil，clone 后是空切片，DeepEqual(nil, []) 本来就是 false，
	// 不归一化就误报“配置在迁移期间被改动”。
	if !reflect.DeepEqual(cloneConfig(d.cfg), old) {
		return Response{Msg: "配置在迁移期间被改动，请重试"}
	}
	if now, err := d.paths.StorageDirStrict(); err != nil || now != current {
		return Response{Msg: "配置在迁移期间被改动，请重试"}
	}
	rollbackConfig := func() {
		if existed {
			_ = os.Rename(bakTmp, target)
		} else {
			_ = os.Remove(target)
		}
	}
	// 定位改名是提交的最后一步，失败时定位文件本身没动过，
	// 不需要 rollbackLocator（旧顺序里它只用于定位已换、状态未换的回滚）。
	// 新状态文件若已改名、随后定位改名失败，要把它删掉：定位还是旧的，
	// 新位置的状态文件是 inert 的残留，留着会挡住下次迁移重试
	//（提交阶段目标状态已存在即拒绝）。
	stateRenamed := false
	rollbackState := func() {
		if stateRenamed {
			_ = os.Remove(statePath)
		}
	}
	if err := os.Rename(cfgTmp, target); err != nil {
		return result("保存目标配置失败", err)
	}
	// 运行状态先于定位文件落盘（G-P2-45）：旧顺序是配置→定位→状态，
	// 在定位改名后、状态改名前崩溃会丢运行状态（任务上次执行记录与
	// 重启预算全丢）；先写好新状态再换定位，中间任何一步崩溃都仍是
	// 旧配置+旧状态一致。定位此时还没换，状态这一步失败只需回滚配置。
	if stateTmp != "" {
		if dir != "" {
			if _, e := os.Stat(statePath); e == nil {
				if filepath.Clean(statePath) != filepath.Clean(curStateFile) {
					rollbackConfig()
					return Response{Msg: "目标运行状态已存在，原文件保留: " + statePath}
				}
				// 目标就是当前状态文件：不用重写。
				stateTmp = ""
			} else if !os.IsNotExist(e) {
				rollbackConfig()
				return result("读取目标运行状态失败", e)
			}
		}
		if stateTmp != "" {
			if err := os.Rename(stateTmp, statePath); err != nil {
				rollbackConfig()
				return result("保存运行状态失败", err)
			}
			stateRenamed = true
		}
	}
	if dir != "" {
		if err := os.Rename(locTmp, locFile); err != nil {
			rollbackState()
			rollbackConfig()
			return result("保存目录定位失败，保持原配置", err)
		}
	} else {
		if err := os.Remove(locFile); err != nil && !errors.Is(err, os.ErrNotExist) {
			rollbackState()
			rollbackConfig()
			return result("保存目录定位失败，保持原配置", err)
		}
	}
	// 定位文件已换：同步 Root 里的备份；迁回默认（定位已删）时
	// 备份也删掉，免得下次定位缺失时把已废弃的旧目录恢复回来。
	// 备份与标记的临时文件已在持锁前预写好，这里只做改名
	// （A7-P2-5）；删标记/删备份是单次 unlink 元数据操作，与改名
	// 同成本，留在提交段内。写失败只记一笔，不让已提交的迁移失败。
	if dir != "" {
		if backupTmp != "" {
			if err := os.Rename(backupTmp, backupPath); err != nil {
				d.lg.Printf("存储目录定位备份写入失败（定位本身已保存）: %v", err)
			}
		} else if backupPreErr != nil {
			d.lg.Printf("存储目录定位备份写入失败（定位本身已保存）: %v", backupPreErr)
		}
		// 1.0.109：记一笔“设过自定义目录”，定位+备份以后全丢时，
		// 靠它判断 Root 下的旧配置是不是迁移残留。只在真·自定义目录
		// 时写：dir == Root 时 Root 就是默认位置，不是自定义目录，
		// 写了会把 Root 记成“自定义目录”、误导以后的 fail-closed
		// 文案（A6-P2-12；flat→categorized 自动升级就走这条路）。
		// 相等且已有旧标记时顺手清掉。
		if canonicalRoot(dir) != canonicalRoot(d.paths.Root) {
			if markerTmp != "" {
				if err := os.Rename(markerTmp, markerPath); err != nil {
					d.lg.Printf("自定义目录标记写入失败（定位本身已保存）: %v", err)
					// A6-P2-15：写失败不能只记一笔就报成功——标记没装上，
					// 残留保护悄悄缺失；成功消息里追加一句警告，用户看得见。
					markerWarn = "（警告：自定义目录标记写入失败，定位丢失后旧配置残留保护可能不生效）"
				}
			} else if markerPreErr != nil {
				d.lg.Printf("自定义目录标记写入失败（定位本身已保存）: %v", markerPreErr)
				markerWarn = "（警告：自定义目录标记写入失败，定位丢失后旧配置残留保护可能不生效）"
			}
		} else if err := removeCustomStorageMarker(d.paths); err != nil {
			d.lg.Printf("自定义目录标记清理失败（目录 %s 不是自定义目录，旧标记已残留）: %v", dir, err)
		}
	} else {
		_ = removeStorageLocatorBackup(d.paths)
		// 1.0.109：迁回默认布局，标记一起清——配置又回到
		// <Root>/配置/ayu.json，旧配置认领分支该恢复正常；
		// 标记留着会把当前配置误判成残留。删失败记一笔，别用 _ =
		// 吞掉（A6-P2-15）：陈旧标记残留会让下次定位丢失时误判 fail-closed。
		if err := removeCustomStorageMarker(d.paths); err != nil {
			d.lg.Printf("自定义目录标记清理失败（迁回默认后旧标记已残留）: %v", err)
		}
	}
	syncDir(filepath.Dir(target))
	syncDir(filepath.Dir(locFile))
	if stateTmp != "" {
		syncDir(filepath.Dir(statePath))
	}
	// 定位文件写成功之后才重写内存里的任务日志路径：提交失败回滚时
	// 内存与落盘的 LogPath 不会已指向不存在的新布局。
	for id, ts := range d.tstate {
		ts.LogPath = taskLogPath(d.paths, next, id)
		d.tstate[id] = ts
	}
	d.cfg = next
	d.installManagerLog(f)
	activated = true
	// 旧备份只留最新一份：提交成功后再清，提交失败回滚时旧备份还在（G-P2-44）。
	// 注意：新备份（backup）不在清理之列，别一起删了。
	if dir == "" && existed {
		if olds, _ := filepath.Glob(target + ".before-storage-*"); len(olds) > 0 {
			for _, old := range olds {
				if old == backup {
					continue
				}
				_ = os.Remove(old)
			}
		}
	}
	// 回滚用的临时文件提交成功后就没用了，清掉。
	_ = os.Remove(bakTmp)
	msg := "配置与日志已统一切换；选择已保存，原文件保留。运行中的服务/任务下次启动切换日志，daemon.out 下次启动生效" + markerWarn
	if clearedLogDirs > 0 {
		msg += fmt.Sprintf("；已清除 %d 个服务的自定义日志目录（日志已并入统一目录）", clearedLogDirs)
	}
	return okMsg(msg)
}

// writeTmpFile 把 data 写进 dir 下的临时文件（0600、fsync 落盘），
// 返回临时文件路径；调用方用 os.Rename 原子提交。提交失败时临时
// 文件由调用方的清理逻辑删掉。实现在 internal/store（R-G4），
// 与 store.WriteBytes 共用同一份临时文件逻辑。
func writeTmpFile(dir string, data []byte) (string, error) {
	return store.WriteTempFile(dir, data)
}

// syncDir 把目录项刷盘（改名后调用，与 store.WriteBytes 的做法一致），
// 失败只记不报错：改名本身已完成，目录同步是耐久性加固。
func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
}
