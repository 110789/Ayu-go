package main

import (
	"bufio"
	"io"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"ayu/internal/spec"
)

// readLines 按行读旧版文本配置。超长行（>1MB）只跳过该行、继续读
// 后面的行，不再像 Scanner 那样整个文件截断；读错记一笔日志（G-P2-52）。
// 1.0.110（A6-P2-21）：用 ReadLine 分段读、累计超 1MB 就丢弃该行剩余
// 部分再继续——旧的 ReadString 会先把一整行（哪怕几百 MB、没有换行符）
// 完整读进内存再判超长。
func readLines(path string, lg *log.Logger) []string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []string
	r := bufio.NewReader(f)
	for {
		var line []byte
		tooLong := false
		var rerr error
		for {
			// ReadLine 分段返回：isPrefix 为真表示本行还有后续片段；
			// 返回的行不含行尾的 \n/\r\n，与旧的 TrimSuffix 逻辑一致。
			frag, isPrefix, err := r.ReadLine()
			if !tooLong {
				if len(line)+len(frag) > 1<<20 {
					tooLong = true
					line = nil
				} else {
					line = append(line, frag...)
				}
			}
			if err != nil {
				rerr = err
				break
			}
			if !isPrefix {
				break
			}
		}
		if tooLong {
			if lg != nil {
				lg.Printf("读取 %s 时有一行超过 1MB，已跳过该行", path)
			}
		} else if len(line) > 0 {
			s := string(line)
			if strings.TrimSpace(s) != "" && !strings.HasPrefix(s, "#") {
				out = append(out, s)
			}
		}
		if rerr != nil {
			if rerr != io.EOF && lg != nil {
				lg.Printf("读取 %s 失败: %v", path, rerr)
			}
			break
		}
	}
	return out
}

func readWords(path string) ([]string, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	return strings.Fields(string(b)), true
}

func readFirstWord(path string) string {
	w, ok := readWords(path)
	if !ok || len(w) == 0 {
		return ""
	}
	return w[0]
}

func padFields(f []string, n int) []string {
	for len(f) < n {
		f = append(f, "")
	}
	return f
}

func legacyTaskState(p Paths, id string) (TaskState, bool) {
	b, err := os.ReadFile(filepath.Join(p.RunDir(), "tasks", id+".state"))
	if err != nil {
		return TaskState{}, false
	}
	f := strings.Fields(string(b))
	if len(f) < 4 {
		return TaskState{}, false
	}
	epoch, err := strconv.ParseInt(f[0], 10, 64)
	if err != nil || epoch <= 0 {
		return TaskState{}, false
	}
	rc := 255
	if n, cerr := strconv.Atoi(f[3]); cerr == nil && n >= 0 {
		rc = n
	}
	// Day/HM 格式不对是损坏的记录：原样进 tstate 会让调度判断
	// （DayKey 比对）与界面展示拿到垃圾值，整条丢弃（G-P2-53）。
	// RC 解析失败仍按旧行为默认 255（测试 TestLegacyTaskStateRejectsGarbage
	// 要求 "-" 记为未完成/失败，别改）。
	if _, err := time.Parse("2006-01-02", f[1]); err != nil {
		return TaskState{}, false
	}
	if _, err := time.Parse("15:04", f[2]); err != nil {
		return TaskState{}, false
	}
	ts := TaskState{LastUnix: epoch, Day: f[1], HM: f[2], RC: rc}
	// 只有 Day、没有 SchedDay 的老记录：把 Day 认作上次定时触发日；
	// 当天的 Day 可能是手动跑出来的，不认（与 tasks.go lastOf 同理）。
	if f[1] != time.Now().Format("2006-01-02") {
		ts.SchedDay = f[1]
	}
	return ts, true
}

