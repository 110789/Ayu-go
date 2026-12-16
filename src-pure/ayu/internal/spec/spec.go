package spec

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

type Kind string

const (
	Daily Kind = "daily"
	Week  Kind = "week"
	Month Kind = "month"
	Every Kind = "every"
	Boot  Kind = "boot"
	// 1.0.182 事件触发：状态由不满足翻转到满足时跑一次，
	// 同一事件周期不重复（判定在守护进程 featureTick 里）。
	Charging Kind = "charging" // 插电时，写法 charging@
	Wifi     Kind = "wifi"     // 连上指定 WiFi 时，写法 wifi@SSID
	Unlock   Kind = "unlock"   // 解锁时，写法 unlock@
)

const CatchUp = 6 * time.Hour

type Trigger struct {
	Kind       Kind
	Days       []int
	DayOfMonth int
	Hour       int
	Min        int
	Interval   time.Duration
	SSID       string // Wifi 触发的 WiFi 名称
}

// IsEvent 事件触发没有时刻表，靠状态翻转，Due/Next 对它无意义。
func (t Trigger) IsEvent() bool {
	return t.Kind == Charging || t.Kind == Wifi || t.Kind == Unlock
}

type Last struct {
	At  time.Time
	Day string
	// SchedDay 是上次**定时触发**的日期；为空时回退到 Day（旧 state
	// 文件/旧版导入的记录只有 Day）。手动执行只更新 Day，不更新它。
	SchedDay string
}

func ParseDuration(s string) (time.Duration, error) {
	bad := fmt.Errorf("间隔格式不对: %q（例如 30s、15m、6h、1d）", s)
	if len(s) < 2 {
		return 0, bad
	}
	n, err := strconv.Atoi(s[:len(s)-1])
	if err != nil || n <= 0 {
		return 0, bad
	}
	var unit time.Duration
	switch s[len(s)-1] {
	case 's':
		unit = time.Second
	case 'm':
		unit = time.Minute
	case 'h':
		unit = time.Hour
	case 'd':
		unit = 24 * time.Hour
	default:
		return 0, bad
	}
	// Guard the multiplication: an absurd count would otherwise wrap
	// time.Duration negative and make a task permanently due or never due.
	if int64(n) > (1<<62)/int64(unit) {
		return 0, bad
	}
	d := time.Duration(n) * unit
	// every@/boot@ 的合理上下限：小于 1 分钟会在 Doze 下频繁唤醒、
	// 耗电；大于 30 天基本等于永不触发。超限直接报错。
	if d < time.Minute || d > 30*24*time.Hour {
		return 0, fmt.Errorf("间隔要在 1m–30d 之间: %q", s)
	}
	return d, nil
}

func parseClock(s string) (int, int, error) {
	hs, ms, ok := strings.Cut(s, ":")
	if !ok {
		return 0, 0, fmt.Errorf("时间格式不对: %q（应为 HH:MM）", s)
	}
	h, err1 := strconv.Atoi(hs)
	m, err2 := strconv.Atoi(ms)
	if err1 != nil || err2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, 0, fmt.Errorf("时间格式不对: %q（应为 HH:MM）", s)
	}
	return h, m, nil
}

