package main

import (
	"fmt"
	"strings"
	"time"
	"unicode"
)

type menuItem struct{ key, label string }
type detailField struct{ label, value, color string }

func stripTerminal(s string) string {
	var b strings.Builder
	escape := false // 在转义序列里（CSI 等）
	osc := false    // 在 OSC 序列里（ESC ] ...），要读到 BEL 或 ST 才结束
	oscEsc := false // 在 OSC 里刚见过 ESC：下一个字符是 \ 就是 ST 终结符
	for _, r := range s {
		if osc {
			if oscEsc {
				oscEsc = false
				if r == '\\' {
					osc = false
					continue
				}
				// 不是 ST：这个 ESC 是新转义序列的开始，OSC 到此中止，
				// r 是新序列的首字符，按 escape 内容继续处理。
				osc = false
				escape = true
			} else if r == 27 {
				oscEsc = true
				continue
			} else if r == '\x07' {
				osc = false
				continue
			} else {
				continue
			}
		}
		if escape {
			// ']' 是 OSC 的开始：此前在 ']' 处提前结束转义，后面
			// 的 "0;title" 会当成正文漏显示出来（G-P2-68）。
			if r == ']' {
				osc = true
				escape = false
				continue
			}
			if r >= '@' && r <= '~' && r != '[' {
				escape = false
			}
			continue
		}
		if r == 27 {
			escape = true
			continue
		}
		if r == '\n' || r == '\t' || !unicode.IsControl(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}
func runeColumns(r rune) int {
	if unicode.IsControl(r) || unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) || r == 0x200d || r == 0xfe0f {
		return 0
	}
	if isWide(r) || r >= 0x1f300 && r <= 0x1faff {
		return 2
	}
	return 1
}
func contentWidth() int {
	w := termWidth() - 4
	if w < 8 {
		return 8
	}
	return w
}
func fitText(s string, w int) string {
	s = stripTerminal(s)
	if dispWidth(s) <= w {
		return s
	}
	if w < 2 {
		return ""
	}
	var b strings.Builder
	n := 0
	for _, r := range s {
		rw := runeColumns(r)
		if n+rw > w-1 {
			break
		}
		b.WriteRune(r)
		n += rw
	}
	return b.String() + "…"
}
func wrapDisplay(s string, w int) []string {
	if w < 1 {
		w = 1
	}
	s = stripTerminal(s)
	var lines []string
	for _, part := range strings.Split(s, "\n") {
		if part == "" {
			lines = append(lines, "")
			continue
		}
		var b strings.Builder
		n := 0
		for _, r := range part {
			if r == '\t' {
				r = ' '
			}
			rw := runeColumns(r)
			if n+rw > w && n > 0 {
				lines = append(lines, b.String())
				b.Reset()
				n = 0
			}
			b.WriteRune(r)
			n += rw
		}
		lines = append(lines, b.String())
	}
	return lines
}
func (u *UI) text(text string) { u.coloredText(text, "") }
func (u *UI) coloredText(text, color string) {
	for _, line := range wrapDisplay(text, contentWidth()) {
		if color != "" {
			fmt.Printf("  %s%s%s\n", color, line, cReset)
		} else {
			fmt.Printf("  %s\n", line)
		}
	}
}
func (u *UI) fields(rows ...detailField) {
	width := 0
	for _, r := range rows {
		if n := dispWidth(r.label); n > width {
			width = n
		}
	}
	if width > 16 {
		width = 16
	}
	if width+6 > contentWidth() {
		for _, r := range rows {
			u.text(r.label)
			u.text(r.value)
		}
		return
	}
	for _, r := range rows {
		label := padRight(fitText(r.label, width), width)
		val := r.value
		if val == "" {
			val = "—"
		}
		for i, line := range wrapDisplay(val, contentWidth()-width-2) {
			prefix := strings.Repeat(" ", width+2)
			if i == 0 {
				prefix = cDim + label + cReset + "  "
			}
			if r.color != "" {
				fmt.Printf("  %s%s%s%s\n", prefix, r.color, line, cReset)
			} else {
				fmt.Printf("  %s%s\n", prefix, line)
			}
		}
	}
}
func (u *UI) menu(items ...menuItem) {
	for i := 0; i < len(items); {
		left := items[i]
		i++
		half := (contentWidth() + 2) / 2
		if i < len(items) && dispWidth(left.label)+3 <= half-2 && dispWidth(items[i].label)+3 <= contentWidth()-half {
			right := items[i]
			i++
			fmt.Printf("  %s%s\n", cell(left.key, left.label, half-3), cell(right.key, right.label, 0))
		} else {
			u.menuOne(left)
		}
	}
}
func (u *UI) menuOne(m menuItem) {
	color := cCyan
	if m.key == "0" {
		color = cRed
	}
	prefix := 3
	for i, line := range wrapDisplay(m.label, contentWidth()-prefix) {
		if i == 0 {
			fmt.Printf("  %s%s%s  %s\n", color, m.key, cReset, line)
		} else {
			fmt.Printf("     %s\n", line)
		}
	}
}
func (u *UI) section(title string) { fmt.Println(); u.coloredText(title, cDim) }

// All services share column widths, including stopped services and long names.
func (u *UI) serviceRows(list []SvcStatus, numbered bool) {
	if len(list) == 0 {
		u.coloredText("暂无服务", cDim)
		return
	}
	width := contentWidth()
	indexWidth := 0
	if numbered {
		indexWidth = len(fmt.Sprint(len(list))) + 2
	}
	available := width - indexWidth
	nameWidth, pidWidth, timeWidth := 8, 1, 8
	for _, s := range list {
		if n := dispWidth(s.Name); n > nameWidth {
			nameWidth = n
		}
		if n := dispWidth(joinInts(s.PIDs)); n > pidWidth {
			pidWidth = n
		}
		if n := dispWidth(fmtDuration(time.Duration(s.Uptime) * time.Second)); n > timeWidth {
			timeWidth = n
		}
	}
	if nameWidth > 20 {
		nameWidth = 20
	}
	if pidWidth > 11 {
		pidWidth = 11
	}
	// name, state, PID, uptime and port are shown only when each column fits.
	full := available >= nameWidth+6+pidWidth+timeWidth+24
	medium := available >= nameWidth+6+pidWidth+timeWidth+11
	if !full && !medium {
		maxName := available - 8
		if maxName < 4 {
			maxName = 4
		}
		if nameWidth > maxName {
			nameWidth = maxName
		}
	}
	for i, s := range list {
		prefix := ""
		if numbered {
			prefix = cCyan + fmt.Sprintf("%*d", indexWidth-2, i+1) + cReset + "  "
		}
		state := stateText(s.Running)
		base := prefix + cYellow + padRight(fitText(s.Name, nameWidth), nameWidth) + cReset + "  " + state
		pid, up, port := "—", "—", "—"
		if s.Running {
			pid = joinInts(s.PIDs)
			up = fmtDuration(time.Duration(s.Uptime) * time.Second)
		}
		if s.Port > 0 {
			status := "未监听"
			if s.PortUp {
				status = "已监听"
			}
			port = fmt.Sprintf("%d %s", s.Port, status)
		}
		if medium || full {
			base += "  PID " + padRight(fitText(pid, pidWidth), pidWidth) + "  " + padRight(up, timeWidth)
			if full {
				base += "  " + padRight(port, 12)
			}
		}
		fmt.Printf("  %s\n", base)
		if !medium && !full {
			if s.Running {
				u.indentedText(indexWidth+2, fmt.Sprintf("PID %s  %s", pid, up))
			}
		}
		if !full && s.Port > 0 {
			u.indentedText(indexWidth+2, "端口 "+port)
		}
		if s.GaveUp {
			u.indentedText(indexWidth+2, "已放弃重启")
		} else if s.Restarts > 0 {
			u.indentedText(indexWidth+2, fmt.Sprintf("连续重启 %d 次", s.Restarts))
		}
	}
}
func (u *UI) indentedText(indent int, text string) {
	if indent > contentWidth()/2 {
		indent = 2
	}
	for _, line := range wrapDisplay(text, contentWidth()-indent) {
		fmt.Printf("  %s%s%s%s\n", strings.Repeat(" ", indent), cDim, line, cReset)
	}
}
func visibleServices(rep Report) []SvcStatus {
	var list []SvcStatus
	for _, s := range rep.Services {
		if !s.Hidden {
			list = append(list, s)
		}
	}
	return list
}
func (u *UI) askEditable(label, def string) string {
	s := u.ask(label, def)
	if s == "-" {
		return ""
	}
	return s
}
func (u *UI) menuFooter() { fmt.Println(); u.menuOne(menuItem{"0", "返回"}); u.rule("─") }
