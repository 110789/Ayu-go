//go:build linux

package main

import (
	"os"
	"strconv"
)

// parseProcStat 从 /proc/<pid>/stat 里读常驻内存（RSS，字段 24，单位页）。
// comm 字段在括号里、可能含空格或括号，所以用最后一个 ')' 定位括号后的字段。
func parseProcStat(data []byte) (rssKB int64, ok bool) {
	f, ok := statFields(data)
	if !ok || len(f) < 22 {
		return 0, false
	}
	rssPages, err := strconv.ParseInt(f[21], 10, 64)
	if err != nil || rssPages < 0 {
		return 0, false
	}
	return rssPages * int64(os.Getpagesize()) / 1024, true
}

func readProcRSS(pid int) (int64, bool) {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0, false
	}
	return parseProcStat(data)
}

// servicePIDsFrom 返回计入一个服务的内存的进程：调用方已算好的 pids，
// 再加上守护进程直接拉起的子进程所在进程组的其他活进程（脚本拉起的
// 子进程也算进来）。认领来的 app 进程不扩组，免得把同组无关进程的
// 内存算到这个服务头上。传了 groupCache 时组展开走缓存（G-P2-6/O-1）。
func (d *Daemon) servicePIDsFrom(s Service, pids []int, cache ...groupCache) []int {
	var gc groupCache
	if len(cache) > 0 {
		gc = cache[0]
	}
	d.mu.Lock()
	child, hasChild := d.children[s.ID]
	d.mu.Unlock()
	if !hasChild {
		return pids
	}
	// 先校验登记的子进程仍存活且 starttime 与登记一致再扩组：
	// 条目过期后组号被系统回收复用，会把无关进程算到该服务头上。
	if !procAlive(child.PID, child.Start) {
		return pids
	}
	seen := map[int]bool{}
	for _, pid := range pids {
		seen[pid] = true
	}
	for _, pid := range d.pidsInGroupCached(gc, child.PID) {
		if !seen[pid] {
			seen[pid] = true
			pids = append(pids, pid)
		}
	}
	return pids
}

// memFor 返回一个服务当前所有进程的常驻内存合计（KB）。每次 status 现读，
// 不采样、不记基线。注意这是方法学近似：共享页会在每个进程里各算一次，
// 多子进程的服务会高估，不是错误。
func (d *Daemon) memFor(s Service, pids []int) int64 {
	var total int64
	for _, pid := range pids {
		if rss, ok := readProcRSS(pid); ok {
			total += rss
		}
	}
	return total
}
