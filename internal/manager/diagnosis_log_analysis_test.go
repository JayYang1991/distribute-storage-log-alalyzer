package manager

import (
	"context"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestFullLogAnalysisToolPersistsCompleteDatasetAndCoverage(t *testing.T) {
	s, wf := diagnosisServer(t)
	cfg := model.DiagnosisConfig{Agents: []model.DiagnosisAgent{{ID: "expert", Executor: "builtin", Instructions: "inspect"}}, Bindings: []model.DiagnosisBinding{{Component: "storage", AgentID: "expert"}}, SREAgentID: "expert"}
	j, e := diagnosis.NewJob("admin", "archive", wf, cfg)
	if e != nil {
		t.Fatal(e)
	}
	if e = s.store.CreateDiagnosis(j); e != nil {
		t.Fatal(e)
	}
	task, e := s.claimDiagnosis("builtin/0")
	if e != nil || task == nil {
		t.Fatal(e)
	}
	raw, e := s.diagnosisTool(context.Background(), j.ID, task.Run.ID, "builtin/0", diagnosis.ToolRequest{Name: "run_log_analysis", File: "storage.log"})
	if e != nil {
		t.Fatal(e)
	}
	var answer struct {
		ID string `json:"analysis_id"`
	}
	if e = json.Unmarshal(raw, &answer); e != nil || answer.ID == "" {
		t.Fatal("missing analysis", e, string(raw))
	}
	j, _ = s.store.GetDiagnosis(j.ID)
	if len(j.LogAnalyses) != 1 || !j.LogAnalyses[0].Result.ScanComplete || !j.LogAnalyses[0].Result.MatchCountExact || !j.LogAnalyses[0].DatasetAvailable {
		t.Fatalf("missing complete record: %+v", j.LogAnalyses)
	}
	raw, e = s.diagnosisTool(context.Background(), j.ID, task.Run.ID, "builtin/0", diagnosis.ToolRequest{Name: "export_match_results", ID: answer.ID})
	if e != nil || !strings.Contains(string(raw), "download_api") {
		t.Fatal("export failed", e)
	}
	user, _ := s.store.GetUserByUsername("admin")
	w := httptest.NewRecorder()
	s.handleUserLogAnalysis(w, httptest.NewRequest("GET", "/", nil), j, answer.ID, user)
	var ticket struct {
		URL string `json:"url"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &ticket)
	if ticket.URL == "" {
		t.Fatal(w.Body)
	}
	download := httptest.NewRecorder()
	s.handleLogAnalysisDownload(download, httptest.NewRequest("GET", ticket.URL, nil))
	if download.Code != 200 || !strings.Contains(download.Body.String(), "disk") {
		t.Fatalf("dataset download failed %d %s", download.Code, download.Body)
	}
	revoked := httptest.NewRecorder()
	s.handleLogAnalysisDownload(revoked, httptest.NewRequest("GET", ticket.URL+"tamper", nil))
	if revoked.Code != 403 {
		t.Fatal("forged ticket accepted")
	}
	// A repeated identical scan reuses the derived computation, not just model memory.
	_, e = s.diagnosisTool(context.Background(), j.ID, task.Run.ID, "builtin/0", diagnosis.ToolRequest{Name: "run_log_analysis", File: "storage.log"})
	if e != nil {
		t.Fatal(e)
	}
	j, _ = s.store.GetDiagnosis(j.ID)
	if !j.LogAnalyses[1].Result.CacheHit {
		t.Fatal("analysis not reused")
	}
	if time.Since(j.LogAnalyses[0].CreatedAt) > time.Minute {
		t.Fatal("bad record clock")
	}
}

func TestQueryAnalysisResultsTool(t *testing.T) {
	s, wf := diagnosisServer(t)
	cfg := model.DiagnosisConfig{Agents: []model.DiagnosisAgent{{ID: "expert", Executor: "builtin", Instructions: "inspect"}}, Bindings: []model.DiagnosisBinding{{Component: "storage", AgentID: "expert"}}, SREAgentID: "expert"}
	j, e := diagnosis.NewJob("admin", "archive", wf, cfg)
	if e != nil {
		t.Fatal(e)
	}
	if e = s.store.CreateDiagnosis(j); e != nil {
		t.Fatal(e)
	}
	task, e := s.claimDiagnosis("builtin/0")
	if e != nil || task == nil {
		t.Fatal(e)
	}

	// 1. 先执行 run_log_analysis
	raw, e := s.diagnosisTool(context.Background(), j.ID, task.Run.ID, "builtin/0", diagnosis.ToolRequest{Name: "run_log_analysis", File: "storage.log"})
	if e != nil {
		t.Fatal(e)
	}
	var scanResp struct {
		ID      string `json:"analysis_id"`
		Summary struct {
			Preview []struct {
				Line       int64  `json:"line"`
				EvidenceID string `json:"evidence_id"`
			} `json:"preview"`
			Clusters []struct {
				First struct {
					EvidenceID string `json:"evidence_id"`
				} `json:"first"`
			} `json:"clusters"`
		} `json:"summary"`
	}
	if e = json.Unmarshal(raw, &scanResp); e != nil || scanResp.ID == "" {
		t.Fatalf("run_log_analysis failed: %v, raw=%s", e, string(raw))
	}
	if len(scanResp.Summary.Preview) > 0 && scanResp.Summary.Preview[0].EvidenceID == "" {
		t.Errorf("expected preview[0].evidence_id to be populated")
	}
	if len(scanResp.Summary.Clusters) > 0 && scanResp.Summary.Clusters[0].First.EvidenceID == "" {
		t.Errorf("expected clusters[0].first.evidence_id to be populated")
	}

	// 2. 测试 query_analysis_results (默认 matches 模式)
	rawMatches, e := s.diagnosisTool(context.Background(), j.ID, task.Run.ID, "builtin/0", diagnosis.ToolRequest{
		Name:  "query_analysis_results",
		ID:    scanResp.ID,
		Mode:  "matches",
		Limit: 5,
	})
	if e != nil {
		t.Fatalf("query_analysis_results matches failed: %v", e)
	}
	var matchesResp struct {
		AnalysisID string `json:"analysis_id"`
		Mode       string `json:"mode"`
		Count      int    `json:"count"`
		Matches    []struct {
			Line       int64  `json:"line"`
			Content    string `json:"content"`
			EvidenceID string `json:"evidence_id"`
		} `json:"matches"`
	}
	if e = json.Unmarshal(rawMatches, &matchesResp); e != nil {
		t.Fatalf("unmarshal matches response failed: %v, raw=%s", e, string(rawMatches))
	}
	if matchesResp.Count == 0 || len(matchesResp.Matches) == 0 {
		t.Fatalf("expected matches, got count=%d", matchesResp.Count)
	}
	// 验证第一条匹配行是否自动登记了 EvidenceID 且可以在 job.Evidence 中找到
	firstMatch := matchesResp.Matches[0]
	if firstMatch.EvidenceID == "" {
		t.Fatalf("expected evidence_id to be auto-registered for match line %d", firstMatch.Line)
	}
	jFresh, _ := s.store.GetDiagnosis(j.ID)
	foundEvidence := false
	for _, ev := range jFresh.Evidence {
		if ev.ID == firstMatch.EvidenceID && ev.File == "storage.log" && ev.LineStart == firstMatch.Line {
			foundEvidence = true
			break
		}
	}
	if !foundEvidence {
		t.Fatalf("auto-registered evidence %s not found in job.Evidence", firstMatch.EvidenceID)
	}

	// 3. 测试二次查询过滤 query="disk"
	rawFiltered, e := s.diagnosisTool(context.Background(), j.ID, task.Run.ID, "builtin/0", diagnosis.ToolRequest{
		Name:  "query_analysis_results",
		ID:    scanResp.ID,
		Mode:  "matches",
		Query: "disk",
		Limit: 5,
	})
	if e != nil {
		t.Fatalf("query_analysis_results filtered failed: %v", e)
	}
	var filteredResp struct {
		Count   int `json:"count"`
		Matches []struct {
			Content string `json:"content"`
		} `json:"matches"`
	}
	if e = json.Unmarshal(rawFiltered, &filteredResp); e != nil {
		t.Fatalf("unmarshal filtered matches failed: %v", e)
	}
	for _, m := range filteredResp.Matches {
		if !strings.Contains(strings.ToLower(m.Content), "disk") {
			t.Fatalf("expected 'disk' in match content: %s", m.Content)
		}
	}

	// 4. 测试 clusters 模式
	rawClusters, e := s.diagnosisTool(context.Background(), j.ID, task.Run.ID, "builtin/0", diagnosis.ToolRequest{
		Name:  "query_analysis_results",
		ID:    scanResp.ID,
		Mode:  "clusters",
		Limit: 10,
	})
	if e != nil {
		t.Fatalf("query_analysis_results clusters failed: %v", e)
	}
	var clustersResp struct {
		Mode     string `json:"mode"`
		Clusters []any  `json:"clusters"`
	}
	if e = json.Unmarshal(rawClusters, &clustersResp); e != nil || clustersResp.Mode != "clusters" {
		t.Fatalf("clusters response invalid: %v, raw=%s", e, string(rawClusters))
	}

	// 5. 测试 histogram 模式
	rawHist, e := s.diagnosisTool(context.Background(), j.ID, task.Run.ID, "builtin/0", diagnosis.ToolRequest{
		Name: "query_analysis_results",
		ID:   scanResp.ID,
		Mode: "histogram",
	})
	if e != nil {
		t.Fatalf("query_analysis_results histogram failed: %v", e)
	}
	var histResp struct {
		Mode      string           `json:"mode"`
		Histogram map[string]int64 `json:"histogram"`
	}
	if e = json.Unmarshal(rawHist, &histResp); e != nil || histResp.Mode != "histogram" {
		t.Fatalf("histogram response invalid: %v, raw=%s", e, string(rawHist))
	}

	// 6. 测试 traces 模式
	rawTraces, e := s.diagnosisTool(context.Background(), j.ID, task.Run.ID, "builtin/0", diagnosis.ToolRequest{
		Name: "query_analysis_results",
		ID:   scanResp.ID,
		Mode: "traces",
	})
	if e != nil {
		t.Fatalf("query_analysis_results traces failed: %v", e)
	}
	var tracesResp struct {
		Mode string `json:"mode"`
	}
	if e = json.Unmarshal(rawTraces, &tracesResp); e != nil || tracesResp.Mode != "traces" {
		t.Fatalf("traces response invalid: %v, raw=%s", e, string(rawTraces))
	}

	// 7. 测试未知 analysis_id 错误防护
	_, e = s.diagnosisTool(context.Background(), j.ID, task.Run.ID, "builtin/0", diagnosis.ToolRequest{
		Name: "query_analysis_results",
		ID:   "analysis-nonexistent",
	})
	if e == nil || !strings.Contains(e.Error(), "unauthorized") {
		t.Fatalf("expected unauthorized or unknown error, got: %v", e)
	}
}
