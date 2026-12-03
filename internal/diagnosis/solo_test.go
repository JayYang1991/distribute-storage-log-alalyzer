package diagnosis

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func soloTestConfig() model.DiagnosisConfig {
	return model.DiagnosisConfig{
		SREAgentID: "leader",
		Skills: []model.DiagnosisSkill{
			{ID: "ceph-osd", Name: "Ceph OSD", Content: "check osd latency"},
			{ID: "net-diag", Name: "Network", Content: "check packet loss"},
		},
		Agents: []model.DiagnosisAgent{
			{ID: "leader", Name: "Leader", Executor: "builtin", Instructions: "coordinate", SkillIDs: []string{"net-diag"}},
			{ID: "storage", Name: "Storage", Executor: "builtin", Instructions: "diagnose storage", SkillIDs: []string{"ceph-osd"}},
			{ID: "outsider", Name: "Outsider", Executor: "builtin", Instructions: "external"},
		},
		Bindings: []model.DiagnosisBinding{
			{Component: "osd", AgentID: "storage", FileAccess: &model.ComponentFileAccess{Mode: "custom", Include: []string{"osd/**"}}},
		},
		Squads: []model.AgentSquad{
			{
				ID:            "sq1",
				Name:          "Storage Squad",
				WorkflowType:  "generic",
				LeaderAgentID: "leader",
				MemberIDs:     []string{"leader", "storage"},
				Instructions:  "优先检查心跳超时",
			},
		},
	}
}

func TestNewSoloJobCreationAndLightTask(t *testing.T) {
	cfg := soloTestConfig()
	if _, err := NewSoloJob("admin", "Inspect", "desc", "", "", cfg); err == nil {
		t.Fatal("expected error when agentID is empty")
	}
	if _, err := NewSoloJob("admin", "Inspect", "desc", "nonexistent", "", cfg); err == nil {
		t.Fatal("expected error when agentID does not exist")
	}

	// Outsider without any squad or archive must succeed cleanly.
	job, err := NewSoloJob("admin", "生成巡检脚本", "请输出一个磁盘健康检查脚本", "outsider", "", cfg)
	if err != nil {
		t.Fatalf("NewSoloJob failed: %v", err)
	}
	if job.Kind != "solo" || !job.IsSolo() {
		t.Fatalf("expected kind=solo and IsSolo=true, got kind=%q", job.Kind)
	}
	if job.Squad != nil || job.Acceptance != nil || job.ArchiveID != "" {
		t.Fatalf("expected solo job without squad/acceptance/archive, got squad=%+v acc=%+v archive=%q", job.Squad, job.Acceptance, job.ArchiveID)
	}
	if len(job.Issues) != 2 || job.Issues[1].Kind != "solo_expert" || job.Issues[1].AgentID != "outsider" {
		t.Fatalf("unexpected issues: %+v", job.Issues)
	}

	now := time.Now().UTC()
	run, err := Claim(job, "builtin", now)
	if err != nil || run == nil {
		t.Fatalf("Claim solo job failed: %v", err)
	}
	task := MakeTask(job, *run)
	if task.Kind != "solo" || task.Squad != nil || len(task.Tools) != 0 {
		t.Fatalf("expected lightweight solo task with no squad and no tools, got kind=%q squad=%v tools=%d", task.Kind, task.Squad, len(task.Tools))
	}
}

