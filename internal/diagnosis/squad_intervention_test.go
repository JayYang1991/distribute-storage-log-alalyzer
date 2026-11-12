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

func TestSquadInjectAndSteer_BlockedAndDoneJob(t *testing.T) {
	now := time.Now().UTC()

	// 1. 测试在小队 blocked (阻塞) 状态下直接向专家插单
	jobBlocked := newTestInterventionJob()
	jobBlocked.Issues[0].Status = "blocked"
	jobBlocked.Issues[0].Phase = "human_input_required"
	jobBlocked.Issues[0].Error = "缺少关键日志权限，排查受阻"
	jobBlocked.Issues[1].Status = "done"
	jobBlocked.Issues[1].Phase = "completed"

	req := model.SquadInjectStageRequest{
		AgentID:      "network_expert",
		Component:    "network",
		Title:        "受阻状态下强制网络深入抓包",
		Instructions: "请执行抓包并验证丢包情况",
		Author:       "sre_operator",
	}
	injected, err := InjectSquadStage(jobBlocked, req, now)
	if err != nil {
		t.Fatalf("InjectSquadStage on blocked job failed: %v", err)
	}
	// 验证主任务自动解阻唤醒为 in_progress
	if jobBlocked.Issues[0].Status != "in_progress" || jobBlocked.Issues[0].Error != "" {
		t.Fatalf("expected job unblocked to in_progress with cleared error, got status=%s err=%s", jobBlocked.Issues[0].Status, jobBlocked.Issues[0].Error)
	}
	if injected.AgentID != "network_expert" || injected.InjectedBy != "sre_operator" {
		t.Fatalf("unexpected injected stage: %+v", injected)
	}
	// 验证由于之前没有 waiting 队长，系统自动配套生成了后续的 squad_leader 复核节点
	lastLeader := jobBlocked.Issues[len(jobBlocked.Issues)-1]
	if lastLeader.Kind != "squad_leader" || lastLeader.Phase != "waiting_members" || len(lastLeader.Dependencies) != 1 || lastLeader.Dependencies[0] != injected.ID {
		t.Fatalf("expected auto-appended review leader depending on injected child, got: %+v", lastLeader)
	}

	// 2. 测试在小队已交付 (done) 状态下向专家插单
	jobDone := newTestInterventionJob()
	jobDone.Issues[0].Status = "done"
	jobDone.Issues[0].Phase = "delivered"
	jobDone.Issues[1].Status = "done"
	jobDone.Issues[1].Phase = "completed"

	req2 := model.SquadInjectStageRequest{
		AgentID:      "storage_expert",
		Component:    "storage",
		Title:        "交付后补充验证存储慢请求",
		Instructions: "请复查 osd slow requests",
		Author:       "sre_lead",
	}
	injected2, err := InjectSquadStage(jobDone, req2, now)
	if err != nil {
		t.Fatalf("InjectSquadStage on done job failed: %v", err)
	}
	// 验证主任务从 done 唤醒为 in_progress
	if jobDone.Issues[0].Status != "in_progress" {
		t.Fatalf("expected done job awakened to in_progress, got %s", jobDone.Issues[0].Status)
	}
	// 验证配套追加了后置队长复核
	reviewLeaderDone := jobDone.Issues[len(jobDone.Issues)-1]
	if reviewLeaderDone.Kind != "squad_leader" || len(reviewLeaderDone.Dependencies) != 1 || reviewLeaderDone.Dependencies[0] != injected2.ID {
		t.Fatalf("expected review leader for done job injection, got: %+v", reviewLeaderDone)
	}

	// 3. 测试对已完成小队的队长 (squad_leader) 和 root 发起追问 (SteerSquadStage)
	jobSteerDone := newTestInterventionJob()
	jobSteerDone.Issues[0].Status = "done"
	jobSteerDone.Issues[0].Phase = "delivered"
	jobSteerDone.Issues[1].Status = "done"
	jobSteerDone.Issues[1].Phase = "completed"
	// 最后一个队长节点也是 done
	leaderDone := model.DiagnosisIssue{
		ID:       "issue-leader-done",
		ParentID: jobSteerDone.Issues[0].ID,
		Kind:     "squad_leader",
		Title:    "首轮交付总结",
		AgentID:  "leader",
		Status:   "done",
		Phase:    "completed",
	}
	jobSteerDone.Issues = append(jobSteerDone.Issues, leaderDone)

	// 对已完成队长节点追问
	if err := SteerSquadStage(jobSteerDone, "issue-leader-done", "交付结论中对网络丢包原因未给出定论，请队长继续深入协调排查", false, now, "sre_admin"); err != nil {
		t.Fatalf("SteerSquadStage on done leader failed: %v", err)
	}
	// 验证主任务唤醒为 in_progress
	if jobSteerDone.Issues[0].Status != "in_progress" {
		t.Fatalf("expected job awakened, got %s", jobSteerDone.Issues[0].Status)
	}
	// 验证追加了新的队长协调节点
	steerLeader := jobSteerDone.Issues[len(jobSteerDone.Issues)-1]
	if steerLeader.Kind != "squad_leader" || !strings.Contains(steerLeader.Title, "深入排查") || steerLeader.Status != "todo" {
		t.Fatalf("expected new leader continuation stage, got %+v", steerLeader)
	}

	// 4. 测试对 blocked (受阻) 状态下的 squad_member 专家阶段发起追问派生
	jobMemberBlocked := newTestInterventionJob()
	jobMemberBlocked.Issues[0].Status = "blocked"
	jobMemberBlocked.Issues[1].Status = "done"
	jobMemberBlocked.Issues[1].Phase = "completed"
	blockedMember := model.DiagnosisIssue{
		ID:        "issue-net-blocked",
		ParentID:  jobMemberBlocked.Issues[0].ID,
		Kind:      "squad_member",
		AgentID:   "network_expert",
		Component: "network",
		Title:     "排查网络超时",
		Status:    "blocked",
		Error:     "网卡数据采集被阻断",
	}
	jobMemberBlocked.Issues = append(jobMemberBlocked.Issues, blockedMember)

	if err := SteerSquadStage(jobMemberBlocked, "issue-net-blocked", "改用备用抓包工具继续排查", false, now, "sre_admin"); err != nil {
		t.Fatalf("SteerSquadStage on blocked member failed: %v", err)
	}
	if jobMemberBlocked.Issues[0].Status != "in_progress" {
		t.Fatalf("expected member blocked job awakened to in_progress, got %s", jobMemberBlocked.Issues[0].Status)
	}
	// 验证派生了新专家阶段与后置队长复核阶段
	derivedMember := jobMemberBlocked.Issues[len(jobMemberBlocked.Issues)-2]
	if derivedMember.Kind != "squad_member" || !strings.Contains(derivedMember.Title, "追加排查") {
		t.Fatalf("expected derived member stage, got %+v", derivedMember)
	}
	finalLeader := jobMemberBlocked.Issues[len(jobMemberBlocked.Issues)-1]
	if finalLeader.Kind != "squad_leader" || len(finalLeader.Dependencies) != 1 || finalLeader.Dependencies[0] != derivedMember.ID {
		t.Fatalf("expected final review leader depending on derived member, got %+v", finalLeader)
	}
}
