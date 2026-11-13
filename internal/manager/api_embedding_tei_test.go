package manager

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"dist-log-analyzer/internal/embeddingruntime"
	"dist-log-analyzer/internal/model"
)

func TestManagerEmbeddingChunkedUploadAndWorkerDeploy(t *testing.T) {
	s, _ := diagnosisServer(t)
	h := s.Handler()

	// 1. Prepare synthetic HuggingFace model archive
	tmp := t.TempDir()
	srcDir := filepath.Join(tmp, "bge-small-zh-v1.5")
	_ = os.MkdirAll(srcDir, 0755)
	_ = os.WriteFile(filepath.Join(srcDir, "config.json"), []byte(`{"hidden_size": 512, "max_position_embeddings": 512, "model_type": "bert"}`), 0644)
	_ = os.WriteFile(filepath.Join(srcDir, "tokenizer.json"), []byte(`{}`), 0644)
	_ = os.WriteFile(filepath.Join(srcDir, "model.safetensors"), []byte(`mock-weights-content`), 0644)

	var tarBuf bytes.Buffer
	if err := embeddingruntime.PackModelDirTarGz(srcDir, &tarBuf); err != nil {
		t.Fatalf("pack failed: %v", err)
	}
	archiveBytes := tarBuf.Bytes()

	// 2. Non-admin should get 403 on upload/init
	_ = s.store.SaveUser(&model.User{Username: "viewer", Role: "user", Status: "active"})
	s.sessions.Store("viewer-token", "viewer")
	initBody, _ := json.Marshal(map[string]string{"name": "bge-small-zh", "file_name": "bge.tar.gz"})
	reqForbid := httptest.NewRequest(http.MethodPost, "/api/embedding/models/upload/init", bytes.NewReader(initBody))
	reqForbid.Header.Set("Authorization", "Bearer viewer-token")
	recForbid := httptest.NewRecorder()
	h.ServeHTTP(recForbid, reqForbid)
	if recForbid.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin, got %d", recForbid.Code)
	}

	// 3. Admin chunked upload: init -> 2 chunks -> complete
	reqInit := httptest.NewRequest(http.MethodPost, "/api/embedding/models/upload/init", bytes.NewReader(initBody))
	reqInit.Header.Set("Authorization", "Bearer admin-token")
	recInit := httptest.NewRecorder()
	h.ServeHTTP(recInit, reqInit)
	if recInit.Code != http.StatusOK {
		t.Fatalf("upload init failed (%d): %s", recInit.Code, recInit.Body.String())
	}
	var initResp map[string]string
	_ = json.Unmarshal(recInit.Body.Bytes(), &initResp)
	uploadID := initResp["upload_id"]
	if uploadID == "" {
		t.Fatal("expected non-empty upload_id")
	}

	mid := len(archiveBytes) / 2
	for _, chunk := range [][]byte{archiveBytes[:mid], archiveBytes[mid:]} {
		reqChunk := httptest.NewRequest(http.MethodPut, "/api/embedding/models/upload/chunk?upload_id="+uploadID, bytes.NewReader(chunk))
		reqChunk.Header.Set("Authorization", "Bearer admin-token")
		recChunk := httptest.NewRecorder()
		h.ServeHTTP(recChunk, reqChunk)
		if recChunk.Code != http.StatusOK {
			t.Fatalf("upload chunk failed (%d): %s", recChunk.Code, recChunk.Body.String())
		}
	}

	compBody, _ := json.Marshal(map[string]string{"upload_id": uploadID, "name": "bge-small-zh-v1.5"})
	reqComp := httptest.NewRequest(http.MethodPost, "/api/embedding/models/upload/complete", bytes.NewReader(compBody))
	reqComp.Header.Set("Authorization", "Bearer admin-token")
	recComp := httptest.NewRecorder()
	h.ServeHTTP(recComp, reqComp)
	if recComp.Code != http.StatusOK {
		t.Fatalf("upload complete failed (%d): %s", recComp.Code, recComp.Body.String())
	}
	var asset model.EmbeddingModelAsset
	_ = json.Unmarshal(recComp.Body.Bytes(), &asset)
	if asset.Dimensions != 512 || asset.Status != "ready" {
		t.Fatalf("unexpected model asset: %+v", asset)
	}

	// 4. Register mock Worker node and verify Manager -> Worker sync + TEI deploy
	synced := false
	deployed := false
	workerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/worker/embedding/models/sync":
			if r.URL.Query().Get("check_only") == "1" {
				_ = json.NewEncoder(w).Encode(map[string]string{"status": "missing"})
				return
			}
			_, _ = io.ReadAll(r.Body)
			synced = true
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"status":       "synced",
				"resolved_dir": "/data/worker/embedding_models/" + asset.ID,
			})
		case "/api/worker/embedding/tei/deploy":
			deployed = true
			var body struct {
				Deployment model.TEIDeployment `json:"deployment"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			body.Deployment.Status = "running"
			body.Deployment.ActualRuntime = "docker"
			_ = json.NewEncoder(w).Encode(body.Deployment)
		default:
			http.NotFound(w, r)
		}
	}))
	defer workerSrv.Close()

	parsedURL, _ := url.Parse(workerSrv.URL)
	wHost, wPortStr, _ := net.SplitHostPort(parsedURL.Host)
	wPort, _ := strconv.Atoi(wPortStr)

	_ = s.store.SaveNode(&model.Node{
		ID:     "worker-gpu-1",
		IP:     wHost,
		Port:   wPort,
		Status: "online",
	})

	depPayload, _ := json.Marshal(map[string]interface{}{
		"model_id":     asset.ID,
		"node_id":      "worker-gpu-1",
		"runtime_mode": "docker",
		"port":         8082,
	})
	reqDep := httptest.NewRequest(http.MethodPost, "/api/embedding/tei/deploy", bytes.NewReader(depPayload))
	reqDep.Header.Set("Authorization", "Bearer admin-token")
	recDep := httptest.NewRecorder()
	h.ServeHTTP(recDep, reqDep)
	if recDep.Code != http.StatusOK {
		t.Fatalf("worker deploy failed (%d): %s", recDep.Code, recDep.Body.String())
	}
	if !synced || !deployed {
		t.Fatalf("expected worker sync (%v) and deploy (%v) to be called", synced, deployed)
	}

	var depOut model.TEIDeployment
	_ = json.Unmarshal(recDep.Body.Bytes(), &depOut)
	if depOut.EndpointURL != "http://"+wHost+":8082" || depOut.Dimensions != 512 {
		t.Fatalf("unexpected deployment output: %+v", depOut)
	}

	// 5. Verify logkb-config snippet endpoint
	reqCfg := httptest.NewRequest(http.MethodGet, "/api/embedding/tei/logkb-config?id="+depOut.ID, nil)
	reqCfg.Header.Set("Authorization", "Bearer admin-token")
	recCfg := httptest.NewRecorder()
	h.ServeHTTP(recCfg, reqCfg)
	if recCfg.Code != http.StatusOK {
		t.Fatalf("logkb-config failed: %d", recCfg.Code)
	}
	var cfgResp map[string]map[string]interface{}
	_ = json.Unmarshal(recCfg.Body.Bytes(), &cfgResp)
	if cfgResp["embedding"]["base_url"] != "http://"+wHost+":8082/v1" {
		t.Fatalf("unexpected logkb embedding base_url: %+v", cfgResp)
	}
}
