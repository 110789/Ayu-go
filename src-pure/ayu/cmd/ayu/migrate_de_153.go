package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// 1.0.153 DE 迁移：默认管理目录与开机二进制由 /data/local/tmp
// 搬进 App 设备加密区（/data/user_de/0/com.ayugo.manager/）。
// 守护进程启动时跑一次（runDaemon 开头，读配置/开日志之前），
// 幂等、best-effort：任何一步失败只记一笔 stderr，继续用原
// 目录启动，绝不因迁移失败拦住守护进程。
//
// 只迁默认的旧 Root（legacyDefaultRoot，/data/local/tmp/Ayu-go-app）：
// 用户显式选过的自定义目录不动（那是他的选择，只改默认）；
// DE Root 已有配置时是已迁过，直接改用 DE Root。
// 旧 /tmp 二进制只在开机脚本不再指着它时才删——脚本还指着它
// （刚升级、App 还没重写脚本）时先留着，等 App 重写脚本后再
// 由 App 删，免得下次开机脚本找不到二进制、守护进程起不来。
// 旧 Root 整个目录改名搬走（同文件系统 /data，内容与权限原样
// 保留）；改名失败时按条目合并搬（moveDirContentsMissing，
// 冲突的旧文件留 .old），再删已空的旧目录。

// rootHasConfig 判定 root 里有没有配置：分类布局 <root>/配置/ayu.json
// 或平铺 <root>/ayu.json，任一存在即算有。
func rootHasConfig(root string) bool {
	if _, err := os.Stat(filepath.Join(root, "配置", "ayu.json")); err == nil {
		return true
	}
	if _, err := os.Stat(filepath.Join(root, "ayu.json")); err == nil {
		return true
	}
	return false
}

// bootScriptUsesLegacyBinary 判定开机脚本是否还指着旧 /tmp 二进制：
// 脚本不存在或读不到按“不指着”处理（没开自启，删二进制无妨）；
// 读得到且内容含旧二进制路径时按“指着”处理，先留着二进制。
func bootScriptUsesLegacyBinary() bool {
	data, err := os.ReadFile(uninstallBootScriptPath)
	if err != nil {
		return false
	}
	return strings.Contains(string(data), legacyBootBinaryPath)
}

// removeLegacyTmpFiles 删掉旧 /tmp 二进制及其旁边 1.0.151 之前
// 的边车文件（/data/local/tmp/Ayu-go.* 的普通文件；Ayu-go-app/
// 是目录，不在 glob 的删除范围——它由 Root 迁移整个搬走）。
// 删不掉的只记一笔，不报错。
func removeLegacyTmpFiles() {
	if err := os.Remove(legacyBootBinaryPath); err != nil && !os.IsNotExist(err) {
		fmt.Fprintf(os.Stderr, "DE 迁移（1.0.153）：旧开机二进制 %s 删不掉，已保留: %v\n", legacyBootBinaryPath, err)
	}
	// 旧二进制旁的边车文件：只删同一目录下 Ayu-go.* 的普通文件，
	// 目录本身（如 Ayu-go-app/，已由 Root 迁移搬走）不动。
	matches, _ := filepath.Glob(filepath.Join(filepath.Dir(legacyBootBinaryPath), "Ayu-go.*"))
	for _, m := range matches {
		fi, err := os.Lstat(m)
		if err != nil || !fi.Mode().IsRegular() {
			continue
		}
		if err := os.Remove(m); err != nil && !os.IsNotExist(err) {
			fmt.Fprintf(os.Stderr, "DE 迁移（1.0.153）：旧边车文件 %s 删不掉，已保留: %v\n", m, err)
		}
	}
}

