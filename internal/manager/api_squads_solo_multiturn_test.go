package manager

import (
	"encoding/json"
	"testing"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

func TestSoloMultiTurnAPIAndSessionTerminalPolicy(t *testing.T) {
	s, _ := squadServer(t)

	// 1. Create solo job -> Turn 1
	w := diagnosisRequest(s, "POST", "squad-tasks", "admin-token", map[string]any{
		"kind":            "solo",
		"title":           "Multi-turn solo test",
		"description":     "Analyze slow write latency",
		"direct_agent_id": "worker",
	})
	var created model.DiagnosisJob
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &created) != nil {
		t.Fatalf("create solo task failed: %d %s", w.Code, w.Body)
	}
	if len(created.SoloTurns) != 1 || created.SoloTurns[0].Turn != 1 {
		t.Fatalf("expected 1 initial solo turn, got %+v", created.SoloTurns)
	}

	// 2. Submitting Turn 2 while Turn 1 is still queued/running must return conflict (409)
	w = diagnosisRequest(s, "POST", "squad-tasks/"+created.ID+"/solo-turn", "admin-token", map[string]any{
		"message": "premature follow-up",
	})
	if w.Code != 409 {
		t.Fatalf("expected 409 conflict while turn 1 active, got %d %s", w.Code, w.Body)
	}

	// 3. Claim and complete Turn 1 -> terminal MUST be false so client keeps session & archive cache alive!
	w = diagnosisRequest(s, "POST", "client/claim", "squad-runtime-token", struct{}{})
	var task1 diagnosis.Task
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &task1) != nil {
		t.Fatalf("claim turn 1 failed: %d %s", w.Code, w.Body)
	}
	w = diagnosisRequest(s, "POST", "client/complete", "squad-runtime-token", map[string]any{
		"job_id":   created.ID,
		"run_id":   task1.Run.ID,
		"revision": task1.Issue.MemoryRevision,
		"result": model.DiagnosisFinding{
			Summary:        "Turn 1 complete",
			Report:         "Observed NVMe write tail latency spike.",
			Verdict:        "supported",
			WorkflowAction: "complete",
		},
	})
	var completeResp struct {
		Ok       bool `json:"ok"`
		Terminal bool `json:"terminal"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &completeResp) != nil {
		t.Fatalf("complete turn 1 failed: %d %s", w.Code, w.Body)
	}
	if !completeResp.Ok || completeResp.Terminal {
		t.Fatalf("expected open solo job to return terminal=false after turn completion, got %+v", completeResp)
	}

	// session-status for Turn 1 issue also remains terminal=false within TTL & same generation
	w = diagnosisRequest(s, "POST", "client/session-status", "squad-runtime-token", map[string]any{
		"job_id":   created.ID,
		"issue_id": task1.Issue.ID,
	})
	var sessStatus struct {
		Terminal bool `json:"terminal"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &sessStatus) != nil || sessStatus.Terminal {
		t.Fatalf("expected open solo session-status terminal=false, code=%d body=%s", w.Code, w.Body)
	}

	// 4. Send Turn 2 -> claim -> verify SoloHistory carried -> cancel Turn 2 -> Turn 1 stays delivered
	w = diagnosisRequest(s, "POST", "squad-tasks/"+created.ID+"/solo-turn", "admin-token", map[string]any{
		"message": "Check smartctl thresholds",
	})
	var turn2Resp struct {
		Ok   bool               `json:"ok"`
		Turn model.SoloTurn     `json:"turn"`
		Job  model.DiagnosisJob `json:"job"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &turn2Resp) != nil || !turn2Resp.Ok {
		t.Fatalf("solo-turn 2 failed: %d %s", w.Code, w.Body)
	}
	if turn2Resp.Turn.Turn != 2 || len(turn2Resp.Job.SoloTurns) != 2 {
		t.Fatalf("expected turn 2 recorded, got %+v", turn2Resp)
	}

	w = diagnosisRequest(s, "POST", "client/claim", "squad-runtime-token", struct{}{})
	var task2 diagnosis.Task
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &task2) != nil {
		t.Fatalf("claim turn 2 failed: %d %s", w.Code, w.Body)
	}
	if task2.SoloTurn != 2 || len(task2.SoloHistory) != 1 || !stringsContains(task2.SoloHistory[0].Report, "NVMe write tail") {
		t.Fatalf("expected turn 2 task to carry turn 1 SoloHistory, got turn=%d hist=%+v", task2.SoloTurn, task2.SoloHistory)
	}

	w = diagnosisRequest(s, "POST", "squad-tasks/"+created.ID+"/solo-cancel-turn", "admin-token", struct{}{})
	var cancelResp struct {
		Ok  bool               `json:"ok"`
		Job model.DiagnosisJob `json:"job"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &cancelResp) != nil || !cancelResp.Ok {
		t.Fatalf("solo-cancel-turn failed: %d %s", w.Code, w.Body)
	}
	if cancelResp.Job.Issues[0].Status != "done" || cancelResp.Job.SoloTurns[1].Status != "cancelled" {
		t.Fatalf("expected cancelled turn 2 with root still done, got root=%q turn2=%q", cancelResp.Job.Issues[0].Status, cancelResp.Job.SoloTurns[1].Status)
	}

	// 5. Turn 3 with reset_session=true bumps generation and marks older issue generation terminal=true
	w = diagnosisRequest(s, "POST", "squad-tasks/"+created.ID+"/solo-turn", "admin-token", map[string]any{
		"message":       "Fresh session analysis",
		"reset_session": true,
	})
	if w.Code != 200 {
		t.Fatalf("solo-turn reset_session failed: %d %s", w.Code, w.Body)
	}
	w = diagnosisRequest(s, "POST", "client/session-status", "squad-runtime-token", map[string]any{
		"job_id":   created.ID,
		"issue_id": task1.Issue.ID,
	})
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &sessStatus) != nil || !sessStatus.Terminal {
		t.Fatalf("expected previous generation issue session-status terminal=true after reset, code=%d body=%s", w.Code, w.Body)
	}

	// List API includes solo_turn_count
	w = diagnosisRequest(s, "GET", "squad-tasks", "admin-token", nil)
	var listItems []map[string]any
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &listItems) != nil || len(listItems) != 1 {
		t.Fatalf("list squad-tasks failed: %d %s", w.Code, w.Body)
	}
	if cnt, _ := listItems[0]["solo_turn_count"].(float64); int(cnt) != 3 {
		t.Fatalf("expected solo_turn_count=3, got %v", listItems[0]["solo_turn_count"])
	}

	// Verify 24h TTL helper transitions completed solo job to terminal=true
	stored, _ := s.store.GetDiagnosis(created.ID)
	stored.Issues[0].Status = "done"
	if !soloSessionTerminal(stored, &task2.Issue, stored.UpdatedAt.Add(25*time.Hour)) {
		t.Fatal("expected solo session older than 24h to be terminal for reaping")
	}
}

func stringsContains(s, sub string) bool {
	return len(s) >= len(sub) && (s == sub || indexString(s, sub) >= 0)
}

func indexString(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
