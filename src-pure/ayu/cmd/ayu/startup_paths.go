package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"ayu/internal/store"
)

// Only an explicit command-line/environment value or an answer from the user
// selects a directory. HOME, XDG_CONFIG_HOME and executable location are not defaults.
func resolveStartupPaths(args []string, in io.Reader, out io.Writer) (Paths, []string, error) {
	p := loadPaths()
	for len(args) > 0 {
		switch {
		case args[0] == "--dir" || args[0] == "-d":
			if len(args) < 2 || args[1] == "" {
				return p, nil, fmt.Errorf("--dir 后面需要填写配置与日志共同目录")
			}
			p.Root = args[1]
			args = args[2:]
		case strings.HasPrefix(args[0], "--dir="):
			p.Root = strings.TrimPrefix(args[0], "--dir=")
			args = args[1:]
			if p.Root == "" {
				return p, nil, fmt.Errorf("--dir 后面需要填写配置与日志共同目录")
			}
		default:
			goto selected
		}
	}
selected:
	if len(args) > 0 {
		switch args[0] {
		case "version", "-v", "--version", "help", "-h", "--help", "install":
			return p, args, nil
		}
	}
	if p.Root == "" {
		selected, err := discoverSelectedRoot()
		if err != nil {
			return p, args, err
		}
		if selected != "" {
			if _, _, err := readConfigAtPaths(Paths{Root: selected}); err != nil {
				if !errors.Is(err, os.ErrNotExist) {
					return p, args, fmt.Errorf("已选目录读取失败，未创建新配置；可用 --dir 指定已有目录: %w", err)
				}
				// 记住的目录配置已被删掉：当作无记录，走下面的新目录
				// 流程（交互询问或要求 --dir），而不是整个启动直接
				// 报错、连只读命令都起不来（G-P2-49）。损坏/不一致仍报错。
			} else {
				p.Root = selected
			}
		}
	}
	if p.Root == "" {
		if len(args) > 0 {
			return p, args, fmt.Errorf("请显式指定配置与日志目录：Ayu-go --dir /你选择的目录 %s", strings.Join(args, " "))
		}
		fmt.Fprintln(out, "尚未选择配置与日志目录；程序没有预设存放目录。")
		fmt.Fprint(out, "请输入共同存放配置和日志的绝对目录（0 退出）: ")
		var b [1]byte
		var line strings.Builder
		for {
			n, err := in.Read(b[:])
			if n > 0 {
				if b[0] == '\n' {
					break
				}
				line.WriteByte(b[0])
			}
			if err != nil {
				if err != io.EOF {
					return p, args, err
				}
				break
			}
			if line.Len() > 8192 {
				return p, args, fmt.Errorf("目录输入过长")
			}
		}
		p.Root = strings.TrimSpace(line.String())
		if p.Root == "" || p.Root == "0" {
			return p, args, fmt.Errorf("未选择存放目录，未创建配置或日志")
		}
	}
	if !filepath.IsAbs(p.Root) {
		return p, args, fmt.Errorf("请填写绝对目录，不使用默认位置: %s", p.Root)
	}
	p.Root = canonicalRoot(p.Root)
	// An explicitly selected alias of a running instance reconnects to its
	// original socket instead of creating a second manager for the same config.
	if exe, err := os.Executable(); err == nil {
		for _, candidate := range ownDaemonProcesses(exe) {
			if sameManagedDirectory(p.Root, candidate.Root) {
				p.Root = candidate.Root
				break
			}
		}
	}
	return p, args, nil
}

