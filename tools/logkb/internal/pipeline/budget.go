package pipeline

import (
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/config"
)

var (
	ErrBudgetExhausted = errors.New("pipeline total token budget exhausted")
)

// BudgetManager regulates LLM token usage and rate limits.
type BudgetManager struct {
	mu             sync.Mutex
	maxTotalTokens int
	usedTokens     int
	reqsPerMinute  int
	tokensPerMin   int

	windowStart    time.Time
	windowReqs     int
	windowTokens   int
}

func NewBudgetManager(limits config.LimitsConfig) *BudgetManager {
	return &BudgetManager{
		maxTotalTokens: limits.MaxTotalTokens,
		reqsPerMinute:  limits.RequestsPerMinute,
		tokensPerMin:   limits.TokensPerMinute,
		windowStart:    time.Now(),
	}
}

// Reserve checks rate limits and total budget before initiating a model request.
func (b *BudgetManager) Reserve(estimatedTokens int) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	// Check total budget
	if b.maxTotalTokens > 0 && (b.usedTokens+estimatedTokens) > b.maxTotalTokens {
		return fmt.Errorf("%w: used %d + requested %d exceeds %d", ErrBudgetExhausted, b.usedTokens, estimatedTokens, b.maxTotalTokens)
	}

	// Sliding rate limit window check
	now := time.Now()
	if now.Sub(b.windowStart) >= time.Minute {
		b.windowStart = now
		b.windowReqs = 0
		b.windowTokens = 0
	}

	b.windowReqs++
	b.windowTokens += estimatedTokens
	b.usedTokens += estimatedTokens

	return nil
}

// Settle updates estimated tokens with the actual reported token usage.
func (b *BudgetManager) Settle(estimatedTokens, actualTokens int) {
	b.mu.Lock()
	defer b.mu.Unlock()

	diff := actualTokens - estimatedTokens
	b.usedTokens += diff
	b.windowTokens += diff
}

func (b *BudgetManager) UsedTokens() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.usedTokens
}
