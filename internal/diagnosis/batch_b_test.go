package diagnosis

import (
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func TestBatchB_BlackboardEventEvidenceRequirement(t *testing.T) {
	j := fixture(t)
	now := time.Now()

	// 1. Factual event without evidence must be rejected
	noEvEvent := model.BlackboardEvent{
		Source:  "storage",
		Summary: "Unbacked assertion: drive broke",
	}
	if _, err := PostBlackboardEvent(j, noEvEvent, now); err == nil {
		t.Fatalf("expected error posting factual event with no evidence")
	}

	// 2. Add registered evidence
	ev := model.DiagnosisEvidence{
		ID:        "ev-b1",
		IssueID:   j.Issues[0].ID,
		File:      "storage.log",
		LineStart: 1,
		LineEnd:   10,
		Content:   "I/O timeout on sdb",
		SHA256:    "dummy",
		CreatedAt: now,
	}
	j.Evidence = append(j.Evidence, ev)

	// 3. Factual event with unknown event time: event_time must remain empty, recorded_at set to platform time
	validEvent := model.BlackboardEvent{
		Source:      "storage",
		Summary:     "I/O timeout confirmed",
		EvidenceIDs: []string{"ev-b1"},
	}
	id, err := PostBlackboardEvent(j, validEvent, now)
	if err != nil {
		t.Fatalf("failed to post valid blackboard event: %v", err)
	}
	saved := j.Blackboard.Events[len(j.Blackboard.Events)-1]
	if saved.ID != id {
		t.Fatalf("expected event ID %s, got %s", id, saved.ID)
	}
	if saved.EventTime != "" {
		t.Fatalf("expected unknown event_time to remain empty, got %q", saved.EventTime)
	}
	if saved.RecordedAt.IsZero() {
		t.Fatalf("expected recorded_at to be set to platform time")
	}

	// 4. Event with specified event time
	timedEvent := model.BlackboardEvent{
		EventTime:   "2026-10-22 10:00:00",
		Source:      "storage",
		Summary:     "Specific time timeout",
		EvidenceIDs: []string{"ev-b1"},
	}
	idTimed, err := PostBlackboardEvent(j, timedEvent, now)
	if err != nil {
		t.Fatalf("failed to post timed event: %v", err)
	}
	savedTimed := j.Blackboard.Events[len(j.Blackboard.Events)-1]
	if savedTimed.ID != idTimed || savedTimed.EventTime != "2026-10-22 10:00:00" {
		t.Fatalf("expected event_time 2026-10-22 10:00:00, got %q", savedTimed.EventTime)
	}
}

func TestBatchB_HypothesisVersioningAndConflict(t *testing.T) {
	j := fixture(t)
	now := time.Now()

	ev1 := model.DiagnosisEvidence{
		ID:        "ev-hyp-1",
		IssueID:   j.Issues[0].ID,
		File:      "storage.log",
		LineStart: 5,
		LineEnd:   15,
		Content:   "kernel: sd 0:0:0:0: [sda] tag#0 FAILED Result: hostbyte=DID_OK driverbyte=DRIVER_SENSE",
		SHA256:    "sha1",
		CreatedAt: now,
	}
	evCounter := model.DiagnosisEvidence{
		ID:        "ev-hyp-counter",
		IssueID:   j.Issues[0].ID,
		File:      "network.log",
		LineStart: 100,
		LineEnd:   110,
		Content:   "network link down eth0",
		SHA256:    "sha2",
		CreatedAt: now,
	}
	j.Evidence = append(j.Evidence, ev1, evCounter)

	// 1. Confidence must be between 0.0 and 1.0
	badConf := model.BlackboardHypothesis{
		Statement:   "Disk timeout",
		Component:   "storage",
		Status:      "proposed",
		Confidence:  1.5,
		EvidenceIDs: []string{"ev-hyp-1"},
	}
	if _, err := PostBlackboardHypothesis(j, badConf, now); err == nil {
		t.Fatalf("expected error for confidence > 1.0")
	}

	// 2. Verified status with counter evidence must provide unexcluded alternative analysis
	badVerified := model.BlackboardHypothesis{
		Statement:          "Disk failure",
		Component:          "storage",
		Status:             "verified",
		Confidence:         0.9,
		EvidenceIDs:        []string{"ev-hyp-1"},
		CounterEvidenceIDs: []string{"ev-hyp-counter"},
	}
	if _, err := PostBlackboardHypothesis(j, badVerified, now); err == nil {
		t.Fatalf("expected error for verified hypothesis with counter-evidence but no unexcluded alternative analysis")
	}

	// 3. Post valid initial hypothesis
	hyp := model.BlackboardHypothesis{
		Statement:   "Slow disk queue bottleneck",
		Component:   "storage",
		Status:      "proposed",
		Confidence:  0.6,
		EvidenceIDs: []string{"ev-hyp-1"},
		ProposedBy:  "storage-expert",
	}
	id, err := PostBlackboardHypothesis(j, hyp, now)
	if err != nil {
		t.Fatalf("failed to post hypothesis: %v", err)
	}
	saved := &j.Blackboard.Hypotheses[len(j.Blackboard.Hypotheses)-1]
	if saved.Version != 1 {
		t.Fatalf("expected initial version 1, got %d", saved.Version)
	}

	// 4. Optimistic locking: update with mismatched expected version must fail
	updateBadVer := model.BlackboardHypothesis{
		ID:         id,
		Version:    99, // wrong expected version
		Statement:  "Updated statement",
		Component:  "storage",
		Status:     "proposed",
		Confidence: 0.7,
	}
	if _, err := PostBlackboardHypothesis(j, updateBadVer, now); err == nil || !strings.Contains(err.Error(), "version conflict") {
		t.Fatalf("expected version conflict error, got: %v", err)
	}

	// 5. Update with matching expected version succeeds and preserves history
	updateGood := model.BlackboardHypothesis{
		ID:                    id,
		Version:               1,
		Statement:             "Confirmed slow disk queue overflow with counter-analysis",
		Component:             "storage",
		Status:                "verified",
		Confidence:            0.95,
		EvidenceIDs:           []string{"ev-hyp-1"},
		CounterEvidenceIDs:    []string{"ev-hyp-counter"},
		UnexcludedAlternative: "Network link drop was transient and did not impact the local disk write queue timeout",
		VerifiedBy:            "storage-lead",
		ProposedBy:            "storage-expert",
	}
	idUpdated, err := PostBlackboardHypothesis(j, updateGood, now)
	if err != nil {
		t.Fatalf("failed to update hypothesis with matching version: %v", err)
	}
	if idUpdated != id {
		t.Fatalf("expected updated ID %s, got %s", id, idUpdated)
	}
	updated := &j.Blackboard.Hypotheses[len(j.Blackboard.Hypotheses)-1]
	if updated.Version != 2 {
		t.Fatalf("expected version 2 after update, got %d", updated.Version)
	}
	if len(updated.History) != 1 {
		t.Fatalf("expected 1 historical record, got %d", len(updated.History))
	}
	if updated.History[0].Version != 1 || updated.History[0].Statement != "Slow disk queue bottleneck" {
		t.Fatalf("historical record statement mismatch: %+v", updated.History[0])
	}
	if updated.VerifiedBy != "storage-lead" {
		t.Fatalf("expected verified_by storage-lead, got %s", updated.VerifiedBy)
	}
}

func TestBatchB_ReadBlackboardPagedAndFiltered(t *testing.T) {
	j := fixture(t)

	// Seed evidence
	evAllowed := model.DiagnosisEvidence{ID: "ev-allowed", IssueID: j.Issues[0].ID, File: "storage.log", Content: "disk full", SHA256: "s1"}
	evDeny := model.DiagnosisEvidence{ID: "ev-deny", IssueID: j.Issues[0].ID, File: "secret.key", Content: "private-key", SHA256: "s2"}
	j.Evidence = append(j.Evidence, evAllowed, evDeny)

	// Seed blackboard events
	j.Blackboard.Events = []model.BlackboardEvent{
		{ID: "bbev-1", EventTime: "2026-10-22 10:00", Source: "storage", Summary: "Event 1", EvidenceIDs: []string{"ev-allowed"}},
		{ID: "bbev-2", EventTime: "2026-10-22 10:05", Source: "network", Summary: "Event 2", EvidenceIDs: []string{"ev-deny"}}, // foreign out-of-scope evidence
		{ID: "bbev-3", EventTime: "2026-10-22 10:10", Source: "storage", Summary: "Event 3", EvidenceIDs: []string{"ev-allowed"}},
	}

	// Seed hypotheses
	j.Blackboard.Hypotheses = []model.BlackboardHypothesis{
		{ID: "hyp-1", Version: 1, Component: "storage", Status: "proposed", Statement: "H1", EvidenceIDs: []string{"ev-allowed"}},
		{ID: "hyp-2", Version: 2, Component: "network", Status: "verified", Statement: "H2", EvidenceIDs: []string{"ev-deny"}},
		{ID: "hyp-3", Version: 3, Component: "storage", Status: "verified", Statement: "H3", EvidenceIDs: []string{"ev-allowed"}},
	}

	issue := &j.Issues[1] // storage component issue, only authorized for storage.log (base security denies secret.key)

	// Read with pagination limit 2
	page := ReadBlackboardPaged(j, issue, ToolRequest{Limit: 2})
	if page.TotalEvents != 2 { // bbev-2 is foreign and only has out-of-scope evidence, so it's omitted
		t.Fatalf("expected 2 visible events, got total %d", page.TotalEvents)
	}
	if len(page.Events) != 2 {
		t.Fatalf("expected 2 paged events, got %d", len(page.Events))
	}

	// Read hypotheses filtered by component = "storage"
	pageStorage := ReadBlackboardPaged(j, issue, ToolRequest{Component: "storage"})
	if pageStorage.TotalHypotheses != 2 {
		t.Fatalf("expected 2 storage hypotheses, got %d", pageStorage.TotalHypotheses)
	}

	// Incremental read since_event_id = "bbev-1"
	pageIncr := ReadBlackboardPaged(j, issue, ToolRequest{SinceEventID: "bbev-1"})
	if len(pageIncr.Events) != 1 || pageIncr.Events[0].ID != "bbev-3" {
		t.Fatalf("expected only bbev-3 after bbev-1, got %+v", pageIncr.Events)
	}
}

func TestBatchB_ListSpecialists(t *testing.T) {
	j := fixture(t)
	j.Config.Agents = []model.DiagnosisAgent{
		{ID: "expert", Name: "Storage Expert", Instructions: "Deep CEPH storage analysis", Executor: "builtin"},
		{ID: "net-remote", Name: "Network Specialist", Instructions: "Kernel TCP / NIC packet drop", Executor: "remote", RuntimeIDs: []string{"rt-1"}},
	}
	j.Config.Bindings = []model.DiagnosisBinding{
		{Component: "storage", AgentID: "expert"},
		{Component: "network", AgentID: "net-remote"},
	}

	// Case 1: remote runtime offline
	runtimes := []model.DiagnosisRuntime{
		{ID: "rt-1", Approved: true, Online: false},
	}
	specialists := ListSpecialists(j, runtimes)
	if len(specialists) != 2 {
		t.Fatalf("expected 2 specialists, got %d", len(specialists))
	}

	storageSpec := specialists[0]
	if storageSpec.AgentID != "expert" || !storageSpec.Available || len(storageSpec.AssignedComponents) == 0 {
		t.Fatalf("storage specialist unexpected: %+v", storageSpec)
	}

	netSpec := specialists[1]
	if netSpec.AgentID != "net-remote" || netSpec.Available { // should be unavailable because rt-1 is offline
		t.Fatalf("expected net-remote to be unavailable, got available=true: %+v", netSpec)
	}

	// Case 2: remote runtime comes online
	runtimes[0].Online = true
	specialistsOnline := ListSpecialists(j, runtimes)
	if !specialistsOnline[1].Available {
		t.Fatalf("expected net-remote to be available when runtime is online")
	}
}

func TestBatchB_ValidateFindingTemporalAndVerificationGuard(t *testing.T) {
	j := fixture(t)
	now := time.Now()

	evCause := model.DiagnosisEvidence{
		ID:        "ev-cause",
		IssueID:   j.Issues[0].ID,
		File:      "storage/disk.log",
		Content:   "2026-10-22 10:15:00 disk controller timeout",
		SHA256:    "c1",
		CreatedAt: now,
	}
	evEffect := model.DiagnosisEvidence{
		ID:        "ev-effect",
		IssueID:   j.Issues[0].ID,
		File:      "network/net.log",
		Content:   "2026-10-22 10:10:00 client connection reset", // 5 minutes BEFORE the cause!
		SHA256:    "e1",
		CreatedAt: now,
	}
	j.Evidence = append(j.Evidence, evCause, evEffect)

	sreIssue := &model.DiagnosisIssue{
		ID:   "issue-sre",
		Kind: "synthesis",
	}

	// 1. Temporal violation: cause occurred at 10:15, effect at 10:10
	badFinding := model.DiagnosisFinding{
		Summary: "Root cause found",
		Verdict: "supported",
		Memory:  "analysis memo",
		CausalLinks: []model.DiagnosisCausalLink{
			{
				From:        "storage",
				To:          "network",
				Explanation: "Disk timeout supposedly caused earlier network reset",
				EvidenceIDs: []string{"ev-cause", "ev-effect"},
			},
		},
		Observations: []model.DiagnosisClaim{
			{Statement: "Disk timeout occurred", EvidenceIDs: []string{"ev-cause"}},
		},
	}
	j.Issues = append(j.Issues, model.DiagnosisIssue{Kind: "component", Component: "storage"}, model.DiagnosisIssue{Kind: "component", Component: "network"})

	err := ValidateFinding(j, sreIssue, badFinding)
	if err == nil || !strings.Contains(err.Error(), "temporal constraint violated") {
		t.Fatalf("expected causal temporal constraint error, got: %v", err)
	}

	// 2. Verification in progress guard: synthesis cannot declare supported while verifications pending
	pendingVer := model.DiagnosisIssue{
		ID:     "ver-1",
		Kind:   "verification",
		Status: "in_progress",
	}
	j.Issues = append(j.Issues, pendingVer)

	validTemporalFinding := model.DiagnosisFinding{
		Summary: "Root cause found",
		Verdict: "supported",
		Memory:  "analysis memo",
		Observations: []model.DiagnosisClaim{
			{Statement: "Disk timeout occurred", EvidenceIDs: []string{"ev-cause"}},
		},
	}
	errVer := ValidateFinding(j, sreIssue, validTemporalFinding)
	if errVer == nil || !strings.Contains(errVer.Error(), "verification tasks are still pending") {
		t.Fatalf("expected verification in progress guard error, got: %v", errVer)
	}

	// Once verification finishes, finding can be accepted
	j.Issues[len(j.Issues)-1].Status = "done"
	if errAccepted := ValidateFinding(j, sreIssue, validTemporalFinding); errAccepted != nil {
		t.Fatalf("expected finding to be valid once verifications complete, got: %v", errAccepted)
	}
}
