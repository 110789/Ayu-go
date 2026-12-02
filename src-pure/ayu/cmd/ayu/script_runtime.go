package main

import (
	"fmt"
	"path/filepath"
	"strings"
)

// scriptInterpreter resolves how to run a script service (.sh/.py/.js):
// the script's own shebang wins when it names a matching runtime,
// otherwise the runtime is discovered the same way tasks discover theirs
// (PATH, PREFIX and the script's own installation layout). No interpreter
// path is ever hard-coded to a specific app or package.
func scriptInterpreter(script, workDir string, warnf func(format string, a ...any)) (string, []string, error) {
	ext := strings.ToLower(filepath.Ext(script))
	if header := taskShebang(script, warnf); len(header) > 0 {
		named, args := resolveShebangRuntime(header)
		if named != "" && isRuntimeForExtension(named, ext) {
			if executableFile(named) {
				return named, args, nil
			}
			if found := findTaskRuntime([]string{filepath.Base(named)}, script, workDir); found != "" {
				return found, args, nil
			}
		}
	}
	var names []string
	switch ext {
	case ".py":
		names = []string{"python3", "python"}
	case ".js":
		names = []string{"node", "nodejs"}
	case ".sh":
		if shell := taskShell(); executableFile(shell) {
			return shell, nil, nil
		}
		names = []string{"bash", "sh"}
	default:
		return "", nil, fmt.Errorf("不支持的脚本类型: %s", script)
	}
	if found := findTaskRuntime(names, script, workDir); found != "" {
		return found, nil, nil
	}
	return "", nil, fmt.Errorf("脚本解释器未找到（%s）：%s；请安装对应解释器或在脚本首行用 #! 指定完整路径", ext, script)
}

func isScriptFile(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".sh", ".py", ".js":
		return true
	}
	return false
}
