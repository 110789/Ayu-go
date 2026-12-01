package main

import (
	"log"
	"os"
	"path/filepath"
	"strings"

	"ayu/internal/store"
)

// The pure edition has no core kinds. A pre-2.0 config may still register
// singbox/mihomo/custom services; those entries keep working by converting
// them once, at load time, into ordinary programs whose argument list is
// the exact command line the old adapters used to build. The conversion
// reads the dropped fields through a shadow struct, because the typed
// model no longer carries them, and the converted config is what gets
// saved from then on. Surviving entries keep dir, exe, name, guard and
// autostart settings; an entry whose old core has no program path at all
// is deleted outright (it could never run and could never be edited).

type legacyCoreShadow struct {
	ID         string   `json:"id"`
	Kind       string   `json:"kind"`
	Dir        string   `json:"dir"`
	Exe        string   `json:"exe"`
	Cfg        string   `json:"cfg"`
	DefaultCfg string   `json:"default_cfg"`
	RunArgs    []string `json:"run_args"`
}

func legacyCoreCommand(sh legacyCoreShadow) (exe string, args []string) {
	cfg := sh.DefaultCfg
	if sh.Cfg != "" {
		if _, err := os.Stat(filepath.Join(sh.Dir, sh.Cfg)); err == nil {
			cfg = sh.Cfg
		} else {
			// 指定的配置不存在：回退默认配置，但要记一笔，不然服务
			// 跑的配置和用户登记的不一致、却没有任何痕迹（G-P2-54）。
			// 这里没有调用方的 lg，只能走标准日志（进 daemon.out）。
			log.Printf("旧核心 %s 指定的配置 %s 不存在，改用默认配置 %s", sh.ID, sh.Cfg, sh.DefaultCfg)
		}
	}
	if sh.Exe == "" {
		// 程序路径为空时 Join 出来的就是目录本身，服务启动必失败：
		// 返回空、由调用方跳过该服务，不要登记一个坏服务（G-P2-54）。
		log.Printf("旧核心 %s 没有程序路径，已跳过", sh.ID)
		return "", nil
	}
	exe = sh.Exe
	if !filepath.IsAbs(exe) {
		exe = filepath.Join(sh.Dir, sh.Exe)
	}
	switch sh.Kind {
	case "mihomo":
		return exe, []string{"-d", ".", "-f", cfg}
	case "singbox":
		return exe, []string{"run", "-D", ".", "-c", cfg}
	case "custom":
		out := make([]string, len(sh.RunArgs))
		for i, a := range sh.RunArgs {
			out[i] = strings.ReplaceAll(a, "{config}", cfg)
		}
		return exe, out
	}
	return exe, nil
}

// convertLegacyCores rewrites core-kind services in c to programs, using
// the shadow fields from the config file at path. It reports whether any
// service changed so the caller can persist and log the migration.
// Entries whose old core has no program path can never start: delete the
// entry (and log it) instead of leaving a dead kind behind — a leftover
// singbox/mihomo/custom entry can neither run nor be edited through
// svc.add, it just sits there forever.
func convertLegacyCores(c *Config, path string) bool {
	var raw struct {
		Services []legacyCoreShadow `json:"services"`
	}
	if err := store.ReadJSON(path, &raw); err != nil {
		return false
	}
	shadow := map[string]legacyCoreShadow{}
	for _, sh := range raw.Services {
		shadow[sh.ID] = sh
	}
	changed := false
	kept := c.Services[:0]
	for i := range c.Services {
		s := &c.Services[i]
		sh, ok := shadow[s.ID]
		if !ok || (sh.Kind != "singbox" && sh.Kind != "mihomo" && sh.Kind != "custom") {
			kept = append(kept, *s)
			continue
		}
		exe, args := legacyCoreCommand(sh)
		if exe == "" {
			log.Printf("旧核心 %s 没有程序路径，已删除登记", sh.ID)
			changed = true
			continue
		}
		s.Kind = "program"
		s.Exe = exe
		if len(args) > 0 {
			s.Args = args
		}
		if s.Dir == "" {
			s.Dir = sh.Dir
		}
		changed = true
		kept = append(kept, *s)
	}
	if changed {
		// kept 与 c.Services 同底数组：先清尾部再截断，避免残留的
		// 旧指针在 len 之外被 cloneConfig 之类的全切片拷贝带走。
		for i := len(kept); i < len(c.Services); i++ {
			c.Services[i] = Service{}
		}
		c.Services = kept
	}
	return changed
}
