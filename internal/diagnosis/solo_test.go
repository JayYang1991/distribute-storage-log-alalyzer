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

func TestSoloHistoricalFollowUpDoesNotTimeoutOnCreatedAt(t *testing.T) {
	cfg := soloTestConfig()
	now := time.Now().UTC()

	job, err := NewSoloJob("alice", "历史会话续问测试", "首轮检查", "outsider", "", cfg)
	if err != nil {
		t.Fatalf("NewSoloJob failed: %v", err)
	}
	// Backdate job creation well past default 4h JobTimeout
	oldTime := now.Add(-12 * time.Hour)
	job.CreatedAt = oldTime
	job.Issues[0].StartedAt = oldTime
	job.Issues[1].QueuedAt = oldTime
	job.SoloTurns[0].CreatedAt = oldTime

	run1, err := Claim(job, "builtin", oldTime.Add(time.Second))
	if err != nil || run1 == nil {
		t.Fatalf("Claim turn 1 failed: %v", err)
	}
	if err := Complete(job, run1.ID, "builtin", model.DiagnosisFinding{
		Summary: "第1轮结论",
		Report:  "第1轮已完成",
	}, 0, oldTime.Add(5*time.Second)); err != nil {
		t.Fatalf("Complete turn 1 failed: %v", err)
	}

	// Follow-up appended 12 hours later must NOT be killed by MaintainQueues on CreatedAt
	turn2, err := SendSoloTurn(job, "12小时后追加提问", now, "alice", false)
	if err != nil {
		t.Fatalf("SendSoloTurn failed: %v", err)
	}
	if MaintainQueues(job, now.Add(2*time.Second), func(model.DiagnosisAgent) string { return "" }) {
		t.Fatalf("expected historical follow-up not to trigger queue mutation before timeout, root=%+v turn=%+v", job.Issues[0], job.SoloTurns[1])
	}
	if job.Issues[0].Status != "in_progress" || job.SoloTurns[1].Status != "queued" || turn2.Turn != 2 {
		t.Fatalf("expected follow-up to stay in_progress/queued, got root=%q turn2=%+v", job.Issues[0].Status, job.SoloTurns[1])
	}

	run2, err := Claim(job, "builtin", now.Add(3*time.Second))
	if err != nil || run2 == nil {
		t.Fatalf("Claim turn 2 failed: %v", err)
	}
	if err := Complete(job, run2.ID, "builtin", model.DiagnosisFinding{
		Summary: "第2轮结论",
		Report:  "12小时后追问已正常回复",
	}, 0, now.Add(5*time.Second)); err != nil {
		t.Fatalf("Complete turn 2 failed: %v", err)
	}

	// Verify per-turn timeout applies cleanly to Turn 3 if Turn 3 itself runs longer than GetJobTimeout()
	if _, err := SendSoloTurn(job, "测试单轮超时", now.Add(10*time.Second), "alice", false); err != nil {
		t.Fatalf("SendSoloTurn turn 3 failed: %v", err)
	}
	run3, err := Claim(job, "builtin", now.Add(11*time.Second))
	if err != nil || run3 == nil {
		t.Fatalf("Claim turn 3 failed: %v", err)
	}
	turnTimeoutAt := now.Add(11*time.Second + job.Config.GetJobTimeout() + time.Minute)
	if !MaintainQueues(job, turnTimeoutAt, func(model.DiagnosisAgent) string { return "" }) {
		t.Fatal("expected MaintainQueues to time out active turn 3 when per-turn timeout exceeded")
	}
	if job.SoloTurns[2].Status != "failed" || !strings.Contains(job.SoloTurns[2].Error, "单轮最大时限") {
		t.Fatalf("expected turn 3 synced failed with per-turn timeout error, got %+v", job.SoloTurns[2])
	}
	if job.Issues[0].Status != "blocked" || job.Issues[3].Status != "failed" || job.Runs[2].Status != "cancelled" {
		t.Fatalf("expected blocked root / failed issue / cancelled run, got root=%q iss=%q run=%q", job.Issues[0].Status, job.Issues[3].Status, job.Runs[2].Status)
	}
	if len(job.Problems) == 0 || job.Problems[len(job.Problems)-1].Code != "solo_turn_timeout" {
		t.Fatalf("expected solo_turn_timeout problem recorded, got %+v", job.Problems)
	}
}

