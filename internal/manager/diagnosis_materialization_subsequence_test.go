package manager

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestMatchesEvidenceExcerptSubsequence(t *testing.T) {
	serverContent := `Nov  4 10:37:30 bdpa1 kernel: [1002171.917806]  connection4:0: ping timeout of 5 secs expired, recv timeout 5, last rx 4395155609, last ping 4395156112, now 4395156616
Nov  4 10:37:30 bdpa1 kernel: [1002171.917812]  connection4:0: detected conn error (1022)
Nov  4 10:37:30 bdpa1 kernel: [1002171.917820]  connection3:0: ping timeout of 5 secs expired, recv timeout 5, last rx 4395155609, last ping 4395156112, now 4395156616
Nov  4 10:37:30 bdpa1 kernel: [1002171.917826]  connection3:0: detected conn error (1022)
Nov  4 10:37:30 bdpa1 kernel: [1002171.917830]  connection2:0: ping timeout of 5 secs expired
Nov  4 10:37:30 bdpa1 kernel: [1002171.917835]  connection1:0: ping timeout of 5 secs expired
Nov  4 10:37:31 bdpa1 iscsid[5579]: Kernel reported iSCSI connection 3:0 error (1022 - ISCSI_ERR_NOP_TIMEDOUT: A NOP has timed out) state (3)`

	// 1. Non-contiguous multi-line excerpt (the exact issue reported by user)
	clientExcerpt := `Nov  4 10:37:30 bdpa1 kernel: [1002171.917806]  connection4:0: ping timeout of 5 secs expired, recv timeout 5, last rx 4395155609, last ping 4395156112, now 4395156616
Nov  4 10:37:30 bdpa1 kernel: [1002171.917826]  connection3:0: detected conn error (1022)
Nov  4 10:37:31 bdpa1 iscsid[5579]: Kernel reported iSCSI connection 3:0 error (1022 - ISCSI_ERR_NOP_TIMEDOUT: A NOP has timed out) state (3)`

	if !matchesEvidenceExcerpt(serverContent, clientExcerpt) {
		t.Fatal("expected non-contiguous multi-line excerpt to match serverContent in subsequence order")
	}

	// 2. Syslog double-space vs single-space tolerance ("Nov  4" vs "Nov 4")
	singleSpacedExcerpt := `Nov 4 10:37:30 bdpa1 kernel: [1002171.917806] connection4:0: ping timeout of 5 secs expired, recv timeout 5, last rx 4395155609, last ping 4395156112, now 4395156616
Nov 4 10:37:31 bdpa1 iscsid[5579]: Kernel reported iSCSI connection 3:0 error (1022 - ISCSI_ERR_NOP_TIMEDOUT: A NOP has timed out) state (3)`
	if !matchesEvidenceExcerpt(serverContent, singleSpacedExcerpt) {
		t.Fatal("expected whitespace-normalized excerpt to match")
	}

	// 3. Excerpt with ellipsis lines ("...")
	ellipsisExcerpt := `Nov  4 10:37:30 bdpa1 kernel: [1002171.917806]  connection4:0: ping timeout of 5 secs expired, recv timeout 5, last rx 4395155609, last ping 4395156112, now 4395156616
...
Nov  4 10:37:31 bdpa1 iscsid[5579]: Kernel reported iSCSI connection 3:0 error (1022 - ISCSI_ERR_NOP_TIMEDOUT: A NOP has timed out) state (3)`
	if !matchesEvidenceExcerpt(serverContent, ellipsisExcerpt) {
		t.Fatal("expected excerpt with ellipsis lines to match")
	}

	// 4. Excerpt with line-number prefixes
	numberedExcerpt := `1194035: Nov  4 10:37:30 bdpa1 kernel: [1002171.917806]  connection4:0: ping timeout of 5 secs expired, recv timeout 5, last rx 4395155609, last ping 4395156112, now 4395156616
1194038: Nov  4 10:37:30 bdpa1 kernel: [1002171.917826]  connection3:0: detected conn error (1022)`
	if !matchesEvidenceExcerpt(serverContent, numberedExcerpt) {
		t.Fatal("expected numbered excerpt to match")
	}

	// 5. Hallucinated / out-of-order line must be rejected
	hallucinatedExcerpt := `Nov  4 10:37:30 bdpa1 kernel: [1002171.917806]  connection4:0: ping timeout of 5 secs expired, recv timeout 5, last rx 4395155609, last ping 4395156112, now 4395156616
Nov  4 10:37:30 bdpa1 kernel: THIS IS A FAKE HALLUCINATED ERROR LINE NOT IN SERVER CONTENT
Nov  4 10:37:31 bdpa1 iscsid[5579]: Kernel reported iSCSI connection 3:0 error (1022 - ISCSI_ERR_NOP_TIMEDOUT: A NOP has timed out) state (3)`
	if matchesEvidenceExcerpt(serverContent, hallucinatedExcerpt) {
		t.Fatal("hallucinated excerpt line must be strictly rejected")
	}

	// 6. Reverse chronological order must be rejected
	reverseExcerpt := `Nov  4 10:37:31 bdpa1 iscsid[5579]: Kernel reported iSCSI connection 3:0 error (1022 - ISCSI_ERR_NOP_TIMEDOUT: A NOP has timed out) state (3)
Nov  4 10:37:30 bdpa1 kernel: [1002171.917806]  connection4:0: ping timeout of 5 secs expired, recv timeout 5, last rx 4395155609, last ping 4395156112, now 4395156616`
	if matchesEvidenceExcerpt(serverContent, reverseExcerpt) {
		t.Fatal("reverse order excerpt must be rejected")
	}
}

