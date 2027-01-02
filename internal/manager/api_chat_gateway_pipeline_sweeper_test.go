package manager

import (
	"context"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func TestChatPipelineSweeperStopsOnCancelAndIsWiredInServerStart(t *testing.T) {
	srv := &Server{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		srv.startChatPipelineSweeper(ctx)
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("startChatPipelineSweeper did not exit on canceled context")
	}

	// Ensure nil context returns immediately without panic.
	srv.startChatPipelineSweeper(nil)

	// Guard against accidentally dropping the sweeper launch from Server.Start.
	src, err := os.ReadFile("server.go")
	if err != nil {
		t.Fatalf("read server.go: %v", err)
	}
	if !strings.Contains(string(src), "startChatPipelineSweeper(ctx)") {
		t.Fatal("server.go must launch startChatPipelineSweeper(ctx)")
	}
}

func TestChatPipelineSweeperConcurrentTimeoutAndCancel(t *testing.T) {
	srv, admin, _ := newPipelineTestServer(t)

	// Case 1: concurrent sweepers on an expired pipeline must emit exactly one timeout notification.
	expired := &model.ChatPipelineRun{
		ID:               "pipe-race-timeout",
		Owner:            "admin",
		Channel:          "wecom",
		GroupID:          "grp-race-1",
		Status:           "waiting_event",
		CurrentStepIndex: 0,
		Steps: []model.ChatPipelineStep{
			{
				ID:         "s1",
				Type:       "wait_archive_report",
				Status:     "waiting_event",
				StartedAt:  time.Now().UTC().Add(-2 * time.Hour),
				TimeoutSec: 60,
			},
		},
		CreatedAt: time.Now().UTC().Add(-2 * time.Hour),
		UpdatedAt: time.Now().UTC().Add(-2 * time.Hour),
	}
	if err := srv.store.SaveChatPipeline(expired); err != nil {
		t.Fatalf("SaveChatPipeline: %v", err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			srv.sweepChatPipelines()
		}()
	}
	wg.Wait()

	got, err := srv.store.GetChatPipeline(expired.ID)
	if err != nil {
		t.Fatalf("GetChatPipeline: %v", err)
	}
	if got.Status != "timed_out" || !got.NotifiedDone {
		t.Fatalf("expected timed_out with NotifiedDone=true, got status=%s notified=%v", got.Status, got.NotifiedDone)
	}
	events, err := srv.store.ListChatOutboundEventsAfter(0, "wecom", 100)
	if err != nil {
		t.Fatalf("ListChatOutboundEventsAfter: %v", err)
	}
	count := 0
	for _, ev := range events {
		if ev.PipelineID == expired.ID {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("expected exactly 1 timeout notification for %s, got %d", expired.ID, count)
	}

	// Case 2: concurrent cancel and sweep on an expired pipeline must never overwrite terminal status.
	cancelTarget := &model.ChatPipelineRun{
		ID:               "pipe-race-cancel",
		Owner:            "admin",
		Channel:          "wecom",
		GroupID:          "grp-race-2",
		Status:           "waiting_event",
		CurrentStepIndex: 0,
		Steps: []model.ChatPipelineStep{
			{
				ID:         "s1",
				Type:       "wait_archive_report",
				Status:     "waiting_event",
				StartedAt:  time.Now().UTC().Add(-2 * time.Hour),
				TimeoutSec: 60,
			},
		},
		CreatedAt: time.Now().UTC().Add(-2 * time.Hour),
		UpdatedAt: time.Now().UTC().Add(-2 * time.Hour),
	}
	if err := srv.store.SaveChatPipeline(cancelTarget); err != nil {
		t.Fatalf("SaveChatPipeline cancelTarget: %v", err)
	}
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = srv.cancelChatPipeline(admin, cancelTarget.ID)
	}()
	go func() {
		defer wg.Done()
		srv.sweepChatPipelines()
	}()
	wg.Wait()

	final, err := srv.store.GetChatPipeline(cancelTarget.ID)
	if err != nil {
		t.Fatalf("GetChatPipeline cancelTarget: %v", err)
	}
	if final.Status != "cancelled" && final.Status != "timed_out" {
		t.Fatalf("expected consistent terminal status, got %s", final.Status)
	}
	// Once terminal, subsequent sweeps must leave the status untouched.
	srv.sweepChatPipelines()
	after, err := srv.store.GetChatPipeline(cancelTarget.ID)
	if err != nil {
		t.Fatalf("GetChatPipeline after resweep: %v", err)
	}
	if after.Status != final.Status {
		t.Fatalf("terminal status changed from %s to %s on subsequent sweep", final.Status, after.Status)
	}
}

func TestChatPipelineSweeperSuppressesStaleAndWaitingConfirmTimeoutNotifications(t *testing.T) {
	srv, _, _ := newPipelineTestServer(t)
	now := time.Now().UTC()

	cases := []struct {
		name      string
		pipeline  *model.ChatPipelineRun
		wantCount int
	}{
		{
			name: "stale_overdue_silent",
			pipeline: &model.ChatPipelineRun{
				ID:               "pipe-stale-overdue",
				Owner:            "admin",
				Channel:          "wecom",
				GroupID:          "grp-stale",
				Status:           "waiting_event",
				CurrentStepIndex: 0,
				Steps: []model.ChatPipelineStep{
					{
						ID:         "s1",
						Type:       "run_squad",
						Status:     "waiting_event",
						StartedAt:  now.Add(-7 * time.Hour),
						TimeoutSec: 60,
					},
				},
				CreatedAt: now.Add(-7 * time.Hour),
				UpdatedAt: now.Add(-7 * time.Hour),
			},
			wantCount: 0,
		},
		{
			name: "waiting_confirm_abandoned_silent",
			pipeline: &model.ChatPipelineRun{
				ID:               "pipe-confirm-abandoned",
				Owner:            "admin",
				Channel:          "wecom",
				GroupID:          "grp-confirm",
				Status:           "waiting_confirm",
				CurrentStepIndex: 0,
				Steps: []model.ChatPipelineStep{
					{
						ID:         "s1",
						Type:       "run_squad",
						Status:     "waiting_confirm",
						StartedAt:  now.Add(-5 * time.Minute),
						TimeoutSec: 60,
					},
				},
				CreatedAt: now.Add(-5 * time.Minute),
				UpdatedAt: now.Add(-5 * time.Minute),
			},
			wantCount: 0,
		},
		{
			name: "fresh_timeout_notifies",
			pipeline: &model.ChatPipelineRun{
				ID:               "pipe-fresh-timeout",
				Owner:            "admin",
				Channel:          "wecom",
				GroupID:          "grp-fresh",
				Status:           "waiting_event",
				CurrentStepIndex: 0,
				Steps: []model.ChatPipelineStep{
					{
						ID:         "s1",
						Type:       "run_squad",
						Status:     "waiting_event",
						StartedAt:  now.Add(-5 * time.Minute),
						TimeoutSec: 60,
					},
				},
				CreatedAt: now.Add(-5 * time.Minute),
				UpdatedAt: now.Add(-5 * time.Minute),
			},
			wantCount: 1,
		},
	}

	for _, tc := range cases {
		if err := srv.store.SaveChatPipeline(tc.pipeline); err != nil {
			t.Fatalf("%s: SaveChatPipeline: %v", tc.name, err)
		}
	}

	srv.sweepChatPipelines()

	events, err := srv.store.ListChatOutboundEventsAfter(0, "wecom", 100)
	if err != nil {
		t.Fatalf("ListChatOutboundEventsAfter: %v", err)
	}

	for _, tc := range cases {
		got, err := srv.store.GetChatPipeline(tc.pipeline.ID)
		if err != nil {
			t.Fatalf("%s: GetChatPipeline: %v", tc.name, err)
		}
		if got.Status != "timed_out" || !got.NotifiedDone {
			t.Fatalf("%s: expected timed_out with NotifiedDone=true, got status=%s notified=%v", tc.name, got.Status, got.NotifiedDone)
		}
		var matched []model.ChatOutboundEvent
		for _, ev := range events {
			if ev.PipelineID == tc.pipeline.ID {
				matched = append(matched, ev)
			}
		}
		if len(matched) != tc.wantCount {
			t.Fatalf("%s: expected %d outbound events, got %d", tc.name, tc.wantCount, len(matched))
		}
		if tc.wantCount == 1 && matched[0].Status != "pipeline_failed" {
			t.Fatalf("%s: expected outbound event status pipeline_failed, got %s", tc.name, matched[0].Status)
		}
	}
}
