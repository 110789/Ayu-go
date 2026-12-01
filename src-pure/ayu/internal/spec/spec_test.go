package spec

import (
	"testing"
	"time"
)

func at(y int, mo time.Month, d, h, mi, s int) time.Time {
	return time.Date(y, mo, d, h, mi, s, 0, time.UTC)
}

func mustParse(t *testing.T, s string) Trigger {
	t.Helper()
	tr, err := Parse(s)
	if err != nil {
		t.Fatalf("Parse(%q) 失败: %v", s, err)
	}
	return tr
}

func TestParseValid(t *testing.T) {
	cases := map[string]string{
		"daily@08:30":      "daily@08:30",
		"daily@8:05":       "daily@08:05",
		"week@1,3,5@09:00": "week@1,3,5@09:00",
		"month@1@09:00":    "month@1@09:00",
		"every@30m":        "every@30m",
		"every@90m":        "every@90m",
		"every@24h":        "every@1d",
		"boot@3m":          "boot@3m",
		"week@7@23:59":     "week@7@23:59",
		"month@31@00:00":   "month@31@00:00",
	}
	for in, want := range cases {
		tr := mustParse(t, in)
		if got := tr.Spec(); got != want {
			t.Errorf("Parse(%q).Spec() = %q, 想要 %q", in, got, want)
		}
	}
}

func TestParseInvalid(t *testing.T) {
	bad := []string{
		"", "daily", "daily@25:00", "daily@08:60", "daily@0830",
		"week@8@08:30", "week@0@08:30", "week@@08:30", "week@1,2",
		"month@0@08:30", "month@32@08:30", "month@x@08:30",
		"every@0m", "every@m", "every@10x", "every@-5m", "boot@", "foo@1h",
		// 间隔上下限 1m–30d：太短耗电、太长等于永不触发。
		"every@2s", "every@30s", "every@31d", "every@1000000h", "boot@10s",
	}
	for _, s := range bad {
		if _, err := Parse(s); err == nil {
			t.Errorf("Parse(%q) 应该报错", s)
		}
	}
}

func TestText(t *testing.T) {
	cases := map[string]string{
		"daily@08:30":      "每天 08:30",
		"week@1,3,5@09:00": "每周一三五 09:00",
		"month@15@10:20":   "每月15日 10:20",
		"every@6h":         "每隔 6h",
		"boot@3m":          "开机后 3m",
	}
	for in, want := range cases {
		if got := mustParse(t, in).Text(); got != want {
			t.Errorf("%q 的描述 = %q, 想要 %q", in, got, want)
		}
	}
}

func TestDailyDueAndCatchUp(t *testing.T) {
	tr := mustParse(t, "daily@08:30")
	boot := at(2026, 11, 18, 0, 0, 0)
	cases := []struct {
		name string
		now  time.Time
		last Last
		want bool
	}{
		{"到点", at(2026, 11, 18, 8, 30, 10), Last{}, true},
		{"差一秒", at(2026, 11, 18, 8, 29, 59), Last{}, false},
		{"补跑窗口内", at(2026, 11, 18, 14, 30, 0), Last{}, true},
		{"超过补跑窗口", at(2026, 11, 18, 14, 30, 1), Last{}, false},
		{"今天已跑过", at(2026, 11, 18, 9, 0, 0), Last{At: at(2026, 11, 18, 8, 30, 5), Day: "2026-11-18"}, false},
		{"昨天跑过今天没跑", at(2026, 11, 18, 8, 31, 0), Last{At: at(2026, 11, 17, 8, 30, 5), Day: "2026-11-17"}, true},
	}
	for _, c := range cases {
		if got := tr.Due(c.now, c.last, boot); got != c.want {
			t.Errorf("%s: Due = %v, 想要 %v", c.name, got, c.want)
		}
	}
}

func TestWeekAndMonth(t *testing.T) {
	boot := at(2026, 11, 18, 0, 0, 0)
	now := at(2026, 11, 18, 9, 0, 5)
	if !mustParse(t, "week@3@09:00").Due(now, Last{}, boot) {
		t.Error("2026-11-18 是周三，week@3 应该到点")
	}
	if mustParse(t, "week@1,2@09:00").Due(now, Last{}, boot) {
		t.Error("周三不该触发 week@1,2")
	}
	if !mustParse(t, "month@18@08:00").Due(now, Last{}, boot) {
		t.Error("18 号 08:00 之后应该触发 month@18")
	}
	if mustParse(t, "month@19@08:00").Due(now, Last{}, boot) {
		t.Error("18 号不该触发 month@19")
	}
}

