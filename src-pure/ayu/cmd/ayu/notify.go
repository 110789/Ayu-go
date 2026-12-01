package main

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// notifyApp 发一条通知（root 方式，1.0.80 起）：守护进程跑 `am broadcast`
// 发一条显式广播给 App 的 NotifyReceiver，App 再用自己的
// NotificationManager 发——这才是正经的 Ayu-go 通知：带 App 的名字
// 和机器人图标，点一下能打开 App。
//
// 之前走 `cmd notification post`：这台 ColorOS 的 cmd 没有 --package，
// 去掉 --package 后命令回 `posting for user 0` 但通知栏里什么也没出来
// （进了 shell_cmd 渠道不显示），用户真机两次确认。此路作废。
//
// 显式广播（-n 指到接收器），App 没在前台也能收到；系统会在需要时把
// App 进程拉起来再投递。尽力而为：发失败只记日志，不影响守护进程干活。
func (d *Daemon) notifyApp(tag, title, body string) {
	if tag == "" || title == "" {
		return
	}
	// 5 秒超时：am 一挂不能拖死 mainLoop（监督与调度全停在这一行）。
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// am 在 /system/bin/am，写绝对路径，不依赖守护进程的 PATH。
	cmd := exec.CommandContext(ctx, "/system/bin/am", "broadcast",
		"-n", "com.ayugo.manager/.NotifyReceiver",
		"-a", "com.ayugo.manager.NOTIFY",
		"--es", "tag", tag,
		"--es", "title", title,
		"--es", "body", body)
	out, err := cmd.CombinedOutput()
	if d.lg == nil {
		return
	}
	if err != nil {
		d.lg.Printf("发通知广播失败 %s: %v %s", tag, err, strings.TrimSpace(string(out)))
		return
	}
	// am 退出码 0 不等于送达：解析输出里的完成行与 result，
	// 异常时记一笔，别静默丢通知。
	text := strings.TrimSpace(string(out))
	if !strings.Contains(text, "Broadcast completed") {
		d.lg.Printf("发通知广播未见完成行 %s: %s", tag, text)
		return
	}
	if i := strings.Index(text, "result="); i >= 0 {
		rest := text[i+len("result="):]
		if j := strings.IndexAny(rest, " \t\r\n"); j >= 0 {
			rest = rest[:j]
		}
		if rest != "0" {
			d.lg.Printf("发通知广播结果异常 %s: result=%s %s", tag, rest, text)
		}
	}
}

// notifySvcCrash：服务意外退出、监督器准备拉起时发（每轮崩溃只发一次）。
func (d *Daemon) notifySvcCrash(s Service) {
	d.notifyApp("svc_"+s.ID, "服务异常："+s.Name+" 已停止", "守护进程正在重新启动…")
}

// notifySvcRecovered：服务拉起成功后，用同一个 tag 把那条通知更新成“已恢复”。
func (d *Daemon) notifySvcRecovered(s Service) {
	body := ""
	if pids := d.pidsOf(s); len(pids) > 0 {
		body = fmt.Sprintf("PID %d", pids[0])
		if kb, ok := readProcRSS(pids[0]); ok {
			body += " · 内存 " + fmtMemKB(kb)
		}
	}
	d.notifyApp("svc_"+s.ID, s.Name+" 已恢复运行", body)
}

// notifySvcGaveUp：服务达到连续重启上限、监督器放弃时发。
func (d *Daemon) notifySvcGaveUp(s Service) {
	d.notifyApp("svc_"+s.ID, s.Name+" 已达重启上限", "等待手动处理")
}

// notifyTaskFailed：定时任务（非手动触发）失败时发。rc==124 是超时。
func (d *Daemon) notifyTaskFailed(t Task, rc int, hardCapped bool) {
	body := fmt.Sprintf("退出码 %d", rc)
	if rc == 124 {
		if hardCapped {
			body = "不限时任务已运行 " + fmtDuration(taskHardCap) + "，已强制结束"
		} else if t.TimeoutSec > 0 {
			body = fmt.Sprintf("超时（%d 秒），已强制结束", t.TimeoutSec)
		}
		// TimeoutSec<=0 时 execTask 一律走硬上限并置 hardCapped=true，
		// 所以 rc==124 且 !hardCapped 且 TimeoutSec<=0 的组合不存在，
		// 不再单列分支；万一走到这里 body 保持“退出码 124”。
	}
	d.notifyApp("task_"+t.ID, "定时任务失败："+t.Name, body)
}

func fmtMemKB(kb int64) string {
	if kb >= 1024 {
		return fmt.Sprintf("%.1f MB", float64(kb)/1024)
	}
	return fmt.Sprintf("%d KB", kb)
}
