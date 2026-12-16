package main

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"
)

// Read only the first literal shell word. Preserve the remaining command
// verbatim so pipelines, redirects and argument quoting keep their meaning.
func taskFirstWord(command string) (word, rest string, literal bool) {
	command = strings.TrimSpace(command)
	var b strings.Builder
	var quote rune
	escaped := false
	for index, r := range command {
		if escaped {
			b.WriteRune(r)
			escaped = false
			continue
		}
		if r == '\\' && quote != '\'' {
			escaped = true
			continue
		}
		if quote != 0 {
			if r == quote {
				quote = 0
				continue
			}
			if quote == '"' && (r == '$' || r == '`') {
				return "", "", false
			}
			b.WriteRune(r)
			continue
		}
		if r == '\'' || r == '"' {
			quote = r
			continue
		}
		if r == '$' || r == '`' {
			return "", "", false
		}
		if unicode.IsSpace(r) || strings.ContainsRune("|&;<>()", r) {
			return b.String(), command[index:], b.Len() > 0
		}
		b.WriteRune(r)
	}
	if escaped || quote != 0 {
		return "", "", false
	}
	return b.String(), "", b.Len() > 0
}
func executableFile(path string) bool {
	if !filepath.IsAbs(path) {
		return false
	}
	fi, err := os.Stat(path)
	return err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0
}
func taskRuntimeDirs(script, workDir string) []string {
	var dirs []string
	add := func(path string) {
		if !filepath.IsAbs(path) {
			return
		}
		path = filepath.Clean(path)
		for _, d := range dirs {
			if d == path {
				return
			}
		}
		dirs = append(dirs, path)
	}
	if prefix := os.Getenv("VIRTUAL_ENV"); prefix != "" {
		add(filepath.Join(prefix, "bin"))
	}
	if prefix := os.Getenv("PREFIX"); prefix != "" {
		add(filepath.Join(prefix, "bin"))
	}
	// Infer a runtime installation from the actual user-provided script/work
	// paths (e.g. files/home -> files/usr/bin), never from a fixed package name.
	for _, start := range []string{filepath.Dir(script), workDir} {
		if !filepath.IsAbs(start) {
			continue
		}
		dir := filepath.Clean(start)
		for depth := 0; depth < 8 && dir != "/"; depth++ {
			add(filepath.Join(dir, "usr", "bin"))
			add(filepath.Join(dir, "bin"))
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
			dir = parent
		}
	}
	return dirs
}
func findTaskRuntime(names []string, script, workDir string) string {
	// childEnv includes the explicitly supplied PREFIX as well as PATH.
	envPath := ""
	for _, entry := range childEnv(nil) {
		if strings.HasPrefix(entry, "PATH=") {
			envPath = strings.TrimPrefix(entry, "PATH=")
		}
	}
	for _, name := range names {
		for _, dir := range filepath.SplitList(envPath) {
			if !filepath.IsAbs(dir) {
				continue
			}
			path := filepath.Join(dir, name)
			if executableFile(path) {
				return path
			}
		}
	}
	for _, dir := range taskRuntimeDirs(script, workDir) {
		for _, name := range names {
			path := filepath.Join(dir, name)
			if executableFile(path) {
				return path
			}
		}
	}
	return ""
}

// taskShebang 只读脚本首行，解析 #! 解释器与参数。
// warnf（可为 nil）由调用方传入 daemon.log 的写入口：首行超长时
// A8-P2-6 以前用标准库 log.Printf，警告只到进程 stderr、进不了
// daemon.log；现在经 warnf 交回调用方记录。
func taskShebang(script string, warnf func(format string, a ...any)) []string {
	f, err := os.Open(script)
	if err != nil {
		return nil
	}
	defer f.Close()
	// 首行分段读、累计超 1MB 就丢弃并回退默认解释器（A7-P2-2）：
	// 旧的 ReadString 会把无换行的超大单行脚本完整读进内存。
	// 与 legacy.go readLines 同款做法。
	reader := bufio.NewReader(f)
	var line []byte
	tooLong := false
	for {
		frag, isPrefix, err := reader.ReadLine()
		if !tooLong {
			if len(line)+len(frag) > 1<<20 {
				tooLong = true
				line = nil
			} else {
				line = append(line, frag...)
			}
		}
		if err != nil || !isPrefix {
			break
		}
	}
	if tooLong {
		if warnf != nil {
			warnf("脚本 %s 首行超过 1MB，已忽略 shebang、回退默认解释器", script)
		}
		return nil
	}
	if len(line) == 0 {
		return nil
	}
	lineString := strings.TrimSpace(strings.TrimPrefix(string(line), "\ufeff"))
	if !strings.HasPrefix(lineString, "#!") {
		return nil
	}
	words, err := splitArgs(strings.TrimSpace(strings.TrimPrefix(lineString, "#!")))
	if err != nil {
		return nil
	}
	return words
}

