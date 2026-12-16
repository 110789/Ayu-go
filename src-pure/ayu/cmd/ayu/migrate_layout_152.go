package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// 1.0.152 布局迁移：日志目录“日志”→“运行日志”，边车文件由 Root 直放
// → <Root>/运行状态/。守护进程启动时跑一次（runDaemon 开头，
// 读配置/开日志之前），幂等、best-effort：任何一步失败只记一笔
// stderr，继续用新路径启动，绝不因迁移失败拦住守护进程。
//
// 安全底线：绝不删没有新去处的数据。文件搬不走（改名失败、目标
// 是目录、内容冲突且改名失败）时留在原地、记一笔，旧目录也随之
// 保留；只有全部条目都搬走后，旧目录才是空的，才删它（os.Remove，
// 空目录才能删，不用 RemoveAll）。

// legacyLogDirName 是 1.0.151 版分类布局的日志目录名
// （<存储目录>/日志/）：只在迁移里认它，新代码一律用
// log_paths.go 的 categorizedLogDirName（运行日志）。
const legacyLogDirName = "日志"

// migrateLayout152 迁一次 1.0.151 版布局：
//   - 所管 Root 里直放的边车文件 → <Root>/运行状态/
//   - 默认 Root（锚点所在）里直放的边车文件 → <默认 Root>/运行状态/
//   - 分类布局的旧日志目录 <存储目录>/日志/ → <存储目录>/运行日志/
//     （存储目录按定位文件解析；解析不到时按 Root 本身算，默认布局下
//     存储目录就是 Root；没有旧目录时是空操作）。
func migrateLayout152(p Paths) {
	if p.Root == "" {
		return
	}
	root := canonicalRoot(p.Root)
	migrateSidecarsInRoot(root)
	if dr := canonicalRoot(defaultRoot); dr != root {
		migrateSidecarsInRoot(dr)
	}
	targets := map[string]bool{root: true}
	if loc, err := p.readStorageLocator(); err == nil && loc.StorageDir != "" && loc.Layout == categorizedLayout {
		targets[filepath.Clean(loc.StorageDir)] = true
	}
	for dir := range targets {
		migrateLogDir(dir)
	}
}

// isLooseSidecarFile 判定 Root 下直放的文件是不是 1.0.151 版边车文件：
// 选择文件、定位备份、自定义标记、通知 token 及其锁。只认确切的文件名
// 模式，不 glob 别的；目录、符号链接等非普通文件不认（调用方再按
// 类型过滤一次）。
func isLooseSidecarFile(name string) bool {
	switch name {
	case "Ayu-go.notify-token", "Ayu-go.notify-token.lock":
		return true
	}
	for _, prefix := range []string{"Ayu-go.last-dir.", "Ayu-go.storage-backup.", "Ayu-go.custom-storage."} {
		if strings.HasPrefix(name, prefix) && strings.HasSuffix(name, ".json") {
			return true
		}
	}
	return false
}

// migrateSidecarsInRoot 把 root 下直放的 1.0.151 版边车文件搬进
// root/运行状态/。root 不存在或没有直放的边车文件时是空操作。
func migrateSidecarsInRoot(root string) {
	ents, err := os.ReadDir(root)
	if err != nil {
		return
	}
	moved := 0
	for _, e := range ents {
		if !isLooseSidecarFile(e.Name()) {
			continue
		}
		if err := moveFilePreserving(filepath.Join(root, e.Name()), filepath.Join(sidecarDir(root), e.Name())); err != nil {
			fmt.Fprintf(os.Stderr, "布局迁移（1.0.152）：边车文件 %s 搬不走，已留在原地: %v\n", filepath.Join(root, e.Name()), err)
			continue
		}
		moved++
	}
	if moved > 0 {
		fmt.Fprintf(os.Stderr, "布局迁移（1.0.152）：%d 个边车文件已从 %s 搬进 %s\n", moved, root, sidecarDir(root))
	}
}

// migrateLogDir 把 <storage>/日志/ 迁成 <storage>/运行日志/：
// 旧目录不存在是空操作；新目录不存在时整个目录改名（同文件系统，
// 内容原样保留）；新旧都存在时把旧目录里新目录缺的文件搬过去，
// 再删已空的旧目录。
func migrateLogDir(storage string) {
	oldDir := filepath.Join(storage, legacyLogDirName)
	newDir := filepath.Join(storage, categorizedLogDirName)
	fi, err := os.Lstat(oldDir)
	if err != nil {
		return
	}
	if !fi.IsDir() {
		// 旧路径存在但不是目录（有人在存储目录下放了一个叫“日志”的
		// 普通文件）：不动它，免得改名后留下一个叫“运行日志”的文件、
		// 把以后建日志目录的 MkdirAll 顶掉。
		fmt.Fprintf(os.Stderr, "布局迁移（1.0.152）：%s 不是目录，已跳过\n", oldDir)
		return
	}
	if _, err := os.Lstat(newDir); os.IsNotExist(err) {
		if err := os.Rename(oldDir, newDir); err != nil {
			fmt.Fprintf(os.Stderr, "布局迁移（1.0.152）：日志目录 %s 改名 %s 失败，已留在原地: %v\n", oldDir, newDir, err)
			return
		}
		fmt.Fprintf(os.Stderr, "布局迁移（1.0.152）：日志目录已由 %s 迁到 %s\n", oldDir, newDir)
		return
	} else if err != nil {
		fmt.Fprintf(os.Stderr, "布局迁移（1.0.152）：日志目录 %s 无法检查，已留在原地: %v\n", newDir, err)
		return
	}
	// 新旧目录都存在：只搬新目录里缺的文件，冲突的旧文件改名
	// 保存在新目录里（.old 后缀），再删已空的旧目录。
	if err := moveDirContentsMissing(oldDir, newDir); err != nil {
		fmt.Fprintf(os.Stderr, "布局迁移（1.0.152）：旧日志目录 %s 未完全搬走，已保留: %v\n", oldDir, err)
		return
	}
	if err := os.Remove(oldDir); err != nil {
		fmt.Fprintf(os.Stderr, "布局迁移（1.0.152）：旧日志目录 %s 删不掉（里面可能还有未搬走的文件），已保留: %v\n", oldDir, err)
		return
	}
	fmt.Fprintf(os.Stderr, "布局迁移（1.0.152）：旧日志目录 %s 已合并进 %s\n", oldDir, newDir)
}