func Parse(s string) (Trigger, error) {
	kind, rest, ok := strings.Cut(s, "@")
	if !ok {
		return Trigger{}, fmt.Errorf("触发格式不对: %q", s)
	}
	switch Kind(kind) {
	case Daily:
		h, m, err := parseClock(rest)
		if err != nil {
			return Trigger{}, err
		}
		return Trigger{Kind: Daily, Hour: h, Min: m}, nil
	case Week:
		dayPart, clock, ok := strings.Cut(rest, "@")
		if !ok {
			return Trigger{}, fmt.Errorf("触发格式不对: %q（应为 week@1,2,3@08:30）", s)
		}
		var days []int
		seen := map[int]bool{}
		for _, p := range strings.Split(dayPart, ",") {
			n, err := strconv.Atoi(p)
			if err != nil || n < 1 || n > 7 {
				return Trigger{}, fmt.Errorf("星期只能是 1-7（1=周一，7=周日）: %q", p)
			}
			if !seen[n] {
				seen[n] = true
				days = append(days, n)
			}
		}
		sort.Ints(days)
		h, m, err := parseClock(clock)
		if err != nil {
			return Trigger{}, err
		}
		return Trigger{Kind: Week, Days: days, Hour: h, Min: m}, nil
	case Month:
		dayPart, clock, ok := strings.Cut(rest, "@")
		if !ok {
			return Trigger{}, fmt.Errorf("触发格式不对: %q（应为 month@1@09:00）", s)
		}
		n, err := strconv.Atoi(dayPart)
		if err != nil || n < 1 || n > 31 {
			return Trigger{}, fmt.Errorf("每月几号只能是 1-31: %q", dayPart)
		}
		h, m, err := parseClock(clock)
		if err != nil {
			return Trigger{}, err
		}
		return Trigger{Kind: Month, DayOfMonth: n, Hour: h, Min: m}, nil
	case Every, Boot:
		d, err := ParseDuration(rest)
		if err != nil {
			return Trigger{}, err
		}
		return Trigger{Kind: Kind(kind), Interval: d}, nil
	case Charging, Unlock:
		// charging@junk 以前会被静默接受并归一化成 charging@：
		// 用户写错了却以为生效，必须明确拒绝。
		if strings.TrimSpace(rest) != "" {
			return Trigger{}, fmt.Errorf("触发格式不对: %q（应为 %s@）", s, kind)
		}
		return Trigger{Kind: Kind(kind)}, nil
	case Wifi:
		ssid := strings.TrimSpace(rest)
		if ssid == "" {
			return Trigger{}, fmt.Errorf("WiFi 触发要写名称（应为 wifi@WiFi名称）")
		}
		if len([]rune(ssid)) > 64 {
			return Trigger{}, fmt.Errorf("WiFi 名称太长（不超过 64 个字符）")
		}
		for _, r := range ssid {
			if r < 0x20 || r == 0x7f {
				return Trigger{}, fmt.Errorf("WiFi 名称不能含控制字符")
			}
		}
		return Trigger{Kind: Wifi, SSID: ssid}, nil
	}
	return Trigger{}, fmt.Errorf("不认识的触发方式: %q", kind)
}

func fmtDur(d time.Duration) string {
	switch {
	case d%(24*time.Hour) == 0:
		return fmt.Sprintf("%dd", int(d/(24*time.Hour)))
	case d%time.Hour == 0:
		return fmt.Sprintf("%dh", int(d/time.Hour))
	case d%time.Minute == 0:
		return fmt.Sprintf("%dm", int(d/time.Minute))
	}
	return fmt.Sprintf("%ds", int(d/time.Second))
}

func (t Trigger) Spec() string {
	switch t.Kind {
	case Daily:
		return fmt.Sprintf("daily@%02d:%02d", t.Hour, t.Min)
	case Week:
		parts := make([]string, 0, len(t.Days))
		for _, d := range t.Days {
			parts = append(parts, strconv.Itoa(d))
		}
		return fmt.Sprintf("week@%s@%02d:%02d", strings.Join(parts, ","), t.Hour, t.Min)
	case Month:
		return fmt.Sprintf("month@%d@%02d:%02d", t.DayOfMonth, t.Hour, t.Min)
	case Every, Boot:
		return fmt.Sprintf("%s@%s", t.Kind, fmtDur(t.Interval))
	case Charging, Unlock:
		return string(t.Kind) + "@"
	case Wifi:
		return "wifi@" + t.SSID
	}
	return ""
}

func weekNames(days []int) string {
	names := []rune("一二三四五六日")
	var b strings.Builder
	for _, d := range days {
		if d >= 1 && d <= 7 {
			b.WriteRune(names[d-1])
		}
	}
	return b.String()
}

