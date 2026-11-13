package worker

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/embeddingruntime"
)

func TestWorkerEmbeddingSyncAndAuth(t *testing.T) {
	tmp := t.TempDir()
	cfg := &config.Config{
		NodeName:     "w1",
		Port:         9091,
		DataDir:      tmp,
		ClusterToken: "secret-cluster-token",
	}
	agent := NewAgent(cfg)
	mux := http.NewServeMux()
	agent.registerEmbeddingRoutes(mux)

	// 1. Unauthorized preflight
	reqUnauth := httptest.NewRequest(http.MethodGet, "/api/worker/embedding/preflight", nil)
	recUnauth := httptest.NewRecorder()
	mux.ServeHTTP(recUnauth, reqUnauth)
	if recUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without cluster token, got %d", recUnauth.Code)
	}

	// 2. Authorized preflight
	reqAuth := httptest.NewRequest(http.MethodGet, "/api/worker/embedding/preflight", nil)
	reqAuth.Header.Set("X-Cluster-Token", "secret-cluster-token")
	recAuth := httptest.NewRecorder()
	mux.ServeHTTP(recAuth, reqAuth)
	if recAuth.Code != http.StatusOK {
		t.Fatalf("expected 200 on preflight, got %d", recAuth.Code)
	}

	// 3. Create synthetic model dir and pack it
	srcModel := filepath.Join(tmp, "src_model")
	_ = os.MkdirAll(srcModel, 0755)
	_ = os.WriteFile(filepath.Join(srcModel, "config.json"), []byte(`{"hidden_size": 768, "model_type": "bert"}`), 0644)
	_ = os.WriteFile(filepath.Join(srcModel, "tokenizer.json"), []byte(`{}`), 0644)
	_ = os.WriteFile(filepath.Join(srcModel, "model.safetensors"), []byte(`weights`), 0644)

	var tarBuf bytes.Buffer
	if err := embeddingruntime.PackModelDirTarGz(srcModel, &tarBuf); err != nil {
		t.Fatalf("pack failed: %v", err)
	}

	// 4. Sync model to worker
	reqSync := httptest.NewRequest(http.MethodPost, "/api/worker/embedding/models/sync?model_id=m1", bytes.NewReader(tarBuf.Bytes()))
	reqSync.Header.Set("X-Cluster-Token", "secret-cluster-token")
	recSync := httptest.NewRecorder()
	mux.ServeHTTP(recSync, reqSync)
	if recSync.Code != http.StatusOK {
		t.Fatalf("sync failed (%d): %s", recSync.Code, recSync.Body.String())
	}
	var syncResp map[string]interface{}
	_ = json.Unmarshal(recSync.Body.Bytes(), &syncResp)
	if syncResp["status"] != "synced" {
		t.Fatalf("expected status 'synced', got %v", syncResp["status"])
	}
	shaVal, _ := syncResp["sha256"].(string)

	// 5. Re-sync with same SHA256 should skip transfer
	reqSkip := httptest.NewRequest(http.MethodPost, "/api/worker/embedding/models/sync?model_id=m1&sha256="+shaVal+"&check_only=1", nil)
	reqSkip.Header.Set("X-Cluster-Token", "secret-cluster-token")
	recSkip := httptest.NewRecorder()
	mux.ServeHTTP(recSkip, reqSkip)
	if recSkip.Code != http.StatusOK {
		t.Fatalf("check_only failed: %d", recSkip.Code)
	}
	var skipResp map[string]interface{}
	_ = json.Unmarshal(recSkip.Body.Bytes(), &skipResp)
	if skipResp["status"] != "already_synced" {
		t.Fatalf("expected already_synced, got %v", skipResp["status"])
	}
}