// moveDirContentsMissing 把 src 下的条目搬进 dst：子目录递归，
// 普通文件走 moveFilePreserving；全部搬走后 src 应只剩空目录，
// 调用方再删它。任一条目搬失败返回错误，src 原样保留。
func moveDirContentsMissing(src, dst string) error {
	ents, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	var firstErr error
	for _, e := range ents {
		srcPath := filepath.Join(src, e.Name())
		dstPath := filepath.Join(dst, e.Name())
		var err error
		if e.IsDir() {
			if mkErr := os.MkdirAll(dstPath, 0o755); mkErr != nil {
				err = mkErr
			} else {
				err = moveDirContentsMissing(srcPath, dstPath)
				if err == nil {
					// 子目录已搬空，删掉它；删不掉（里面还有东西）
					// 不算这轮的失败，顶层按旧目录非空保留。
					_ = os.Remove(srcPath)
				}
			}
		} else if e.Type().IsRegular() {
			err = moveFilePreserving(srcPath, dstPath)
		} else {
			fmt.Fprintf(os.Stderr, "布局迁移（1.0.152）：跳过非普通文件 %s（不是目录也不是普通文件）\n", srcPath)
			err = fmt.Errorf("跳过非普通文件 %s", srcPath)
		}
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// moveFilePreserving 把一个普通文件从 src 搬到 dst，绝不丢数据：
//   - dst 不存在：直接改名（同文件系统，内容与权限原样保留）。
//   - dst 已存在且内容相同：删掉 src 那份重复文件。
//   - dst 已存在且内容不同：src 改名存进 dst 旁边（.old、.old-2…），
//     旧内容保留待查，不覆盖新文件。
//   - src 不是普通文件、或 dst 是目录：不搬，返回错误。
func moveFilePreserving(src, dst string) error {
	fi, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s 不是普通文件", src)
	}
	if di, err := os.Lstat(dst); err == nil {
		if di.IsDir() {
			return fmt.Errorf("目标 %s 是目录，无法覆盖", dst)
		}
		if !di.Mode().IsRegular() {
			return fmt.Errorf("目标 %s 不是普通文件，无法覆盖", dst)
		}
		same, cmpErr := sameFileContents(src, dst)
		if cmpErr != nil {
			return cmpErr
		}
		if same {
			return os.Remove(src)
		}
		// 内容冲突：旧文件改名保留，不覆盖新文件。
		keep := dst + ".old"
		for i := 2; ; i++ {
			if _, err := os.Lstat(keep); os.IsNotExist(err) {
				break
			} else if err != nil {
				return err
			}
			keep = fmt.Sprintf("%s.old-%d", dst, i)
		}
		if err := os.Rename(src, keep); err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "布局迁移（1.0.152）：%s 在新位置已有不同内容，旧文件保留为 %s\n", src, keep)
		return nil
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return os.Rename(src, dst)
}

// sameFileContents 比较两个普通文件内容是否相同（先比大小，
// 大小不同直接判不同，免得把几十 MB 的日志全读进内存；
// 再比字节；读失败返回错误，调用方按“搬不走”处理）。
func sameFileContents(a, b string) (bool, error) {
	fa, err := os.Stat(a)
	if err != nil {
		return false, err
	}
	fb, err := os.Stat(b)
	if err != nil {
		return false, err
	}
	if fa.Size() != fb.Size() {
		return false, nil
	}
	// 分块流式比较：大小相同的两个大日志不该全量读进内存。
	fa2, err := os.Open(a)
	if err != nil {
		return false, err
	}
	defer fa2.Close()
	fb2, err := os.Open(b)
	if err != nil {
		return false, err
	}
	defer fb2.Close()
	ba := make([]byte, 64*1024)
	bb := make([]byte, 64*1024)
	for {
		na, ea := io.ReadFull(fa2, ba)
		nb, eb := io.ReadFull(fb2, bb)
		if na != nb || !bytes.Equal(ba[:na], bb[:nb]) {
			return false, nil
		}
		if ea == io.EOF || ea == io.ErrUnexpectedEOF {
			return eb == io.EOF || eb == io.ErrUnexpectedEOF, nil
		}
		if ea != nil {
			return false, ea
		}
		if eb != nil && eb != io.ErrUnexpectedEOF {
			return false, eb
		}
	}
}