func importLegacy(p Paths, c *Config, lg *log.Logger) {
	dir := p.ConfDir()
	count := 0
	// 本次导入新增的服务：旧 autostart 文件只对它们生效，已有服务
	// 的自启设置不动（G-P2-51）。
	imported := map[string]bool{}

	// Old core registrations import as ordinary programs: the command line
	// the removed adapters used to build is baked into Args, and the
	// per-core selected config file (cfg.<id>) is applied to it.
	for _, line := range readLines(filepath.Join(dir, "cores.conf"), lg) {
		f := padFields(strings.SplitN(line, "|", 6), 6)
		if !validID(f[0]) || c.service(f[0]) != nil {
			continue
		}
		if f[2] != "singbox" && f[2] != "mihomo" {
			// kind=custom 的命令不在 cores.conf 里（没有 run_args 列），
			// 按 legacyCoreCommand 的 custom 分支转不出来：至少记一笔，
			// 别让它无声消失（G-P2-50）。
			if f[2] == "custom" {
				lg.Printf("导入核心 %s 时 kind=custom 已跳过：cores.conf 里没有自定义命令，无法转换", f[0])
			}
			continue
		}
		name := f[1]
		if name == "" {
			name = f[0]
		}
		sh := legacyCoreShadow{ID: f[0], Kind: f[2], Dir: f[3], Exe: f[4], DefaultCfg: f[5]}
		if sel := readFirstWord(filepath.Join(dir, "cfg."+f[0])); sel != "" {
			sh.Cfg = sel
		}
		exe, args := legacyCoreCommand(sh)
		if exe == "" {
			continue
		}
		c.Services = append(c.Services, Service{ID: f[0], Name: name, Kind: "program", Dir: f[3], Exe: exe, Args: args, Restart: true})
		imported[f[0]] = true
		count++
	}

	for _, line := range readLines(filepath.Join(dir, "bins.conf"), lg) {
		f := padFields(strings.SplitN(line, "|", 6), 6)
		if !validID(f[0]) || f[2] == "" || c.service(f[0]) != nil {
			continue
		}
		args, err := splitArgs(f[3])
		if err != nil {
			lg.Printf("导入 %s 时参数解析失败，已忽略参数: %v", f[0], err)
			args = nil
		}
		name := f[1]
		if name == "" {
			name = f[0]
		}
		dirPath := f[4]
		if dirPath == "" {
			dirPath = filepath.Dir(f[2])
		}
		port, _ := strconv.Atoi(f[5])
		c.Services = append(c.Services, Service{ID: f[0], Name: name, Kind: "program", Dir: dirPath, Exe: f[2], Args: args, Port: port, Restart: true, Log: true})
		imported[f[0]] = true
		count++
	}

	for _, line := range readLines(filepath.Join(dir, "tasks.conf"), lg) {
		f := padFields(strings.SplitN(line, "|", 7), 7)
		if !validID(f[0]) || c.task(f[0]) != nil || strings.TrimSpace(f[6]) == "" {
			continue
		}
		tr, err := spec.Parse(f[2])
		if err != nil {
			lg.Printf("导入任务 %s 时触发格式无效，已跳过: %v", f[0], err)
			continue
		}
		timeout, err := strconv.Atoi(f[4])
		if err != nil || timeout < 0 {
			timeout = 1800
		}
		name := f[1]
		if name == "" {
			name = f[0]
		}
		// 导入的任务补 CreatedUnix：every@ 从未跑过时以它为基线，
		// 不补的话每次守护进程重启都从零重计时（G-P1-10）。
		c.Tasks = append(c.Tasks, Task{ID: f[0], Name: name, Trigger: tr.Spec(), Dir: f[3], Cmd: f[6], TimeoutSec: timeout, Enabled: f[5] != "0", CreatedUnix: time.Now().Unix()})
		count++
	}

	if words, found := readWords(filepath.Join(dir, "hidden")); found {
		for _, id := range words {
			if s := c.service(id); s != nil {
				s.Hidden = true
			}
		}
	}

	if words, found := readWords(filepath.Join(dir, "autostart")); found {
		for i := range c.Services {
			if imported[c.Services[i].ID] {
				c.Services[i].Auto = false
			}
		}
		// The old "core" autostart key meant "the selected core": map it to
		// that service's own autostart flag (core.state names it).
		current := readFirstWord(filepath.Join(dir, "core.state"))
		for _, key := range words {
			if key == "core" {
				if s := c.service(current); s != nil && imported[s.ID] {
					s.Auto = true
				}
				continue
			}
			id := strings.TrimPrefix(key, "u:")
			if s := c.service(id); s != nil && imported[s.ID] {
				s.Auto = true
			}
		}
	}

	if count > 0 {
		lg.Printf("已从旧版脚本的配置导入 %d 项（程序/任务/核心）", count)
	}
}
