package diagnosis

import (
	"context"
	"strings"
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestRemoteSandboxToolsIncludedInAllowlistsAndCatalog(t *testing.T) {
	remoteTools := []string{"sandbox_push", "sandbox_exec", "sandbox_pull", "register_remote_evidence"}
	for _, name := range remoteTools {
		if !IsSquadArchiveTool(name) {
			t.Errorf("IsSquadArchiveTool(%q) = false, want true", name)
		}
	}
	if !LocalToolNeedsJournal("register_remote_evidence") {
		t.Error("LocalToolNeedsJournal(register_remote_evidence) = false, want true")
	}

	job := &model.DiagnosisJob{
		ID:        "job-sb-1",
		Kind:      "squad",
		ArchiveID: "arc-1",
		Squad: &model.AgentSquad{
			ID:            "sq-1",
			LeaderAgentID: "ag-lead",
			MemberIDs:     []string{"ag-lead", "ag-1"},
		},
	}
	issue := &model.DiagnosisIssue{ID: "iss-1", Kind: "squad_member", AgentID: "ag-1"}
	squadTools := SquadTaskToolCatalog(job, issue)
	for _, name := range remoteTools {
		if FindTool(squadTools, name) == nil {
			t.Errorf("SquadTaskToolCatalog missing remote sandbox tool %q", name)
		}
	}

	soloJob := &model.DiagnosisJob{
		ID:        "job-solo-sb",
		Kind:      "solo",
		ArchiveID: "arc-1",
	}
	soloAgent := model.DiagnosisAgent{ID: "ag-solo", Name: "OS Expert", Executor: "remote"}
	soloTask := MakeSoloTask(soloJob, model.DiagnosisRun{ID: "run-1"}, Task{
		JobID:         soloJob.ID,
		Kind:          "solo",
		ArchiveID:     soloJob.ArchiveID,
		Agent:         soloAgent,
		RemoteSandbox: true,
	})
	for _, name := range remoteTools {
		if FindTool(soloTask.Tools, name) == nil {
			t.Errorf("solo remote task tools missing %q", name)
		}
	}
}

func TestRemoteSandboxPromptAvoidsLocalInputsContradiction(t *testing.T) {
	task := Task{
		JobID:           "job-rsb-prompt",
		Kind:            "squad",
		ArchiveID:       "arc-1",
		RemoteSandbox:   true,
		ConfiguredFiles: []string{"osd/osd.0.log"},
		Agent: model.DiagnosisAgent{
			ID:       "ag-1",
			Name:     "OSD Expert",
			Executor: "remote",
		},
		Issue: model.DiagnosisIssue{
			ID:       "iss-1",
			Kind:     "squad_member",
			Title:    "OSD 诊断",
			Question: "分析 OSD 丢包",
		},
	}

	var capturedPrompt string
	_, err := Execute(context.Background(), task, func(_ context.Context, _, prompt string) (string, error) {
		capturedPrompt = prompt
		return `{"result":{"summary":"完成","memory":"已排查","report":"结论","workflow_action":"complete"}}`, nil
	}, nil, func(string, string, ...string) error { return nil })
	if err != nil {
		t.Fatalf("Execute failed: %v", err)
	}
	if strings.Contains(capturedPrompt, "可在本地 $TASK_INPUTS (inputs/) 目录下直接访问") {
		t.Fatalf("remote_sandbox prompt must not claim files are directly accessible in local $TASK_INPUTS:\n%s", capturedPrompt)
	}
	for _, want := range []string{"/inputs/", "register_remote_evidence", "items", "result.register_evidences"} {
		if !strings.Contains(capturedPrompt, want) {
			t.Fatalf("remote_sandbox prompt missing %q:\n%s", want, capturedPrompt)
		}
	}
}

func TestSquadInstructionsIncludeP1EfficiencyGuidance(t *testing.T) {
	for _, want := range []string{"已确认事实与阴性结论", "artifact_issue_ids", "批量探针", "items", "ev-..."} {
		if !strings.Contains(squadLeaderExecutorInstructions, want) {
			t.Errorf("squadLeaderExecutorInstructions missing %q", want)
		}
	}
	for _, want := range []string{"已确认事实与阴性结论", "批量探针", "register_remote_evidence", "items", "避免大段复述原始日志"} {
		if !strings.Contains(squadMemberExecutorInstructions, want) {
			t.Errorf("squadMemberExecutorInstructions missing %q", want)
		}
	}
}
