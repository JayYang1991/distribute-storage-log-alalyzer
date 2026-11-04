package diagnosis

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func TestUnwrapToolParams(t *testing.T) {
	// 1. Nested params with fields
	nested := []byte(`{"name":"list_directory","params":{"limit":100,"offset":0}}`)
	unwrapped := unwrapToolParams(nested)
	var req ToolRequest
	if err := json.Unmarshal(unwrapped, &req); err != nil {
		t.Fatalf("failed to unmarshal unwrapped tool params: %v", err)
	}
	if req.Name != "list_directory" || req.Limit != 100 || req.Offset != 0 {
		t.Fatalf("unexpected unmarshaled req: %+v", req)
	}

	// 2. Empty params: {"params":{}} (as codeagent sent in Turn 1)
	emptyParams := []byte(`{"name":"list_directory","params":{}}`)
	var emptyReq ToolRequest
	if err := json.Unmarshal(emptyParams, &emptyReq); err != nil {
		t.Fatalf("failed to unmarshal empty params tool request: %v", err)
	}
	if emptyReq.Name != "list_directory" {
		t.Fatalf("unexpected empty req: %+v", emptyReq)
	}

	// 3. Nested "parameters": {"path":"ceph"}
	nestedParameters := []byte(`{"name":"list_directory","parameters":{"path":"ceph"}}`)
	var paramReq ToolRequest
	if err := json.Unmarshal(nestedParameters, &paramReq); err != nil {
		t.Fatalf("failed to unmarshal parameters tool request: %v", err)
	}
	if paramReq.Name != "list_directory" || paramReq.Path != "ceph" {
		t.Fatalf("unexpected param req: %+v", paramReq)
	}
}

