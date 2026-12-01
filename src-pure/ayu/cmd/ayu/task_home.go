package main

import (
	"os"
	"path/filepath"
	"strings"
)

func usableTaskHome(path string) bool {
	if !filepath.IsAbs(path) || filepath.Clean(path) == string(filepath.Separator) {
		return false
	}
	fi, err := os.Stat(path)
	return err == nil && fi.IsDir()
}

// Derive HOME only from a usable inherited HOME, the task's own explicit
// working directory, or the command's user-specified script location. Never
// invent a Termux package or mutate the manager/service environment.
func taskHome(command, workDir string) string {
	if inherited := os.Getenv("HOME"); usableTaskHome(inherited) {
		return inherited
	}
	if usableTaskHome(workDir) {
		return filepath.Clean(workDir)
	}
	first, rest, literal := taskFirstWord(command)
	if !literal {
		return ""
	}
	if filepath.IsAbs(first) {
		// Bare script command or the resolved interpreter + script form.
		if ext := strings.ToLower(filepath.Ext(first)); ext == ".py" || ext == ".sh" || ext == ".js" {
			if dir := filepath.Dir(first); usableTaskHome(dir) {
				return dir
			}
		}
		// A known runtime installation can supply its associated home directory.
		binDir := filepath.Dir(first)
		if filepath.Base(binDir) == "bin" && filepath.Base(filepath.Dir(binDir)) == "usr" {
			home := filepath.Join(filepath.Dir(filepath.Dir(binDir)), "home")
			if usableTaskHome(home) {
				return home
			}
		}
	}
	for i := 0; i < 12 && strings.TrimSpace(rest) != ""; i++ {
		word, remaining, ok := taskFirstWord(rest)
		if !ok {
			break
		}
		rest = remaining
		if strings.HasPrefix(word, "-") {
			continue
		}
		if filepath.IsAbs(word) {
			ext := strings.ToLower(filepath.Ext(word))
			if ext == ".py" || ext == ".sh" || ext == ".js" {
				if dir := filepath.Dir(word); usableTaskHome(dir) {
					return dir
				}
			}
		}
		break
	}
	return ""
}

func taskExecutionEnv(command, workDir string, fallbacks ...string) []string {
	env := taskRuntimeEnv(command)
	home := taskHome(command, workDir)
	if home == "" {
		// 推不出 home 时用任务工作目录兜底（工作目录本身已验过存在），
		// 再按 /data/local/tmp → 配置根目录 → 系统临时目录的顺序试
		// 存在性，与 taskWorkingDirectory 同款（A6-P2-22）：
		// os.TempDir() 在安卓上常是 /tmp，而 /tmp 通常不存在，子进程
		// 往 $HOME/.config、$HOME/.cache 写时会失败。fallbacks 是
		// 调用方给的兜底目录（配置根目录）。
		// 总比带着 HOME=/ 跑强——子进程往 / 写配置/缓存会在根目录
		// 留下垃圾，甚至悄悄成功（G-P2-58）。
		// taskHome 内部已先试过工作目录，这里一般只剩后面的兜底。
		if usableTaskHome(workDir) {
			home = filepath.Clean(workDir)
		} else if usableTaskHome("/data/local/tmp") {
			home = "/data/local/tmp"
		} else {
			for _, fb := range fallbacks {
				if usableTaskHome(fb) {
					home = filepath.Clean(fb)
					break
				}
			}
			if home == "" {
				home = os.TempDir()
			}
		}
	}
	if home == "" || usableTaskHome(os.Getenv("HOME")) {
		return env
	}
	// Repair only absent/invalid/root HOME. Valid, explicitly configured XDG
	// locations survive; root-derived fallbacks are repaired for this task only.
	replacements := map[string]string{"HOME": home}
	defaults := map[string]string{
		"XDG_CONFIG_HOME": filepath.Join(home, ".config"),
		"XDG_CACHE_HOME":  filepath.Join(home, ".cache"),
		"XDG_DATA_HOME":   filepath.Join(home, ".local", "share"),
		"XDG_STATE_HOME":  filepath.Join(home, ".local", "state"),
	}
	rootDefaults := map[string]string{"XDG_CONFIG_HOME": "/.config", "XDG_CACHE_HOME": "/.cache", "XDG_DATA_HOME": "/.local/share", "XDG_STATE_HOME": "/.local/state"}
	for key, value := range defaults {
		existing := os.Getenv(key)
		if existing == "" || !filepath.IsAbs(existing) || filepath.Clean(existing) == "/" || filepath.Clean(existing) == rootDefaults[key] {
			replacements[key] = value
		}
	}
	seen := map[string]bool{}
	result := make([]string, 0, len(env)+len(replacements))
	for _, item := range env {
		key, _, ok := strings.Cut(item, "=")
		if !ok {
			continue
		}
		if value, changed := replacements[key]; changed {
			if !seen[key] {
				result = append(result, key+"="+value)
				seen[key] = true
			}
		} else {
			result = append(result, item)
		}
	}
	for _, key := range []string{"HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME"} {
		if value, ok := replacements[key]; ok && !seen[key] {
			result = append(result, key+"="+value)
		}
	}
	return result
}

func taskWorkingDirectory(command, configured string, fallbacks ...string) string {
	if configured != "" {
		return configured
	}
	if home := taskHome(command, ""); home != "" {
		return home
	}
	// No new storage root is selected here; retain existing fallback solely for
	// tasks with neither a configured directory nor an inferable script home.
	// os.UserHomeDir() 只是读环境/口令库，不保证可用：HOME="/" 或口令库
	// 里是根目录时必须再验一次，不可用就往下试兜底，别让任务
	// 以 / 为工作目录跑。
	if home, err := os.UserHomeDir(); err == nil && usableTaskHome(home) {
		return home
	}
	// 系统临时目录在安卓上常是 /tmp，而 /tmp 通常不存在：按顺序试
	// /data/local/tmp 与调用方给的兜底（如配置根目录），逐个验存在
	//（G-P2-59）。全都不可用才回退 os.TempDir()（原行为）。
	if usableTaskHome("/data/local/tmp") {
		return "/data/local/tmp"
	}
	for _, fb := range fallbacks {
		if usableTaskHome(fb) {
			return filepath.Clean(fb)
		}
	}
	return os.TempDir()
}
