package manager

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestStandaloneFullFileScanDoesNotRequireModel(t *testing.T) {
	s, _ := diagnosisServer(t)
	w := diagnosisRequest(s, "POST", "file-analyses", "admin-token", map[string]string{"archive_id": "archive", "file": "storage.log"})
	var created struct {
		ID string `json:"job_id"`
	}
	if e := json.Unmarshal(w.Body.Bytes(), &created); w.Code != 201 || e != nil || created.ID == "" {
		t.Fatalf("start: %d %s %v", w.Code, w.Body, e)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		j, e := s.store.GetDiagnosis(created.ID)
		if e != nil {
			t.Fatal(e)
		}
		if j.Issues[0].Status != "in_progress" {
			if j.Issues[0].Status != "done" || len(j.LogAnalyses) != 1 || !j.LogAnalyses[0].Result.MatchCountExact {
				t.Fatalf("bad standalone scan: %+v", j)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("standalone analysis did not finish")
}
func TestStandaloneScanRejectsMissingArchive(t *testing.T) {
	s, _ := diagnosisServer(t)
	w := diagnosisRequest(s, "POST", "file-analyses", "admin-token", map[string]string{"archive_id": "missing", "file": "storage.log"})
	if w.Code != 400 || !strings.Contains(w.Body.String(), "not ready") {
		t.Fatal(w.Code, w.Body)
	}
}

func TestStandaloneScanRequiresAuthentication(t *testing.T) {
	s, _ := diagnosisServer(t)
	w := diagnosisRequest(s, "POST", "file-analyses", "", map[string]string{"archive_id": "archive", "file": "storage.log"})
	if w.Code != 401 {
		t.Fatal(w.Code, w.Body)
	}
}