func TestLocalEvidenceSubsequenceAndLineWindowMappingAPI(t *testing.T) {
	s, _ := diagnosisServer(t)

	// 1. Provision runtime
	created := seedLegacyRuntime(t, s, "Subsequence Test Runtime")
	w := diagnosisRequest(s, "PUT", "runtimes/"+created.Runtime.ID, "admin-token", map[string]bool{"approved": true})
	if w.Code != 200 {
		t.Fatalf("approve runtime: %d %s", w.Code, w.Body)
	}

	regPayload := map[string]interface{}{
		"platform":       "linux/amd64",
		"client_version": "v1.0.0",
		"agents": []model.DiagnosisCapability{
			{ID: "cmd-exec", Name: "Host Native", Kind: "command", Available: true},
		},
		"host_capability": &model.HostExecutionCapability{
			ProtocolVersions: []string{"host_native/v1"},
			HostNative:       true,
			OS:               "linux",
			Arch:             "amd64",
			CanCleanup:       true,
			MaxConcurrency:   2,
		},
	}
	w = diagnosisRequest(s, "POST", "client/register", created.Token, regPayload)
	if w.Code != 200 {
		t.Fatalf("register: %d %s", w.Code, w.Body)
	}

	// 2. Prepare synthetic archive with a multi-line message log
	arcDir := t.TempDir()
	logPath := filepath.Join(arcDir, "messages.log")
	var logLines []string
	for i := 1; i <= 200; i++ {
		switch i {
		case 120:
			logLines = append(logLines, fmt.Sprintf("Nov  4 10:37:30 bdpa1 kernel: [%06d.100] connection4:0: ping timeout of 5 secs expired", i))
		case 123:
			logLines = append(logLines, fmt.Sprintf("Nov  4 10:37:30 bdpa1 kernel: [%06d.101] connection3:0: detected conn error (1022)", i))
		case 135:
			logLines = append(logLines, "Nov  4 10:37:31 bdpa1 iscsid[5579]: Kernel reported iSCSI connection 3:0 error (1022 - ISCSI_ERR_NOP_TIMEDOUT)")
		default:
			logLines = append(logLines, fmt.Sprintf("Nov  4 10:37:%02d bdpa1 normal-daemon[%d]: heartbeat tick normal at line %d", (i/60)%60, i, i))
		}
	}
	if err := os.WriteFile(logPath, []byte(strings.Join(logLines, "\n")+"\n"), 0644); err != nil {
		t.Fatal(err)
	}

	arc := &model.LogArchive{
		ID:          "arc-subseq-1",
		Filename:    "messages.tar.gz",
		ExtractPath: arcDir,
		Status:      "ready",
		Username:    "admin",
	}
	_ = s.store.SaveArchive(arc)

	diagCfg := model.DiagnosisConfig{
		Agents: []model.DiagnosisAgent{
			{
				ID:           "subseq-agent",
				Name:         "Host Native",
				Executor:     "remote",
				ExecutorID:   "cmd-exec",
				RuntimeIDs:   []string{created.Runtime.ID},
				Instructions: "inspect iscsi logs",
			},
		},
		Bindings: []model.DiagnosisBinding{
			{
				Component: "General",
				AgentID:   "subseq-agent",
				FileAccess: &model.ComponentFileAccess{
					Mode:    "custom",
					Include: []string{"**"},
				},
			},
		},
		SREAgentID: "subseq-agent",
	}
	_ = s.store.SaveDiagnosisConfig(diagCfg)

	// 3. Create Diagnosis Task
	wTask := diagnosisRequest(s, "POST", "jobs", "admin-token", map[string]interface{}{
		"archive_id": arc.ID,
		"symptom":    "iscsi timeout issue",
	})
	if wTask.Code != 201 {
		t.Fatalf("create job: %d %s", wTask.Code, wTask.Body)
	}
	var jobCreated struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(wTask.Body.Bytes(), &jobCreated)
	jobID := jobCreated.ID

	// Claim task
	wClaim := diagnosisRequest(s, "POST", "client/claim", created.Token, struct{}{})
	if wClaim.Code != 200 {
		t.Fatalf("claim: %d %s", wClaim.Code, wClaim.Body)
	}
	var task struct {
		JobID string             `json:"job_id"`
		Run   model.DiagnosisRun `json:"run"`
	}
	_ = json.Unmarshal(wClaim.Body.Bytes(), &task)

	// 4. Create line_window materialization for lines 100..150
	wMat := diagnosisRequest(s, "POST", "client/materializations", created.Token, map[string]interface{}{
		"job_id":          jobID,
		"run_id":          task.Run.ID,
		"file_id":         "messages.log",
		"selection":       model.MaterializationSelection{Kind: "line_window", StartLine: 100, EndLine: 150},
		"idempotency_key": "subseq-mat-1",
	})
	if wMat.Code != 200 {
		t.Fatalf("materialize line_window: %d %s", wMat.Code, wMat.Body)
	}
	var manifest model.MaterializationManifest
	_ = json.Unmarshal(wMat.Body.Bytes(), &manifest)

	// 5. Test Tier 1A: caller passes physical line numbers (120..135) to line_window materialization
	// with non-contiguous 3-line excerpt!
	excerpt3Lines := "Nov  4 10:37:30 bdpa1 kernel: [000120.100] connection4:0: ping timeout of 5 secs expired\n" +
		"Nov  4 10:37:30 bdpa1 kernel: [000123.101] connection3:0: detected conn error (1022)\n" +
		"Nov  4 10:37:31 bdpa1 iscsid[5579]: Kernel reported iSCSI connection 3:0 error (1022 - ISCSI_ERR_NOP_TIMEDOUT)"

	wEv := diagnosisRequest(s, "POST", "client/evidence/register-local", created.Token, model.LocalEvidenceRegisterRequest{
		JobID:             jobID,
		RunID:             task.Run.ID,
		MaterializationID: manifest.MaterializationID,
		LocalStartLine:    120, // physical line number inside [100..150]
		LocalEndLine:      135,
		Excerpt:           excerpt3Lines,
		Statement:         "Observed iSCSI timeout on multiple connections",
	})
	if wEv.Code != 200 {
		t.Fatalf("expected 200 for physical line input with subsequence excerpt, got %d %s", wEv.Code, wEv.Body)
	}

	var evResp struct {
		EvidenceID string                  `json:"evidence_id"`
		Verified   bool                    `json:"verified"`
		Evidence   model.DiagnosisEvidence `json:"evidence"`
	}
	_ = json.Unmarshal(wEv.Body.Bytes(), &evResp)
	if !evResp.Verified || evResp.Evidence.LineStart != 120 || evResp.Evidence.LineEnd != 135 {
		t.Fatalf("evidence metadata mismatch: start=%d end=%d verified=%v", evResp.Evidence.LineStart, evResp.Evidence.LineEnd, evResp.Verified)
	}

	// 6. Test Tier 2 physical interpretation directly with non-contiguous excerpt
	wEvPhys := diagnosisRequest(s, "POST", "client/evidence/register-local", created.Token, model.LocalEvidenceRegisterRequest{
		JobID:             jobID,
		RunID:             task.Run.ID,
		MaterializationID: manifest.MaterializationID,
		LocalStartLine:    120,
		LocalEndLine:      135,
		Excerpt:           "Nov 4 10:37:30 bdpa1 kernel: [000120.100] connection4:0: ping timeout of 5 secs expired\nNov 4 10:37:31 bdpa1 iscsid[5579]: Kernel reported iSCSI connection 3:0 error (1022 - ISCSI_ERR_NOP_TIMEDOUT)", // single spaced
		Statement:         "Observed iSCSI timeout (single spaced)",
	})
	if wEvPhys.Code != 200 {
		t.Fatalf("expected 200 for physical read with single-spaced excerpt, got %d %s", wEvPhys.Code, wEvPhys.Body)
	}

	// 7. Test Mismatched / Hallucinated excerpt gives exact "evidence_unverifiable" (not "line range exceeds")
	wEvMismatch := diagnosisRequest(s, "POST", "client/evidence/register-local", created.Token, model.LocalEvidenceRegisterRequest{
		JobID:             jobID,
		RunID:             task.Run.ID,
		MaterializationID: manifest.MaterializationID,
		LocalStartLine:    120,
		LocalEndLine:      135,
		Excerpt:           "Nov  4 10:37:30 bdpa1 kernel: FABRICATED ERROR MSG",
	})
	if wEvMismatch.Code != 400 || !strings.Contains(wEvMismatch.Body.String(), "evidence_unverifiable") {
		t.Fatalf("expected 400 evidence_unverifiable, got %d %s", wEvMismatch.Code, wEvMismatch.Body)
	}
}
