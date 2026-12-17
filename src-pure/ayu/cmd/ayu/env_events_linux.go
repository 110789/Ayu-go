//go:build linux

package main

import (
	"encoding/binary"
	"fmt"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

// envEvents 环境事件源（事件驱动，WiFi 快速触发）：三路并行，
// 任一路收到相关变化都唤醒主循环现评条件，读数仍走原有
// wifiSSID/chargingState/deviceUnlocked 单次读取，事件本身不
// 下结论（SSID 只能靠 cmd wifi status 读，事件只负责“现在
// 就去读”，驻留确认见 features.go condDwell）：
//
//   - RTNETLINK（NETLINK_ROUTE，RTMGRP_LINK + IPv4/IPv6
//     IFADDR 组）：WiFi 关联/断开在接口层表现为 carrier/
//     operstate 变化（RTM_NEWLINK）与 DHCP 地址增删
//     （RTM_NEWADDR/DELADDR），这是内核网络栈的正式通知
//     通道，root 下可绑，是 WiFi 连/断最可靠的事件源。
//     不订阅 ROUTE 组：路由变化太频繁且与 SSID 无关，
//     地址+链路已覆盖关联完成/断开的时点。
//   - uevent netlink（NETLINK_KOBJECT_UEVENT）：power_supply
//     变化（插拔充电）、rfkill（WiFi 开关）、net 子系统
//     接口增删。单靠它不可靠：SSID 关联/断开时 wlan 接口
//     本身常不增删、状态不变，uevent 可能根本不发——这正是
//     旧版“事件驱动却仍慢”的主因之一，故与 RTNETLINK 并行
//     互补（充电仍主要靠它）。
//   - inotify 盯 CE 数据目录父目录（解锁后 CE 目录出现）+
//     power_supply 目录（充电兜底）。
//
// 不用 inotify 盯 /proc/net/wireless：procfs 是虚拟文件系统，
// 内容变化不产生 fsnotify/inotify 事件（watch 即使加得上也
// 永不触发），盯它等于没有事件源；同理 sysfs 属性文件
// （operstate/carrier）也不发 inotify（只能 poll POLLPRI，
// 而 RTM_NEWLINK 已覆盖同一变化，不重复实现）。
//
// 事件源部分失败（权限/SELinux/内核不支持）只丢那一路，其余
// 继续；全部失败才返回错误。按类记录哪路活着（wifiOK 只认
// RTNETLINK、chargeOK 认 uevent、unlockOK 认 inotify 盯到 CE
// 父目录）：哪类缺了，哪类条件沿用 15 秒兜底评估，其余类
// 走事件 + 5 分钟漏报兜底，不一刀切拉长或缩短。
//
// 唤醒合并：相关事件常成串到达（关联一瞬间 link+addr+uevent
// 连发），notify 做 300ms 前沿+尾随合并——第一发立即唤醒，
// 窗口内的后续事件合并成窗口末尾的一次补唤醒（不丢：补唤醒
// 时 WiFi 缓存已被失效重读，见 Daemon.envKick），避免主循环
// 被事件串拖着连跑 cmd wifi status。
//
// 日志只留结果行（1.0.203）：事件本身不记日志、不汇总，
// 只负责唤醒评估。无关接口（rmnet 移动数据、回环、隧道）
// 事件直接过滤、不唤醒，免得移动数据链路变化反复触发
// WiFi 读数 fork。
type envEvents struct {
	mu      sync.Mutex
	fds     []int
	sockFds []int // 可 Shutdown 唤醒阻塞 Recv 的套接字 fd
	stopR   int   // inotify 停止管道读端（epoll 监听，close 时唤醒）
	stopW   int
	closed  bool
	onExit  func(kind string) // 某一路 loop 非主动退出时回调（清 env 标志降级兜底）

	sources  []string // 已启用的事件源名（失败日志用）
	failed   []string // 建不起来的事件源及原因
	wifiOK   bool     // RTNETLINK 活着（WiFi 条件事件源）
	chargeOK bool     // uevent 活着（充电条件事件源）
	unlockOK bool     // inotify 盯到 CE 父目录（解锁事件源）

	coalesce *envNotifyCoalescer
}

const (
	netlinkKobjectUevent = 15
	netlinkRoute         = 0
	// RTNETLINK 多播组（linux/rtnetlink.h）。
	rtmgrpLink       = 1
	rtmgrpIPv4Ifaddr = 0x10
	rtmgrpIPv6Ifaddr = 0x100
	// RTNETLINK 消息类型。
	rtmNewLink = 16
	rtmDelLink = 17
	rtmNewAddr = 20
	rtmDelAddr = 21
)

// irrelevantIface 与 WiFi/充电/解锁条件无关的接口（移动数据
// rmnet/ccmni、回环、隧道等）：事件直接过滤、不唤醒评估。
func irrelevantIface(name string) bool {
	for _, pre := range []string{"rmnet", "ccmni", "rev_rmnet", "v4-rmnet", "mnet", "lo", "dummy", "tun", "ppp"} {
		if name == pre || strings.HasPrefix(name, pre+"_") || strings.HasPrefix(name, pre+"-") ||
			(len(name) > len(pre) && strings.HasPrefix(name, pre) && name[len(pre)] >= '0' && name[len(pre)] <= '9') {
			return true
		}
	}
	return false
}

func newEnvEvents(notify func(), onExit func(kind string)) (*envEvents, error) {
	e := &envEvents{
		stopR:    -1,
		stopW:    -1,
		onExit:   onExit,
		coalesce: newEnvNotifyCoalescer(300*time.Millisecond, notify),
	}
	// RTNETLINK：链路 + IPv4/IPv6 地址变化（WiFi 关联/断开主力）。
	if fd, err := bindNetlink(netlinkRoute, rtmgrpLink|rtmgrpIPv4Ifaddr|rtmgrpIPv6Ifaddr); err == nil {
		e.fds = append(e.fds, fd)
		e.sockFds = append(e.sockFds, fd)
		e.sources = append(e.sources, "RTNETLINK链路/地址")
		e.wifiOK = true
		go e.rtnetlinkLoop(fd)
	} else {
		e.failed = append(e.failed, fmt.Sprintf("RTNETLINK: %v", err))
	}
	// uevent：电源/rfkill/接口增删（充电主力，WiFi 互补）。
	if fd, err := bindNetlink(netlinkKobjectUevent, 1); err == nil {
		e.fds = append(e.fds, fd)
		e.sockFds = append(e.sockFds, fd)
		e.sources = append(e.sources, "uevent")
		e.chargeOK = true
		go e.ueventLoop(fd)
	} else {
		e.failed = append(e.failed, fmt.Sprintf("uevent: %v", err))
	}
	// inotify：CE 父目录（解锁）+ power_supply 目录（充电兜底）。
	if ino, err := syscall.InotifyInit1(syscall.IN_CLOEXEC | syscall.IN_NONBLOCK); err == nil {
		watched := 0
		for _, dir := range []string{"/data/data", "/data/user/0", "/sys/class/power_supply"} {
			_, werr := syscall.InotifyAddWatch(ino, dir, syscall.IN_CREATE|syscall.IN_MOVED_TO|syscall.IN_ATTRIB)
			if werr == nil {
				watched++
				if dir != "/sys/class/power_supply" {
					e.unlockOK = true
				}
			}
		}
		if watched > 0 {
			e.fds = append(e.fds, ino)
			e.sources = append(e.sources, "inotify")
			var pipeFds [2]int
			if err := syscall.Pipe(pipeFds[:]); err == nil {
				e.stopR, e.stopW = pipeFds[0], pipeFds[1]
			}
			go e.inotifyLoop(ino)
		} else {
			syscall.Close(ino)
			e.failed = append(e.failed, "inotify: 无目录可盯")
		}
	} else {
		e.failed = append(e.failed, fmt.Sprintf("inotify: %v", err))
	}
	if len(e.fds) == 0 {
		return nil, fmt.Errorf("全部环境事件源不可用（%s）", strings.Join(e.failed, "；"))
	}
	return e, nil
}

func bindNetlink(proto int, groups uint32) (int, error) {
	fd, err := syscall.Socket(syscall.AF_NETLINK, syscall.SOCK_DGRAM|syscall.SOCK_CLOEXEC, proto)
	if err != nil {
		return -1, err
	}
	// 接收缓冲放大：事件串突发时少丢（丢了有 ENOBUFS 补唤醒+
	// 轮询兜底，但能不丢就不丢）。best-effort，失败不拦。
	_ = syscall.SetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_RCVBUF, 256*1024)
	addr := &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK, Groups: groups}
	if err := syscall.Bind(fd, addr); err != nil {
		syscall.Close(fd)
		return -1, err
	}
	return fd, nil
}

