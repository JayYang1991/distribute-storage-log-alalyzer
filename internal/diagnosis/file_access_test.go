package diagnosis

import (
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func TestValidateFilePattern(t *testing.T) {
	valid := []string{
		"**/ceph/osd.*.log",
		"**/ceph/osd.*.log.*",
		"**/messages",
		"**/ceph.conf",
		"**/old/**",
		"var/log/**/*.log",
		"var/log/*.log",
		"messages",
		"**",
		"a/b/c.log",
		"node-1/daemon_?.log",
	}
	for _, p := range valid {
		if err := ValidateFilePattern(p); err != nil {
			t.Errorf("expected pattern %q to be valid, got: %v", p, err)
		}
	}

	invalid := []struct {
		pattern string
		reason  string
	}{
		{"", "empty pattern"},
		{"   ", "whitespace only"},
		{" **/messages", "leading space"},
		{"**/messages ", "trailing space"},
		{"/var/log/messages", "leading slash"},
		{"var/log/", "trailing slash"},
		{"var\\log\\messages", "backslash"},
		{"c:/var/log", "colon"},
		{"var//log", "empty segment"},
		{"var/../log", "relative traversal"},
		{"var/./log", "dot traversal"},
		{"var/log/***", "three stars"},
		{"var/log/a**b", "double star in text"},
		{"var/log/**/**", "consecutive double stars"},
		{"var/**/log/**/sub/**/deep/**", "more than 3 double stars"},
		{"var/log/??????", "more than 5 question marks"},
		{strings.Repeat("a", 257), "exceeds length"},
		{"var/log/[0-9].log", "illegal character"},
		{"var/log/{a,b}.log", "illegal character"},
	}
	for _, tc := range invalid {
		if err := ValidateFilePattern(tc.pattern); err == nil {
			t.Errorf("expected pattern %q to be invalid (%s), got nil", tc.pattern, tc.reason)
		}
	}
}

func TestMatchComponentFileAccess_CustomRules(t *testing.T) {
	access := &model.ComponentFileAccess{
		Mode: "custom",
		Include: []string{
			"**/ceph/osd.*.log",
			"**/ceph/osd.*.log.*",
			"**/messages",
			"**/ceph.conf",
		},
		Exclude: []string{
			"**/old/**",
			"**/backup/**",
		},
	}

	// 1. Component name ("存储 OSD") completely different from log paths, matches correctly
	ok, reason := MatchComponentFileAccess("存储 OSD", access, "var/log/ceph/osd.1.log")
	if !ok || !strings.HasPrefix(reason, "matched_include") {
		t.Fatalf("expected allowed, got ok=%v, reason=%s", ok, reason)
	}

	// 2. Multi-rule union
	ok, _ = MatchComponentFileAccess("存储 OSD", access, "etc/ceph/ceph.conf")
	if !ok {
		t.Fatalf("expected ceph.conf allowed by union")
	}
	ok, _ = MatchComponentFileAccess("存储 OSD", access, "var/log/messages")
	if !ok {
		t.Fatalf("expected messages allowed by union")
	}

	// 3. Exclude priority over include
	ok, reason = MatchComponentFileAccess("存储 OSD", access, "var/log/ceph/old/ceph/osd.1.log")
	if ok || !strings.HasPrefix(reason, "matched_exclude") {
		t.Fatalf("expected excluded by old/**, got ok=%v, reason=%s", ok, reason)
	}
	ok, reason = MatchComponentFileAccess("存储 OSD", access, "var/log/backup/ceph/osd.1.log")
	if ok || !strings.HasPrefix(reason, "matched_exclude") {
		t.Fatalf("expected excluded by backup/**, got ok=%v, reason=%s", ok, reason)
	}

	// 4. Case sensitivity
	ok, _ = MatchComponentFileAccess("存储 OSD", access, "var/log/ceph/OSD.1.log")
	if ok {
		t.Fatalf("expected case-sensitive mismatch for OSD.1.log")
	}

	// 5. Unmatched file
	ok, reason = MatchComponentFileAccess("存储 OSD", access, "var/log/mysql.log")
	if ok || reason != "no_include_match" {
		t.Fatalf("expected no_include_match, got ok=%v, reason=%s", ok, reason)
	}

	// 6. Custom with empty include denies all
	emptyInclude := &model.ComponentFileAccess{Mode: "custom", Include: []string{}}
	ok, reason = MatchComponentFileAccess("存储 OSD", emptyInclude, "var/log/ceph/osd.1.log")
	if ok || reason != "custom_empty_include" {
		t.Fatalf("expected custom_empty_include, got ok=%v, reason=%s", ok, reason)
	}
}

func TestMatchComponentFileAccess_BaseSecurityOverridesRules(t *testing.T) {
	// Custom rule includes everything (**), but base security must still reject sensitive files
	allAccess := &model.ComponentFileAccess{
		Mode:    "custom",
		Include: []string{"**"},
	}

	sensitiveFiles := []string{
		"etc/ssl/private.key",
		"etc/certs/server.pem",
		"etc/secret.secret",
		"var/log/.hidden_log",
		"var/log/hidden/audit.log",
		"var/log/private/app.log",
		"../escape.log",
		"/abs/path.log",
		"c:\\windows\\path.log",
		".index/meta.db",
	}

	for _, f := range sensitiveFiles {
		ok, reason := MatchComponentFileAccess("Storage", allAccess, f)
		if ok || reason != "base_security_violation" {
			t.Errorf("expected base_security_violation for %q, got ok=%v, reason=%s", f, ok, reason)
		}
	}
}

func TestMatchComponentFileAccess_LegacyCompatibility(t *testing.T) {
	// When access is nil or Mode is legacy, component name substring matching and common logs apply
	ok, reason := MatchComponentFileAccess("osd", nil, "var/log/ceph/osd-1.log")
	if !ok || reason != "legacy_match" {
		t.Fatalf("expected legacy match by component substring, got ok=%v, reason=%s", ok, reason)
	}

	// Common system logs allowed in legacy
	ok, _ = MatchComponentFileAccess("osd", &model.ComponentFileAccess{Mode: "legacy"}, "var/log/messages")
	if !ok {
		t.Fatalf("expected legacy match for messages")
	}
	ok, _ = MatchComponentFileAccess("osd", &model.ComponentFileAccess{Mode: "legacy"}, "etc/app.conf")
	if !ok {
		t.Fatalf("expected legacy match for .conf")
	}

	// Unrelated file denied
	ok, reason = MatchComponentFileAccess("osd", nil, "var/log/nginx/access.log")
	if ok || reason != "legacy_unmatched" {
		t.Fatalf("expected legacy_unmatched, got ok=%v, reason=%s", ok, reason)
	}
}

func TestIsFileAllowedForIssue_Scenarios(t *testing.T) {
	cfg := model.DiagnosisConfig{
		Agents: []model.DiagnosisAgent{
			{ID: "sre-agent", Executor: "builtin"},
			{ID: "osd-agent", Executor: "builtin"},
			{ID: "mon-agent", Executor: "builtin"},
			{ID: "general-agent", Executor: "builtin"},
		},
		SREAgentID:     "sre-agent",
		GeneralAgentID: "general-agent",
		Bindings: []model.DiagnosisBinding{
			{
				Component: "OSD",
				AgentID:   "osd-agent",
				FileAccess: &model.ComponentFileAccess{
					Mode:    "custom",
					Include: []string{"**/ceph/osd.*.log", "**/messages"},
					Exclude: []string{"**/backup/**"},
				},
			},
			{
				Component: "MON",
				AgentID:   "mon-agent",
				FileAccess: &model.ComponentFileAccess{
					Mode:    "custom",
					Include: []string{"**/ceph/mon.*.log", "**/backup/**"},
					Exclude: []string{"**/messages"},
				},
			},
			{
				Component: "MDS",
				AgentID:   "general-agent",
				FileAccess: &model.ComponentFileAccess{
					Mode:    "custom",
					Include: []string{"**/ceph/mds.*.log"},
				},
			},
		},
	}

	job := &model.DiagnosisJob{
		ID:     "job-1",
		Config: cfg,
		Issues: []model.DiagnosisIssue{
			{ID: "issue-root", Kind: "root"},
			{ID: "issue-osd", Kind: "component", Component: "OSD", AgentID: "osd-agent"},
			{ID: "issue-mon", Kind: "component", Component: "MON", AgentID: "mon-agent"},
			// Notice MDS is in config bindings but is NOT a participating component in this job
			{ID: "issue-synthesis", Kind: "synthesis", AgentID: "sre-agent"},
		},
	}

	// 1. OSD component issue checks
	issueOSD := &job.Issues[1]
	if !IsFileAllowedForIssue(job, issueOSD, "var/log/ceph/osd.1.log") {
		t.Errorf("expected osd.1.log allowed for OSD issue")
	}
	if IsFileAllowedForIssue(job, issueOSD, "var/log/ceph/mon.a.log") {
		t.Errorf("mon.a.log should NOT be allowed for OSD issue")
	}
	if IsFileAllowedForIssue(job, issueOSD, "var/log/backup/ceph/osd.1.log") {
		t.Errorf("backup should be excluded for OSD issue")
	}
	if !IsFileAllowedForIssue(job, issueOSD, "var/log/messages") {
		t.Errorf("messages should be allowed for OSD issue")
	}

	// 2. MON component issue checks
	issueMON := &job.Issues[2]
	if !IsFileAllowedForIssue(job, issueMON, "var/log/ceph/mon.a.log") {
		t.Errorf("expected mon.a.log allowed for MON issue")
	}
	if IsFileAllowedForIssue(job, issueMON, "var/log/ceph/osd.1.log") {
		t.Errorf("osd.1.log should NOT be allowed for MON issue")
	}
	if !IsFileAllowedForIssue(job, issueMON, "var/log/backup/test.log") {
		t.Errorf("backup should be allowed for MON issue")
	}
	if IsFileAllowedForIssue(job, issueMON, "var/log/messages") {
		t.Errorf("messages excluded for MON issue")
	}

	// 3. Fallback / General agent takeover does NOT expand permissions
	issueOSDFallback := &model.DiagnosisIssue{
		ID:        "issue-osd-fb",
		Kind:      "component",
		Component: "OSD",
		AgentID:   "general-agent", // Taken over by general agent
	}
	if !IsFileAllowedForIssue(job, issueOSDFallback, "var/log/ceph/osd.1.log") {
		t.Errorf("osd.1.log must be allowed for OSD under general agent takeover")
	}
	if IsFileAllowedForIssue(job, issueOSDFallback, "var/log/ceph/mon.a.log") {
		t.Errorf("mon.a.log must NOT be allowed under general agent takeover")
	}

	// 4. Cross-verification child issue uses target component scope
	verifIssue := &model.DiagnosisIssue{
		ID:            "issue-verif",
		Kind:          "verification",
		SourceIssueID: "issue-osd",
		TargetIssueID: "issue-mon",
		Component:     "MON",
		AgentID:       "mon-agent",
	}
	if !IsFileAllowedForIssue(job, verifIssue, "var/log/ceph/mon.a.log") {
		t.Errorf("verification child targeting MON must access mon.a.log")
	}
	if IsFileAllowedForIssue(job, verifIssue, "var/log/ceph/osd.1.log") {
		t.Errorf("verification child targeting MON must NOT access osd.1.log")
	}

	// 5. Dynamic inquiry specialist uses target component scope
	specialistIssue := &model.DiagnosisIssue{
		ID:            "issue-spec",
		Kind:          "verification",
		SourceIssueID: "issue-osd",
		Component:     "MON",
		AgentID:       "expert-consultant", // Recruited specialist
	}
	if !IsFileAllowedForIssue(job, specialistIssue, "var/log/ceph/mon.a.log") {
		t.Errorf("specialist inquiry on MON must access mon.a.log")
	}
	if IsFileAllowedForIssue(job, specialistIssue, "var/log/ceph/osd.1.log") {
		t.Errorf("specialist inquiry on MON must NOT access osd.1.log")
	}

	// 6. SRE Synthesis issue: union of participating components (OSD + MON)
	issueSRE := &job.Issues[3]
	// OSD allowed file -> SRE allowed
	if !IsFileAllowedForIssue(job, issueSRE, "var/log/ceph/osd.1.log") {
		t.Errorf("SRE must allow osd.1.log (allowed by OSD)")
	}
	// MON allowed file -> SRE allowed
	if !IsFileAllowedForIssue(job, issueSRE, "var/log/ceph/mon.a.log") {
		t.Errorf("SRE must allow mon.a.log (allowed by MON)")
	}
	// Messages: OSD allows, MON excludes. SRE union must allow!
	// "某组件的排除规则限制该组件自身；SRE 并集允许另一参与组件明确允许的同一文件。"
	if !IsFileAllowedForIssue(job, issueSRE, "var/log/messages") {
		t.Errorf("SRE must allow messages because OSD explicitly allowed it")
	}
	// Backup: MON allows, OSD excludes. SRE union must allow!
	if !IsFileAllowedForIssue(job, issueSRE, "var/log/backup/test.log") {
		t.Errorf("SRE must allow backup/test.log because MON explicitly allowed it")
	}
	// Non-participating component (MDS): NOT allowed for SRE!
	// "SRE 为参与组件并集，未参与组件不进入范围。"
	if IsFileAllowedForIssue(job, issueSRE, "var/log/ceph/mds.a.log") {
		t.Errorf("SRE must NOT allow mds.a.log because MDS was not a participating component in this job")
	}
	// Random unallowed file
	if IsFileAllowedForIssue(job, issueSRE, "var/log/nginx.log") {
		t.Errorf("SRE must NOT allow unassociated file nginx.log")
	}
}

func TestMakeTask_Isolation(t *testing.T) {
	cfg := model.DiagnosisConfig{
		Agents: []model.DiagnosisAgent{
			{ID: "sre-agent", Executor: "builtin"},
			{ID: "osd-agent", Executor: "builtin"},
			{ID: "mon-agent", Executor: "builtin"},
		},
		SREAgentID: "sre-agent",
		Bindings: []model.DiagnosisBinding{
			{
				Component: "OSD",
				AgentID:   "osd-agent",
				FileAccess: &model.ComponentFileAccess{
					Mode:    "custom",
					Include: []string{"**/osd.*.log"},
				},
			},
			{
				Component: "MON",
				AgentID:   "mon-agent",
				FileAccess: &model.ComponentFileAccess{
					Mode:    "custom",
					Include: []string{"**/mon.*.log"},
				},
			},
		},
	}

	job := &model.DiagnosisJob{
		ID:     "job-iso",
		Config: cfg,
		Issues: []model.DiagnosisIssue{
			{ID: "issue-root", Kind: "root"},
			{
				ID:        "issue-osd",
				Kind:      "component",
				Component: "OSD",
				AgentID:   "osd-agent",
				Result: &model.DiagnosisFinding{
					Summary:      "OSD disk bad",
					Observations: []model.DiagnosisClaim{{Statement: "disk error in osd.1.log", EvidenceIDs: []string{"ev-osd-1"}}},
				},
			},
			{
				ID:        "issue-mon",
				Kind:      "component",
				Component: "MON",
				AgentID:   "mon-agent",
				Result: &model.DiagnosisFinding{
					Summary:      "MON quorum lost",
					Observations: []model.DiagnosisClaim{{Statement: "mon election timeout in mon.a.log", EvidenceIDs: []string{"ev-mon-1"}}},
				},
			},
			{ID: "issue-synthesis", Kind: "synthesis", AgentID: "sre-agent"},
		},
		Evidence: []model.DiagnosisEvidence{
			{ID: "ev-osd-1", File: "var/log/osd.1.log", Content: "CRITICAL osd write failure"},
			{ID: "ev-mon-1", File: "var/log/mon.a.log", Content: "ERROR mon quorum failed"},
		},
		Blackboard: model.IncidentBlackboard{
			Events: []model.BlackboardEvent{
				{ID: "bbev-osd", Source: "OSD", Summary: "OSD write failure", EvidenceIDs: []string{"ev-osd-1"}},
				{ID: "bbev-mon", Source: "MON", Summary: "MON quorum failed", EvidenceIDs: []string{"ev-mon-1"}},
			},
			Hypotheses: []model.BlackboardHypothesis{
				{ID: "hyp-1", Component: "OSD", Statement: "OSD disk is slow", EvidenceIDs: []string{"ev-osd-1"}},
				{ID: "hyp-2", Component: "MON", Statement: "MON split brain", EvidenceIDs: []string{"ev-mon-1"}},
			},
		},
	}

	// 1. Task for OSD:
	runOSD := model.DiagnosisRun{ID: "run-osd", IssueID: "issue-osd", Status: "running", Deadline: time.Now().Add(time.Hour)}
	taskOSD := MakeTask(job, runOSD)

	// Injected evidence: MUST only contain OSD evidence, NOT MON evidence
	if len(taskOSD.Evidence) != 1 || taskOSD.Evidence[0].ID != "ev-osd-1" {
		t.Fatalf("OSD task evidence leaked out-of-scope evidence: %+v", taskOSD.Evidence)
	}

	// Reports from other components: MON observation claims must be redacted
	for _, r := range taskOSD.Reports {
		if r.ID == "issue-mon" {
			if r.Result != nil && len(r.Result.Observations) > 0 {
				t.Fatalf("OSD task leaked MON observation details: %+v", r.Result)
			}
		}
	}

	// Blackboard: OSD should NOT see MON event that references only out-of-scope files
	for _, ev := range taskOSD.Blackboard.Events {
		if ev.ID == "bbev-mon" {
			t.Fatalf("OSD task blackboard leaked MON event: %+v", ev)
		}
	}
	// OSD hypothesis should have evidence ID, but MON hypothesis should have evidence ID stripped
	for _, hyp := range taskOSD.Blackboard.Hypotheses {
		if hyp.ID == "hyp-2" && len(hyp.EvidenceIDs) > 0 {
			t.Fatalf("OSD task blackboard leaked MON hypothesis evidence ID: %+v", hyp)
		}
	}

	// 2. Task for SRE: SRE gets all evidence and all events
	runSRE := model.DiagnosisRun{ID: "run-sre", IssueID: "issue-synthesis", Status: "running", Deadline: time.Now().Add(time.Hour)}
	taskSRE := MakeTask(job, runSRE)
	if len(taskSRE.Evidence) != 2 {
		t.Fatalf("SRE task should receive union of evidence, got %d", len(taskSRE.Evidence))
	}
	if len(taskSRE.Blackboard.Events) != 2 {
		t.Fatalf("SRE task should receive all blackboard events, got %d", len(taskSRE.Blackboard.Events))
	}

	// 3. Verify ConfiguredFiles and FileAccess are populated for component agent
	if len(taskOSD.ConfiguredFiles) != 1 || taskOSD.ConfiguredFiles[0] != "**/osd.*.log" {
		t.Fatalf("expected configured file **/osd.*.log, got: %v", taskOSD.ConfiguredFiles)
	}
	if taskOSD.FileAccess == nil || taskOSD.FileAccess.Mode != "custom" {
		t.Fatalf("expected custom FileAccess on OSD task, got: %+v", taskOSD.FileAccess)
	}

	// 4. Verify Materialization and Local Input tools are in ToolCatalog
	for _, expectedTool := range []string{"request_log_materialization", "list_local_inputs", "register_local_evidence", "submit_analysis_artifact"} {
		if FindTool(taskOSD.Tools, expectedTool) == nil {
			t.Fatalf("missing required tool %q in task tools catalog", expectedTool)
		}
	}
}
