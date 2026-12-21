package diagnosis

import (
	"testing"
	"time"
)

func TestValidateCronAndNextCronTime(t *testing.T) {
	valid := []string{
		"* * * * *",
		"*/15 * * * *",
		"0 9 * * 1-5",
		"30 23 1,15 * *",
		"0 0 * * 7",
		"@hourly",
		"@daily",
		"@weekly",
	}
	for _, expr := range valid {
		if err := ValidateCron(expr); err != nil {
			t.Fatalf("expected valid cron %q, got error: %v", expr, err)
		}
	}

	invalid := []string{
		"",
		"* * * *",
		"60 * * * *",
		"* 24 * * *",
		"* * 32 * *",
		"* * * 13 *",
		"*/0 * * * *",
		"5-2 * * * *",
		"abc * * * *",
	}
	for _, expr := range invalid {
		if err := ValidateCron(expr); err == nil {
			t.Fatalf("expected invalid cron %q to fail", expr)
		}
	}

	// Verify weekday jump (Friday 2026-12-18 10:00 -> Monday 2026-12-21 09:00 UTC)
	base := time.Date(2026, 12, 18, 10, 0, 30, 0, time.UTC)
	next, err := NextCronTime("0 9 * * 1-5", base, time.UTC)
	if err != nil {
		t.Fatalf("NextCronTime failed: %v", err)
	}
	want := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	if !next.Equal(want) {
		t.Fatalf("got %s, want %s", next, want)
	}

	// Verify timezone conversion (Asia/Shanghai UTC+8: 09:00 CST = 01:00 UTC)
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Skip("Asia/Shanghai timezone unavailable")
	}
	nextTZ, err := NextCronTime("0 9 * * *", time.Date(2026, 12, 21, 0, 30, 0, 0, time.UTC), loc)
	if err != nil {
		t.Fatalf("NextCronTime with TZ failed: %v", err)
	}
	wantTZ := time.Date(2026, 12, 21, 1, 0, 0, 0, time.UTC)
	if !nextTZ.Equal(wantTZ) {
		t.Fatalf("TZ got %s, want %s", nextTZ, wantTZ)
	}

	// Verify DOW 7 treated as Sunday (2026-12-19 Sat -> 2026-12-20 Sun)
	nextSun, err := NextCronTime("0 8 * * 7", time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC), time.UTC)
	if err != nil {
		t.Fatalf("NextCronTime DOW=7 failed: %v", err)
	}
	if nextSun.Weekday() != time.Sunday || nextSun.Day() != 20 {
		t.Fatalf("DOW=7 got %s", nextSun)
	}

	// Verify step interval
	nextStep, err := NextCronTime("*/15 * * * *", time.Date(2026, 12, 21, 10, 14, 0, 0, time.UTC), time.UTC)
	if err != nil {
		t.Fatalf("NextCronTime step failed: %v", err)
	}
	wantStep := time.Date(2026, 12, 21, 10, 15, 0, 0, time.UTC)
	if !nextStep.Equal(wantStep) {
		t.Fatalf("step got %s, want %s", nextStep, wantStep)
	}

	// Verify unsatisfiable date (Feb 30)
	if _, err := NextCronTime("0 0 30 2 *", base, time.UTC); err == nil {
		t.Fatal("expected error for unsatisfiable Feb 30 cron")
	}
}