func TestEvery(t *testing.T) {
	boot := at(2026, 11, 18, 0, 0, 0)
	tr := mustParse(t, "every@30m")
	now := at(2026, 11, 18, 12, 0, 0)
	if !tr.Due(now, Last{At: now.Add(-31 * time.Minute)}, boot) {
		t.Error("距上次 31 分钟应该到点")
	}
	if tr.Due(now, Last{At: now.Add(-29 * time.Minute)}, boot) {
		t.Error("距上次 29 分钟不该到点")
	}
	if !tr.Due(at(2026, 11, 18, 0, 31, 0), Last{}, boot) {
		t.Error("从没跑过时，从开机时刻起算 31 分钟应该到点")
	}
	if tr.Due(at(2026, 11, 18, 0, 29, 0), Last{}, boot) {
		t.Error("从没跑过时，开机后 29 分钟不该到点")
	}
}

func TestBoot(t *testing.T) {
	boot := at(2026, 11, 18, 10, 0, 0)
	tr := mustParse(t, "boot@5m")
	if tr.Due(at(2026, 11, 18, 10, 4, 0), Last{}, boot) {
		t.Error("开机后 4 分钟不该到点")
	}
	if !tr.Due(at(2026, 11, 18, 10, 6, 0), Last{}, boot) {
		t.Error("开机后 6 分钟应该到点")
	}
	if tr.Due(at(2026, 11, 18, 10, 7, 0), Last{At: at(2026, 11, 18, 10, 6, 0)}, boot) {
		t.Error("本次开机已经跑过，不该再触发")
	}
	if !tr.Due(at(2026, 11, 18, 10, 6, 0), Last{At: at(2026, 11, 17, 9, 0, 0)}, boot) {
		t.Error("上次是开机之前跑的，本次开机应该再跑一次")
	}
}

func TestNext(t *testing.T) {
	boot := at(2026, 11, 18, 0, 0, 0)

	tr := mustParse(t, "daily@08:30")
	got, ok := tr.Next(at(2026, 11, 18, 7, 0, 0), Last{}, boot)
	if !ok || !got.Equal(at(2026, 11, 18, 8, 30, 0)) {
		t.Errorf("早上 7 点的下次时间 = %v %v", got, ok)
	}
	got, ok = tr.Next(at(2026, 11, 18, 9, 0, 0), Last{Day: "2026-11-18", At: at(2026, 11, 18, 8, 30, 0)}, boot)
	if !ok || !got.Equal(at(2026, 11, 19, 8, 30, 0)) {
		t.Errorf("今天已跑过，下次应该是明天 08:30，得到 %v %v", got, ok)
	}
	got, ok = tr.Next(at(2026, 11, 18, 20, 0, 0), Last{}, boot)
	if !ok || !got.Equal(at(2026, 11, 19, 8, 30, 0)) {
		t.Errorf("过了补跑窗口，下次应该是明天，得到 %v %v", got, ok)
	}

	wk := mustParse(t, "week@1@09:00")
	got, ok = wk.Next(at(2026, 11, 18, 10, 0, 0), Last{}, boot)
	if !ok || !got.Equal(at(2026, 11, 23, 9, 0, 0)) {
		t.Errorf("周三之后的下一个周一 = %v %v", got, ok)
	}

	ev := mustParse(t, "every@1h")
	got, ok = ev.Next(at(2026, 11, 18, 12, 10, 0), Last{At: at(2026, 11, 18, 12, 0, 0)}, boot)
	if !ok || !got.Equal(at(2026, 11, 18, 13, 0, 0)) {
		t.Errorf("every 下次 = %v %v", got, ok)
	}

	bt := mustParse(t, "boot@10m")
	if _, ok := bt.Next(at(2026, 11, 18, 5, 0, 0), Last{At: at(2026, 11, 18, 0, 20, 0)}, boot); ok {
		t.Error("本次开机已跑过的 boot 任务不该再有下次")
	}
}

func TestNextNeverInPastWhenNotDue(t *testing.T) {
	boot := at(2026, 11, 18, 0, 0, 0)
	specs := []string{"daily@08:30", "week@1,2,3,4,5,6,7@06:00", "month@18@08:00", "every@17m", "boot@9m"}
	nows := []time.Time{
		at(2026, 11, 18, 0, 1, 0), at(2026, 11, 18, 8, 29, 59), at(2026, 11, 18, 8, 30, 0),
		at(2026, 11, 18, 15, 0, 0), at(2026, 11, 18, 23, 59, 59), at(2026, 11, 19, 0, 0, 0),
	}
	for _, s := range specs {
		tr := mustParse(t, s)
		for _, now := range nows {
			last := Last{At: boot.Add(-time.Hour), Day: "2026-11-17"}
			if tr.Due(now, last, boot) {
				continue
			}
			n, ok := tr.Next(now, last, boot)
			if ok && !n.After(now) {
				t.Errorf("%s 在 %v 不到点，但下次时间 %v 不在未来，调度会空转", s, now, n)
			}
		}
	}
}