func TestSoloExecuteAcceptsPlainMarkdownAndJSON(t *testing.T) {
	cfg := soloTestConfig()
	job, err := NewSoloJob("admin", "编写检查方案", "给出健康检查步骤", "storage", "", cfg)
	if err != nil {
		t.Fatalf("NewSoloJob failed: %v", err)
	}
	now := time.Now().UTC()
	run, err := Claim(job, "builtin", now)
	if err != nil || run == nil {
		t.Fatalf("Claim failed: %v", err)
	}
	task := MakeTask(job, *run)

	// Model returns plain Markdown directly (no JSON envelope).
	finding, err := Execute(context.Background(), task, func(ctx context.Context, sys, prompt string) (string, error) {
		for _, forbidden := range []string{"acceptance_criteria", "squad_leader", "register_local_evidence", "append_memory", "search_logs", "小队", "task.squad.memory", "blackboard", "local_inputs", "unmaterialized_files"} {
			if strings.Contains(sys, forbidden) || strings.Contains(prompt, forbidden) {
				t.Fatalf("solo prompt leaked %q:\nsys=%s\nprompt=%s", forbidden, sys, prompt)
			}
		}
		return "# 巡检方案\n\n1. 检查 SMART 状态\n2. 检查 OSD 延迟", nil
	}, nil, func(string, string, ...string) error { return nil })
	if err != nil {
		t.Fatalf("Execute solo plain markdown failed: %v", err)
	}
	if !strings.Contains(finding.Report, "检查 SMART 状态") || finding.Summary == "" {
		t.Fatalf("unexpected solo finding: %+v", finding)
	}

	if err := Complete(job, run.ID, "builtin", finding, 0, now.Add(time.Second)); err != nil {
		t.Fatalf("Complete solo failed: %v", err)
	}
	if job.Issues[0].Status != "done" || job.Issues[0].Phase != "delivered" {
		t.Fatalf("expected delivered root issue, got status=%q phase=%q", job.Issues[0].Status, job.Issues[0].Phase)
	}

	// Resume with follow-up guidance and JSON envelope response.
	if err := ResumeSolo(job, "补充监控告警阈值", now.Add(2*time.Second), "admin"); err != nil {
		t.Fatalf("ResumeSolo failed: %v", err)
	}
	run2, err := Claim(job, "builtin", now.Add(3*time.Second))
	if err != nil || run2 == nil {
		t.Fatalf("Claim resumed solo failed: %v", err)
	}
	task2 := MakeTask(job, *run2)
	finding2, err := Execute(context.Background(), task2, func(ctx context.Context, sys, prompt string) (string, error) {
		b, _ := json.Marshal(map[string]any{
			"result": map[string]any{
				"summary": "已补充阈值",
				"report":  "详细阈值配置说明",
			},
		})
		return string(b), nil
	}, nil, func(string, string, ...string) error { return nil })
	if err != nil {
		t.Fatalf("Execute resumed solo JSON failed: %v", err)
	}
	if finding2.Summary != "已补充阈值" || finding2.Report != "详细阈值配置说明" {
		t.Fatalf("unexpected resumed solo finding: %+v", finding2)
	}

	// Tool calls must be blocked when solo task has no tools/archive.
	toolCalled := false
	turn := 0
	finding3, err := Execute(context.Background(), task, func(ctx context.Context, sys, prompt string) (string, error) {
		turn++
		if turn == 1 {
			return `{"tool":{"name":"register_local_evidence","materialization_id":"m1","start_line":1,"end_line":2}}`, nil
		}
		return "直接交付的最终答案", nil
	}, func(ctx context.Context, req ToolRequest) (json.RawMessage, error) {
		toolCalled = true
		return nil, nil
	}, func(string, string, ...string) error { return nil })
	if err != nil {
		t.Fatalf("Execute solo after blocked tool call failed: %v", err)
	}
	if toolCalled {
		t.Fatal("expected tool callback never to be invoked for toolless solo task")
	}
	if finding3.Report != "直接交付的最终答案" {
		t.Fatalf("unexpected finding after tool rejection: %+v", finding3)
	}
}

func TestEscalateSoloToSquadJob(t *testing.T) {
	cfg := soloTestConfig()
	now := time.Now().UTC()

	orchJob, err := NewSquadJob("admin", "Squad task", "desc", "sq1", cfg)
	if err != nil {
		t.Fatalf("NewSquadJob failed: %v", err)
	}
	if _, err := EscalateSoloToSquadJob(orchJob, "admin", "sq1", "", cfg, now); err == nil {
		t.Fatal("expected EscalateSoloToSquadJob to reject non-solo job")
	}

	soloJob, err := NewSoloJob("admin", "节点延迟排查", "分析可能原因", "storage", "", cfg)
	if err != nil {
		t.Fatalf("NewSoloJob failed: %v", err)
	}
	run, err := Claim(soloJob, "builtin", now)
	if err != nil || run == nil {
		t.Fatalf("Claim failed: %v", err)
	}
	if err := Complete(soloJob, run.ID, "builtin", model.DiagnosisFinding{
		Summary: "发现疑似网络抖动",
		Report:  "存储侧无明显报错，建议联动网络专家会诊",
	}, 0, now.Add(time.Second)); err != nil {
		t.Fatalf("Complete failed: %v", err)
	}

	escalated, err := EscalateSoloToSquadJob(soloJob, "operator", "", "请网络专家联合排查", cfg, now.Add(2*time.Second))
	if err != nil {
		t.Fatalf("EscalateSoloToSquadJob failed: %v", err)
	}
	if escalated.Kind != "squad" || escalated.IsSolo() {
		t.Fatalf("expected escalated orchestrated squad job, got kind=%q", escalated.Kind)
	}
	if escalated.EscalatedFromJobID != soloJob.ID {
		t.Fatalf("expected EscalatedFromJobID=%q, got %q", soloJob.ID, escalated.EscalatedFromJobID)
	}
	if !strings.Contains(escalated.TaskDescription, "存储侧无明显报错") || !strings.Contains(escalated.TaskDescription, "请网络专家联合排查") {
		t.Fatalf("expected escalated description to preserve summary and guidance: %s", escalated.TaskDescription)
	}
}
