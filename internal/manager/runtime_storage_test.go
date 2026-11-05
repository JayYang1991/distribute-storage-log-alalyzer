package manager

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

func TestRuntimeStorage_APIs(t *testing.T) {
	tmpDir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir

	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("创建 Store 失败: %v", err)
	}
	defer st.Close()

	srv := NewServer(cfg, st, http.Dir(tmpDir))
	handler := srv.Handler()

	adminToken := "test-admin-token"
	srv.sessions.Store(adminToken, "admin")
	_ = st.SaveUser(&model.User{
		Username: "admin",
		Role:     model.RoleAdmin,
		Status:   "active",
	})

	rtToken := "client-secret-token"
	h := sha256.Sum256([]byte(rtToken))
	tokenHash := hex.EncodeToString(h[:])

	rtID := "rt-storage-test-1"
	rt := model.DiagnosisRuntime{
		ID:        rtID,
		Name:      "test-worker-node",
		Approved:  true,
		TokenHash: tokenHash,
		LastSeen:  time.Now().UTC(),
		Storage: &model.DiagnosisRuntimeStorage{
			DiskTotalBytes:  100000000000,
			DiskFreeBytes:   60000000000,
			DiskUsedBytes:   40000000000,
			DiskUsedPercent: 40.0,
			TaskBytes:       5000000000,
			TaskCount:       10,
			TaskFiles:       50,
			DiskMountPoint:  "/var/data",
			Tasks: []model.TaskStorageSummary{
				{
					JobKey:     "job-101",
					IssueKey:   "issue-202",
					InstanceID: "inst-303",
					Path:       "rt-storage-test-1/job-101/issue-202/inst-303",
					SizeBytes:  1048576,
					Bytes:      1048576,
					FileCount:  5,
					IsActive:   false,
					Residual:   true,
				},
			},
			UpdatedAt: time.Now().UTC(),
		},
	}
	if err := st.SaveDiagnosisRuntime(rt); err != nil {
		t.Fatalf("保存 Runtime 失败: %v", err)
	}

	// 1. GET /api/diagnosis/runtimes/:id/storage
	{
		req := httptest.NewRequest("GET", "/api/diagnosis/runtimes/"+rtID+"/storage", nil)
		req.Header.Set("Authorization", "Bearer "+adminToken)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)

		if w.Code != http.StatusOK {
			t.Fatalf("GET storage 期望状态 200, 实际 %d: %s", w.Code, w.Body.String())
		}
		var resp struct {
			ID      string                          `json:"id"`
			Online  bool                            `json:"online"`
			Storage *model.DiagnosisRuntimeStorage `json:"storage"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("解析 storage 响应失败: %v", err)
		}
		if resp.ID != rtID {
			t.Fatalf("期望 runtime id %s, 实际 %s", rtID, resp.ID)
		}
		if !resp.Online {
			t.Fatalf("期望 runtime 在线")
		}
		if resp.Storage == nil || resp.Storage.TaskBytes != 5000000000 {
			t.Fatalf("storage 数据不匹配: %+v", resp.Storage)
		}
		if len(resp.Storage.Tasks) != 1 || resp.Storage.Tasks[0].Path != "rt-storage-test-1/job-101/issue-202/inst-303" || resp.Storage.Tasks[0].SizeBytes != 1048576 || resp.Storage.Tasks[0].Bytes != 1048576 || !resp.Storage.Tasks[0].Residual {
			t.Fatalf("storage tasks 字段不匹配: %+v", resp.Storage.Tasks)
		}
	}

	// 2. POST /api/diagnosis/runtimes/:id/clean 下发清理指令
	var cleanReqID string
	{
		cleanBody := map[string]interface{}{
			"older_than": "72h",
			"job_key":    "job-123",
			"dry_run":    true,
		}
		bodyBytes, _ := json.Marshal(cleanBody)
		req := httptest.NewRequest("POST", "/api/diagnosis/runtimes/"+rtID+"/clean", bytes.NewReader(bodyBytes))
		req.Header.Set("Authorization", "Bearer "+adminToken)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)

		if w.Code != http.StatusOK {
			t.Fatalf("POST clean 期望状态 200, 实际 %d: %s", w.Code, w.Body.String())
		}
		var cleanResp struct {
			Status       string                      `json:"status"`
			RequestID    string                      `json:"request_id"`
			CleanRequest *model.RuntimeCleanRequest `json:"clean_request"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &cleanResp); err != nil {
			t.Fatalf("解析 clean 响应失败: %v", err)
		}
		if cleanResp.Status != "queued" || cleanResp.RequestID == "" {
			t.Fatalf("clean 响应状态异常: %+v", cleanResp)
		}
		if cleanResp.CleanRequest == nil || cleanResp.CleanRequest.OlderThan != "72h" || !cleanResp.CleanRequest.DryRun {
			t.Fatalf("clean_request 字段不匹配: %+v", cleanResp.CleanRequest)
		}
		cleanReqID = cleanResp.RequestID
	}

	// 3. 校验 claim 响应 Header 包含 X-Has-Clean-Request: true
	{
		req := httptest.NewRequest("POST", "/api/diagnosis/client/claim", bytes.NewReader([]byte("{}")))
		req.Header.Set("Authorization", "Bearer "+rtToken)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)

		if w.Header().Get("X-Has-Clean-Request") != "true" {
			t.Fatalf("期望 claim 响应头包含 X-Has-Clean-Request: true, 实际: %s", w.Header().Get("X-Has-Clean-Request"))
		}
	}

	// 4. 客户端上报清理结果 POST /api/diagnosis/client/clean-report
	{
		report := model.RuntimeCleanResult{
			RequestID:          cleanReqID,
			CleanedAt:          time.Now().UTC(),
			DryRun:             true,
			RemovedCount:       3,
			BytesFreed:         1234567,
			SkippedActiveCount: 1,
			Storage: &model.DiagnosisRuntimeStorage{
				DiskTotalBytes:  100000000000,
				DiskFreeBytes:   61000000000,
				DiskUsedBytes:   39000000000,
				DiskUsedPercent: 39.0,
				TaskBytes:       3765433000,
				TaskCount:       7,
				TaskFiles:       35,
				DiskMountPoint:  "/var/data",
				UpdatedAt:       time.Now().UTC(),
			},
		}
		repBytes, _ := json.Marshal(report)
		req := httptest.NewRequest("POST", "/api/diagnosis/client/clean-report", bytes.NewReader(repBytes))
		req.Header.Set("Authorization", "Bearer "+rtToken)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)

		if w.Code != http.StatusOK {
			t.Fatalf("clean-report 期望 200, 实际 %d: %s", w.Code, w.Body.String())
		}

		// 检查 Runtime 状态: CleanRequest 已清空, CleanResult 已记录, Storage 已更新
		latestRt, getErr := st.GetDiagnosisRuntime(rtID)
		if getErr != nil {
			t.Fatalf("读取最新 Runtime 失败: %v", getErr)
		}
		if latestRt.CleanRequest != nil {
			t.Fatalf("期望 CleanRequest 已清空, 实际: %+v", latestRt.CleanRequest)
		}
		if latestRt.CleanResult == nil || latestRt.CleanResult.RequestID != cleanReqID {
			t.Fatalf("期望 CleanResult 为 %s, 实际: %+v", cleanReqID, latestRt.CleanResult)
		}
		if latestRt.Storage == nil || latestRt.Storage.TaskCount != 7 {
			t.Fatalf("期望更新后的 TaskCount 为 7, 实际: %+v", latestRt.Storage)
		}
	}

	// 5. 测试离线 Runtime 下发清理指令应被拒绝 (400)
	{
		offlineRt := rt
		offlineRt.ID = "rt-offline-test"
		offlineRt.LastSeen = time.Now().UTC().Add(-10 * time.Minute)
		_ = st.SaveDiagnosisRuntime(offlineRt)

		cleanBody := map[string]interface{}{"dry_run": true}
		bodyBytes, _ := json.Marshal(cleanBody)
		req := httptest.NewRequest("POST", "/api/diagnosis/runtimes/"+offlineRt.ID+"/clean", bytes.NewReader(bodyBytes))
		req.Header.Set("Authorization", "Bearer "+adminToken)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)

		if w.Code != http.StatusBadRequest {
			t.Fatalf("离线 Runtime 期望返回 400, 实际 %d: %s", w.Code, w.Body.String())
		}
	}
}
