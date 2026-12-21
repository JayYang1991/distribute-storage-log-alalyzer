package manager

import (
	"context"
	"log"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

func (s *Server) startAutopilotScheduler(ctx context.Context) {
	if s.cfg != nil && s.cfg.HAMode != "" && s.cfg.HAMode != "standalone" {
		log.Print("[Autopilot] scheduler disabled in HA mode")
		return
	}
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			s.runDueAutopilots(ctx, now.UTC())
		}
	}
}

func (s *Server) runDueAutopilots(ctx context.Context, now time.Time) {
	list, err := s.store.ListAutopilots()
	if err != nil {
		log.Printf("[Autopilot] list error: %v", err)
		return
	}
	for _, ap := range list {
		if !ap.Enabled || ap.ScheduleCron == "" {
			continue
		}
		if ap.NextRunAt.IsZero() {
			loc, err := time.LoadLocation(ap.EffectiveTimezone())
			if err != nil {
				loc = time.UTC
			}
			if next, err := diagnosis.NextCronTime(ap.ScheduleCron, now, loc); err == nil {
				_ = s.store.UpdateAutopilot(ap.ID, func(item *model.Autopilot) error {
					item.NextRunAt = next
					return nil
				})
			}
			continue
		}
		if now.Before(ap.NextRunAt) {
			continue
		}
		// Advance NextRunAt BEFORE triggering so slow triggers don't double-fire.
		loc, err := time.LoadLocation(ap.EffectiveTimezone())
		if err != nil {
			loc = time.UTC
		}
		next, err := diagnosis.NextCronTime(ap.ScheduleCron, now, loc)
		if err == nil {
			_ = s.store.UpdateAutopilot(ap.ID, func(item *model.Autopilot) error {
				item.NextRunAt = next
				return nil
			})
		}
		if _, _, err := s.triggerAutopilot(ctx, ap, "cron", "scheduler", ""); err != nil {
			log.Printf("[Autopilot] trigger %s (%s) skipped/failed: %v", ap.ID, ap.Name, err)
		}
	}
}