// removeLegacyConfigBackups 删掉 1.0.155 及之前版本留下的配置备份
// 目录 <Root>/备份（1.0.156 起配置备份功能已移除，改成配置导出
// 与导入；用户确认旧备份无用）。只删 Root 下确切叫“备份”的目录，
// 且必须是真实目录（不是符号链接，免得跟到别处）；其他任何东西
// 都不动。best-effort：删不掉只记一笔 stderr，继续启动。
// 每次启动都跑一次（幂等），自定义 Root 也一样清。
func removeLegacyConfigBackups(p Paths) {
	if p.Root == "" {
		return
	}
	dir := filepath.Join(p.Root, "备份")
	fi, err := os.Lstat(dir)
	if err != nil {
		return
	}
	if !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
		return
	}
	if err := os.RemoveAll(dir); err != nil {
		fmt.Fprintf(os.Stderr, "清理旧配置备份目录 %s 失败，已保留: %v\n", dir, err)
		return
	}
	fmt.Fprintf(os.Stderr, "已删除旧配置备份目录 %s（1.0.156 起备份功能已移除）\n", dir)
}

// migrateDE153 把默认的旧 Root（/tmp）迁到 DE Root。p.Root 可能被
// 改写成 DE Root（调用方继续用更新后的 p 启动）。自定义 Root 不动；
// DE Root 已有配置时直接改用它；旧 Root 与 DE Root 都没有配置时不动
// （全新安装，守护进程会在 DE Root 建新配置）。
func migrateDE153(p *Paths) {
	if p == nil || p.Root == "" {
		return
	}
	root := canonicalRoot(p.Root)
	legacy := canonicalRoot(legacyDefaultRoot)
	de := canonicalRoot(defaultRoot)
	// 自定义目录：不动，只认默认旧 Root 与 DE Root。
	if root != legacy && root != de {
		return
	}
	// DE Root 已有配置：已迁过。所管 Root 还是旧的时改用 DE。
	if rootHasConfig(de) {
		if root == legacy {
			p.Root = de
			fmt.Fprintf(os.Stderr, "DE 迁移（1.0.153）：配置已在 %s，改用新目录\n", de)
		}
		return
	}
	// DE Root 没有配置，旧 Root 有配置：整个目录搬过去。
	if !rootHasConfig(legacy) {
		return
	}
	if err := os.MkdirAll(filepath.Dir(de), 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "DE 迁移（1.0.153）：建 DE 父目录失败，未迁移: %v\n", err)
		return
	}
	moved := false
	if _, err := os.Lstat(de); os.IsNotExist(err) {
		if err := os.Rename(legacy, de); err == nil {
			moved = true
		} else {
			fmt.Fprintf(os.Stderr, "DE 迁移（1.0.153）：旧目录改名失败，改按条目合并搬: %v\n", err)
		}
	}
	if !moved {
		if err := os.MkdirAll(de, 0o755); err != nil {
			fmt.Fprintf(os.Stderr, "DE 迁移（1.0.153）：建 DE 目录失败，未迁移: %v\n", err)
			return
		}
		if err := moveDirContentsMissing(legacy, de); err != nil {
			fmt.Fprintf(os.Stderr, "DE 迁移（1.0.153）：旧目录未完全搬走，已保留: %v\n", err)
			// 并发兜底：另一个进程可能刚把旧目录搬走了（改名竞态）——
			// DE 里已有配置时改用 DE，别继续用已不存在的旧 Root，
			// 否则会在旧位置建一份空配置，两个守护进程各管一份。
			if rootHasConfig(de) {
				p.Root = de
				fmt.Fprintf(os.Stderr, "DE 迁移（1.0.153）：DE 里已有配置（另一进程刚迁完），改用新目录\n")
			}
			return
		}
		if err := os.Remove(legacy); err != nil {
			fmt.Fprintf(os.Stderr, "DE 迁移（1.0.153）：旧目录 %s 删不掉（里面可能还有未搬走的文件），已保留: %v\n", legacy, err)
			return
		}
	}
	fmt.Fprintf(os.Stderr, "DE 迁移（1.0.153）：管理目录已由 %s 迁到 %s\n", legacy, de)
	p.Root = de
	// 旧 /tmp 二进制：开机脚本不再指着它时才删，脚本还指着它
	// 时先留着，等 App 重写脚本后再由 App 删。
	if bootScriptUsesLegacyBinary() {
		fmt.Fprintf(os.Stderr, "DE 迁移（1.0.153）：开机脚本还指着旧二进制，先留着，等 App 重写脚本后再删\n")
		return
	}
	removeLegacyTmpFiles()
}
