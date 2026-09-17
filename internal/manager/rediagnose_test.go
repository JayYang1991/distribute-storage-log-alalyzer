package manager

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

func TestReDiagnoseArchiveAPI(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "rediag_test_*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	s, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("failed to create store: %v", err)
	}
	defer s.Close()

	srv := NewServer(cfg, s, http.Dir(tmpDir))

	adminToken := "tok_admin_rediag"
	user1Token := "tok_user1_rediag"
	user2Token := "tok_user2_rediag"
	srv.sessions.Store(adminToken, "admin")
	srv.sessions.Store(user1Token, "user1")
	srv.sessions.Store(user2Token, "user2")
	_ = s.SaveUser(&model.User{ID: "u_admin", Username: "admin", Role: model.RoleAdmin})
	_ = s.SaveUser(&model.User{ID: "u_user1", Username: "user1", Role: model.RoleUser})
	_ = s.SaveUser(&model.User{ID: "u_user2", Username: "user2", Role: model.RoleUser})

	// 模拟解压后的日志目录与文件
	extractDir := filepath.Join(tmpDir, "extracted", "user1", "arc_rediag_01")
	if err := os.MkdirAll(extractDir, 0755); err != nil {
		t.Fatalf("failed to create extractDir: %v", err)
	}
	logContent := "2026-09-17 10:00:01.123 [ERROR] [raft] raft cluster election timeout, leader lost!\n2026-09-17 10:00:02.456 [INFO] [heartbeat] node ping ok\n"
	if err := os.WriteFile(filepath.Join(extractDir, "raft.log"), []byte(logContent), 0644); err != nil {
		t.Fatalf("failed to write log file: %v", err)
	}

	arc := &model.LogArchive{
		ID:          "arc_rediag_01",
		Filename:    "cluster-raft.tar.gz",
		UserID:      "u_user1",
		Username:    "user1",
		Category:    "Generic",
		Status:      "ready",
		ExtractPath: extractDir,
	}
	_ = s.SaveArchive(arc)

	// 初始先保存一个老报告（模拟只有 0 个事件）
	oldRep := &model.DiagnosisReport{
		ArchiveID:   arc.ID,
		UserID:      arc.UserID,
		ArchiveName: arc.Filename,
		Category:    "Generic",
		HealthScore: 100,
		TotalEvents: 0,
		AIAnalysis: &model.AIAnalysisResult{
			RawMarkdown: "Old AI Analysis content",
		},
	}
	_ = s.SaveReport(oldRep)

	// 1. 无权限用户 (user2) 尝试重新诊断 -> 403
	reqForbidden := httptest.NewRequest(http.MethodPost, "/api/archives/arc_rediag_01/diagnose", nil)
	reqForbidden.Header.Set("Authorization", "Bearer "+user2Token)
	wForbidden := httptest.NewRecorder()
	srv.handleArchiveItem(wForbidden, reqForbidden)
	if wForbidden.Code != http.StatusForbidden {
		t.Fatalf("expected 403 Forbidden for non-owner, got %d", wForbidden.Code)
	}

	// 2. 添加针对 raft election timeout 的规则
	_ = s.SaveRule(&model.Rule{
		ID:          "rule_test_raft",
		Name:        "Raft 选主超时",
		Pattern:     "election timeout",
		IsRegex:     true,
		Severity:    "CRITICAL",
		StorageType: "Generic",
		Suggestion:  "检查节点网络联通性与心跳超时配置",
		Enabled:     true,
		CreatedAt:   time.Now(),
	})

	// 3. 属主 user1 通过 /api/archives/:id/diagnose 触发重新诊断
	reqUser1 := httptest.NewRequest(http.MethodPost, "/api/archives/arc_rediag_01/diagnose", nil)
	reqUser1.Header.Set("Authorization", "Bearer "+user1Token)
	wUser1 := httptest.NewRecorder()
	srv.handleArchiveItem(wUser1, reqUser1)
	if wUser1.Code != http.StatusOK {
		t.Fatalf("expected 200 OK from /api/archives/:id/diagnose, got %d: %s", wUser1.Code, wUser1.Body.String())
	}

	var newRep model.DiagnosisReport
	if err := json.Unmarshal(wUser1.Body.Bytes(), &newRep); err != nil {
		t.Fatalf("failed to decode report json: %v", err)
	}

	if newRep.TotalEvents != 1 {
		t.Errorf("expected 1 detected event after re-diagnosing with new rule, got %d", newRep.TotalEvents)
	}
	if len(newRep.Events) > 0 && newRep.Events[0].RuleName != "Raft 选主超时" {
		t.Errorf("expected event rule name 'Raft 选主超时', got %s", newRep.Events[0].RuleName)
	}
	if newRep.AIAnalysis == nil || newRep.AIAnalysis.RawMarkdown != "Old AI Analysis content" {
		t.Errorf("expected preserved AIAnalysis, got %+v", newRep.AIAnalysis)
	}

	// 4. 验证通过 /api/reports/:id 发送 POST 请求重新诊断
	reqReportsPost := httptest.NewRequest(http.MethodPost, "/api/reports/arc_rediag_01", nil)
	reqReportsPost.Header.Set("Authorization", "Bearer "+user1Token)
	wReportsPost := httptest.NewRecorder()
	srv.handleReports(wReportsPost, reqReportsPost)
	if wReportsPost.Code != http.StatusOK {
		t.Fatalf("expected 200 OK from POST /api/reports/:id, got %d: %s", wReportsPost.Code, wReportsPost.Body.String())
	}

	// 5. 验证存储中的最新报告与归档状态
	savedRep, err := s.GetReport(arc.ID)
	if err != nil {
		t.Fatalf("failed to load saved report: %v", err)
	}
	if savedRep.TotalEvents != 1 {
		t.Errorf("expected saved report TotalEvents=1, got %d", savedRep.TotalEvents)
	}

	updatedArc, _ := s.GetArchive(arc.ID)
	if !updatedArc.HasReport || updatedArc.DiagnoseStatus != "completed" {
		t.Errorf("expected archive has_report=true and diagnose_status=completed, got has_report=%v, status=%s", updatedArc.HasReport, updatedArc.DiagnoseStatus)
	}
}
