package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

func TestSingleFileUpdatedGlobalOutputBudget(t *testing.T) {
	for _, tc := range []struct {
		name      string
		spec      ModelSpec
		apiWindow int
	}{
		{"small_context", ModelSpec{ModelName: "global-budget-8k-test", ContextWindow: 8192, MaxOutputTokens: 1024}, 0},
		{"large_context", ModelSpec{ModelName: "global-budget-64k-test", ContextWindow: 65536, MaxOutputTokens: 8192}, 0},
		{"unknown_context", ModelSpec{ModelName: "global-budget-unknown-test"}, 0},
		{"api_context", ModelSpec{ModelName: "deployed-single-file-alias"}, 65536},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tm := GetDefaultTokenSpecManager()
			if tc.spec.ContextWindow > 0 {
				tm.RegisterOrUpdateSpec(tc.spec)
			}
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/models" && tc.apiWindow > 0 {
					fmt.Fprintf(w, `{"data":[{"id":%q,"max_model_len":%d}]}`, tc.spec.ModelName, tc.apiWindow)
					return
				}
				if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
					http.NotFound(w, r)
					return
				}

				requests.Add(1)
				var payload struct {
					MaxTokens int `json:"max_tokens"`
					Messages  []struct {
						Content string `json:"content"`
					} `json:"messages"`
				}
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
					t.Error(err)
					return
				}
				window := tm.GetModelSpec(tc.spec.ModelName).ContextWindow
				if tc.apiWindow > 0 {
					window = tc.apiWindow
				}
				if payload.MaxTokens != window/2 {
					t.Errorf("updated output quota = %d, want %d", payload.MaxTokens, window/2)
				}
				tokens := payload.MaxTokens + 512
				for _, m := range payload.Messages {
					tokens += tm.EstimateTokens(m.Content)
				}
				if tokens > window {
					t.Errorf("actual request exceeds context: %d > %d", tokens, window)
				}
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"诊断完成\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
			}))
			defer server.Close()
			settings := config.DefaultConfig()
			settings.DataDir = t.TempDir()
			st, err := store.NewStore(settings)
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			cfg := model.AIConfig{Provider: "openai", BaseURL: server.URL, Model: tc.spec.ModelName, MaxTokens: 8192}
			svc, err := NewService(st, cfg)
			if err != nil {
				t.Fatal(err)
			}
			archive := &model.LogArchive{ID: "legacy-archive", Username: "legacy-user", Status: "ready", UploadTime: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)}
			if err := st.SaveArchive(archive); err != nil {
				t.Fatal(err)
			}
			// Populate the old archive's reusable scan artifact before changing the system default.
			var events []model.SingleFileEvent
			for i := 0; i < 40; i++ {
				events = append(events, model.SingleFileEvent{LineNumber: int64(i + 1), Level: "ERROR", Content: strings.Repeat("磁盘故障阻塞等待", 24), Template: strings.Repeat("错误聚类模式", 24), Count: 10})
			}
			opts := model.SingleFileAIScanOptions{ArchiveID: archive.ID, FileVersion: "legacy-version"}
			ruleVersion := svc.GetEffectiveRuleVersion()
			scanKey := GenerateScanCacheKey(archive.ID, "legacy-user", "storage.log", opts.FileVersion, []string{"ERROR"}, opts, ruleVersion)
			svc.cacheMgr.PutScanArtifact(&SingleFileScanArtifact{ScanKey: scanKey, ArchiveID: archive.ID, FilePath: "storage.log", FileVersion: opts.FileVersion, RuleVersion: ruleVersion,
				Stats: model.SingleFileAIScanStats{TotalLinesScanned: 400, TotalClusters: 40, RuleVersion: ruleVersion}, Events: events})
			cfg.MaxTokens = 65536
			if err := svc.UpdateConfig(cfg); err != nil {
				t.Fatal(err)
			}
			effective, custom := svc.GetEffectiveConfig("legacy-user")
			if custom || effective.MaxTokens != 65536 {
				t.Fatalf("global inheritance stale: %+v custom=%v", effective, custom)
			}
			// The file is deliberately unavailable: success proves the old scan artifact is reusable,
			// but its prompt must be rebuilt with the current system configuration.
			beforeIdentity := svc.BuildInferenceCacheIdentity("legacy-user", archive.ID, "storage.log", opts.FileVersion, []string{"ERROR"}, opts)
			result, err := svc.StreamAnalyzeSingleFileWithOptions(context.Background(), "legacy-user", filepath.Join(t.TempDir(), "missing-storage.log"), "storage.log", []string{"ERROR"}, opts, SingleFileAICallbacks{})
			if err != nil {
				t.Fatalf("old archive after 8k -> 64k update: %v", err)
			}
			if after := svc.BuildInferenceCacheIdentity("legacy-user", archive.ID, "storage.log", opts.FileVersion, []string{"ERROR"}, opts); after != beforeIdentity {
				t.Fatal("metadata warmup changed queued run identity")
			}
			if result.Stats.SelectedClusters <= 0 {
				t.Fatal("budget clipping dropped all evidence")
			}
			if requests.Load() != 1 {
				t.Fatalf("model requests = %d, want 1", requests.Load())
			}
		})
	}
}
