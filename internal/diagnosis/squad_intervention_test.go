package diagnosis

import (
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func newTestInterventionJob() *model.DiagnosisJob {
	cfg := model.DiagnosisConfig{
		SREAgentID: "leader",
		Agents: []model.DiagnosisAgent{
			{ID: "leader", Name: "Leader Agent", Executor: "builtin", Instructions: "Coordinate diagnosis"},
			{ID: "network_expert", Name: "Network Expert", Executor: "builtin", Instructions: "Inspect network anomalies"},
			{ID: "storage_expert", Name: "Storage Expert", Executor: "builtin", Instructions: "Inspect storage and OSDs"},
		},
		Bindings: []model.DiagnosisBinding{
			{AgentID: "network_expert", Component: "network"},
			{AgentID: "storage_expert", Component: "storage"},
		},
		Squads: []model.AgentSquad{
			{
				ID:            "sq-test",
				Name:          "Test Squad",
				LeaderAgentID: "leader",
				MemberIDs:     []string{"leader", "network_expert", "storage_expert"},
				Instructions:  "Test squad instructions",
			},
		},
	}
	job, err := NewSquadJob("admin", "Test Squad Symptom", "Desc", "sq-test", cfg)
	if err != nil {
		panic(err)
	}
	job.Acceptance = &model.SquadAcceptance{
		Criteria: []model.SquadAcceptanceCriterion{
			{ID: "C1", Description: "Verify root cause", Verification: "Log proof"},
		},
	}
	return job
}

func TestSquadLeaderDirective_GateAndConsumption(t *testing.T) {
	now := time.Now().UTC()
	job := newTestInterventionJob()

	// 1. 下达强指令：必须派发 network_expert，严禁派发 storage_expert
	d, err := AddSquadLeaderDirective(job, "生产发生网络丢包，优先排查网络，严禁看存储", []string{"network_expert"}, []string{"storage_expert"}, nil, "sre_admin", now)
	if err != nil {
		t.Fatalf("AddSquadLeaderDirective failed: %v", err)
	}
	if d.Status != "pending" {
		t.Fatalf("expected pending status, got %s", d.Status)
	}
	if len(job.SquadDirectives) != 1 {
		t.Fatalf("expected 1 directive in job, got %d", len(job.SquadDirectives))
	}

	// 2. 验证 MakeSquadTask 注入置顶强指令
	leaderIssue := &job.Issues[1]
	leaderTask := MakeSquadTask(job, model.DiagnosisRun{ID: "run-1", IssueID: leaderIssue.ID}, Task{Issue: *leaderIssue})
	foundGate := false
	for _, g := range leaderTask.HumanGuidance {
		if g.Author == "System Mandatory Directive Gate" {
			foundGate = true
			if !strings.Contains(g.Content, "network_expert") || !strings.Contains(g.Content, "storage_expert") {
				t.Fatalf("directive content missing required/excluded agents: %s", g.Content)
			}
			break
		}
	}
	if !foundGate {
		t.Fatal("expected System Mandatory Directive Gate guidance in leader task")
	}

	// 3. 测试 validateSquadResult 门禁拦截

	// 3a. 违规分派：包含了禁派的 storage_expert
	badDispatchExclude := model.DiagnosisFinding{
		Summary:        "dispatching",
		Memory:         "planning",
		WorkflowAction: "dispatch",
		Assignments: []model.SquadAssignment{
			{RequestID: "req-1", AgentID: "storage_expert", Title: "Check disk", Instructions: "Check osd logs"},
		},
	}
	if err := ValidateSquadFinding(job, leaderIssue, badDispatchExclude); err == nil || !strings.Contains(err.Error(), "严禁分派智能体 storage_expert") {
		t.Fatalf("expected exclude agent error, got: %v", err)
	}

	// 3b. 违规分派：漏掉了必派的 network_expert
	badDispatchRequire := model.DiagnosisFinding{
		Summary:        "dispatching",
		Memory:         "planning",
		WorkflowAction: "dispatch",
		Assignments: []model.SquadAssignment{
			{RequestID: "req-1", AgentID: "leader", Title: "Leader subtask", Instructions: "Leader self plan"},
		},
	}
	if err := ValidateSquadFinding(job, leaderIssue, badDispatchRequire); err == nil || !strings.Contains(err.Error(), "必须分派智能体 network_expert") {
		t.Fatalf("expected require agent error, got: %v", err)
	}

	// 3c. 违规交付：有未满足的必派指令直接尝试 complete
	badComplete := model.DiagnosisFinding{
		Summary:        "trying to finish",
		Memory:         "done memory",
		WorkflowAction: "complete",
		AcceptanceChecks: []model.SquadAcceptanceCheck{
			{CriterionID: "C1", Status: "passed", Reason: "verified", EvidenceIssueIDs: []string{leaderIssue.ID}},
		},
	}
	if err := ValidateSquadFinding(job, leaderIssue, badComplete); err == nil || !strings.Contains(err.Error(), "存在未满足的人工专家分派强指令") {
		t.Fatalf("expected blocked complete error, got: %v", err)
	}

	// 3d. 合规分派：成功分派 network_expert
	goodDispatch := model.DiagnosisFinding{
		Summary:        "valid dispatching",
		Memory:         "planning valid",
		WorkflowAction: "dispatch",
		Assignments: []model.SquadAssignment{
			{RequestID: "req-net-1", AgentID: "network_expert", Title: "Check eth0", Instructions: "Inspect packet drops"},
		},
	}
	if err := ValidateSquadFinding(job, leaderIssue, goodDispatch); err != nil {
		t.Fatalf("expected valid dispatch, got error: %v", err)
	}

	// 4. 执行 CompleteSquad，验证指令流转为 applied
	job.Runs = append(job.Runs, model.DiagnosisRun{
		ID:         "run-dispatch-1",
		RuntimeID:  "rt-1",
		IssueID:    leaderIssue.ID,
		Status:     "running",
		LeaseUntil: now.Add(time.Hour),
		Deadline:   now.Add(time.Hour),
	})
	if err := CompleteSquad(job, "run-dispatch-1", "rt-1", goodDispatch, 0, now); err != nil {
		t.Fatalf("CompleteSquad failed: %v", err)
	}
	if job.SquadDirectives[0].Status != "applied" {
		t.Fatalf("expected directive status to be 'applied', got: %s", job.SquadDirectives[0].Status)
	}
	if job.SquadDirectives[0].AppliedAt.IsZero() {
		t.Fatal("expected AppliedAt to be set")
	}
}

func TestInjectSquadStage_BarrierAttachment(t *testing.T) {
	now := time.Now().UTC()
	job := newTestInterventionJob()

	// 模拟已存在一个 waiting_members 状态的队长节点
	leaderWaiting := model.DiagnosisIssue{
		ID:           "issue-leader-barrier",
		ParentID:     job.Issues[0].ID,
		Kind:         "squad_leader",
		Title:        "Waiting members",
		AgentID:      "leader",
		Status:       "todo",
		Phase:        "waiting_members",
		Dependencies: []string{"issue-existing-1"},
	}
	job.Issues = append(job.Issues, leaderWaiting)

	// 人工直接插单
	req := model.SquadInjectStageRequest{
		AgentID:      "network_expert",
		Component:    "network",
		Title:        "临时增加抓包分析",
		Instructions: "请分析 08:30:00 ~ 08:35:00 之间的 TCP 重传",
		WindowStart:  "2026-11-11 08:30:00",
		WindowEnd:    "2026-11-11 08:35:00",
		Author:       "sre_expert",
	}

	injected, err := InjectSquadStage(job, req, now)
	if err != nil {
		t.Fatalf("InjectSquadStage failed: %v", err)
	}
	if injected.AgentID != "network_expert" || injected.InjectedBy != "sre_expert" {
		t.Fatalf("unexpected injected stage attributes: %+v", injected)
	}
	if injected.WindowStart != "2026-11-11 08:30:00" || injected.WindowEnd != "2026-11-11 08:35:00" {
		t.Fatalf("time window mismatch: %s ~ %s", injected.WindowStart, injected.WindowEnd)
	}

	// 关键验证：队长节点的 Dependencies 必须包含新插入的 stage ID（屏障动态挂载）
	barrierLeader := Issue(job, "issue-leader-barrier")
	if barrierLeader == nil {
		t.Fatal("expected barrier leader issue to exist")
	}
	foundDep := false
	for _, dep := range barrierLeader.Dependencies {
		if dep == injected.ID {
			foundDep = true
			break
		}
	}
	if !foundDep {
		t.Fatalf("expected waiting leader dependencies to contain %s, got %v", injected.ID, barrierLeader.Dependencies)
	}
}

func TestSteerSquadStage_TodoInProgressAndDone(t *testing.T) {
	now := time.Now().UTC()
	job := newTestInterventionJob()

	// 1. 测试针对待执行 (todo) 阶段追加命令
	todoStage := model.DiagnosisIssue{
		ID:       "issue-todo-1",
		ParentID: job.Issues[0].ID,
		Kind:     "squad_member",
		AgentID:  "network_expert",
		Title:    "Network check",
		Question: "Original instructions",
		Status:   "todo",
	}
	job.Issues = append(job.Issues, todoStage)

	if err := SteerSquadStage(job, "issue-todo-1", "注意检查 MTU 大小", false, now, "sre_admin"); err != nil {
		t.Fatalf("SteerSquadStage on todo failed: %v", err)
	}
	stage := Issue(job, "issue-todo-1")
	if !strings.Contains(stage.Question, "注意检查 MTU 大小") {
		t.Fatalf("expected question to contain steered command, got: %s", stage.Question)
	}

	// 2. 测试针对进行中 (in_progress) 阶段发起抢占纠偏重跑 (preempt=true)
	inProgStage := model.DiagnosisIssue{
		ID:             "issue-prog-1",
		ParentID:       job.Issues[0].ID,
		Kind:           "squad_member",
		AgentID:        "storage_expert",
		Title:          "Storage scan",
		Question:       "Analyze all logs",
		Status:         "in_progress",
		MemoryEpoch:    1,
		MemoryRevision: 1,
	}
	job.Issues = append(job.Issues, inProgStage)

	if err := SteerSquadStage(job, "issue-prog-1", "方向错误，停止全量扫描，改为重点关注 osd.3 错误", true, now, "sre_admin"); err != nil {
		t.Fatalf("SteerSquadStage preempt failed: %v", err)
	}
	prog := Issue(job, "issue-prog-1")
	if prog.Status != "todo" || prog.Phase != "retry_queued" {
		t.Fatalf("expected stage to be reset to todo/retry_queued, got status=%s phase=%s", prog.Status, prog.Phase)
	}
	if prog.MemoryEpoch != 2 {
		t.Fatalf("expected MemoryEpoch incremented to 2, got epoch=%d", prog.MemoryEpoch)
	}
	if !strings.Contains(prog.Question, "重点关注 osd.3 错误") {
		t.Fatalf("expected question to contain preempt command, got: %s", prog.Question)
	}

	// 3. 测试针对已完成 (done) 阶段派生追加任务
	doneStage := model.DiagnosisIssue{
		ID:       "issue-done-1",
		ParentID: job.Issues[0].ID,
		Kind:     "squad_member",
		AgentID:  "network_expert",
		Title:    "Network report done",
		Question: "Check eth0",
		Status:   "done",
		Result: &model.DiagnosisFinding{
			Report: "Found some packet loss on eth0",
		},
	}
	job.Issues = append(job.Issues, doneStage)

	if err := SteerSquadStage(job, "issue-done-1", "请基于刚才的结果进一步排查网桥配置", false, now, "sre_admin"); err != nil {
		t.Fatalf("SteerSquadStage on done stage failed: %v", err)
	}
	// 验证生成了派生阶段
	lastIssue := job.Issues[len(job.Issues)-1]
	if lastIssue.Kind != "squad_member" || !strings.Contains(lastIssue.Title, "追加排查") {
		t.Fatalf("expected derived stage, got %+v", lastIssue)
	}
	if len(lastIssue.ArtifactIssueIDs) != 1 || lastIssue.ArtifactIssueIDs[0] != "issue-done-1" {
		t.Fatalf("expected derived stage to inherit artifact issue-done-1, got %v", lastIssue.ArtifactIssueIDs)
	}
}