// flags 三路事件源当前是否活着（loop 退出会清对应标志）。
func (e *envEvents) flags() (wifi, charge, unlock bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.wifiOK, e.chargeOK, e.unlockOK
}

// describe 已启用/失败的事件源一行说明，事件源不全时记失败日志用。
func (e *envEvents) describe() string {
	s := strings.Join(e.sources, "+")
	if len(e.failed) > 0 {
		s += "（不可用：" + strings.Join(e.failed, "；") + "）"
	}
	return s
}

// emit 派发一条相关事件：只合并唤醒，不记日志。
func (e *envEvents) emit(now time.Time) {
	e.coalesce.fire(now)
}

// loopExited 一路 loop 退出时清对应可用标志并回调守护进程
// 清 env 标志（兜底降级）；主动 close 引起的退出不回调。
func (e *envEvents) loopExited(kind string) {
	e.mu.Lock()
	closed := e.closed
	switch kind {
	case "wifi":
		e.wifiOK = false
	case "charge":
		e.chargeOK = false
	case "unlock":
		e.unlockOK = false
	}
	onExit := e.onExit
	e.mu.Unlock()
	if !closed && onExit != nil {
		onExit(kind)
	}
}

func (e *envEvents) ueventLoop(fd int) {
	defer e.loopExited("charge")
	buf := make([]byte, 8192)
	for {
		n, _, err := syscall.Recvfrom(fd, buf, 0)
		now := time.Now()
		if err != nil {
			if err == syscall.ENOBUFS {
				// 接收缓冲溢出丢了事件：不知道丢的是什么，
				// 直接补一次评估，不能装没事。
				e.emit(now)
				continue
			}
			return
		}
		if classifyUevent(string(buf[:n])) {
			e.emit(now)
		}
	}
}