func (t Trigger) Text() string {
	switch t.Kind {
	case Daily:
		return fmt.Sprintf("每天 %02d:%02d", t.Hour, t.Min)
	case Week:
		return fmt.Sprintf("每周%s %02d:%02d", weekNames(t.Days), t.Hour, t.Min)
	case Month:
		return fmt.Sprintf("每月%d日 %02d:%02d", t.DayOfMonth, t.Hour, t.Min)
	case Every:
		return "每隔 " + fmtDur(t.Interval)
	case Boot:
		return "开机后 " + fmtDur(t.Interval)
	case Charging:
		return "插电时"
	case Wifi:
		return "连上 WiFi " + t.SSID + " 时"
	case Unlock:
		return "解锁时"
	}
	return ""
}

func (t Trigger) dayMatches(day time.Time) bool {
	switch t.Kind {
	case Daily:
		return true
	case Week:
		wd := int(day.Weekday())
		if wd == 0 {
			wd = 7
		}
		for _, d := range t.Days {
			if d == wd {
				return true
			}
		}
		return false
	case Month:
		// 当月没有这一天时兜底到当月最后一天执行（month@31 在 2 月
		// 28 日跑、4 月 30 日跑），而不是静默跳过整个月。
		lastDay := time.Date(day.Year(), day.Month()+1, 0, 0, 0, 0, 0, day.Location()).Day()
		if t.DayOfMonth > lastDay {
			return day.Day() == lastDay
		}
		return day.Day() == t.DayOfMonth
	}
	return false
}

func (t Trigger) target(day time.Time) time.Time {
	// 夏令时边界：不存在的时间点（如春季跳过的 02:30）会被 Go 归一化
	// 到有效时间、重复的时间点只跑第一次；国内无夏令时，基本碰不到，
	// 这里只注明、不做特殊处理（G-P2-32）。
	return time.Date(day.Year(), day.Month(), day.Day(), t.Hour, t.Min, 0, 0, day.Location())
}

func DayKey(t time.Time) string {
	return t.Format("2006-01-02")
}

func (t Trigger) Due(now time.Time, last Last, boot time.Time) bool {
	switch t.Kind {
	case Daily, Week, Month:
		if !t.dayMatches(now) {
			return false
		}
		tg := t.target(now)
		if now.Before(tg) || now.Sub(tg) > CatchUp {
			return false
		}
		// 以“上次定时触发的日期”判断，不以“上次任何一次执行”判断：
		// 手动跑一次、或改触发时间后，当天那次定时不能被悄悄吃掉。
		day := last.SchedDay
		if day == "" {
			day = last.Day
		}
		return day != DayKey(now)
	case Every:
		base := last.At
		if base.IsZero() {
			base = boot
		}
		// 时钟被拨回、基线落在未来时，不等墙钟追上基线+间隔：
		// 按现在重算，不然任务长期停摆（G-P2-31）。
		if base.After(now) {
			base = now
		}
		return now.Sub(base) >= t.Interval
	case Boot:
		if !last.At.IsZero() && !last.At.Before(boot) {
			return false
		}
		return now.Sub(boot) >= t.Interval
	}
	return false
}

func (t Trigger) Next(now time.Time, last Last, boot time.Time) (time.Time, bool) {
	if t.Due(now, last, boot) {
		return now, true
	}
	switch t.Kind {
	case Daily, Week, Month:
		// 循环上限 1500 天（约 4 年多）：month@29 的下个闰日可能在
		// 400 天外，400 天的上限会让 Next 找不到、闹钟直接不设。
		for i := 0; i <= 1500; i++ {
			day := now.AddDate(0, 0, i)
			if !t.dayMatches(day) {
				continue
			}
			tg := t.target(day)
			if tg.After(now) {
				return tg, true
			}
		}
		return time.Time{}, false
	case Every:
		base := last.At
		if base.IsZero() {
			base = boot
		}
		if base.After(now) {
			base = now
		}
		return base.Add(t.Interval), true
	case Boot:
		if !last.At.IsZero() && !last.At.Before(boot) {
			return time.Time{}, false
		}
		return boot.Add(t.Interval), true
	}
	return time.Time{}, false
}
