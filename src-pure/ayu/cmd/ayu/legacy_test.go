package main

import (
	"io"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestImportLegacy(t *testing.T) {
	root := t.TempDir()
	p := Paths{Root: filepath.Join(root, "Ayu日志")}
	dir := p.ConfDir()
	writeFile(t, filepath.Join(dir, "bins.conf"), "# 标识|名称|程序路径|参数|工作目录|端口\nayu|私人影院|/data/local/tmp/私人影院/Ayu|--port 8080 --outdir ./out|/data/local/tmp/私人影院|8080\nbad id|x|/bin/x|||\n")
	writeFile(t, filepath.Join(dir, "tasks.conf"), "# h\ncheckin|每日签到|daily@08:30|/tmp|60|1|python3 /x/checkin.py | tee /dev/null\nbadtrig|坏的|daily@99:99|/tmp|60|1|echo x\noff|停用的|every@1h|/tmp|0|0|echo y\n")
	writeFile(t, filepath.Join(dir, "cores.conf"), "# h\nsbs|sing-box smart|singbox|/data/x|sing-box|ebpf.json\nsingbox|冲突|singbox|/x|sing-box|a.json\n")
	writeFile(t, filepath.Join(dir, "hidden"), "magpie\n")
	writeFile(t, filepath.Join(dir, "autostart"), "substore core u:ayu\n")
	writeFile(t, filepath.Join(dir, "cfg.singbox"), "dd.json\n")
	writeFile(t, filepath.Join(dir, "core.state"), "sbs\n")

	cfg := defaultConfig(p)
	importLegacy(p, &cfg, log.New(io.Discard, "", 0))

	ayu := cfg.service("ayu")
	if ayu == nil {
		t.Fatal("没有导入 ayu")
	}
	if !reflect.DeepEqual(ayu.Args, []string{"--port", "8080", "--outdir", "./out"}) || ayu.Port != 8080 || !ayu.Auto || ayu.Kind != "program" {
		t.Errorf("ayu 导入结果不对: %+v", *ayu)
	}
	if cfg.service("bad id") != nil {
		t.Error("非法标识不应该被导入")
	}

	ci := cfg.task("checkin")
	if ci == nil || ci.Cmd != "python3 /x/checkin.py | tee /dev/null" || ci.TimeoutSec != 60 || !ci.Enabled || ci.Trigger != "daily@08:30" {
		t.Errorf("checkin 导入结果不对: %+v", ci)
	}
	if cfg.task("badtrig") != nil {
		t.Error("触发格式无效的任务不应该被导入")
	}
	if off := cfg.task("off"); off == nil || off.Enabled {
		t.Errorf("停用的任务应该保持停用: %+v", off)
	}

	// 旧核心登记导入为普通程序，写死参数烘焙进 Args
	if s := cfg.service("sbs"); s == nil || s.Kind != "program" || s.Exe != "/data/x/sing-box" || !reflect.DeepEqual(s.Args, []string{"run", "-D", ".", "-c", "ebpf.json"}) {
		t.Errorf("旧核心 sbs 应转换为普通程序: %+v", s)
	}
	if s := cfg.service("singbox"); s == nil || s.Dir != "/x" || !reflect.DeepEqual(s.Args, []string{"run", "-D", ".", "-c", "a.json"}) {
		t.Errorf("cores.conf 中的 singbox 应转换为普通程序（所选配置不存在时用默认）: %+v", s)
	}
	// autostart 里的 core 对应 core.state 指向的 sbs，映射为它自己的自启
	if s := cfg.service("sbs"); s == nil || !s.Auto {
		t.Error("autostart 里有 core，sbs 应设为自启")
	}
}

func TestImportLegacyNoFilesKeepsDefaults(t *testing.T) {
	p := Paths{Root: filepath.Join(t.TempDir(), "x")}
	cfg := defaultConfig(p)
	before := len(cfg.Services)
	importLegacy(p, &cfg, log.New(io.Discard, "", 0))
	if len(cfg.Services) != before {
		t.Errorf("没有旧文件时不该改动默认空配置: services=%d", len(cfg.Services))
	}
}