func TestExtractEnvelopeJSON(t *testing.T) {
	// Case 1: Conversational CoT text before JSON (Turn 1 from user log)
	cotTurn1 := `I must not use Bash — the platform protocol expects direct JSON tool calls. Let me invoke the archive browser.

{"tool":{"name":"list_directory","params":{}}}`
	res1 := extractEnvelopeJSON(cotTurn1)
	var env1 struct {
		Tool *ToolRequest `json:"tool"`
	}
	if err := json.Unmarshal(res1, &env1); err != nil || env1.Tool == nil || env1.Tool.Name != "list_directory" {
		t.Fatalf("Case 1 failed: %v, extracted=%s", err, string(res1))
	}

	// Case 2: Conversational text with memory (Turn 2 from user log)
	cotTurn2 := `Understood — the correct format is {"tool":{"name":"...", ...params}} with parameters directly in the tool object. Let me explore the archive.

{"tool":{"name":"list_directory"},"memory":"Listing authorized archive root to identify available logs for block device IO error analysis."}`
	res2 := extractEnvelopeJSON(cotTurn2)
	var env2 struct {
		Tool   *ToolRequest `json:"tool"`
		Memory string       `json:"memory"`
	}
	if err := json.Unmarshal(res2, &env2); err != nil || env2.Tool == nil || env2.Tool.Name != "list_directory" || env2.Memory == "" {
		t.Fatalf("Case 2 failed: %v, extracted=%s", err, string(res2))
	}

	// Case 3: Double opening braces (Turn 3 from user log)
	cotTurn3 := `{{"tool":{"name":"list_directory","limit":100,"offset":0}}`
	res3 := extractEnvelopeJSON(cotTurn3)
	var env3 struct {
		Tool *ToolRequest `json:"tool"`
	}
	if err := json.Unmarshal(res3, &env3); err != nil || env3.Tool == nil || env3.Tool.Limit != 100 {
		t.Fatalf("Case 3 failed: %v, extracted=%s", err, string(res3))
	}

	// Case 4: Markdown fenced JSON
	fenced := "```json\n{\"result\":{\"summary\":\"all good\",\"verdict\":\"supported\"}}\n```\nHope this helps!"
	res4 := extractEnvelopeJSON(fenced)
	var env4 struct {
		Result *model.DiagnosisFinding `json:"result"`
	}
	if err := json.Unmarshal(res4, &env4); err != nil || env4.Result == nil || env4.Result.Summary != "all good" {
		t.Fatalf("Case 4 failed: %v, extracted=%s", err, string(res4))
	}

	// Case 5: Trailing commas in object and array
	trailingCommas := `{"result":{"summary":"plan ready","workflow_action":"plan","acceptance_criteria":[{"id":"C1","description":"test, with comma } inside string","verification":"verify method",},],"memory":"done",},}`
	res5 := extractEnvelopeJSON(trailingCommas)
	var env5 struct {
		Result *model.DiagnosisFinding `json:"result"`
	}
	if err := json.Unmarshal(res5, &env5); err != nil || env5.Result == nil || len(env5.Result.AcceptanceCriteria) != 1 {
		t.Fatalf("Case 5 trailing commas failed: %v, extracted=%s", err, string(res5))
	}

	// Case 6: Markdown fenced JSON with trailing commas and unclosed fence
	fencedWithTrailing := "```json\n{\"result\":{\"summary\":\"unclosed with trailing\",\"workflow_action\":\"plan\",}}\n"
	res6 := extractEnvelopeJSON(fencedWithTrailing)
	var env6 struct {
		Result *model.DiagnosisFinding `json:"result"`
	}
	if err := json.Unmarshal(res6, &env6); err != nil || env6.Result == nil || env6.Result.Summary != "unclosed with trailing" {
		t.Fatalf("Case 6 unclosed fence with trailing comma failed: %v, extracted=%s", err, string(res6))
	}

	// Case 7: Markdown fenced JSON with syntax error inside does not bleed backticks into error
	brokenFenced := "```json\n{\"result\": bad-syntax\n```"
	res7 := extractEnvelopeJSON(brokenFenced)
	err7 := json.Unmarshal(res7, &env6)
	if err7 == nil {
		t.Fatalf("expected error on broken syntax, got nil")
	}
	if strings.Contains(err7.Error(), "invalid character '`'") {
		t.Fatalf("broken markdown must not expose backtick error: %v", err7)
	}

	// Case 8: Truncated JSON inside report string auto-repairs
	truncatedReport := `{"result":{"summary":"完成复核","workflow_action":"complete","acceptance_checks":[{"criterion_id":"C1","status":"passed","reason":"验证通过"}],"report":"### 深度排查报告\n1. 节点网络闪断导致连接重试\n2. 存储降级`
	res8 := extractEnvelopeJSON(truncatedReport)
	var env8 struct {
		Result *model.DiagnosisFinding `json:"result"`
	}
	if err := json.Unmarshal(res8, &env8); err != nil || env8.Result == nil || env8.Result.Summary != "完成复核" || len(env8.Result.AcceptanceChecks) != 1 {
		t.Fatalf("Case 8 truncated report failed: %v, extracted=%s", err, string(res8))
	}
	if !strings.Contains(env8.Result.Report, "存储降级") {
		t.Fatalf("Case 8 report truncated text missing: %s", env8.Result.Report)
	}

	// Case 9: Direct unwrapped finding is automatically wrapped into result
	directFinding := `{"summary":"排查完成","workflow_action":"complete","acceptance_checks":[{"criterion_id":"C1","status":"passed","reason":"符合要求"}],"report":"交付总结","memory":"已办结"}`
	res9 := extractEnvelopeJSON(directFinding)
	var env9 struct {
		Result *model.DiagnosisFinding `json:"result"`
	}
	if err := json.Unmarshal(res9, &env9); err != nil || env9.Result == nil || env9.Result.Summary != "排查完成" || env9.Result.WorkflowAction != "complete" {
		t.Fatalf("Case 9 direct finding failed: %v, extracted=%s", err, string(res9))
	}

	// Case 10: Thinking tags (<think>...</think>) stripped cleanly
	thinking := "<think>\nI need to check C1 and C2 criteria and provide a complete review report.\nThe tool read_squad_tasks showed all children are done.\n</think>\n```json\n{\"result\":{\"summary\":\"思考后输出结果\",\"workflow_action\":\"complete\",\"acceptance_checks\":[{\"criterion_id\":\"C1\",\"status\":\"passed\",\"reason\":\"通过\"}],\"report\":\"详细结论\"}}\n```\nHope this is helpful."
	res10 := extractEnvelopeJSON(thinking)
	var env10 struct {
		Result *model.DiagnosisFinding `json:"result"`
	}
	if err := json.Unmarshal(res10, &env10); err != nil || env10.Result == nil || env10.Result.Summary != "思考后输出结果" {
		t.Fatalf("Case 10 thinking tags failed: %v, extracted=%s", err, string(res10))
	}

	// Case 11: Truncated with dangling comma or key inside array
	truncatedArray := `{"result":{"summary":"部分检查项","workflow_action":"complete","acceptance_checks":[{"criterion_id":"C1","status":"passed","reason":"验证正常"}, {"criterion_id":`
	res11 := extractEnvelopeJSON(truncatedArray)
	var env11 struct {
		Result *model.DiagnosisFinding `json:"result"`
	}
	if err := json.Unmarshal(res11, &env11); err != nil || env11.Result == nil || len(env11.Result.AcceptanceChecks) != 1 {
		t.Fatalf("Case 11 truncated array failed: %v, extracted=%s", err, string(res11))
	}

	// Case 12: Truncated with newline and open brace across elements (must not synthesize empty {})
	truncatedOpenBrace := "{\"result\":{\"summary\":\"制定验收标准\",\"memory\":\"已规划\",\"workflow_action\":\"plan\",\"acceptance_criteria\":[{\"id\":\"C6\",\"description\":\"提出可验证根因\",\"verification\":\"日志行号\"},\n  {\n"
	res12 := extractEnvelopeJSON(truncatedOpenBrace)
	var env12 struct {
		Result *model.DiagnosisFinding `json:"result"`
	}
	if err := json.Unmarshal(res12, &env12); err != nil || env12.Result == nil || len(env12.Result.AcceptanceCriteria) != 1 {
		t.Fatalf("Case 12 truncated open brace failed: %v, extracted=%s", err, string(res12))
	}
	if env12.Result.AcceptanceCriteria[0].ID != "C6" {
		t.Fatalf("Case 12 expected C6, got %s", env12.Result.AcceptanceCriteria[0].ID)
	}

	// Case 13: Truncated inside element string: repaired JSON parses, but C7 is missing verification and flagged by checkIncompleteResult
	truncatedInElement := "{\"result\":{\"summary\":\"制定验收标准\",\"memory\":\"已规划\",\"workflow_action\":\"plan\",\"acceptance_criteria\":[{\"id\":\"C6\",\"description\":\"提出可验证根因\",\"verification\":\"日志行号\"},\n  {\"id\":\"C7\",\"description\":\"半截目标"
	res13 := extractEnvelopeJSON(truncatedInElement)
	var env13 struct {
		Result *model.DiagnosisFinding `json:"result"`
	}
	if err := json.Unmarshal(res13, &env13); err != nil || env13.Result == nil || len(env13.Result.AcceptanceCriteria) != 2 {
		t.Fatalf("Case 13 truncated in element failed: %v, extracted=%s", err, string(res13))
	}
	if env13.Result.AcceptanceCriteria[1].Verification != "" {
		t.Fatalf("Case 13 expected empty verification for truncated C7, got: %s", env13.Result.AcceptanceCriteria[1].Verification)
	}
	planTask := Task{Kind: "squad", Issue: model.DiagnosisIssue{Kind: "squad_leader"}}
	if reason := checkIncompleteResult(planTask, env13.Result); !strings.Contains(reason, "残缺项") {
		t.Fatalf("expected checkIncompleteResult to reject truncated criterion, got: %s", reason)
	}

	// Case 14: Top-level memory envelope
	topLevelMem := `{"result":{"summary":"制定验收标准","workflow_action":"plan","acceptance_criteria":[{"id":"C1","description":"目标1","verification":"方法1"}]},"memory":"顶层记忆"}`
	res14 := extractEnvelopeJSON(topLevelMem)
	var env14 struct {
		Result *model.DiagnosisFinding `json:"result"`
		Memory string                  `json:"memory"`
	}
	if err := json.Unmarshal(res14, &env14); err != nil || env14.Memory != "顶层记忆" {
		t.Fatalf("Case 14 top-level memory failed: %v, extracted=%s", err, string(res14))
	}
}

