package manager

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"dist-log-analyzer/internal/diagnostictools"
	"dist-log-analyzer/internal/model"
)

func TestSquadTaskLogKBPreTriageAndToolDispatch(t *testing.T) {
	s, _ := diagnosisServer(t)
	token := "admin-token"
	h := s.Handler()

	osdTar := buildTestLogKBTarGz(t, "gen-osd", []map[string]any{{
		"card_id":            "c-osd-1",
		"module":             "osd",
		"log":                map[string]any{"raw_format": "osd %d heartbeat timeout"},
		"direct_trigger":     map[string]string{"text": "OSD peer heartbeat timed out"},
		"candidate_causes":   []map[string]string{{"description": "Network jitter or hung OSD"}},
		"verification_steps": []map[string]string{{"description": "Check osd_heartbeat_grace"}},
	}}, []map[string]any{{
		"point_id": "p-osd", "card_id": "c-osd-1", "vectors": map[string][]float32{"log_text": {1, 0, 0}},
	}}, false)
	monTar := buildTestLogKBTarGz(t, "gen-mon", []map[string]any{{
		"card_id":        "c-mon-1",
		"module":         "mon",
		"log":            map[string]any{"raw_format": "mon election timeout"},
		"direct_trigger": map[string]string{"text": "Monitor paxos election expired"},
	}}, []map[string]any{{
		"point_id": "p-mon", "card_id": "c-mon-1", "vectors": map[string][]float32{"log_text": {0, 1, 0}},
	}}, false)

	if rec := uploadTestLogKBBundle(t, h, token, "osd.tar.gz", "OSD KB", `["osd"]`, osdTar); rec.Code != http.StatusOK {
		t.Fatalf("upload osd: %d %s", rec.Code, rec.Body.String())
	}
	if rec := uploadTestLogKBBundle(t, h, token, "mon.tar.gz", "MON KB", `["mon"]`, monTar); rec.Code != http.StatusOK {
		t.Fatalf("upload mon: %d %s", rec.Code, rec.Body.String())
	}

	cfg, err := s.store.GetDiagnosisConfig()
	if err != nil {
		t.Fatal(err)
	}
	cfg.SREAgentID = "leader-1"
	cfg.Agents = append(cfg.Agents,
		model.DiagnosisAgent{ID: "leader-1", Name: "Leader", Executor: "builtin", Instructions: "Coordinate squad diagnosis"},
		model.DiagnosisAgent{ID: "member-osd", Name: "OSD Expert", Executor: "builtin", Instructions: "Analyze OSD logs"},
		model.DiagnosisAgent{ID: "member-mon", Name: "MON Expert", Executor: "builtin", Instructions: "Analyze MON logs"},
	)
	cfg.Bindings = []model.DiagnosisBinding{
		{AgentID: "member-osd", Component: "osd"},
		{AgentID: "member-mon", Component: "mon"},
	}
	cfg.Squads = []model.AgentSquad{{
		ID:            "sq-logkb",
		Name:          "LogKB Squad",
		LeaderAgentID: "leader-1",
		MemberIDs:     []string{"leader-1", "member-osd", "member-mon"},
	}}
	if err := s.store.SaveDiagnosisConfig(cfg); err != nil {
		t.Fatal(err)
	}

	enableTrue := true
	bodyBytes, _ := json.Marshal(map[string]any{
		"squad_id":                "sq-logkb",
		"title":                   "osd 12 heartbeat timeout",
		"description":             "OSD peer heartbeat timed out on cluster",
		"enable_logkb_pre_triage": enableTrue,
	})
	req := httptest.NewRequest(http.MethodPost, "/api/diagnosis/squad-tasks", bytes.NewReader(bodyBytes))
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create squad task failed: %d %s", rec.Code, rec.Body.String())
	}

	var created model.DiagnosisJob
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("unmarshal created job: %v", err)
	}
	if !created.EnableLogKBPreTriage {
		t.Fatal("expected EnableLogKBPreTriage to be true")
	}
	if len(created.LogKBPreTriage) == 0 || created.LogKBPreTriage[0].Component != "osd" {
		t.Fatalf("expected top pre-triage candidate component to be osd, got %+v", created.LogKBPreTriage)
	}

	// Verify GET /api/diagnosis/jobs/{id} returns logkb_pre_triage
	getReq := httptest.NewRequest(http.MethodGet, "/api/diagnosis/jobs/"+created.ID, nil)
	getReq.Header.Set("Authorization", "Bearer "+token)
	getRec := httptest.NewRecorder()
	h.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("get squad task failed: %d %s", getRec.Code, getRec.Body.String())
	}
	var fetched model.DiagnosisJob
	_ = json.Unmarshal(getRec.Body.Bytes(), &fetched)
	if len(fetched.LogKBPreTriage) == 0 || fetched.LogKBPreTriage[0].Component != "osd" {
		t.Fatalf("expected GET squad task to include logkb_pre_triage, got %+v", fetched.LogKBPreTriage)
	}

	// Verify full diagnosisTool dispatch works for search_diagnostic_knowledge without ArchiveID
	leaderIssueID := ""
	for _, iss := range created.Issues {
		if iss.Kind == "squad_leader" {
			leaderIssueID = iss.ID
			break
		}
	}
	if leaderIssueID == "" {
		t.Fatal("missing squad_leader issue")
	}
	if err := s.store.UpdateDiagnosis(created.ID, func(job *model.DiagnosisJob) error {
		job.Issues[0].Status = "in_progress"
		for idx := range job.Issues {
			if job.Issues[idx].ID == leaderIssueID {
				job.Issues[idx].Status = "in_progress"
			}
		}
		job.Runs = append(job.Runs, model.DiagnosisRun{
			ID:         "run-leader",
			IssueID:    leaderIssueID,
			RuntimeID:  "builtin",
			Status:     "running",
			LeaseUntil: time.Now().Add(time.Minute),
			Deadline:   time.Now().Add(10 * time.Minute),
			StartedAt:  time.Now(),
		})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	raw, err := s.diagnosisTool(context.Background(), created.ID, "run-leader", "builtin", diagnostictools.ToolRequest{
		Name:  "search_diagnostic_knowledge",
		Query: "osd 12 heartbeat timeout",
	})
	if err != nil {
		t.Fatalf("diagnosisTool search_diagnostic_knowledge failed: %v", err)
	}
	var toolOut struct {
		Count int `json:"count"`
	}
	if err := json.Unmarshal(raw, &toolOut); err != nil || toolOut.Count == 0 {
		t.Fatalf("expected non-zero search_diagnostic_knowledge results, got %s (err=%v)", raw, err)
	}
}
