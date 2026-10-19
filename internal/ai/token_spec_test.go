package ai

import (
	"testing"
)

func TestTokenSpecManager_GetModelSpec(t *testing.T) {
	tm := NewTokenSpecManager()

	// 1. 精确匹配
	spec := tm.GetModelSpec("deepseek-r1")
	if spec.ContextWindow != 65536 {
		t.Errorf("expected 65536, got %d", spec.ContextWindow)
	}

	// 2. 模糊/前缀匹配
	specQwen := tm.GetModelSpec("qwen2.5:72b-instruct")
	if specQwen.ContextWindow != 32768 {
		t.Errorf("expected 32768 for qwen2.5, got %d", specQwen.ContextWindow)
	}

	// 3. 兜底
	specUnknown := tm.GetModelSpec("unknown-custom-model-v1")
	if specUnknown.ContextWindow != 8192 {
		t.Errorf("expected 8192 fallback, got %d", specUnknown.ContextWindow)
	}
}

func TestTokenSpecManager_MostSpecificFamily(t *testing.T) {
	tm := NewTokenSpecManager()
	for _, tc := range []struct {
		model  string
		window int
	}{
		{"org/llama-3.3:70b", 131072},
		{"llama-3.1-instruct", 131072},
		{"org/llama-3:8b", 8192},
		{"qwen2.5-coder:32b", 131072},
		{"qwen2.5:72b", 32768},
		{"gpt-4o-mini-2024-07-18", 128000},
	} {
		for i := 0; i < 100; i++ {
			if spec := tm.GetModelSpec(tc.model); spec.ContextWindow != tc.window {
				t.Fatalf("%s: got window %d, want %d", tc.model, spec.ContextWindow, tc.window)
			}
		}
	}
	// Learned exact specifications remain authoritative over family defaults.
	tm.RegisterOrUpdateSpec(ModelSpec{ModelName: "org/llama-3.3:70b", ContextWindow: 16384, MaxOutputTokens: 4096, Learned: true})
	if spec := tm.GetModelSpec("org/llama-3.3:70b"); spec.ContextWindow != 16384 || !spec.Learned {
		t.Fatalf("lost learned spec: %+v", spec)
	}
}

func TestTokenSpecManager_LearnFromError(t *testing.T) {
	tm := NewTokenSpecManager()

	errMsg := "This model's maximum context length is 4096 tokens. However, your messages resulted in 5210 tokens."
	limit, learned := tm.LearnFromError("my-custom-model", errMsg)
	if !learned || limit != 4096 {
		t.Fatalf("expected learn 4096, got %d, learned=%v", limit, learned)
	}

	spec := tm.GetModelSpec("my-custom-model")
	if spec.ContextWindow != 4096 {
		t.Errorf("expected updated ContextWindow 4096, got %d", spec.ContextWindow)
	}
	if !spec.Learned {
		t.Errorf("expected spec.Learned to be true")
	}
}

func TestTokenSpecManager_EstimateTokensAndTruncate(t *testing.T) {
	tm := NewTokenSpecManager()

	chineseText := "这是一段针对Ceph分布式存储系统的排障日志分析，发现由于磁盘IO延迟导致元数据写悬挂。"
	tokens := tm.EstimateTokens(chineseText)
	if tokens <= 0 || tokens > len([]rune(chineseText)) {
		t.Errorf("unexpected token count %d for chinese text length %d", tokens, len([]rune(chineseText)))
	}

	truncated := tm.TruncateText(chineseText, 15)
	truncTokens := tm.EstimateTokens(truncated)
	if truncTokens > 18 {
		t.Errorf("expected truncated text to be within budget ~15 tokens, got %d tokens: %s", truncTokens, truncated)
	}
}