// classifyUevent 解析一条 uevent 报文（首段 action@devpath，
// 其余 NUL 分隔 KEY=VALUE），只认电源/rfkill/net 接口三类，
// 其余返回 false 不唤醒。wlan 兜底：个别 SoC 的 WiFi 驱动
// uevent 子系统不是 net（如 platform），路径/接口名带 wlan
// 的也算网络事件，宁可多评一次不可漏。
func classifyUevent(msg string) bool {
	kv := map[string]string{}
	for _, part := range strings.Split(msg, "\x00") {
		if i := strings.IndexByte(part, '='); i > 0 {
			kv[part[:i]] = part[i+1:]
		}
	}
	switch kv["SUBSYSTEM"] {
	case "power_supply", "rfkill":
		return true
	case "net":
		name := kv["INTERFACE"]
		if name == "" {
			name = kv["DEVPATH"]
		}
		return !irrelevantIface(name)
	}
	return strings.Contains(msg, "wlan")
}

func (e *envEvents) rtnetlinkLoop(fd int) {
	defer e.loopExited("wifi")
	buf := make([]byte, 32768)
	for {
		n, _, err := syscall.Recvfrom(fd, buf, 0)
		now := time.Now()
		if err != nil {
			if err == syscall.ENOBUFS {
				e.emit(now)
				continue
			}
			return
		}
		for i := 0; i < parseRtnetlink(buf[:n]); i++ {
			e.emit(now)
		}
	}
}

// nativeEndian netlink 报文是本机字节序。arm64/amd64 都是
// 小端，但不写死，按运行时判定。
var nativeEndian = func() binary.ByteOrder {
	var i uint16 = 0xff
	if *(*byte)(unsafe.Pointer(&i)) == 0xff {
		return binary.LittleEndian
	}
	return binary.BigEndian
}()

// parseRtnetlink 解析一包 RTNETLINK 多播报文（可含多条
// nlmsghdr），只数链路/地址增删的相关事件条数；截断/未知
// 类型跳过不 panic。接口名优先取报文属性（IFLA_IFNAME/
// IFA_LABEL），删接口/删地址时接口可能已不存在，查系统
// 接口表不可靠，报文自带名字最准。
func parseRtnetlink(buf []byte) int {
	out := 0
	for len(buf) >= 16 {
		msgLen := int(nativeEndian.Uint32(buf[0:4]))
		msgType := nativeEndian.Uint16(buf[4:6])
		if msgLen < 16 || msgLen > len(buf) {
			break // 截断/损坏：剩下的不可信，停
		}
		body := buf[16:msgLen]
		switch msgType {
		case rtmNewLink, rtmDelLink:
			// ifinfomsg 16 字节：family,pad,type,index,flags,change。
			if len(body) >= 16 {
				name := rtattrString(body[16:], 3) // IFLA_IFNAME
				if !irrelevantIface(name) {
					out++
				}
			}
		case rtmNewAddr, rtmDelAddr:
			// ifaddrmsg 8 字节：family,prefixlen,flags,scope,index。
			if len(body) >= 8 {
				name := rtattrString(body[8:], 3) // IFA_LABEL
				if !irrelevantIface(name) {
					out++
				}
			}
		}
		// nlmsg 对齐 4 字节。
		adv := (msgLen + 3) &^ 3
		if adv >= len(buf) {
			break
		}
		buf = buf[adv:]
	}
	return out
}

