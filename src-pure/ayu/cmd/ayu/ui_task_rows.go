package main

import (
	"fmt"
	"strings"
)

func taskIndicator(t TaskStatus) (string, string) {
	if t.Enabled {
		return "●", cGreen + cBold
	}
	return "○", cDim
}
func taskResultColor(t TaskStatus) string {
	if t.Running {
		return cYellow
	}
	if t.LastUnix == 0 {
		return cDim
	}
	if t.LastRC == 0 {
		return cGreen
	}
	return cRed
}
func (u *UI) taskRows(tasks []TaskStatus) {
	for i, t := range tasks {
		key := fmt.Sprintf("%2d", i+1)
		mark, color := taskIndicator(t)
		prefixWidth := dispWidth(key) + 4
		width := contentWidth() - prefixWidth
		if width < 4 {
			width = 4
		}
		name := t.Name
		if name == "" {
			name = t.ID
		}
		for lineIndex, line := range wrapDisplay(name, width) {
			if lineIndex == 0 {
				fmt.Printf("  %s%s%s  %s%s%s %s\n", cCyan, key, cReset, color, mark, cReset, line)
			} else {
				fmt.Printf("  %s%s\n", strings.Repeat(" ", prefixWidth), line)
			}
		}
		u.indentedText(prefixWidth, t.Text)
		for _, line := range wrapDisplay(lastText(t), contentWidth()-prefixWidth) {
			fmt.Printf("  %s%s%s%s\n", strings.Repeat(" ", prefixWidth), taskResultColor(t), line, cReset)
		}
	}
}
