package gateway

import (
	"strings"
	"testing"
	"time"
)

// TestScheduledRunPreamble locks in the directives that stop a scheduled run
// from behaving like a user conversation (the observed failure: the agent tried
// to register a schedule and asked a non-existent user for channel info).
func TestScheduledRunPreamble(t *testing.T) {
	tokyo, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		t.Skip("tzdata unavailable:", err)
	}
	// 23:45 JST on Dec 8 is still Dec 8 in Tokyo but Dec 8 14:45 UTC — the
	// preamble must use the job's zone.
	got := scheduledRunPreamble("morning-market", "discord", "123",
		time.Date(2026, 12, 8, 23, 45, 0, 0, tokyo))

	for _, want := range []string{
		`[SCHEDULED RUN name="morning-market" channel_type=discord channel_id=123]`,
		"NOT a user",
		"Do not ask questions",
		"Do not create, modify, or offer",
		"this schedule already exists",
		"perform the underlying work now",
		"Today is 2026-12-08 (Tuesday).",
		"never\ninfer the date from the newest daily note",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("preamble missing %q:\n%s", want, got)
		}
	}
	if !strings.HasSuffix(got, "\n\n") {
		t.Error("preamble should end with a blank line separating it from the task")
	}
}

// TestCurrentTimeLine pins the clock header the gateway prepends to every
// prompt. Without it the nightly memory job inferred "today" from the newest
// daily note and fell one day further behind after every missed night.
func TestCurrentTimeLine(t *testing.T) {
	tokyo, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		t.Skip("tzdata unavailable:", err)
	}
	cases := []struct {
		now  time.Time
		want string
	}{
		{time.Date(2026, 12, 8, 23, 45, 0, 0, tokyo), "[CURRENT TIME] 2026-12-08 23:45 (Tuesday, JST, Asia/Tokyo)\n"},
		{time.Date(2026, 12, 8, 14, 45, 0, 0, time.UTC), "[CURRENT TIME] 2026-12-08 14:45 (Tuesday, UTC)\n"},
	}
	for _, c := range cases {
		if got := currentTimeLine(c.now); got != c.want {
			t.Errorf("currentTimeLine(%v) = %q, want %q", c.now, got, c.want)
		}
	}
}
