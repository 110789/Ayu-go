package main

import (
	"fmt"
	"os"
)

func cmdStorage(c *Client, args []string) int {
	if len(args) == 0 {
		rep, err := c.report()
		if err != nil {
			return show("", err)
		}
		if rep.StorageDir != "" {
			fmt.Printf("配置与日志统一目录: %s\n", rep.StorageDir)
		} else {
			fmt.Println("当前保留旧版默认布局；使用 storage set 统一设置。")
		}
		fmt.Printf("配置文件: %s\n日志目录: %s\n运行状态: %s\n", rep.ConfigPath, reportLogRoot(rep), rep.RuntimeDir)
		for _, s := range rep.Services {
			fmt.Printf("服务 %s: %s\n", s.ID, serviceReportedLogPath(rep, s))
		}
		for _, t := range rep.Tasks {
			fmt.Printf("任务 %s: %s\n", t.ID, taskReportedLogPath(rep, t))
		}
		return 0
	}
	if len(args) == 2 && args[0] == "set" {
		return show(c.run("storage.set", args[1]))
	}
	fmt.Fprintln(os.Stderr, "用法: Ayu-go storage | storage set <共同存放配置和日志的绝对目录|->")
	return 2
}