func TestSoloQueueTimeoutAndReapSyncSoloTurn(t *testing.T) {
	cfg := soloTestConfig()
	now := time.Now().UTC()

	job, err := NewSoloJob("alice", "排队超时与重试同步测试", "question 1", "outsider", "", cfg)
	if err != nil {
		t.Fatalf("NewSoloJob failed: %v", err)
	}
	//Unavailable runtime immediately records warning problem at T+1s without failing yet
	if !MaintainQueues(job, now.Add(time.Second), func(model.DiagnosisAgent) string { return "宿主机客户端离线" }) {
		t.Fatal("expected immediate solo_runtime_unavailable warning recorded")
	}
	if len(job.Problems) == 0 || job.Problems[len(job.Problems)-1].Code != "solo_runtime_unavailable" {
		t.Fatalf("expected solo_runtime_unavailable problem, got %+v", job.Problems)
	}
	if job.SoloTurns[0].Status != "queued" || job.Issues[0].Status != "in_progress" {
		t.Fatalf("expected job still queued at T+1s, got root=%q turn=%q", job.Issues[0].Status, job.SoloTurns[0].Status)
	}

	// After 30s unavailable, queue timeout fails Turn 1 and syncs SoloTurn (never leaving turn stuck in queued)
	if !MaintainQueues(job, now.Add(35*time.Second), func(model.DiagnosisAgent) string { return "宿主机客户端离线" }) {
		t.Fatal("expected MaintainQueues to fail solo turn on queue timeout")
	}
	if job.SoloTurns[0].Status != "failed" || !strings.Contains(job.SoloTurns[0].Error, "宿主机客户端离线") {
		t.Fatalf("expected SoloTurn failed with offline reason, got %+v", job.SoloTurns[0])
	}
	if job.Issues[0].Status != "blocked" || job.Issues[1].Status != "failed" {
		t.Fatalf("expected root=blocked and expert=failed, got root=%q expert=%q", job.Issues[0].Status, job.Issues[1].Status)
	}

	// Reap after 3 attempts also syncs SoloTurn to failed
	jobReap, err := NewSoloJob("alice", "租约重试耗尽同步", "q", "outsider", "", cfg)
	if err != nil {
		t.Fatal(err)
	}
	for attempt := 0; attempt < 3; attempt++ {
		r, claimErr := Claim(jobReap, "builtin", now.Add(time.Duration(attempt)*time.Minute))
		if claimErr != nil || r == nil {
			t.Fatalf("claim attempt %d failed: %v", attempt+1, claimErr)
		}
		Reap(jobReap, r.LeaseUntil.Add(time.Second))
	}
	if jobReap.Issues[1].Status != "blocked" || jobReap.SoloTurns[0].Status != "failed" || !strings.Contains(jobReap.SoloTurns[0].Error, "重试次数已耗尽") {
		t.Fatalf("expected 3rd Reap to mark SoloTurn failed, got iss=%+v turn=%+v", jobReap.Issues[1], jobReap.SoloTurns[0])
	}
}

func TestReconcileSoloStateHealsCorruptedHistoricalJob(t *testing.T) {
	cfg := soloTestConfig()
	now := time.Now().UTC()
	job, err := NewSoloJob("alice", "历史损坏状态自愈", "first q", "outsider", "", cfg)
	if err != nil {
		t.Fatal(err)
	}
	run1, _ := Claim(job, "builtin", now.Add(-6*time.Hour))
	_ = Complete(job, run1.ID, "builtin", model.DiagnosisFinding{Summary: "首轮完成", Report: "首轮正文"}, 0, now.Add(-6*time.Hour+time.Second))

	if _, err := SendSoloTurn(job, "追问导致旧版超时", now, "alice", false); err != nil {
		t.Fatal(err)
	}
	// Simulate the exact legacy corruption bug: root failed with timeout, issue cancelled, turn stuck queued
	job.Issues[0].Status = "failed"
	job.Issues[0].Phase = "timeout"
	job.Issues[0].Error = "诊断任务执行超过最大总时限 (4h0m0s)，已超时终止"
	job.Issues[2].Status = "cancelled"
	job.Issues[2].Phase = "job_timeout"
	job.UpdatedAt = now.Add(time.Second)

	if !ReconcileSoloState(job) {
		t.Fatal("expected ReconcileSoloState to report changes")
	}
	if job.SoloTurns[1].Status != "cancelled" || !strings.Contains(job.SoloTurns[1].Error, "已超时终止") {
		t.Fatalf("expected turn 2 reconciled to cancelled with root error, got %+v", job.SoloTurns[1])
	}

	// User can subsequently append Turn 3 cleanly
	turn3, err := SendSoloTurn(job, "继续分析", now.Add(2*time.Second), "alice", false)
	if err != nil {
		t.Fatalf("SendSoloTurn after self-heal failed: %v", err)
	}
	if turn3.Turn != 3 || job.Issues[0].Status != "in_progress" {
		t.Fatalf("expected turn 3 queued and root active, got turn=%+v root=%q", turn3, job.Issues[0].Status)
	}
}

