//go:build linux

package main

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// 1.0.109（audit #4 J-P1-2 长期修法）：通知广播带 token，接收器
// 对不上就丢。token 在二进制旁生成一次、之后一直复用。
func TestNotifyTokenGenerateAndPersist(t *testing.T) {
	path := filepath.Join(t.TempDir(), "Ayu-go.notify-token")
	tok1, err := loadOrCreateNotifyTokenAt(path)
	if err != nil {
		t.Fatal(err)
	}
	if !validNotifyToken(tok1) {
		t.Fatalf("生成的 token 应为 32 位小写十六进制，得到 %q", tok1)
	}
	tok2, err := loadOrCreateNotifyTokenAt(path)
	if err != nil {
		t.Fatal(err)
	}
	if tok2 != tok1 {
		t.Fatalf("第二次加载应返回同一个 token，得到 %q vs %q", tok2, tok1)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("token 文件应为 0600，得到 %o", fi.Mode().Perm())
	}
}

func TestNotifyTokenInvalidRegenerated(t *testing.T) {
	path := filepath.Join(t.TempDir(), "Ayu-go.notify-token")
	for _, bad := range []string{"", "garbage", "0123456789abcdef", "0123456789ABCDEF0123456789ABCDEF", "0123456789abcdef0123456789abcdeg"} {
		if err := os.WriteFile(path, []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		tok, err := loadOrCreateNotifyTokenAt(path)
		if err != nil {
			t.Fatal(err)
		}
		if !validNotifyToken(tok) || tok == bad {
			t.Fatalf("非法内容 %q 应被重新生成合法 token，得到 %q", bad, tok)
		}
	}
}

// token 必须作为 --es token 带进 am broadcast 参数表，放在最后三项。
func TestNotifyBroadcastArgsIncludeToken(t *testing.T) {
	const tok = "0123456789abcdef0123456789abcdef"
	args := notifyBroadcastArgs("svc_x", "标题", "内容", tok)
	if len(args) == 0 || args[0] != "/system/bin/am" {
		t.Fatalf("参数表应以 /system/bin/am 开头，得到 %v", args)
	}
	if got := args[len(args)-3:]; got[0] != "--es" || got[1] != "token" || got[2] != tok {
		t.Fatalf("参数表最后三项应为 --es token <token>，得到 %v", got)
	}
	// token 之前是 tag/title/body 三组 extra，顺序固定。
	if args[2] != "-n" || args[4] != "-a" || args[6] != "--es" || args[7] != "tag" {
		t.Fatalf("参数表前段应为 -n 接收器 -a 动作 --es tag，得到 %v", args)
	}
}

// 1.0.110（A6-P1-2）：并发首次通知只生成一个 token——读-判-生成-写
// 全程持锁，第二个调用进锁后重读文件即看到第一个写好的合法 token。
func TestNotifyTokenConcurrentFirstCreate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "Ayu-go.notify-token")
	const n = 16
	toks := make([]string, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			toks[i], errs[i] = loadOrCreateNotifyTokenAt(path)
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("第 %d 个并发加载失败: %v", i, err)
		}
		if toks[i] != toks[0] {
			t.Fatalf("并发首次生成应得到同一个 token，得到 %q vs %q", toks[i], toks[0])
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(raw)) != toks[0] {
		t.Fatalf("落盘的 token 应与返回的一致，得到 %q vs %q", strings.TrimSpace(string(raw)), toks[0])
	}
}

// 1.0.110（A6-P2-16）：已存在且合法的 token 文件权限不是 0600 时纠正为 0600。
func TestNotifyTokenEnforces0600(t *testing.T) {
	path := filepath.Join(t.TempDir(), "Ayu-go.notify-token")
	const tok = "0123456789abcdef0123456789abcdef"
	if err := os.WriteFile(path, []byte(tok), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := loadOrCreateNotifyTokenAt(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != tok {
		t.Fatalf("合法 token 应原样复用，得到 %q", got)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("已存在 token 文件的权限应被纠正为 0600，得到 %o", fi.Mode().Perm())
	}
}

// 1.0.152：token 文件搬进所管的 Root/运行状态/，不再直接放 Root 下；
// "(deleted)" 后缀问题随之消失（Root 路径不会带这个后缀）。
func TestNotifyTokenPathInRoot(t *testing.T) {
	if got := notifyTokenPathFor("/data/local/tmp/Ayu-go-app"); got != "/data/local/tmp/Ayu-go-app/运行状态/Ayu-go.notify-token" {
		t.Fatalf("token 应在 Root/运行状态/ 里，得到 %q", got)
	}
	if got := notifyTokenPathFor("/data/ayu"); got != "/data/ayu/运行状态/Ayu-go.notify-token" {
		t.Fatalf("token 应在 Root/运行状态/ 里，得到 %q", got)
	}
}
