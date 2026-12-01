package spec

import "testing"

// Regression tests added in 1.7.1 for the hardening fixes in Parse.

func TestParseDurationRejectsOverflow(t *testing.T) {
	for _, s := range []string{"999999999999999999d", "999999999999999999h", "99999999999999d"} {
		if _, err := ParseDuration(s); err == nil {
			t.Errorf("ParseDuration(%q) should reject values that overflow time.Duration", s)
		}
	}
	if _, err := Parse("every@999999999999999999h"); err == nil {
		t.Error("Parse should reject an overflowing interval")
	}
}

func TestParseWeekDedupesAndSortsDays(t *testing.T) {
	tr, err := Parse("week@5,1,5,3@08:30")
	if err != nil {
		t.Fatal(err)
	}
	if got := tr.Spec(); got != "week@1,3,5@08:30" {
		t.Errorf("week days should be deduplicated and sorted, got %q", got)
	}
}
