//go:build linux

package main

import (
	"errors"
	"fmt"
	"runtime"
	"sync"
	"syscall"
)

// pidfd_open is syscall 434 on the supported ARM64 and x86 Linux ABIs.
// No external dependency and no periodic polling are used on this path.
func openProcessEvent(pid int) (int, error) {
	switch runtime.GOARCH {
	case "arm64", "amd64", "386", "arm", "riscv64":
	default:
		return -1, syscall.ENOSYS
	}
	fd, _, errno := syscall.Syscall(434, uintptr(pid), 0, 0)
	if errno != 0 {
		return -1, errno
	}
	return int(fd), nil
}

type processWatch struct {
	id    string
	info  procInfo
	fd    int
	token int32
}
type processEvents struct {
	mu                  sync.Mutex
	epfd                int
	stopRead, stopWrite int
	closed, failed      bool
	token               int32
	watches             map[string]processWatch
	byFD                map[int]processWatch
	unsupported         map[string]procInfo
	deadNotified        map[string]procInfo
	done                chan struct{}
	notify              func()
	open                func(int) (int, error)
}

func newProcessEvents(notify func()) (*processEvents, error) {
	ep, err := syscall.EpollCreate1(syscall.EPOLL_CLOEXEC)
	if err != nil {
		return nil, err
	}
	pipe := make([]int, 2)
	if err := syscall.Pipe2(pipe, syscall.O_CLOEXEC|syscall.O_NONBLOCK); err != nil {
		syscall.Close(ep)
		return nil, err
	}
	m := &processEvents{epfd: ep, stopRead: pipe[0], stopWrite: pipe[1], watches: map[string]processWatch{}, byFD: map[int]processWatch{}, unsupported: map[string]procInfo{}, deadNotified: map[string]procInfo{}, done: make(chan struct{}), notify: notify, open: openProcessEvent}
	event := &syscall.EpollEvent{Events: syscall.EPOLLIN, Fd: int32(m.stopRead)}
	if err := syscall.EpollCtl(ep, syscall.EPOLL_CTL_ADD, m.stopRead, event); err != nil {
		syscall.Close(pipe[0])
		syscall.Close(pipe[1])
		syscall.Close(ep)
		return nil, err
	}
	go m.loop()
	return m, nil
}
func sameProcess(a, b procInfo) bool { return a.PID == b.PID && a.Start == b.Start }
func (m *processEvents) removeLocked(id string) {
	if w, ok := m.watches[id]; ok {
		_ = syscall.EpollCtl(m.epfd, syscall.EPOLL_CTL_DEL, w.fd, nil)
		_ = syscall.Close(w.fd)
		delete(m.byFD, w.fd)
		delete(m.watches, id)
	}
	delete(m.unsupported, id)
}
func (m *processEvents) sync(targets map[string]procInfo) error {
	m.mu.Lock()
	needNotify := false
	defer func() {
		// 持锁时只记“要通知”，锁放掉再调 notify：锁里 go notify 会
		// 瞬时起一批 goroutine 去争 d.mu，死亡进程一多就放大争用。
		m.mu.Unlock()
		if needNotify {
			m.notify()
		}
	}()
	if m.closed || m.failed {
		return fmt.Errorf("进程退出监听已关闭")
	}
	for id, w := range m.watches {
		if next, ok := targets[id]; !ok || !sameProcess(w.info, next) {
			m.removeLocked(id)
		}
	}
	for id, p := range m.unsupported {
		if next, ok := targets[id]; !ok || !sameProcess(p, next) {
			delete(m.unsupported, id)
		}
	}
	for id, p := range m.deadNotified {
		if next, ok := targets[id]; !ok || !sameProcess(p, next) {
			delete(m.deadNotified, id)
		}
	}
	var firstError error
	for id, p := range targets {
		if w, ok := m.watches[id]; ok && sameProcess(w.info, p) {
			continue
		}
		if prior, ok := m.unsupported[id]; ok && sameProcess(prior, p) {
			continue
		}
		if !procAlive(p.PID, p.Start) {
			// 1.0.221：同一已死登记只通知一次。原来每次 sync 都 notify，
			// 监督 tick 又 sync 同一死 PID，主循环忙转烧 CPU。
			if prior, ok := m.deadNotified[id]; !ok || !sameProcess(prior, p) {
				m.deadNotified[id] = p
				needNotify = true
			}
			continue
		}
		fd, err := m.open(p.PID)
		if err != nil {
			if errors.Is(err, syscall.ESRCH) {
				if prior, ok := m.deadNotified[id]; !ok || !sameProcess(prior, p) {
					m.deadNotified[id] = p
					needNotify = true
				}
				continue
			}
			m.unsupported[id] = p
			if firstError == nil {
				firstError = fmt.Errorf("服务 %s 退出事件不可用，采用原版检查间隔兜底: %w", id, err)
			}
			continue
		}
		// Birth-time recheck closes the PID reuse race between /proc and pidfd_open.
		if !procAlive(p.PID, p.Start) {
			_ = syscall.Close(fd)
			if prior, ok := m.deadNotified[id]; !ok || !sameProcess(prior, p) {
				m.deadNotified[id] = p
				needNotify = true
			}
			continue
		}
		m.token++
		if m.token == 0 {
			m.token++
		}
		watch := processWatch{id: id, info: p, fd: fd, token: m.token}
		event := &syscall.EpollEvent{Events: syscall.EPOLLIN | syscall.EPOLLHUP | syscall.EPOLLERR, Fd: int32(fd), Pad: watch.token}
		if err := syscall.EpollCtl(m.epfd, syscall.EPOLL_CTL_ADD, fd, event); err != nil {
			_ = syscall.Close(fd)
			m.unsupported[id] = p
			if firstError == nil {
				firstError = err
			}
			continue
		}
		m.watches[id] = watch
		m.byFD[fd] = watch
	}
	return firstError
}
func (m *processEvents) loop() {
	defer close(m.done)
	events := make([]syscall.EpollEvent, 32)
	for {
		n, err := syscall.EpollWait(m.epfd, events, -1)
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			m.mu.Lock()
			m.failed = true
			m.mu.Unlock()
			m.notify()
			return
		}
		changed := false
		for _, event := range events[:n] {
			if int(event.Fd) == m.stopRead {
				return
			}
			m.mu.Lock()
			if w, ok := m.byFD[int(event.Fd)]; ok && w.token == event.Pad {
				m.removeLocked(w.id)
				changed = true
			}
			m.mu.Unlock()
		}
		if changed {
			m.notify()
		}
	}
}
func (m *processEvents) close() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	_, _ = syscall.Write(m.stopWrite, []byte{1})
	m.mu.Unlock()
	<-m.done
	m.mu.Lock()
	for id := range m.watches {
		m.removeLocked(id)
	}
	_ = syscall.Close(m.stopRead)
	_ = syscall.Close(m.stopWrite)
	_ = syscall.Close(m.epfd)
	m.mu.Unlock()
}

