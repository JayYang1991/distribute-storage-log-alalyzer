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

	if !strings.Contains(leaderSystem, "your FIRST leader turn must generate") {
		t.Errorf("expected leader system instructions to contain leader acceptance protocol, got: %s", leaderSystem)
	}
	if !strings.Contains(memberSystem, "You are an expert member of a general-purpose squad workflow") {
		t.Errorf("expected member system instructions to contain member-specific instructions, got: %s", memberSystem)
	}
	if strings.Contains(memberSystem, "your FIRST leader turn must generate") {
		t.Errorf("member instructions should not contain leader first-turn mandate, got: %s", memberSystem)
	}
}