func TestSanitizeJSONTrailingCommas(t *testing.T) {
	input := `{"a": 1, "b": [1, 2, ], "c": {"d": "hello, } world", "e": "quote \" inside, }", }, }`
	expected := `{"a": 1, "b": [1, 2 ], "c": {"d": "hello, } world", "e": "quote \" inside, }" } }`
	got := sanitizeJSONTrailingCommas(input)
	if got != expected {
		t.Fatalf("expected:\n%s\ngot:\n%s", expected, got)
	}
	var probe map[string]any
	if err := json.Unmarshal([]byte(got), &probe); err != nil {
		t.Fatalf("sanitized json failed to unmarshal: %v\njson: %s", err, got)
	}
}

func TestExecuteWithToolLogging(t *testing.T) {
	task := Task{
		JobID: "job-1",
		Issue: model.DiagnosisIssue{ID: "issue-1", Kind: "component"},
		Run:   model.DiagnosisRun{ID: "run-1", Deadline: time.Now().Add(time.Minute)},
		Agent: model.DiagnosisAgent{ID: "expert-1", Instructions: "test"},
		Tools: ToolCatalog(),
	}

	step := 0
	complete := func(ctx context.Context, system, prompt string) (string, error) {
		step++
		if step == 1 {
			return `Let me check files first:
{"tool":{"name":"list_directory","params":{"path":""}},"memory":"Listing files"}`, nil
		}
		return `{"result":{"summary":"Diagnosis complete: healthy","verdict":"supported","memory":"Done."}}`, nil
	}

	tool := func(ctx context.Context, req ToolRequest) (json.RawMessage, error) {
		if req.Name != "list_directory" {
			t.Fatalf("unexpected tool name: %s", req.Name)
		}
		return json.RawMessage(`{"files":["ceph.log","messages"]}`), nil
	}

	var logs []string
	checkpoint := func(memory, phase string, logChunk ...string) error {
		if len(logChunk) > 0 && logChunk[0] != "" {
			logs = append(logs, logChunk[0])
		}
		return nil
	}

	finding, err := Execute(context.Background(), task, complete, tool, checkpoint)
	if err != nil {
		t.Fatalf("Execute failed: %v", err)
	}
	if finding.Verdict != "supported" {
		t.Fatalf("unexpected verdict: %s", finding.Verdict)
	}

	allLogs := strings.Join(logs, "")
	if !strings.Contains(allLogs, "[TOOL CALL] list_directory") {
		t.Fatalf("expected [TOOL CALL] in logs, got:\n%s", allLogs)
	}
	if !strings.Contains(allLogs, "[TOOL RESULT] list_directory") {
		t.Fatalf("expected [TOOL RESULT] in logs, got:\n%s", allLogs)
	}
}

