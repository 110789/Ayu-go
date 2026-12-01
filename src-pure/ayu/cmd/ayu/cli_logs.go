package main

import (
	"fmt"
	"os"
)

func cmdLogs(c *Client, args []string) int {
	if len(args) == 0 {
		rep, err := c.report()
		if err != nil {
			return show("", err)
		}
		fmt.Printf("日志根目录: %s\n", reportLogRoot(rep))
		if rep.LogDir == "" {
			fmt.Println("使用默认目录（跟随数据目录）")
		}
		for _, s := range rep.Services {
			fmt.Printf("%s: %s\n", s.ID, serviceReportedLogPath(rep, s))
		}
		return 0
	}
	if len(args) == 2 && args[0] == "set" {
		return show(c.run("logs.set", args[1]))
	}
	if len(args) == 3 && args[0] == "service" {
		return show(c.run("logs.service", args[1], args[2]))
	}
	fmt.Fprintln(os.Stderr, "用法: Ayu-go logs | logs set <绝对目录|-> | logs service <标识> <绝对目录|->")
	return 2
}
