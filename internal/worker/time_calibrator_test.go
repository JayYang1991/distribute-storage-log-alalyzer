package worker

import (
	"testing"
)

func TestGlobalTimeCalibrator(t *testing.T) {
	t.Run("Standard 24h midnight wrap", func(t *testing.T) {
		cal := NewGlobalTimeCalibrator("2026-06-02")
		inputs := []string{
			"2026-06-02 23:31:58",
			"2026-06-02 23:31:59",
			"2026-06-02 00:00:01", // chunk 1 reset baseDate
			"2026-06-02 04:20:10",
		}
		expected := []string{
			"2026-06-02 23:31:58",
			"2026-06-02 23:31:59",
			"2026-06-03 00:00:01",
			"2026-06-03 04:20:10",
		}
		for i, in := range inputs {
			out := cal.Calibrate(in)
			if out != expected[i] {
				t.Fatalf("idx %d: input %s expected %s, got %s", i, in, expected[i], out)
			}
		}
	})

	t.Run("12h AM/PM format midnight wrap", func(t *testing.T) {
		cal := NewGlobalTimeCalibrator("2026-06-02")
		inputs := []string{
			"11:31:58 PM",
			"11:31:59 PM",
			"12:00:01 AM",
			"04:20:10 AM",
		}
		expected := []string{
			"2026-06-02 23:31:58",
			"2026-06-02 23:31:59",
			"2026-06-03 00:00:01",
			"2026-06-03 04:20:10",
		}
		for i, in := range inputs {
			out := cal.Calibrate(in)
			if out != expected[i] {
				t.Fatalf("idx %d: input %s expected %s, got %s", i, in, expected[i], out)
			}
		}
	})

	t.Run("Multi-day continuous run across 3 days", func(t *testing.T) {
		cal := NewGlobalTimeCalibrator("2026-06-02")
		inputs := []string{
			"23:00:00", // Day 1: 2026-06-02
			"01:00:00", // Day 2: 2026-06-03
			"23:30:00", // Day 2: 2026-06-03
			"00:15:00", // Day 3: 2026-06-04
			"10:00:00", // Day 3: 2026-06-04
		}
		expected := []string{
			"2026-06-02 23:00:00",
			"2026-06-03 01:00:00",
			"2026-06-03 23:30:00",
			"2026-06-04 00:15:00",
			"2026-06-04 10:00:00",
		}
		for i, in := range inputs {
			out := cal.Calibrate(in)
			if out != expected[i] {
				t.Fatalf("idx %d: input %s expected %s, got %s", i, in, expected[i], out)
			}
		}
	})

	t.Run("Explicit date in source updates correctly", func(t *testing.T) {
		cal := NewGlobalTimeCalibrator("2026-06-02")
		inputs := []string{
			"2026-06-02 23:00:00",
			"2026-06-03 01:00:00",
			"2026-06-03 02:00:00",
		}
		expected := []string{
			"2026-06-02 23:00:00",
			"2026-06-03 01:00:00",
			"2026-06-03 02:00:00",
		}
		for i, in := range inputs {
			out := cal.Calibrate(in)
			if out != expected[i] {
				t.Fatalf("idx %d: input %s expected %s, got %s", i, in, expected[i], out)
			}
		}
	})

	t.Run("Explicit multi-day gap with midnight wrap", func(t *testing.T) {
		cal := NewGlobalTimeCalibrator("2026-09-16")
		inputs := []string{
			"2026-09-16 23:59:00",
			"2026-09-20 00:00:00", // Clock wraps 23 -> 00 AND explicit 4-day jump
			"00:01:00",            // Implicit time inherits updated date
			"2026-09-16 00:02:00", // Stale cross-chunk legacy date must not regress
			"23:59:00",
			"00:00:00", // Next midnight wrap rolls to 2026-09-21
		}
		expected := []string{
			"2026-09-16 23:59:00",
			"2026-09-20 00:00:00",
			"2026-09-20 00:01:00",
			"2026-09-20 00:02:00",
			"2026-09-20 23:59:00",
			"2026-09-21 00:00:00",
		}
		for i, in := range inputs {
			out := cal.Calibrate(in)
			if out != expected[i] {
				t.Fatalf("idx %d: input %s expected %s, got %s", i, in, expected[i], out)
			}
		}
	})
}
