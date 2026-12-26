package ai

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestCompleteVisionAnalysis(t *testing.T) {
	var gotAuth string
	var gotBody map[string]interface{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			http.NotFound(w, r)
			return
		}
		gotAuth = r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"choices": []map[string]interface{}{
				{"message": map[string]string{"content": "检测到报错：OSD heartbeat timeout (10.10.2.13)"}},
			},
			"usage": map[string]int{"prompt_tokens": 120, "completion_tokens": 25, "total_tokens": 145},
		})
	}))
	defer srv.Close()

	svc := &Service{
		cfg: model.AIConfig{
			Enabled:  true,
			Provider: "openai",
			BaseURL:  srv.URL,
			APIKey:   "sk-vision-test",
			Model:    "gpt-4o-mini",
		},
	}
	out, usage, err := svc.CompleteVisionAnalysis(context.Background(), "admin", "你是SRE专家", "提取截图报错", []VisionImage{
		{Name: "err.png", MimeType: "image/png", Base64Data: "iVBORw0KGgo="},
	})
	if err != nil {
		t.Fatalf("CompleteVisionAnalysis failed: %v", err)
	}
	if !strings.Contains(out, "OSD heartbeat timeout") {
		t.Fatalf("unexpected vision response: %q", out)
	}
	if usage.TotalTokens != 145 {
		t.Fatalf("expected total_tokens=145, got %+v", usage)
	}
	if gotAuth != "Bearer sk-vision-test" {
		t.Fatalf("expected Bearer auth header, got %q", gotAuth)
	}
	raw, _ := json.Marshal(gotBody)
	if !strings.Contains(string(raw), "data:image/png;base64,iVBORw0KGgo=") {
		t.Fatalf("expected inline data URI in request body: %s", string(raw))
	}
}
