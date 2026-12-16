package spec

import (
	"strings"
	"testing"
)

// 1.0.191：charging@/unlock@ 后带垃圾必须拒绝，不再静默归一化；
// wifi@SSID 限长并拒控制字符。
func TestParseEventTriggerStrict(t *testing.T) {
	for _, bad := range []string{
		"charging@junk", "unlock@anything",
		"wifi@" + strings.Repeat("a", 65),
		"wifi@ho\x01me",
	} {
		if _, err := Parse(bad); err == nil {
			t.Fatalf("应拒绝 %q", bad)
		}
	}
	for _, good := range []string{"charging@", "unlock@", "wifi@阿佑", "wifi@a@b"} {
		if _, err := Parse(good); err != nil {
			t.Fatalf("应接受 %q: %v", good, err)
		}
	}
}