func TestSquadLeaderAndMemberDistinctInstructions(t *testing.T) {
	leaderTask := Task{
		Kind: "squad",
		Issue: model.DiagnosisIssue{
			ID:   "issue-leader",
			Kind: "squad_leader",
		},
		Agent: model.DiagnosisAgent{
			ID:   "leader",
			Name: "Squad Leader",
		},
	}

	memberTask := Task{
		Kind: "squad",
		Issue: model.DiagnosisIssue{
			ID:   "issue-member",
			Kind: "squad_member",
		},
		Agent: model.DiagnosisAgent{
			ID:   "worker",
			Name: "Worker Agent",
		},
	}

	var leaderSystem string
	_, _ = Execute(context.Background(), leaderTask, func(ctx context.Context, system, prompt string) (string, error) {
		leaderSystem = system
		return `{"result":{"summary":"done","memory":"done","workflow_action":"complete"}}`, nil
	}, nil, nil)

	var memberSystem string
	_, _ = Execute(context.Background(), memberTask, func(ctx context.Context, system, prompt string) (string, error) {
		memberSystem = system
		return `{"result":{"summary":"done","memory":"done","workflow_action":"complete"}}`, nil
	}, nil, nil)

	if !strings.Contains(leaderSystem, "队长的【首轮执行】必须且仅能") {
		t.Errorf("expected leader system instructions to contain leader acceptance protocol, got: %s", leaderSystem)
	}
	if !strings.Contains(memberSystem, "你是由队长领导的通用小队工作流") {
		t.Errorf("expected member system instructions to contain member-specific instructions, got: %s", memberSystem)
	}
	if strings.Contains(memberSystem, "队长的【首轮执行】必须且仅能") {
		t.Errorf("member instructions should not contain leader first-turn mandate, got: %s", memberSystem)
	}
}

