package pipeline_test

import (
	"errors"
	"testing"

	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/config"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/pipeline"
)

func TestBudgetManager_ReserveAndSettle(t *testing.T) {
	bm := pipeline.NewBudgetManager(config.LimitsConfig{
		MaxTotalTokens:    1000,
		RequestsPerMinute: 60,
		TokensPerMinute:   2000,
	})

	err := bm.Reserve(300)
	if err != nil {
		t.Fatalf("unexpected reservation error: %v", err)
	}

	if bm.UsedTokens() != 300 {
		t.Errorf("expected 300 used tokens, got %d", bm.UsedTokens())
	}

	// Settle with actual 250 tokens
	bm.Settle(300, 250)
	if bm.UsedTokens() != 250 {
		t.Errorf("expected 250 used tokens after settlement, got %d", bm.UsedTokens())
	}

	// Request exceeding remaining budget (250 + 800 = 1050 > 1000)
	err = bm.Reserve(800)
	if !errors.Is(err, pipeline.ErrBudgetExhausted) {
		t.Fatalf("expected ErrBudgetExhausted, got %v", err)
	}
}
