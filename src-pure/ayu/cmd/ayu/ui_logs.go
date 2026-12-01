package main

import (
	"fmt"
	"path/filepath"
	"strings"
)

// 日志路径推导只留 daemon 侧一份（log_paths.go 的 effectiveLogRoot /
// serviceLogPath / taskLogPath / managerLogDir）：UI 侧直接用报告里的
// 字段拼出同一份 Config/Paths 再调过去，不再各写一套布局规则（R-G3）。
// 两套实现此前已经分叉：UI 侧的兜底漏了 app 服务 Dir/run.log 的情况（G-P2-41）。
func reportLogRoot(rep Report) string {
	return effectiveLogRoot(Paths{Root: rep.Root}, Config{StorageDir: rep.StorageDir, StorageLayout: rep.StorageLayout, LogDir: rep.LogDir})
}
func reportConfigPath(rep Report, p Paths) string {
	if rep.ConfigPath != "" {
		return rep.ConfigPath
	}
	return p.ConfigFile()
}
func serviceReportedLogPath(rep Report, s SvcStatus) string {
	if s.LogPath != "" {
		return s.LogPath
	}
	return serviceLogPath(Paths{Root: rep.Root}, Config{StorageDir: rep.StorageDir, StorageLayout: rep.StorageLayout, LogDir: rep.LogDir}, Service{ID: s.ID, Kind: s.Kind, Dir: s.Dir, LogDir: s.LogDir})
}
func taskReportedLogPath(rep Report, t TaskStatus) string {
	if t.LogPath != "" {
		return t.LogPath
	}
	return taskLogPath(Paths{Root: rep.Root}, Config{StorageDir: rep.StorageDir, StorageLayout: rep.StorageLayout, LogDir: rep.LogDir}, t.ID)
}
func (u *UI) logSettingsScreen() {
	for {
		if !u.refresh() {
			return
		}
		u.header("更换配置目录")
		dir := u.rep.StorageDir
		if dir == "" {
			dir = u.rep.Root
		}
		runtime := u.rep.RuntimeDir
		if runtime == "" {
			runtime = filepath.Join(u.rep.Root, "运行状态")
		}
		u.fields(detailField{"当前目录", dir, ""}, detailField{"配置文件", reportConfigPath(u.rep, u.p), ""}, detailField{"日志目录", reportLogRoot(u.rep), ""}, detailField{"运行状态", runtime, ""})
		fmt.Println()
		u.menuOne(menuItem{"1", "更换目录"})
		u.menuOne(menuItem{"2", "查看分类文件"})
		u.menuFooter()
		switch strings.ToLower(u.prompt()) {
		case "1":
			path := u.ask("新目录（绝对路径，0 返回）:", "")
			if path == "" || path == "0" {
				continue
			}
			msg, err := u.c.run("storage.set", path)
			if err != nil {
				u.say(msg, err)
				u.pause()
			} else {
				u.say("配置目录已更换", nil)
				u.pause()
			}
		case "2":
			u.storageFilesScreen()
		case "", "0":
			return
		default:
			u.invalid()
		}
	}
}
func (u *UI) storageFilesScreen() {
	u.header("分类文件")
	u.section("配置")
	u.fields(detailField{"配置文件", reportConfigPath(u.rep, u.p), ""})
	u.section("日志 · 管理器")
	manager := managerLogDir(Paths{Root: u.rep.Root}, Config{StorageDir: u.rep.StorageDir, StorageLayout: u.rep.StorageLayout, LogDir: u.rep.LogDir})
	for _, name := range []string{"daemon.log", "daemon.out", "boot.log"} {
		u.fields(detailField{name, filepath.Join(manager, name), ""})
	}
	u.section("日志 · 服务")
	if len(u.rep.Services) == 0 {
		u.text("暂无服务")
	}
	for _, s := range u.rep.Services {
		u.fields(detailField{s.Name, serviceReportedLogPath(u.rep, s), ""})
	}
	u.section("日志 · 任务")
	if len(u.rep.Tasks) == 0 {
		u.text("暂无任务")
	}
	for _, t := range u.rep.Tasks {
		u.fields(detailField{t.Name, taskReportedLogPath(u.rep, t), ""})
	}
	u.section("运行状态")
	dir := u.rep.RuntimeDir
	if dir == "" {
		dir = filepath.Join(u.rep.Root, "运行状态")
	}
	u.fields(detailField{"状态文件", filepath.Join(dir, "state.json"), ""})
	u.pause()
}