func TestSanitizeFindingArrays(t *testing.T) {
	finding := &model.DiagnosisFinding{
		Summary: "测试数据清洗",
		AcceptanceCriteria: []model.SquadAcceptanceCriterion{
			{ID: "C1", Description: "有效标准", Verification: "核对指标"},
			{ID: "", Description: "", Verification: ""}, // 空项应该被清洗
			{ID: "C2", Description: "另一有效标准", Verification: "检查日志"},
		},
		AcceptanceChecks: []model.SquadAcceptanceCheck{
			{CriterionID: "C1", Status: "passed", Reason: "全部正常"},
			{CriterionID: "", Status: "", Reason: ""}, // 空项应该被清洗
		},
		Assignments: []model.SquadAssignment{
			{RequestID: "req-1", Title: "排查任务", Instructions: "具体说明"},
			{RequestID: "", Title: "", Instructions: ""}, // 空项应该被清洗
		},
	}

	sanitizeFindingArrays(finding)

	if len(finding.AcceptanceCriteria) != 2 {
		t.Fatalf("expected 2 valid criteria, got %d", len(finding.AcceptanceCriteria))
	}
	if finding.AcceptanceCriteria[0].ID != "C1" || finding.AcceptanceCriteria[1].ID != "C2" {
		t.Errorf("unexpected criteria: %+v", finding.AcceptanceCriteria)
	}

	if len(finding.AcceptanceChecks) != 1 || finding.AcceptanceChecks[0].CriterionID != "C1" {
		t.Fatalf("expected 1 valid check, got %d", len(finding.AcceptanceChecks))
	}

	if len(finding.Assignments) != 1 || finding.Assignments[0].RequestID != "req-1" {
		t.Fatalf("expected 1 valid assignment, got %d", len(finding.Assignments))
	}
}

func TestCheckIncompleteResult(t *testing.T) {
	planTask := Task{
		Kind: "squad",
		Issue: model.DiagnosisIssue{
			ID:   "issue-lead",
			Kind: "squad_leader",
		},
		Squad: &SquadContext{
			Acceptance: &model.SquadAcceptance{Status: "planning", Criteria: nil},
		},
	}

	// 1. Missing summary
	if reason := checkIncompleteResult(planTask, &model.DiagnosisFinding{Memory: "m", WorkflowAction: "plan"}); !strings.Contains(reason, "summary") {
		t.Errorf("expected missing summary error, got: %s", reason)
	}

	// 2. Missing memory for squad
	if reason := checkIncompleteResult(planTask, &model.DiagnosisFinding{Summary: "s", WorkflowAction: "plan"}); !strings.Contains(reason, "memory") {
		t.Errorf("expected missing memory error, got: %s", reason)
	}

	// 3. Squad plan missing criteria
	if reason := checkIncompleteResult(planTask, &model.DiagnosisFinding{Summary: "s", Memory: "m", WorkflowAction: "plan"}); !strings.Contains(reason, "acceptance_criteria") {
		t.Errorf("expected missing criteria error, got: %s", reason)
	}

	// 4. Squad plan with incomplete criterion (empty verification)
	incompleteCritFinding := &model.DiagnosisFinding{
		Summary:        "s",
		Memory:         "m",
		WorkflowAction: "plan",
		AcceptanceCriteria: []model.SquadAcceptanceCriterion{
			{ID: "C1", Description: "desc", Verification: ""},
		},
	}
	if reason := checkIncompleteResult(planTask, incompleteCritFinding); !strings.Contains(reason, "残缺项") {
		t.Errorf("expected incomplete criterion error, got: %s", reason)
	}

	// 5. Squad plan complete and valid
	completePlanFinding := &model.DiagnosisFinding{
		Summary:        "s",
		Memory:         "m",
		WorkflowAction: "plan",
		AcceptanceCriteria: []model.SquadAcceptanceCriterion{
			{ID: "C1", Description: "desc", Verification: "ver"},
		},
	}
	if reason := checkIncompleteResult(planTask, completePlanFinding); reason != "" {
		t.Errorf("expected complete plan to pass check, got: %s", reason)
	}
}

