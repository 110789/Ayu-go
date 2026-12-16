//go:build linux

package main

import (
	"context"
	"encoding/binary"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
)

// 卸载看门（1.0.147 移植到 1.0.150）：Android 不给被卸载的 App 回调，所以由以 root
// 身份跑在 App 之外的守护进程自己发现 App 没了、再自清理。
//
// 触发条件认设备加密区数据目录消失：升级时它还在，不会误触发；
// 卸载时系统删掉整个 DE 目录，inotify 事件即到。不能只看
// /data/data（凭据加密区）：重启后首次解锁前 CE 还没挂好，stat
// 会报不存在，2026-12-16 真机就因此在开机早期误判卸载、跑了一遍
// 清理。DE 区解锁前就在，所以判定与看门都以 DE 为准，CE 只作
// 第二重确认：两个都不存在才算卸载。
//
// 事件驱动、零稳态开销：watch goroutine 只阻塞在 inotify 的 Read 上，
// 不轮询、不新增唤醒、不动监督间隔/报告缓存/端口缓存。它只发信号，
// 清理本身由主循环（runMainLoop 的 select 分支）同步做，不和监督抢跑。
//
// 1.0.153：配置根与二进制都在 App 设备加密区（DE 存储），卸载时系统
// 自动删整个 DE 目录，清理只剩“停服务 + 删开机脚本”两件事（开机脚本
// 在 /data/adb/service.d/，不在 DE 区，系统不会删）。

// 固定 Android 路径（包级变量，供测试覆盖；生产值即下面这几个）。
var (
	// uninstallAppDataDir 是 App 的数据目录：它消失 = App 已卸载。
	uninstallAppDataDir = "/data/user_de/0/com.ayugo.manager"
	// uninstallAppCEDataDir 是凭据加密区数据目录，只作第二重确认：
	// 解锁前它不存在是正常的，单独消失不算卸载。
	uninstallAppCEDataDir = "/data/data/com.ayugo.manager"
	// uninstallAppDataParentDir 是 inotify 要盯的父目录（DE 区，
	// 解锁前就存在，看门在开机早期也能建起来）。
	uninstallAppDataParentDir = "/data/user_de/0"
	// uninstallBootScriptPath 是开机脚本：卸载清理时删掉，免得下次
	// 开机又把已删的守护进程拉起来。1.0.153 起它是唯一要删的文件：
	// 配置根与二进制都在 DE 存储里，卸载时系统自动删。
	uninstallBootScriptPath = "/data/adb/service.d/ayu-go.sh"
)

const uninstallAppPackageName = "com.ayugo.manager"

// isAppDataDirGone 判定 App 数据目录是否已不存在。stat 报错但不是
// “不存在”（如权限问题）时按“还在”处理：别因一次瞬时错误就把
// 守护进程和全部服务清掉。
func isAppDataDirGone() bool {
	return isDirGone(uninstallAppDataDir) && isDirGone(uninstallAppCEDataDir)
}

func isDirGone(path string) bool {
	_, err := os.Stat(path)
	return err != nil && os.IsNotExist(err)
}

// logcatUninstall 往 logcat 写一行卸载清理的留底（best-effort：
// daemon.log 在配置根里，清理时连配置根一起删，删了就没了，所以
// 清理前先写 logcat）。log 命令失败就忽略，不影响清理本身。
func logcatUninstall(msg string) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = exec.CommandContext(ctx, "log", "-p", "i", "-t", "Ayu-go", msg).Run()
}

// uninstallWatcher 用 inotify 盯 parentDir：里面名为
// uninstallAppPackageName 的子目录被删（IN_DELETE）或移走
// （IN_MOVED_FROM）时，往 notify 发一个信号后停止。
// 只有这一个事件名会触发：父目录里别的 App 目录被删与我们无关。
type uninstallWatcher struct {
	fd     int
	wd     int
	notify chan<- struct{}
	once   sync.Once
}

func newUninstallWatcher(parentDir string, notify chan<- struct{}) (*uninstallWatcher, error) {
	fd, err := syscall.InotifyInit()
	if err != nil {
		return nil, err
	}
	wd, err := syscall.InotifyAddWatch(fd, parentDir, syscall.IN_DELETE|syscall.IN_MOVED_FROM)
	if err != nil {
		_ = syscall.Close(fd)
		return nil, err
	}
	w := &uninstallWatcher{fd: fd, wd: wd, notify: notify}
	go w.loop()
	return w, nil
}

// Close 关掉 inotify fd：阻塞在 Read 上的 loop 随即返回、退出。
// 多次调用无害。
func (w *uninstallWatcher) Close() {
	w.once.Do(func() { _ = syscall.Close(w.fd) })
}

func (w *uninstallWatcher) loop() {
	var buf [4096]byte
	for {
		n, err := syscall.Read(w.fd, buf[:])
		if err != nil || n <= 0 {
			return
		}
		if w.handleEvents(buf[:n]) {
			return
		}
	}
}

// inotifyEventSize 是内核 struct inotify_event 的头大小（wd/mask/
// cookie/len 共 16 字节）。注意不能用 unsafe.Sizeof(syscall.
// InotifyEvent{})：Go 里它是 20（含零长 Name 数组的填充），按它
// 切事件会越界、把第一个事件整个丢掉。
const inotifyEventSize = 16

// handleEvents 解析一次 Read 读到的 inotify 事件：命中目标目录消失
// 就发信号并返回 true（调用方停止监听）；否则返回 false 继续等。
func (w *uninstallWatcher) handleEvents(data []byte) bool {
	const eventSize = inotifyEventSize
	for off := 0; off+eventSize <= len(data); {
		mask := binary.LittleEndian.Uint32(data[off+4 : off+8])
		nameLen := binary.LittleEndian.Uint32(data[off+12 : off+16])
		end := off + eventSize + int(nameLen)
		if end > len(data) {
			return false
		}
		if mask&(syscall.IN_DELETE|syscall.IN_MOVED_FROM) != 0 {
			name := strings.TrimRight(string(data[off+eventSize:end]), "\x00")
			if name == uninstallAppPackageName {
				select {
				case w.notify <- struct{}{}:
				default:
				}
				return true
			}
		}
		off = end
	}
	return false
}