func TestSoloMalformedToolEnvelopeNotPersistedAsReport(t *testing.T) {
	codec := &soloTextOrJSONCodec{allowTools: true}

	// Exact incident payload: unknown params (archive_id/include_files) + trailing </parameter>.
	incidentPayload := `{"tool":{"name":"get_archive_version","archive_id":"arc_1798507096954652450","include_files":true},"memory":"请求归档包文件明细/清单"}</parameter>`
	if step, err := codec.Decode(incidentPayload); err == nil || step != nil {
		t.Fatalf("expected decode error for invalid get_archive_version envelope, got step=%+v err=%v", step, err)
	}

	// Truncated/broken JSON tool envelope must also be rejected (not silently repaired into a narrower valid call).
	for _, brokenEnvelope := range []string{
		`{"tool":{"name":"get_archive_version","include_files":true</parameter>`,
		`{"tool":{"include_files":true</parameter>`,
	} {
		if step, err := codec.Decode(brokenEnvelope); err == nil || step != nil {
			t.Fatalf("expected decode error for truncated tool envelope %q, got step=%+v err=%v", brokenEnvelope, step, err)
		}
	}

	// Verify solo-specific correction & budget warnings mention Markdown output and forbid </parameter>.
	if corr := codec.FormatInvalidCorrection(nil, "tool"); !strings.Contains(corr, "</parameter>") || !strings.Contains(corr, "Markdown") {
		t.Fatalf("expected solo FormatInvalidCorrection to forbid </parameter> and mention Markdown, got %q", corr)
	}
	if warn := codec.FormatBudgetLimitWarning(); !strings.Contains(warn, "</parameter>") || !strings.Contains(warn, "Markdown") {
		t.Fatalf("expected solo FormatBudgetLimitWarning to forbid </parameter> and mention Markdown, got %q", warn)
	}

	// Verify Execute feeds the decode error back and lets the model recover with a clean final report.
	cfg := soloTestConfig()
	job, err := NewSoloJob("admin", "排查抓包", "分析归档", "storage", "arc-1", cfg)
	if err != nil {
		t.Fatalf("NewSoloJob failed: %v", err)
	}
	run, err := Claim(job, "builtin", time.Now().UTC(), []string{"builtin"})
	if err != nil {
		t.Fatalf("Claim failed: %v", err)
	}
	task := MakeTask(job, *run)
	turn := 0
	var sawFeedback bool
	finding, err := Execute(context.Background(), task, func(ctx context.Context, sys, prompt string) (string, error) {
		turn++
		if turn == 1 {
			return incidentPayload, nil
		}
		if strings.Contains(prompt, "invalid tool call envelope") {
			sawFeedback = true
		}
		return "已完成分析：归档为 Generic 且未发现有效抓包证据。", nil
	}, func(ctx context.Context, req ToolRequest) (json.RawMessage, error) {
		return nil, nil
	}, func(string, string, ...string) error { return nil })
	if err != nil {
		t.Fatalf("Execute failed after recovery: %v", err)
	}
	if !sawFeedback {
		t.Fatal("expected Execute to feed invalid tool envelope error back to model on next turn")
	}
	if strings.Contains(finding.Report, "</parameter>") || strings.Contains(finding.Report, `"tool"`) {
		t.Fatalf("final report must not contain raw tool envelope or XML tag, got %q", finding.Report)
	}
}