func TestExecute_SquadPlanningTruncationRecovery(t *testing.T) {
	planTask := Task{
		Kind: "squad",
		Issue: model.DiagnosisIssue{
			ID:   "issue-lead",
			Kind: "squad_leader",
		},
		Squad: &SquadContext{
			Acceptance: &model.SquadAcceptance{Status: "planning", Criteria: nil},
		},
		Agent: model.DiagnosisAgent{ID: "leader", Name: "Leader"},
	}

	attempts := 0
	var receivedPromptTurn2 string
	finding, err := Execute(context.Background(), planTask, func(ctx context.Context, system, prompt string) (string, error) {
		attempts++
		if attempts == 1 {
			// First turn: model output is truncated during acceptance_criteria, omitting memory and closing brackets
			return `{"result":{"summary":"制定验收标准","workflow_action":"plan","acceptance_criteria":[{"id":"C1","description":"检查指标","verification":"Prometheus"},` + "\n  {\n", nil
		}
		// Second turn: prompt should contain correction about incomplete response
		receivedPromptTurn2 = prompt
		return `{"result":{"summary":"制定验收标准完整版","memory":"规划完成并冻结","workflow_action":"plan","acceptance_criteria":[{"id":"C1","description":"检查指标","verification":"Prometheus"}]}}`, nil
	}, nil, func(memory, phase string, logChunk ...string) error { return nil })

	if err != nil {
		t.Fatalf("expected successful recovery in Execute, got: %v", err)
	}
	if attempts != 2 {
		t.Fatalf("expected 2 attempts for recovery, got %d", attempts)
	}
	if finding.Summary != "制定验收标准完整版" || finding.Memory != "规划完成并冻结" || len(finding.AcceptanceCriteria) != 1 {
		t.Fatalf("unexpected finding: %+v", finding)
	}
	if !strings.Contains(receivedPromptTurn2, "INCOMPLETE OR TRUNCATED RESPONSE") {
		t.Errorf("turn 2 prompt should contain incomplete response warning, got: %s", receivedPromptTurn2)
	}
}

func TestExtractEnvelopeJSONDetailed_TruncationDetection(t *testing.T) {
	// Case 1: Complete JSON should not be marked as truncated
	completeJSON := `{"result":{"summary":"正常摘要","memory":"正常记忆","workflow_action":"plan","acceptance_criteria":[{"id":"C1","description":"目标1","verification":"方法1"}]}}`
	rawBytes, wasTruncated := extractEnvelopeJSONDetailed(completeJSON)
	if wasTruncated {
		t.Fatalf("expected wasTruncated=false for complete JSON, got true")
	}
	if len(rawBytes) == 0 {
		t.Fatalf("expected valid bytes extracted")
	}

	// Case 2: Truncated JSON inside array requiring bracket completion should be marked as wasTruncated=true
	truncatedJSON := `{"result":{"summary":"制定验收标准","memory":"规划中","workflow_action":"plan","acceptance_criteria":[{"id":"C1","description":"完整目标","verification":"完整验证"},` + "\n  {\"id\":\"C2\","
	rawBytes2, wasTruncated2 := extractEnvelopeJSONDetailed(truncatedJSON)
	if !wasTruncated2 {
		t.Fatalf("expected wasTruncated=true for truncated JSON repaired by bracket stack, got false")
	}
	if len(rawBytes2) == 0 {
		t.Fatalf("expected repaired JSON bytes")
	}

	// Case 3: Truncated inside markdown fence
	truncatedMarkdown := "```json\n" + `{"result":{"summary":"制定标准","memory":"记忆","workflow_action":"plan","acceptance_criteria":[{"id":"C1","description":"D","verification":"V"}]`
	rawBytes3, wasTruncated3 := extractEnvelopeJSONDetailed(truncatedMarkdown)
	if !wasTruncated3 {
		t.Fatalf("expected wasTruncated=true for truncated markdown fence JSON, got false")
	}
	if len(rawBytes3) == 0 {
		t.Fatalf("expected repaired markdown bytes")
	}
}

func TestSanitizeFindingArrays_DroppedCount(t *testing.T) {
	f := &model.DiagnosisFinding{
		AcceptanceCriteria: []model.SquadAcceptanceCriterion{
			{ID: "C1", Description: "有效目标", Verification: "有效验证"},
			{ID: "", Description: "", Verification: ""}, // 空项，应被剔除
			{ID: "C2", Description: "有效目标2", Verification: "有效验证2"},
			{ID: "   ", Description: "  ", Verification: " "}, // 空白字符项，应被剔除
		},
	}
	dropped := sanitizeFindingArrays(f)
	if dropped != 2 {
		t.Fatalf("expected dropped=2, got %d", dropped)
	}
	if len(f.AcceptanceCriteria) != 2 {
		t.Fatalf("expected 2 valid criteria remaining, got %d", len(f.AcceptanceCriteria))
	}
	if f.AcceptanceCriteria[0].ID != "C1" || f.AcceptanceCriteria[1].ID != "C2" {
		t.Fatalf("unexpected remaining criteria: %+v", f.AcceptanceCriteria)
	}
}