// rtattrString 在 rtattr 序列里找指定类型的字符串属性
// （NUL 结尾），找不到返回空。len 含头 4 字节、4 对齐。
func rtattrString(attrs []byte, want uint16) string {
	for len(attrs) >= 4 {
		l := int(nativeEndian.Uint16(attrs[0:2]))
		typ := nativeEndian.Uint16(attrs[2:4])
		if l < 4 || l > len(attrs) {
			return ""
		}
		if typ == want {
			return strings.TrimRight(string(attrs[4:l]), "\x00")
		}
		adv := (l + 3) &^ 3
		if adv >= len(attrs) {
			return ""
		}
		attrs = attrs[adv:]
	}
	return ""
}

func (e *envEvents) inotifyLoop(fd int) {
	defer e.loopExited("unlock")
	// 1.0.221：非阻塞 fd + epoll + 停止管道。原来阻塞 Read，
	// close 关 fd 唤不醒，panic 重进每轮泄漏一个 goroutine。
	ep, err := syscall.EpollCreate1(syscall.EPOLL_CLOEXEC)
	if err != nil {
		return
	}
	defer syscall.Close(ep)
	_ = syscall.EpollCtl(ep, syscall.EPOLL_CTL_ADD, fd, &syscall.EpollEvent{Events: syscall.EPOLLIN, Fd: int32(fd)})
	if e.stopR >= 0 {
		_ = syscall.EpollCtl(ep, syscall.EPOLL_CTL_ADD, e.stopR, &syscall.EpollEvent{Events: syscall.EPOLLIN, Fd: int32(e.stopR)})
	}
	buf := make([]byte, 4096)
	events := make([]syscall.EpollEvent, 4)
	for {
		nEv, err := syscall.EpollWait(ep, events, -1)
		if err != nil {
			if err == syscall.EINTR {
				continue
			}
			return
		}
		for i := 0; i < nEv; i++ {
			if int(events[i].Fd) == e.stopR {
				return
			}
			for {
				n, rerr := syscall.Read(fd, buf)
				if rerr != nil || n <= 0 {
					break
				}
				now := time.Now()
				for j := 0; j < parseInotify(buf[:n]); j++ {
					e.emit(now)
				}
			}
		}
	}
}

// parseInotify 解析 inotify 事件流（每条 16 字节头 + 可选
// 文件名），数相关事件条数（power_supply 与 CE 父目录的
// 变化都唤醒评估，不再分类）。
func parseInotify(buf []byte) int {
	out := 0
	for len(buf) >= 16 {
		nameLen := int(nativeEndian.Uint32(buf[12:16]))
		if 16+nameLen > len(buf) {
			break
		}
		out++
		buf = buf[16+nameLen:]
	}
	return out
}

func (e *envEvents) close() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return
	}
	e.closed = true
	e.coalesce.stop()
	if e.stopW >= 0 {
		_, _ = syscall.Write(e.stopW, []byte{1})
	}
	for _, fd := range e.sockFds {
		// Shutdown 唤醒阻塞中的 Recvfrom（单 Close 在 Linux
		// 上不保证唤醒另一线程的 recv）。
		_ = syscall.Shutdown(fd, syscall.SHUT_RDWR)
	}
	for _, fd := range e.fds {
		syscall.Close(fd)
	}
	if e.stopR >= 0 {
		syscall.Close(e.stopR)
		e.stopR = -1
	}
	if e.stopW >= 0 {
		syscall.Close(e.stopW)
		e.stopW = -1
	}
}

// envNotifyCoalescer 唤醒合并：窗口内第一发立即 notify，
// 后续事件只记 pending，窗口末尾补发一次（尾随不丢）。
// 关联瞬间 link/addr/uevent 连发时主循环最多跑两轮评估，
// 且补发那轮读到的是关联完成后的新状态。
type envNotifyCoalescer struct {
	mu      sync.Mutex
	window  time.Duration
	notify  func()
	last    time.Time
	pending bool
	timer   *time.Timer
	stopped bool
}

func newEnvNotifyCoalescer(window time.Duration, notify func()) *envNotifyCoalescer {
	return &envNotifyCoalescer{window: window, notify: notify}
}

func (c *envNotifyCoalescer) fire(now time.Time) {
	c.mu.Lock()
	if c.stopped {
		c.mu.Unlock()
		return
	}
	if c.last.IsZero() || now.Sub(c.last) >= c.window {
		c.last = now
		c.pending = false
		c.mu.Unlock()
		c.notify()
		return
	}
	if !c.pending {
		c.pending = true
		delay := c.window - now.Sub(c.last)
		c.timer = time.AfterFunc(delay, func() {
			c.mu.Lock()
			c.pending = false
			c.last = time.Now()
			stopped := c.stopped
			c.mu.Unlock()
			if !stopped {
				c.notify()
			}
		})
	}
	c.mu.Unlock()
}

func (c *envNotifyCoalescer) stop() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stopped = true
	if c.timer != nil {
		c.timer.Stop()
	}
}