func TestSoloRemoteExposesDiscoveryTools(t *testing.T) {
	cfg := soloTestConfig()
	cfg.Agents[0].Executor = "remote"
	cfg.Agents[0].RuntimeIDs = []string{"rt-remote"}
	job, err := NewSoloJob("admin", "远程排查", "查看归档文件并分析", "storage", "arc-remote-1", cfg)
	if err != nil {
		t.Fatalf("NewSoloJob failed: %v", err)
	}
	task := MakeTask(job, model.DiagnosisRun{IssueID: job.Issues[1].ID})
	for _, want := range []string{"list_directory", "find_files", "list_tools", "get_archive_version", "request_log_materialization", "register_local_evidence"} {
		if FindTool(task.Tools, want) == nil {
			t.Errorf("expected remote solo task with archive to expose tool %q", want)
		}
	}
	verTool := FindTool(task.Tools, "get_archive_version")
	if verTool == nil || !strings.Contains(verTool.Description, "list_directory") || !strings.Contains(verTool.Description, "不接受任何参数") {
		t.Errorf("expected get_archive_version description to clarify no-params and point to list_directory, got %+v", verTool)
	}
	// Every zero-parameter tool in ToolCatalog must explicitly note it accepts no parameters.
	for _, def := range ToolCatalog() {
		if len(def.Parameters) == 0 && !strings.Contains(def.Description, "不接受任何参数") {
			t.Errorf("zero-parameter tool %q should explicitly document 不接受任何参数, got %q", def.Name, def.Description)
		}
	}
}

func TestExtractReportSummaryAndPromptGuidance(t *testing.T) {
	// 1. Report starting with H1 title and having a ## 结论摘要 section.
	reportWithSection := strings.Join([]string{
		"# 抓包.7z 丢包原因分析（操作系统视角）",
		"",
		"- 归档：arc_123",
		"- 时间：2026-12-29",
		"",
		"## 结论摘要",
		"结论为 **probable**：18:46:29 出现 1ms 微突发导致网卡 RX Ring 溢出，rx_discards_phy 同步增长，TCP 重传突增至 183 次/秒。",
		"建议优先核查并调大网卡 Ring Buffer 与 softnet_backlog。",
		"",
		"## 详细证据",
		"| 编号 | 指标 |",
		"| --- | --- |",
		"| E1 | rx_discards_phy +42 |",
	}, "\n")
	got := soloSummaryFromReport(reportWithSection)
	if strings.Contains(got, "抓包.7z 丢包原因分析（操作系统视角）") {
		t.Fatalf("expected summary to skip H1 title, got %q", got)
	}
	if !strings.Contains(got, "18:46:29 出现 1ms 微突发") || !strings.Contains(got, "183 次/秒") {
		t.Fatalf("expected summary to extract conclusion section body, got %q", got)
	}

	// 2. Report without summary heading skips leading title and metadata lines.
	reportNoSection := strings.Join([]string{
		"# 网络丢包排查报告",
		"归档：arc_456",
		"---",
		"",
		"现场抓包显示 18:46:29 存在瞬时带宽尖峰，超出队列处理能力并触发重传。",
		"",
		"## 后续命令",
		"```bash",
		"ethtool -g eth0",
		"```",
	}, "\n")
	got2 := ExtractReportSummary(reportNoSection)
	if strings.Contains(got2, "网络丢包排查报告") || strings.Contains(got2, "归档：") {
		t.Fatalf("expected leading title and metadata skipped, got %q", got2)
	}
	if !strings.Contains(got2, "瞬时带宽尖峰") {
		t.Fatalf("expected first substantive paragraph extracted, got %q", got2)
	}

	// 3. Single-line report fallback still returns content.
	if got3 := ExtractReportSummary("# 简短结论"); got3 != "简短结论" {
		t.Fatalf("expected degenerate single-line fallback, got %q", got3)
	}

	// 4. Solo and Squad prompts explicitly require concise executive summary.
	if !strings.Contains(soloExecutorInstructions, "## 结论摘要") {
		t.Fatalf("expected soloExecutorInstructions to require ## 结论摘要")
	}
	if !strings.Contains(squadLeaderExecutorInstructions, "150~400 字") {
		t.Fatalf("expected squadLeaderExecutorInstructions to specify summary length and elements")
	}
	if !strings.Contains(squadMemberExecutorInstructions, "勿只写标题") {
		t.Fatalf("expected squadMemberExecutorInstructions to warn against title-only summary")
	}
}
