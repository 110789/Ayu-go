package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"ayu/internal/store"
)

// notifyTokenPathFor 是 token 文件在 Root 里的完整路径（1.0.152 起：
// 写进所管的 Root/运行状态/，不再直接放 Root 下）：守护进程第一次
// 发通知时在 Root 里生成一个随机 token，之后每次发通知都把它
// 当 extra 带上；App 的 NotifyReceiver 收到广播先对 token，
// 对不上就丢掉——别的 App 再也不能伪造通知。文件名不带 Root
// 哈希：token 只认“这份 Root”，不认二进制；两个不同 Root 的
// 守护进程各有自己的 token，同一 Root 的两份二进制（私有目录 +
// 开机）共用同一个 token（它们本来就是同一个 App 的守护进程）。
func notifyTokenPathFor(root string) string {
	return filepath.Join(sidecarDir(root), "Ayu-go.notify-token")
}

// validNotifyToken 校验 token 格式：32 位小写十六进制。
func validNotifyToken(tok string) bool {
	if len(tok) != 32 {
		return false
	}
	for _, c := range tok {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// notifyTokenMu 串行化 token 的加载-生成-写盘（A6-P1-2）：notifyApp
// 的调用方是并发的（监督、任务执行、重启重试各走自己的 goroutine），
// token 文件不存在的那一刻两个并发通知会各自生成一个不同的 token、
// 各自写盘，后写者获胜，先写者那条广播带的 token 就失效、被接收器
// 丢掉。读-判-生成-写全程持锁，第二个调用进锁后重读文件即看到第一
// 个写好的合法 token，不再重复生成。注意：这里只加锁、不加内存缓存——
// 文件仍是唯一事实来源，token 文件被删后下次通知会重新生成，接收器
// 每次现读也能对上；纯内存缓存会让删文件后守护进程永远发旧 token。
var notifyTokenMu sync.Mutex

// loadOrCreateNotifyTokenAt 读 path 里的 token；文件不存在或内容
// 不是合法 token 时生成一个新的写回去。写失败返回错误，调用方
// 不发这条通知——没 token 的广播接收器一定会丢掉，发了也白发。
// 文件 0600、原子写（store.WriteBytes），只有 root 与同 UID 能读。
func loadOrCreateNotifyTokenAt(path string) (string, error) {
	notifyTokenMu.Lock()
	defer notifyTokenMu.Unlock()
	// 跨进程互斥（A7-P2-4）：notifyTokenMu 只防进程内并发，两个
	// 共用同一份二进制的守护进程同时首次生成仍可能各写一个
	// token、后写者获胜。锁文件与 token 同目录，flock 在文件描述符
	// 关闭时自动释放；锁建不出来也不堵通知，退回进程内锁（旧行为）。
	lockf, lerr := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if lerr == nil {
		_ = syscall.Flock(int(lockf.Fd()), syscall.LOCK_EX)
		defer func() {
			_ = syscall.Flock(int(lockf.Fd()), syscall.LOCK_UN)
			_ = lockf.Close()
		}()
	}
	if raw, err := os.ReadFile(path); err == nil {
		if tok := strings.TrimSpace(string(raw)); validNotifyToken(tok) {
			// 已存在且合法的 token 也要验权限：0600 只在创建时由
			// store.WriteBytes 保证，文件若已被改松（手动创建、旧版
			// 遗留），这里纠正为 0600；纠正失败就删掉重建，别让一个
			// 别人能读的 token 继续用（A6-P2-16）。
			if fi, serr := os.Stat(path); serr == nil && fi.Mode().Perm() != 0o600 {
				if cerr := os.Chmod(path, 0o600); cerr == nil {
					return tok, nil
				}
				_ = os.Remove(path)
			} else {
				return tok, nil
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		// token 路径是目录、或读报非 NotExist 错误时不再直接返回：
		// 删掉挡路的旧文件再重建，别让一条通知永久发不出去
		// （A7-P2-4）。删不掉（如非空目录）时下面的写盘仍会失败、
		// 照常返回错误。
		fmt.Fprintf(os.Stderr, "通知 token 读取失败（%v），尝试删除后重建: %s\n", err, path)
		if rerr := os.Remove(path); rerr != nil {
			fmt.Fprintf(os.Stderr, "通知 token 旧文件删除失败: %v\n", rerr)
		}
	}
	var rnd [16]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return "", fmt.Errorf("生成通知 token 失败: %w", err)
	}
	tok := hex.EncodeToString(rnd[:])
	if err := store.WriteBytes(path, []byte(tok)); err != nil {
		return "", fmt.Errorf("保存通知 token 失败 %s: %w", path, err)
	}
	return tok, nil
}

func loadOrCreateNotifyToken(root string) (string, error) {
	return loadOrCreateNotifyTokenAt(notifyTokenPathFor(root))
}

// 注意（A6-P2-16，有意不做轮换）：token 没有轮换入口——token 是 0600
// root-only 文件，无调用方、无触发时机，单独立一个无调用方的轮换
// IPC 命令等于死代码；轮换需求留待以后有调用方时再做。

// notifyBroadcastArgs 拼 am broadcast 的完整参数表（可测：token
// 必须作为 --es token 带上，顺序固定）。
func notifyBroadcastArgs(tag, title, body, token string) []string {
	return []string{"/system/bin/am", "broadcast",
		"-n", "com.ayugo.manager/.NotifyReceiver",
		"-a", "com.ayugo.manager.NOTIFY",
		"--es", "tag", tag,
		"--es", "title", title,
		"--es", "body", body,
		"--es", "token", token}
}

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
type notifyJob struct {
	d                *Daemon
	tag, title, body string
	done             chan struct{} // 非空时是 flush 屏障：worker 处理到这里就关它
}

// 通知异步队列：am broadcast 最坏卡 5 秒，同步发会把调用它的
// 主循环（监督/探活/条件检查）一起拖住。单 worker 串行发送
// 保持同 tag 通知的先后（崩溃→恢复不能倒序）；队列满时丢弃
// 并记日志，绝不阻塞调用方。守护进程退出时队列里没发出的
// 通知会丢——尽力而为的通知可以接受这个取舍。
var (
	notifyQueue      = make(chan notifyJob, 64)
	notifyWorkerOnce sync.Once
)

func startNotifyWorker() {
	notifyWorkerOnce.Do(func() {
		go func() {
			for j := range notifyQueue {
				if j.done != nil {
					close(j.done)
					continue
				}
				j.d.sendNotify(j.tag, j.title, j.body)
			}
		}()
	})
}

func (d *Daemon) notifyApp(tag, title, body string) {
	if tag == "" || title == "" {
		return
	}
	startNotifyWorker()
	select {
	case notifyQueue <- notifyJob{d: d, tag: tag, title: title, body: body}:
	default:
		if d.lg != nil {
			d.lg.Printf("通知队列已满，丢弃通知 %s", tag)
		}
	}
}

func (d *Daemon) sendNotify(tag, title, body string) {
	// 1.0.109：广播带 token，接收器对不上就丢（audit #4 J-P1-2 的
	// 长期修法）。token 拿不到就不发——没 token 的广播一定会被丢，
	// 发了也白发，只记一笔。
	token, err := loadOrCreateNotifyToken(d.paths.Root)
	if err != nil {
		if d.lg != nil {
			d.lg.Printf("通知 token 拿不到，跳过通知 %s: %v", tag, err)
		}
		return
	}
	// 5 秒超时：am 一挂不能拖死 mainLoop（监督与调度全停在这一行）。
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// am 在 /system/bin/am，写绝对路径，不依赖守护进程的 PATH。
	args := notifyBroadcastArgs(tag, title, body, token)
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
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

// flushNotifyQueue 等队列里已排的通知都发完。仅测试保留：
// 异步 worker 会在测试清理临时目录后还写 token 文件，测试
// 靠它收敛；生产路径不调用，不要当死代码删。
func flushNotifyQueue() {
	startNotifyWorker()
	done := make(chan struct{})
	notifyQueue <- notifyJob{done: done}
	<-done
}
