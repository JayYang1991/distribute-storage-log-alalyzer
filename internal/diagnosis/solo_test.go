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

func TestSoloMultiTurnLifecycleAndPrompt(t *testing.T) {
	cfg := soloTestConfig()
	now := time.Now().UTC()

	job, err := NewSoloJob("alice", "写入毛刺分析", "分析第一轮写入毛刺可能原因", "outsider", "", cfg)
	if err != nil {
		t.Fatalf("NewSoloJob failed: %v", err)
	}
	if len(job.SoloTurns) != 1 || job.SoloTurns[0].Turn != 1 || job.SoloTurns[0].Status != "queued" || job.SoloTurns[0].Prompt != "分析第一轮写入毛刺可能原因" {
		t.Fatalf("unexpected initial solo turns: %+v", job.SoloTurns)
	}

	run1, err := Claim(job, "builtin", now)
	if err != nil || run1 == nil {
		t.Fatalf("Claim turn 1 failed: %v", err)
	}
	if job.SoloTurns[0].Status != "running" || job.SoloTurns[0].RunID != run1.ID {
		t.Fatalf("expected turn 1 running with run_id=%q, got %+v", run1.ID, job.SoloTurns[0])
	}
	if err := Complete(job, run1.ID, "builtin", model.DiagnosisFinding{
		Summary: "第1轮结论：WAL sync 尖峰",
		Report:  "详细分析第1轮：nvme0n1 fsync 耗时达到 420ms，导致日志落盘阻塞。",
	}, 0, now.Add(time.Second)); err != nil {
		t.Fatalf("Complete turn 1 failed: %v", err)
	}
	if job.SoloTurns[0].Status != "done" || !strings.Contains(job.SoloTurns[0].Report, "nvme0n1 fsync") {
		t.Fatalf("expected turn 1 done with report, got %+v", job.SoloTurns[0])
	}

	// Send follow-up Turn 2
	turn2, err := SendSoloTurn(job, "请给出排查 nvme0n1 smartctl 的具体命令", now.Add(2*time.Second), "bob", false)
	if err != nil {
		t.Fatalf("SendSoloTurn turn 2 failed: %v", err)
	}
	if turn2.Turn != 2 || turn2.SessionGen != 0 || turn2.Author != "bob" || turn2.Status != "queued" {
		t.Fatalf("unexpected turn 2 metadata: %+v", turn2)
	}
	// Duplicate turn while queued/running must conflict
	if _, err := SendSoloTurn(job, "concurrent msg", now.Add(2*time.Second), "bob", false); err == nil {
		t.Fatal("expected concurrent SendSoloTurn while queued to conflict")
	}

	run2, err := Claim(job, "builtin", now.Add(3*time.Second))
	if err != nil || run2 == nil {
		t.Fatalf("Claim turn 2 failed: %v", err)
	}
	task2 := MakeTask(job, *run2)
	if task2.SoloTurn != 2 || len(task2.SoloHistory) != 1 || task2.SoloHistory[0].Turn != 1 {
		t.Fatalf("expected task2 to carry SoloTurn=2 and 1 SoloHistory entry, got SoloTurn=%d history=%+v", task2.SoloTurn, task2.SoloHistory)
	}

	// Stateless Execute must include Turn 1 history + Turn 2 prompt with zero forbidden keywords.
	var statelessPrompt string
	_, err = Execute(context.Background(), task2, func(ctx context.Context, sys, prompt string) (string, error) {
		statelessPrompt = prompt
		forbidden := []string{
			"acceptance_criteria", "squad_leader", "register_local_evidence",
			"append_memory", "search_logs", "小队", "task.squad.memory",
			"blackboard", "local_inputs", "unmaterialized_files",
		}
		for _, kw := range forbidden {
			if strings.Contains(sys, kw) || strings.Contains(prompt, kw) {
				t.Fatalf("toolless multi-turn solo prompt leaked forbidden keyword %q", kw)
			}
		}
		return "执行 smartctl -a /dev/nvme0n1", nil
	}, nil, func(string, string, ...string) error { return nil })
	if err != nil {
		t.Fatalf("stateless Execute turn 2 failed: %v", err)
	}
	if !strings.Contains(statelessPrompt, "nvme0n1 fsync") || !strings.Contains(statelessPrompt, "请给出排查 nvme0n1 smartctl 的具体命令") {
		t.Fatalf("expected stateless prompt to carry turn 1 history and turn 2 follow-up, got:\n%s", statelessPrompt)
	}

	// Incremental ExecuteSession with NativeSessionActive=true must send only Turn 2 follow-up.
	task2Active := task2
	task2Active.NativeSessionActive = true
	var sessionPrompt string
	_, err = ExecuteSession(context.Background(), task2Active, func(ctx context.Context, sys, prompt string) (string, error) {
		sessionPrompt = prompt
		return "执行 smartctl -a /dev/nvme0n1", nil
	}, nil, func(string, string, ...string) error { return nil })
	if err != nil {
		t.Fatalf("ExecuteSession turn 2 failed: %v", err)
	}
	if strings.Contains(sessionPrompt, "nvme0n1 fsync 耗时达到 420ms") || !strings.Contains(sessionPrompt, "请给出排查 nvme0n1 smartctl 的具体命令") {
		t.Fatalf("expected active native session prompt to stay incremental without repeating turn 1 report body, got:\n%s", sessionPrompt)
	}

	// Cancel Turn 2 while running -> root must remain done so Turn 1 stays intact and conversation stays open.
	if err := CancelSoloTurn(job, now.Add(4*time.Second), "bob"); err != nil {
		t.Fatalf("CancelSoloTurn turn 2 failed: %v", err)
	}
	if job.SoloTurns[1].Status != "cancelled" || job.Issues[0].Status != "done" || job.SoloTurns[0].Status != "done" {
		t.Fatalf("expected cancelled turn 2 with delivered root and done turn 1, got root=%q t1=%q t2=%q", job.Issues[0].Status, job.SoloTurns[0].Status, job.SoloTurns[1].Status)
	}

	// Turn 3 with resetSession=true increments SoloSessionGen and clears prior SoloHistory for the new generation.
	turn3, err := SendSoloTurn(job, "换个角度检查网络 RTT", now.Add(5*time.Second), "alice", true)
	if err != nil {
		t.Fatalf("SendSoloTurn resetSession failed: %v", err)
	}
	if !turn3.SessionReset || turn3.SessionGen != 1 || job.SoloSessionGen != 1 || turn3.Turn != 3 {
		t.Fatalf("unexpected turn 3 session reset metadata: gen=%d turn=%+v", job.SoloSessionGen, turn3)
	}
	run3, err := Claim(job, "builtin", now.Add(6*time.Second))
	if err != nil || run3 == nil {
		t.Fatalf("Claim turn 3 failed: %v", err)
	}
	task3 := MakeTask(job, *run3)
	if task3.SoloSessionGen != 1 || len(task3.SoloHistory) != 0 {
		t.Fatalf("expected fresh SoloSessionGen=1 to start with empty SoloHistory, got gen=%d history=%+v", task3.SoloSessionGen, task3.SoloHistory)
	}
	if err := Complete(job, run3.ID, "builtin", model.DiagnosisFinding{
		Summary: "第3轮结论：网络 RTT 正常",
		Report:  "ping 平均 0.18ms，无丢包。",
	}, 0, now.Add(7*time.Second)); err != nil {
		t.Fatalf("Complete turn 3 failed: %v", err)
	}

	// Escalate carries multi-turn digest of all completed turns.
	escalated, err := EscalateSoloToSquadJob(job, "alice", "sq1", "需要联合排查", cfg, now.Add(8*time.Second))
	if err != nil {
		t.Fatalf("EscalateSoloToSquadJob multi-turn failed: %v", err)
	}
	if !strings.Contains(escalated.TaskDescription, "第 1 轮对话") || !strings.Contains(escalated.TaskDescription, "第 3 轮对话") || !strings.Contains(escalated.TaskDescription, "共 2 轮已完成对话") {
		t.Fatalf("expected multi-turn digest in escalated job, got:\n%s", escalated.TaskDescription)
	}

	// Also verify cancelling Turn 1 when no completed turn exists marks root cancelled.
	jobFresh, err := NewSoloJob("alice", "首轮取消测试", "question 1", "outsider", "", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Claim(jobFresh, "builtin", now); err != nil {
		t.Fatal(err)
	}
	if err := CancelSoloTurn(jobFresh, now.Add(time.Second), "alice"); err != nil {
		t.Fatalf("CancelSoloTurn turn 1 failed: %v", err)
	}
	if jobFresh.Issues[0].Status != "cancelled" || jobFresh.SoloTurns[0].Status != "cancelled" {
		t.Fatalf("expected fresh job root and turn 1 cancelled, got root=%q turn=%q", jobFresh.Issues[0].Status, jobFresh.SoloTurns[0].Status)
	}
}
