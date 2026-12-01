package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestSplitArgs(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"", nil},
		{"--port 8080 --outdir ./out", []string{"--port", "8080", "--outdir", "./out"}},
		{`-c "my config.yaml" -v`, []string{"-c", "my config.yaml", "-v"}},
		{`a 'b c' d`, []string{"a", "b c", "d"}},
		{`x\ y z`, []string{"x y", "z"}},
		{`"a\"b"`, []string{`a"b`}},
		// 双引号内只有 \$、\`、\"、\\、换行才吃掉反斜杠，其余保留原样。
		{`"a\nb"`, []string{`a\nb`}},
		{`"a\$b"`, []string{"a$b"}},
		{`"a\\b"`, []string{`a\b`}},
		{"\"a\\`b\"", []string{"a`b"}},
		{"\"a\\\nb\"", []string{"ab"}},
		{`""`, []string{""}},
		{"  多个   空格  ", []string{"多个", "空格"}},
		{"路径/私人影院/Ayu --x", []string{"路径/私人影院/Ayu", "--x"}},
	}
	for _, c := range cases {
		got, err := splitArgs(c.in)
		if err != nil {
			t.Errorf("splitArgs(%q) 报错: %v", c.in, err)
			continue
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("splitArgs(%q) = %#v, 想要 %#v", c.in, got, c.want)
		}
	}
}

func TestSplitArgsErrors(t *testing.T) {
	for _, s := range []string{`"没闭合`, `'没闭合`, `末尾反斜杠\`} {
		if _, err := splitArgs(s); err == nil {
			t.Errorf("splitArgs(%q) 应该报错", s)
		}
	}
}

func TestQuoteArgsRoundTrip(t *testing.T) {
	in := []string{"--name", "my app", `say "hi"`, "", "plain"}
	got, err := splitArgs(quoteArgs(in))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, in) {
		t.Fatalf("往返不一致: %#v", got)
	}
}

func TestShellQuote(t *testing.T) {
	if got := shellQuote("it's"); got != `'it'\''s'` {
		t.Fatalf("shellQuote = %s", got)
	}
}

func TestDispWidth(t *testing.T) {
	if dispWidth("Ayu 面板") != 8 {
		t.Errorf("Ayu 面板 宽度应为 8，得到 %d", dispWidth("Ayu 面板"))
	}
	if dispWidth("定时任务") != 8 {
		t.Errorf("定时任务 宽度应为 8，得到 %d", dispWidth("定时任务"))
	}
	if got := padRight("核心", 6); got != "核心  " {
		t.Errorf("padRight = %q", got)
	}
}

func TestTailBuf(t *testing.T) {
	b := &tailBuf{max: 5}
	b.Write([]byte("abc"))
	b.Write([]byte("defgh"))
	if b.String() != "defgh" {
		t.Fatalf("尾部缓冲 = %q", b.String())
	}
}

func TestFmtDuration(t *testing.T) {
	if got := fmtDuration(3661 * time.Second); got != "01:01:01" {
		t.Errorf("fmtDuration = %s", got)
	}
	if got := fmtDuration(50 * time.Hour); got != "2天2时0分" {
		t.Errorf("fmtDuration = %s", got)
	}
	if got := fmtDuration(25*time.Hour + 30*time.Minute + 45*time.Second); got != "1天1时30分" {
		t.Errorf("fmtDuration = %s", got)
	}
}

func TestValidID(t *testing.T) {
	for _, ok := range []string{"a", "ayu", "my-app_2"} {
		if !validID(ok) {
			t.Errorf("%q 应该合法", ok)
		}
	}
	for _, bad := range []string{"", "A", "a b", "私人影院", "a/b", "a.b"} {
		if validID(bad) {
			t.Errorf("%q 应该不合法", bad)
		}
	}
}

func TestPreferredBinPathPrefix(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PREFIX", dir)
	if got := preferredBinPath(); got != filepath.Join(dir, "bin") {
		t.Fatalf("PREFIX 分支应返回 %s，得到 %q", filepath.Join(dir, "bin"), got)
	}
}

func TestPreferredBinPathFallback(t *testing.T) {
	t.Setenv("PREFIX", "")
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	old := termuxBinCandidates
	termuxBinCandidates = []string{bin}
	defer func() { termuxBinCandidates = old }()
	if got := preferredBinPath(); got != bin {
		t.Fatalf("无 PREFIX 时应探测到 %s，得到 %q", bin, got)
	}
}

func TestPreferredBinPathMissing(t *testing.T) {
	t.Setenv("PREFIX", "")
	old := termuxBinCandidates
	termuxBinCandidates = []string{filepath.Join(t.TempDir(), "no-such-bin")}
	defer func() { termuxBinCandidates = old }()
	if got := preferredBinPath(); got != "" {
		t.Fatalf("目录不存在时应返回空，得到 %q", got)
	}
}

func TestEnsureBinPath(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PREFIX", dir)
	t.Setenv("PATH", "/system/bin:/sbin")
	ensureBinPath()
	if got := os.Getenv("PATH"); got != bin+":/system/bin:/sbin" {
		t.Fatalf("应把 %s 补到 PATH 最前面，得到 %q", bin, got)
	}
	// 再跑一次不重复加
	ensureBinPath()
	if got := os.Getenv("PATH"); got != bin+":/system/bin:/sbin" {
		t.Fatalf("重复调用不应重复加，得到 %q", got)
	}
}

func TestChildEnvIncludesBin(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PREFIX", dir)
	t.Setenv("PATH", "/system/bin")
	env := childEnv(nil)
	for _, item := range env {
		if strings.HasPrefix(item, "PATH=") {
			if !strings.HasPrefix(item, "PATH="+bin+":") {
				t.Fatalf("子进程 PATH 应以 %s 开头，得到 %q", bin, item)
			}
			return
		}
	}
	t.Fatal("childEnv 没有 PATH")
}