func TestCheckIncompleteResult_TruncationGuard(t *testing.T) {
	planTask := Task{
		Kind: "squad",
		Issue: model.DiagnosisIssue{
			ID:   "issue-lead",
			Kind: "squad_leader",
		},
		Squad: &SquadContext{
			Acceptance: &model.SquadAcceptance{Status: "planning", Criteria: nil},
		},
	}

	finding := &model.DiagnosisFinding{
		Summary:        "制定规划摘要",
		Memory:         "已完成规划依据",
		WorkflowAction: "plan",
		AcceptanceCriteria: []model.SquadAcceptanceCriterion{
			{ID: "C1", Description: "目标1", Verification: "验证1"},
		},
	}

	// When wasTruncated is false, check passes
	if reason := checkIncompleteResult(planTask, finding, false); reason != "" {
		t.Fatalf("expected check to pass when not truncated, got: %s", reason)
	}

	// When wasTruncated is true, check must fail with truncation reason
	if reason := checkIncompleteResult(planTask, finding, true); !strings.Contains(reason, "物理截断") {
		t.Fatalf("expected check to reject truncated plan output, got: %s", reason)
	}

	// For squad_leader complete stage, truncation should also be rejected
	reviewTask := Task{
		Kind: "squad",
		Issue: model.DiagnosisIssue{
			ID:   "issue-lead",
			Kind: "squad_leader",
		},
		Squad: &SquadContext{
			Acceptance: &model.SquadAcceptance{
				Status: "reviewing",
				Criteria: []model.SquadAcceptanceCriterion{
					{ID: "C1", Description: "目标1", Verification: "验证1"},
				},
			},
		},
	}
	completeFinding := &model.DiagnosisFinding{
		Summary:        "复核摘要",
		Memory:         "复核记忆",
		WorkflowAction: "complete",
		AcceptanceChecks: []model.SquadAcceptanceCheck{
			{CriterionID: "C1", Status: "passed", Reason: "验证通过"},
		},
	}
	if reason := checkIncompleteResult(reviewTask, completeFinding, false); reason != "" {
		t.Fatalf("expected review check to pass when not truncated, got: %s", reason)
	}
	if reason := checkIncompleteResult(reviewTask, completeFinding, true); !strings.Contains(reason, "物理截断") {
		t.Fatalf("expected review check to reject truncated complete output, got: %s", reason)
	}
}

