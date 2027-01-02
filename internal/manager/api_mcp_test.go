package manager

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

func TestMCPServerProtocolToolsAndAuth(t *testing.T) {
	tmpDir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	cfg.InitialAdmin.Username = "admin"
	cfg.InitialAdmin.Password = "pass123"
	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	srv := NewServer(cfg, st, http.Dir(tmpDir))

	adminTok := "mcp-admin-tok"
	srv.sessions.Store(adminTok, "admin")
	_ = st.SaveUser(&model.User{Username: "admin", Role: model.RoleAdmin, Status: "active"})
	guestTok := "mcp-guest-tok"
	srv.sessions.Store(guestTok, "guest")
	_ = st.SaveUser(&model.User{Username: "guest", Role: "guest", Status: "active"})

	_ = st.SaveDiagnosisConfig(model.DiagnosisConfig{
		SREAgentID: "lead",
		Agents: []model.DiagnosisAgent{
			{ID: "lead", Name: "Lead", Instructions: "lead", Executor: "builtin"},
			{ID: "worker", Name: "Worker", Instructions: "work", Executor: "builtin"},
		},
		Squads: []model.AgentSquad{
			{ID: "sq-1", Name: "Storage Squad", LeaderAgentID: "lead", MemberIDs: []string{"lead", "worker"}},
		},
	})

	// Seed a real archive and diagnosis report for MCP log tools and dynamic resources.
	arcDir := filepath.Join(tmpDir, "arc-mcp")
	if err := os.MkdirAll(arcDir, 0755); err != nil {
		t.Fatal(err)
	}
	logContent := "2026-12-24 10:00:00 INFO service started\n" +
		"2026-12-24 10:01:00 ERROR osd heartbeat timeout detected\n" +
		"2026-12-24 10:01:05 INFO recovery started\n"
	if err := os.WriteFile(filepath.Join(arcDir, "osd.log"), []byte(logContent), 0644); err != nil {
		t.Fatal(err)
	}
	_ = st.SaveArchive(&model.LogArchive{
		ID:          "arc-mcp-1",
		UserID:      "admin",
		Username:    "admin",
		Filename:    "osd-failure.tar.gz",
		Status:      "ready",
		ExtractPath: arcDir,
		FileCount:   1,
		HasReport:   true,
		Tags:        []string{"ceph", "prod"},
		UploadTime:  time.Now().UTC(),
	})
	_ = st.SaveReport(&model.DiagnosisReport{
		ArchiveID:       "arc-mcp-1",
		ArchiveName:     "osd-failure.tar.gz",
		Status:          "completed",
		TotalEvents:     1,
		HealthScore:     60,
		SummaryText:     "Heartbeat timeout found",
		SeveritySummary: map[string]int{"ERROR": 1},
		Events: []model.DiagnosisEvent{
			{ID: "ev-1", ArchiveID: "arc-mcp-1", RuleName: "OSD Timeout", Severity: "ERROR", FilePath: "osd.log", LineNumber: 2, MatchedContent: "osd heartbeat timeout detected"},
		},
		AnalyzedAt: time.Now().UTC(),
	})

	callMCP := func(token string, payload interface{}) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, "/api/mcp", bytes.NewReader(raw))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, req)
		return w
	}

	callTool := func(id int, name string, args map[string]interface{}) string {
		t.Helper()
		w := callMCP(adminTok, map[string]interface{}{
			"jsonrpc": "2.0",
			"id":      id,
			"method":  "tools/call",
			"params": map[string]interface{}{
				"name":      name,
				"arguments": args,
			},
		})
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"isError":false`) {
			t.Fatalf("MCP tool %s failed: code=%d body=%s", name, w.Code, w.Body.String())
		}
		var env struct {
			Result struct {
				Content []struct{ Text string } `json:"content"`
			} `json:"result"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil || len(env.Result.Content) == 0 {
			t.Fatalf("MCP tool %s invalid envelope: %s", name, w.Body.String())
		}
		return env.Result.Content[0].Text
	}

	// 1. Auth guard: unauthenticated 401, guest 403.
	if w := callMCP("", map[string]interface{}{"jsonrpc": "2.0", "id": 1, "method": "ping"}); w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 unauth, got %d", w.Code)
	}
	if w := callMCP(guestTok, map[string]interface{}{"jsonrpc": "2.0", "id": 1, "method": "ping"}); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 guest, got %d", w.Code)
	}

	// 2. GET metadata discovery uses DisplayVersion().
	getReq := httptest.NewRequest(http.MethodGet, "/api/mcp", nil)
	getReq.Header.Set("Authorization", "Bearer "+adminTok)
	getW := httptest.NewRecorder()
	srv.Handler().ServeHTTP(getW, getReq)
	if getW.Code != http.StatusOK || !strings.Contains(getW.Body.String(), "streamable-http") || !strings.Contains(getW.Body.String(), config.DisplayVersion()) {
		t.Fatalf("GET /api/mcp failed: %d %s", getW.Code, getW.Body.String())
	}

	// 3. initialize (with prompts capability), notification (202), ping.
	initW := callMCP(adminTok, map[string]interface{}{"jsonrpc": "2.0", "id": 1, "method": "initialize"})
	if initW.Code != http.StatusOK || !strings.Contains(initW.Body.String(), "2025-03-26") || !strings.Contains(initW.Body.String(), `"prompts"`) {
		t.Fatalf("initialize failed: %d %s", initW.Code, initW.Body.String())
	}
	notifW := callMCP(adminTok, map[string]interface{}{"jsonrpc": "2.0", "method": "notifications/initialized"})
	if notifW.Code != http.StatusAccepted {
		t.Fatalf("notifications/initialized expected 202, got %d", notifW.Code)
	}
	if w := callMCP(adminTok, map[string]interface{}{"jsonrpc": "2.0", "id": 2, "method": "ping"}); w.Code != http.StatusOK {
		t.Fatalf("ping failed: %d", w.Code)
	}

	// 4. tools/list contains 79 tools (including upload_task_artifact, report delivery, chat media, escalation/steering, agent, HA, log, noise, IM gateway tools, and full-platform operational tools).
	listW := callMCP(adminTok, map[string]interface{}{"jsonrpc": "2.0", "id": 3, "method": "tools/list"})
	var listResp struct {
		Result struct {
			Tools []struct{ Name string } `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(listW.Body.Bytes(), &listResp); err != nil || len(listResp.Result.Tools) != 80 {
		t.Fatalf("expected 80 MCP tools, got %d (%s)", len(listResp.Result.Tools), listW.Body.String())
	}
	present := make(map[string]bool, len(listResp.Result.Tools))
	for _, tool := range listResp.Result.Tools {
		present[tool.Name] = true
	}
	for _, reqName := range []string{
		"upload_task_artifact",
		"regenerate_task_report",
		"send_task_report",
		"list_archive_chat_media",
		"get_report_policy",
		"update_report_policy",
		"escalate_solo_task",
		"steer_task",
		"upsert_agent",
		"get_ha_status",
		"query_system_logs",
		"list_noise_proposals",
		"review_noise_proposal",
		"reset_chat_session",
	} {
		if !present[reqName] {
			t.Fatalf("expected %s in MCP tools/list", reqName)
		}
	}

	// 5. Create squad task (with idempotency_key) and verify replay + search_tasks + get_task_result.
	create1 := callTool(4, "create_squad_task", map[string]interface{}{
		"title":           "MCP Created OSD Check",
		"squad_id":        "sq-1",
		"idempotency_key": "mcp-idem-001",
		"priority":        "high",
	})
	if !strings.Contains(create1, "MCP Created OSD Check") {
		t.Fatalf("create_squad_task failed: %s", create1)
	}
	var createdJob model.DiagnosisJob
	if err := json.Unmarshal([]byte(create1), &createdJob); err != nil || createdJob.ID == "" {
		t.Fatalf("expected created job ID, got %+v (err=%v)", createdJob, err)
	}
	create2 := callTool(5, "create_squad_task", map[string]interface{}{
		"title":           "MCP Duplicate Should Replay",
		"squad_id":        "sq-1",
		"idempotency_key": "mcp-idem-001",
	})
	if !strings.Contains(create2, createdJob.ID) {
		t.Fatalf("expected idempotent replay to return job %s, got %s", createdJob.ID, create2)
	}
	if out := callTool(6, "search_tasks", map[string]interface{}{"q": "MCP Created", "compact": true}); !strings.Contains(out, "MCP Created OSD Check") {
		t.Fatalf("search_tasks failed: %s", out)
	}
	if out := callTool(7, "get_task_result", map[string]interface{}{"job_id": createdJob.ID}); !strings.Contains(out, createdJob.ID) {
		t.Fatalf("get_task_result failed: %s", out)
	}

	// Mark job done and verify wait_for_task returns immediately with completed=true.
	_ = st.UpdateDiagnosis(createdJob.ID, func(j *model.DiagnosisJob) error {
		j.Issues[0].Status = "done"
		j.Issues[0].Result = &model.DiagnosisFinding{Summary: "All clear", Verdict: "supported", Report: "Detailed report"}
		return nil
	})
	if out := callTool(8, "wait_for_task", map[string]interface{}{"job_id": createdJob.ID, "timeout_sec": 3}); !strings.Contains(out, `"completed":true`) {
		t.Fatalf("wait_for_task failed: %s", out)
	}

	// 6. Direct log tools & health & solo turn.
	if out := callTool(9, "get_system_health", map[string]interface{}{}); !strings.Contains(out, config.DisplayVersion()) {
		t.Fatalf("get_system_health failed: %s", out)
	}
	if out := callTool(10, "list_archives", map[string]interface{}{"tag": "ceph"}); !strings.Contains(out, "arc-mcp-1") {
		t.Fatalf("list_archives failed: %s", out)
	}
	if out := callTool(11, "get_archive", map[string]interface{}{"archive_id": "arc-mcp-1"}); !strings.Contains(out, "Heartbeat timeout found") {
		t.Fatalf("get_archive failed: %s", out)
	}
	if out := callTool(12, "list_archive_files", map[string]interface{}{"archive_id": "arc-mcp-1", "pattern": "*.log"}); !strings.Contains(out, "osd.log") {
		t.Fatalf("list_archive_files failed: %s", out)
	}
	if out := callTool(13, "get_archive_report", map[string]interface{}{"archive_id": "arc-mcp-1", "severity": "ERROR"}); !strings.Contains(out, "OSD Timeout") {
		t.Fatalf("get_archive_report failed: %s", out)
	}
	if out := callTool(14, "search_logs", map[string]interface{}{"archive_id": "arc-mcp-1", "keyword": "heartbeat"}); !strings.Contains(out, "heartbeat timeout") {
		t.Fatalf("search_logs failed: %s", out)
	}
	if out := callTool(15, "read_log_lines", map[string]interface{}{"archive_id": "arc-mcp-1", "path": "osd.log", "start_line": 2, "limit": 1}); !strings.Contains(out, "heartbeat timeout") {
		t.Fatalf("read_log_lines failed: %s", out)
	}
	if out := callTool(16, "read_log_by_time", map[string]interface{}{"archive_id": "arc-mcp-1", "path": "osd.log", "timestamp": "2026-12-24 10:01:00", "window_sec": 10}); !strings.Contains(out, "heartbeat timeout") {
		t.Fatalf("read_log_by_time failed: %s", out)
	}
	if out := callTool(17, "search_logkb", map[string]interface{}{"query": "heartbeat timeout"}); !strings.Contains(out, `"hits":`) {
		t.Fatalf("search_logkb failed: %s", out)
	}

	// Solo create + send_solo_turn (after marking turn 1 done).
	soloOut := callTool(18, "create_solo_task", map[string]interface{}{"title": "Solo check", "agent_id": "worker"})
	var soloJob model.DiagnosisJob
	if err := json.Unmarshal([]byte(soloOut), &soloJob); err != nil || soloJob.ID == "" {
		t.Fatalf("expected solo job ID, got %+v (err=%v)", soloJob, err)
	}
	_ = st.UpdateDiagnosis(soloJob.ID, func(j *model.DiagnosisJob) error {
		for i := range j.Issues {
			j.Issues[i].Status = "done"
		}
		if len(j.SoloTurns) > 0 {
			j.SoloTurns[0].Status = "done"
		}
		return nil
	})
	if out := callTool(19, "send_solo_turn", map[string]interface{}{"job_id": soloJob.ID, "message": "follow-up check"}); !strings.Contains(out, "follow-up check") {
		t.Fatalf("send_solo_turn failed: %s", out)
	}

	// 7. resources/list, resources/templates/list, dynamic resources/read.
	resListW := callMCP(adminTok, map[string]interface{}{"jsonrpc": "2.0", "id": 20, "method": "resources/list"})
	if !strings.Contains(resListW.Body.String(), "analyzer://agents") || !strings.Contains(resListW.Body.String(), "analyzer://archives") {
		t.Fatalf("resources/list failed: %s", resListW.Body.String())
	}
	tplW := callMCP(adminTok, map[string]interface{}{"jsonrpc": "2.0", "id": 21, "method": "resources/templates/list"})
	if !strings.Contains(tplW.Body.String(), "analyzer://archives/{archive_id}/report") || !strings.Contains(tplW.Body.String(), "analyzer://tasks/{job_id}/result") {
		t.Fatalf("resources/templates/list failed: %s", tplW.Body.String())
	}
	for _, tc := range []struct {
		uri  string
		want string
	}{
		{"analyzer://squads", "Storage Squad"},
		{"analyzer://archives", "arc-mcp-1"},
		{"analyzer://archives/arc-mcp-1/report", "OSD Timeout"},
		{"analyzer://tasks/" + createdJob.ID + "/result", "All clear"},
	} {
		w := callMCP(adminTok, map[string]interface{}{
			"jsonrpc": "2.0",
			"id":      22,
			"method":  "resources/read",
			"params":  map[string]interface{}{"uri": tc.uri},
		})
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), tc.want) {
			t.Fatalf("resources/read %s failed: %s", tc.uri, w.Body.String())
		}
	}

	// 8. prompts/list and prompts/get.
	pListW := callMCP(adminTok, map[string]interface{}{"jsonrpc": "2.0", "id": 23, "method": "prompts/list"})
	if !strings.Contains(pListW.Body.String(), "triage_archive") || !strings.Contains(pListW.Body.String(), "compare_with_baseline") || !strings.Contains(pListW.Body.String(), "deep_squad_diagnosis") {
		t.Fatalf("prompts/list failed: %s", pListW.Body.String())
	}
	pGetW := callMCP(adminTok, map[string]interface{}{
		"jsonrpc": "2.0",
		"id":      24,
		"method":  "prompts/get",
		"params": map[string]interface{}{
			"name":      "triage_archive",
			"arguments": map[string]interface{}{"archive_id": "arc-mcp-1", "symptom": "slow IO"},
		},
	})
	if pGetW.Code != http.StatusOK || !strings.Contains(pGetW.Body.String(), "arc-mcp-1") {
		t.Fatalf("prompts/get failed: %s", pGetW.Body.String())
	}
}