func (d *Daemon) requestSupervision() { d.mu.Lock(); d.supReq = true; d.mu.Unlock(); d.kick() }
func (d *Daemon) refreshProcessEvents(m *processEvents) {
	if m == nil {
		return
	}
	targets := map[string]procInfo{}
	cfg := d.snapshot()
	for _, service := range cfg.Services {
		if service.Hidden || !service.Restart {
			continue
		}
		d.mu.Lock()
		want := d.desired[service.ID]
		pi, tracked := d.procs[service.ID]
		owned, local := d.children[service.ID]
		d.mu.Unlock()
		if !want {
			continue
		}
		if tracked {
			if !local || !sameProcess(pi, owned) {
				targets[service.ID] = pi
			}
			continue
		}
		// Compatibility only: the original archive's legacy app registrations may
		// need one discovery scan. Cache identities so subsequent checks are PID-only.
		pids := d.pidsOf(service)
		if len(pids) > 0 {
			pid := pids[0]
			targets[service.ID] = procInfo{PID: pid, Start: procStartTime(pid)}
		}
	}
	if err := m.sync(targets); err != nil {
		// pidfd/epoll 失效后每个监督 tick 都会失败：只在报错内容
		// 变化时记一次，别每个 tick 打一条刷屏。
		msg := err.Error()
		d.mu.Lock()
		changed := d.eventsErr != msg
		d.eventsErr = msg
		d.mu.Unlock()
		if changed {
			d.lg.Printf("%v", err)
		}
	} else {
		d.mu.Lock()
		d.eventsErr = ""
		d.mu.Unlock()
	}
}

func (m *processEvents) mode(id string, interval int) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.watches[id]; ok && !m.closed && !m.failed {
		return "退出事件（pidfd）"
	}
	if _, ok := m.unsupported[id]; ok || m.closed || m.failed {
		return fmt.Sprintf("间隔兜底（%d 秒）", interval)
	}
	return "准备监听"
}