func TestLocalInputsPromptRenderingAndGuidance(t *testing.T) {
	task := Task{
		JobID: "job-local-test",
		Run:   model.DiagnosisRun{ID: "run-local-test"},
		Issue: model.DiagnosisIssue{ID: "issue-local-test", Component: "storage"},
		Agent: model.DiagnosisAgent{ID: "agent-local", Executor: "remote", Instructions: "analyze"},
		LocalInputs: []model.MaterializationManifest{
			{
				MaterializationID:  "mat-001",
				SourceRelativePath: "storage/osd.1.log",
				LocalRelativePath:  "storage/osd.1.log",
				ContentSize:        12582912, // 12 MiB
				Selection:          model.MaterializationSelection{Kind: "full"},
			},
			{
				MaterializationID:  "mat-002",
				SourceRelativePath: "storage/osd.2.log",
				LocalRelativePath:  "storage/osd.2.log",
				ContentSize:        2048,
				Selection:          model.MaterializationSelection{Kind: "time_window", StartTime: "2026-11-01 10:00:00", EndTime: "2026-11-01 10:05:00"},
			},
		},
		UnmaterializedFiles: []string{
			"storage/giant.log (超出 500 MiB 预下载预算)",
		},
	}

	var capturedSystem, capturedPrompt string
	_, err := Execute(context.Background(), task, func(ctx context.Context, system, prompt string) (string, error) {
		capturedSystem = system
		capturedPrompt = prompt
		return `{"result":{"summary":"done","memory":"done"}}`, nil
	}, nil, nil)
	if err != nil {
		t.Fatalf("execute failed: %v", err)
	}

	// 1. System instructions must contain Dual-Engine Local Analysis Guidance
	if !strings.Contains(capturedSystem, "双引擎协同原则") {
		t.Errorf("system prompt must contain dual-engine guidance, got: %s", capturedSystem)
	}
	if !strings.Contains(capturedSystem, "自由编码深度推演") {
		t.Errorf("system prompt must explicitly empower Python/Shell deep analysis")
	}

	// 2. Prompt must list the materialized files with paths, materialization IDs, and size
	if !strings.Contains(capturedPrompt, "## [本地已就绪物理日志清单 / LOCAL LOGS READY (HIGH PRIORITY)]") {
		t.Errorf("prompt must contain local logs ready header, got: %s", capturedPrompt)
	}
	if !strings.Contains(capturedPrompt, "../inputs/storage/osd.1.log") || !strings.Contains(capturedPrompt, "mat-001") {
		t.Errorf("prompt must detail local path and materialization id for osd.1.log")
	}
	if !strings.Contains(capturedPrompt, "12.00 MiB") {
		t.Errorf("prompt should format human-readable MiB size")
	}
	if !strings.Contains(capturedPrompt, "mat-002") || !strings.Contains(capturedPrompt, "time_window") {
		t.Errorf("prompt must detail selection kind for osd.2.log")
	}

	// 3. Prompt must advise against remote search_logs for downloaded files
	if !strings.Contains(capturedPrompt, "禁止对上述已下载文件发起低效且受限的远程 search_logs 轮询") {
		t.Errorf("prompt must advise prioritizing local files over remote search_logs")
	}

	// 4. Prompt must detail unmaterialized candidates
	if !strings.Contains(capturedPrompt, "storage/giant.log (超出 500 MiB 预下载预算)") {
		t.Errorf("prompt must list unmaterialized files")
	}
}

func TestSquadMemberFormatIncompleteCorrection_NeverInjectsLeaderHint(t *testing.T) {
	codec := &squadJSONCodec{
		task: Task{
			Kind: "squad",
			Issue: model.DiagnosisIssue{
				ID:   "issue-member-1",
				Kind: "squad_member",
			},
			Squad: &SquadContext{
				Acceptance: &model.SquadAcceptance{
					Criteria: []model.SquadAcceptanceCriterion{
						{ID: "OS-A1", Description: "系统日志检索", Verification: "vmstat"},
					},
				},
			},
		},
	}

	hint := codec.FormatIncompleteCorrection("缺少 summary", false)
	if strings.Contains(hint, "小队复核阶段格式提示") || strings.Contains(hint, `"acceptance_checks":`) {
		t.Fatalf("队员补全提示词严禁包含小队长复核与 acceptance_checks 示例，实际输出: %s", hint)
	}
	if !strings.Contains(hint, "【队员格式提示】") || !strings.Contains(hint, "workflow_action\":\"complete\"") {
		t.Fatalf("队员补全提示词未包含正确的队员引导，实际输出: %s", hint)
	}
	if !strings.Contains(hint, "严禁包含 acceptance_checks") {
		t.Fatalf("队员补全提示词应明确负向约束，实际输出: %s", hint)
	}
}

func TestSquadLeaderFormatIncompleteCorrection_InjectsLeaderHint(t *testing.T) {
	codec := &squadJSONCodec{
		task: Task{
			Kind: "squad",
			Issue: model.DiagnosisIssue{
				ID:   "issue-leader-1",
				Kind: "squad_leader",
			},
			Squad: &SquadContext{
				Acceptance: &model.SquadAcceptance{
					Criteria: []model.SquadAcceptanceCriterion{
						{ID: "OS-A1", Description: "系统日志检索", Verification: "vmstat"},
					},
				},
			},
		},
	}

	hint := codec.FormatIncompleteCorrection("缺少 summary", false)
	if !strings.Contains(hint, "【小队复核阶段格式提示】") || !strings.Contains(hint, "acceptance_checks") {
		t.Fatalf("小队长复核阶段补全提示词应包含复核指导，实际输出: %s", hint)
	}
}