// resolveShebangRuntime 解析 shebang 首行，返回解释器名与剩余参数。
// "#!/usr/bin/env -S python3 -u" 这类写法里，-S 后的参数要按空格再切
// 一次：不切的话 "python3 -u" 会被整个当成解释器名，找不到文件就
// 回退默认解释器、-u 被悄悄丢掉（G-P2-56）。任务与脚本服务两处共用（R-G2）。
func resolveShebangRuntime(header []string) (named string, args []string) {
	if len(header) == 0 {
		return "", nil
	}
	named, args = header[0], header[1:]
	if filepath.Base(named) == "env" {
		if len(args) > 0 && args[0] == "-S" {
			args = args[1:]
			// env -S 把余下内容当一个参数传进来（常带空格）：
			// 再按 shell 词法切一次；切失败就保持原样。
			if split, err := splitArgs(strings.Join(args, " ")); err == nil && len(split) > 0 {
				args = split
			}
		}
		if len(args) > 0 {
			named, args = args[0], args[1:]
		} else {
			named = ""
		}
	}
	return named, args
}

func isRuntimeForExtension(name, extension string) bool {
	name = strings.ToLower(filepath.Base(name))
	switch extension {
	case ".py":
		return strings.HasPrefix(name, "python") || strings.HasPrefix(name, "pypy")
	case ".js":
		return name == "node" || name == "nodejs" || name == "bun"
	case ".sh":
		return name == "sh" || name == "bash" || name == "dash" || name == "zsh" || name == "ash"
	}
	return false
}
func taskCommand(command, workDir string, warnf func(format string, a ...any)) (string, error) {
	command = strings.TrimSpace(command)
	first, rest, literal := taskFirstWord(command)
	if !literal {
		return command, nil
	}
	script := first
	if !filepath.IsAbs(script) {
		if !filepath.IsAbs(workDir) {
			return command, nil
		}
		script = filepath.Join(workDir, script)
	}
	extension := strings.ToLower(filepath.Ext(script))
	if extension != ".py" && extension != ".js" && extension != ".sh" {
		return command, nil
	}
	fi, err := os.Stat(script)
	if err != nil || fi.IsDir() {
		return command, nil
	}
	var runtime string
	var flags []string
	header := taskShebang(script, warnf)
	if len(header) > 0 {
		named, args := resolveShebangRuntime(header)
		if isRuntimeForExtension(named, extension) {
			if executableFile(named) {
				runtime = named
			} else {
				runtime = findTaskRuntime([]string{filepath.Base(named)}, script, workDir)
			}
			if runtime != "" {
				flags = args
			}
		}
	}
	if runtime == "" {
		switch extension {
		case ".py":
			runtime = findTaskRuntime([]string{"python3", "python"}, script, workDir)
		case ".js":
			runtime = findTaskRuntime([]string{"node", "nodejs"}, script, workDir)
		case ".sh":
			runtime = findTaskRuntime([]string{"bash", "sh"}, script, workDir)
			if runtime == "" {
				if shell := taskShell(); executableFile(shell) {
					runtime = shell
				}
			}
		}
	}
	if runtime == "" {
		return "", fmt.Errorf("脚本解释器未找到（%s）：%s；已检查脚本首行、PATH、PREFIX 与脚本所在安装目录，请安装对应解释器或在任务命令中指定其完整路径", extension, script)
	}
	parts := []string{shellQuote(runtime)}
	for _, flag := range flags {
		parts = append(parts, shellQuote(flag))
	}
	parts = append(parts, shellQuote(script))
	return strings.Join(parts, " ") + rest, nil
}

func taskRuntimeEnv(command string) []string {
	first, _, literal := taskFirstWord(command)
	if !literal || !filepath.IsAbs(first) {
		return childEnv(nil)
	}
	dir := filepath.Dir(first)
	var path string
	for _, item := range childEnv(nil) {
		if strings.HasPrefix(item, "PATH=") {
			path = strings.TrimPrefix(item, "PATH=")
		}
	}
	if !strings.Contains(":"+path+":", ":"+dir+":") {
		if path != "" {
			path = dir + ":" + path
		} else {
			path = dir
		}
	}
	return childEnv([]string{"PATH=" + path})
}