// Fresh explicitly selected directories use categorized config/log/state layout.
// Existing instances retain their files and storage locator for compatibility.
func prepareStartupDirectory(p Paths) error {
	if p.Root == "" || !filepath.IsAbs(p.Root) {
		return fmt.Errorf("请先选择配置与日志共同存放的绝对目录")
	}
	if _, err := os.Lstat(p.StorageLocatorFile()); err == nil {
		_, _, err := readConfigAtPaths(p)
		if err != nil {
			return err
		}
		// 自愈（1.0.109 起）：定位指着自定义目录、但标记还没写过时
		// 补写——1.0.109 之前设的自定义目录没有标记，靠这次补写，
		// 否则以后定位+备份一丢，旧配置认领分支还会把残留当真。
		if loc, lerr := p.readStorageLocator(); lerr == nil && loc.StorageDir != "" && canonicalRoot(loc.StorageDir) != canonicalRoot(p.Root) {
			ensureCustomStorageMarker(p, loc.StorageDir)
		}
		return nil
	} else if !os.IsNotExist(err) {
		return err
	}
	legacy := filepath.Join(p.ConfDir(), "ayu.json")
	if _, err := os.Lstat(legacy); err == nil {
		var c Config
		if err := store.ReadJSON(legacy, &c); err != nil {
			return err
		}
		// 1.0.110（A6-P1-1）：标记检查提前到两个认领分支之前——
		// 不论残留配置的 StorageDir 是 Root（分类布局，最常见的
		// 迁移残留形态）还是 ""（无绑定），标记在就说明这份是
		// 迁移后留下的残留，一律 fail-closed；只有标记不存在时
		// 才按下面的分支认领。1.0.109 只在 StorageDir == "" 的子
		// 分支里查标记，分类残留照旧被认领。
		if m, state, merr := lookupCustomStorageMarker(p); state == markerPresent {
			return markerResidualError(legacy, m.StorageDir)
		} else if state == markerBad {
			return markerBadError(merr)
		}
		if c.StorageDir != "" {
			if c.StorageDir != p.Root || c.StorageLayout != categorizedLayout {
				return fmt.Errorf("已有配置目录不匹配，原文件保留: %s", legacy)
			}
			return writeStorageLocator(p, storageLocator{StorageDir: p.Root, Layout: categorizedLayout})
		}
		// 没有 StorageDir 绑定的旧配置，又没有标记：真·老用户
		// 的配置（从没设过自定义目录），照常认领。
		return nil
	} else if !os.IsNotExist(err) {
		return err
	}
	target := filepath.Join(p.Root, "ayu.json")
	if fi, err := os.Lstat(target); err == nil {
		if !fi.Mode().IsRegular() {
			return fmt.Errorf("目标配置不是普通文件，原文件保留: %s", target)
		}
		var c Config
		if err := store.ReadJSON(target, &c); err != nil {
			return fmt.Errorf("读取已有配置失败，原文件保留: %w", err)
		}
		// A6-P1-1：平铺分支同样先查标记再认领（标记在 = 迁移残留，
		// fail-closed；标记损坏 = 无法判断，同样 fail-closed）。
		if m, state, merr := lookupCustomStorageMarker(p); state == markerPresent {
			return markerResidualError(target, m.StorageDir)
		} else if state == markerBad {
			return markerBadError(merr)
		}
		if c.StorageDir == "" && c.StorageLayout == "" {
			// 平铺的普通 ayu.json：认领它，写空布局定位文件继续，
			// 而不是以“storage_dir 不匹配”拒绝（G-P2-48）。
			return writeStorageLocator(p, storageLocator{StorageDir: p.Root})
		}
		if c.StorageDir != p.Root {
			return fmt.Errorf("已有配置的 storage_dir 不匹配，原文件保留: %s", target)
		}
		return writeStorageLocator(p, storageLocator{StorageDir: p.Root, Layout: c.StorageLayout})
	} else if !os.IsNotExist(err) {
		return err
	}
	// 定位文件缺失、Root 下又没有任何配置：先试 Root 里的备份
	//（删定位/重装后仍能指回原目录）；没有备份且 Root 里还留着
	// 守护进程跑过的痕迹（运行状态/日志目录），说明这不是全新
	// 目录——不要静默建空配置把原目录里的真实配置孤立，fail-closed
	// 等用户用 storage set 指回原目录。
	if restored, rerr := restoreStorageLocatorFromBackup(p); rerr != nil {
		return rerr
	} else if restored {
		// A6-P2-13：定位刚靠备份救回来，正是最需要补标记的时刻
		// （1.0.109 之前设的自定义目录本来就没有标记），与定位
		// 已存在分支同款自愈；否则备份再丢一次，残留就不受保护。
		if loc, lerr := p.readStorageLocator(); lerr == nil && loc.StorageDir != "" && canonicalRoot(loc.StorageDir) != canonicalRoot(p.Root) {
			ensureCustomStorageMarker(p, loc.StorageDir)
		}
		_, _, err := readConfigAtPaths(p)
		return err
	}
	if rootHasDaemonTraces(p) {
		return fmt.Errorf("存储目录定位文件已丢失（定位文件 %s），且 Root 里没有可用备份；原配置未被删除，请用 `storage set <旧目录>` 指回原目录", p.StorageLocatorFile())
	}
	dir, err := validateLogDir(p.Root)
	if err != nil {
		return err
	}
	c := defaultConfig(p)
	c.StorageDir = dir
	c.StorageLayout = categorizedLayout
	target = storageConfigPath(dir, c.StorageLayout)
	if err := prepareLogRoot(p, c); err != nil {
		return err
	}
	if err := store.WriteJSON(target, c); err != nil {
		return err
	}
	if err := writeStorageLocator(p, storageLocator{StorageDir: dir, Layout: categorizedLayout}); err != nil {
		_ = os.Remove(target)
		return err
	}
	return nil
}

// rootHasDaemonTraces 判定 Root 是否留着守护进程跑过的痕迹：运行
// 状态文件/锁、或 ensure() 建出来的配置与日志目录。全新目录没有
// 这些，定位缺失时可以建默认配置；有痕迹的说明原配置在别的存储
// 目录里，静默建空配置会把它孤立。
func rootHasDaemonTraces(p Paths) bool {
	for _, path := range []string{
		filepath.Join(p.RunDir(), "state.json"),
		filepath.Join(p.RunDir(), "ayud.lock"),
		p.ConfDir(), p.BootLogDir(), p.TaskLogDir(), p.ProgLogDir(),
	} {
		if _, err := os.Lstat(path); err == nil {
			return true
		}
	}
	return false
}
