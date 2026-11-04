package diagnosis

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func TestIsBogusToolMissingResult(t *testing.T) {
	// Case 1: Exact error from user log
	userErrorFinding := &model.DiagnosisFinding{
		Summary: "操作系统专家（OS Diagnostics Agent）未能完成日志取证：当前运行环境中不存在任务声明的诊断平台工具（list_tools、list_directory、find_files、search_logs、global_search、get_log_statistics、read_log_context、read_blackboard 等均提示 No such tool / No matching deferred tools，RefreshMcpTools 仅返回 codebase-mcp(0 工具) 与未连接的 w3-search）。本地工作目录仅包含任务描述文件 prompt.txt/system.txt，没有任何授权日志归档内容，且平台明确要求不执行 shell 命令、不猜测远端路径。因此无法查看系统日志以确认“是否存在块设备报错”。结论状态：insufficient（证据不足）",
		Verdict: "insufficient",
		Memory:  "已执行：1) 尝试调用平台工具 list_directory/list_tools → 均报 No such tool available；2) ToolSearch 多次检索（search_logs/list_directory/select:list_tools 等）无匹配；3) RefreshMcpTools 确认无相关 MCP 服务提供日志归档能力；4) 读取本地 prompt.txt/system.txt 确认任务描述与专家角色，本地无日志数据。结论：诊断平台工具在本运行环境不可用，无法完成“分析系统日志查看是否存在块设备报错”的取证",
		Unknowns: []string{
			"授权日志归档的路径与内容未知：本运行环境无法访问远程归档，平台日志工具（list_directory/search_logs/get_log_statistics/read_log_context 等）在工具目录中不存在，无法确认是否有系统日志/内核日志可供分析。",
		},
	}
	if !isBogusToolMissingResult(userErrorFinding) {
		t.Fatal("expected userErrorFinding to be identified as bogus tool missing result")
	}

	// Case 2: Legitimate insufficient finding after actually querying logs
	legitFinding := &model.DiagnosisFinding{
		Summary: "经查询 storage.log 与 dmesg，未在故障时间窗口内发现磁盘 I/O 报错，证据不足以判定为硬件故障",
		Verdict: "insufficient",
		Memory:  "已执行 search_logs 与 read_log_context，未发现关键特征",
		Unknowns: []string{
			"缺少内核 syslog 文件",
		},
	}
	if isBogusToolMissingResult(legitFinding) {
		t.Fatal("expected legitimate finding NOT to be identified as bogus tool missing result")
	}

	// Case 3: Nil finding
	if isBogusToolMissingResult(nil) {
		t.Fatal("expected nil finding to return false")
	}

	// Case 4: Missing log finding with search attempts should NOT be treated as bogus tool missing
	missingLogFinding := &model.DiagnosisFinding{
		Summary: "未能完成日志取证：当前运行环境中不存在 storage.log，经 search_logs 检索亦无记录，证据不足",
		Verdict: "insufficient",
		Memory:  "尝试使用 search_logs 搜索 timeout，返回 0 条匹配记录，确认日志不存在",
		Unknowns: []string{
			"storage.log 不在归档中",
		},
	}
	if isBogusToolMissingResult(missingLogFinding) {
		t.Fatal("expected missing log finding NOT to be identified as bogus tool missing result")
	}

	// Case 5: Squad member reporting ToolSearch / ExecuteTool missing in Report
	squadMemberReportFinding := &model.DiagnosisFinding{
		Summary:        "阶段分析完成",
		Memory:         "已尝试检索工具",
		Report:         "本运行时中 read_log_context / register_local_evidence 平台工具实际不可用（ToolSearch 无匹配项，ExecuteTool 返回 null），因此未能登记 ev-... 形式的平台证据 ID。",
		WorkflowAction: "complete",
	}
	if !isBogusToolMissingResult(squadMemberReportFinding) {
		t.Fatal("expected squadMemberReportFinding with Report error to be identified as bogus tool missing result")
	}
}

func TestBogusToolMissingSelfHealingInExecute(t *testing.T) {
	task := Task{
		JobID: "job-bogus-heal",
		Issue: model.DiagnosisIssue{ID: "issue-1", Kind: "component"},
		Run:   model.DiagnosisRun{ID: "run-1", Deadline: time.Now().Add(time.Minute)},
		Agent: model.DiagnosisAgent{ID: "os-expert", Instructions: "analyze os logs"},
		Tools: ToolCatalog(),
	}

	turn := 0
	var receivedPrompts []string

	complete := func(ctx context.Context, system, prompt string) (string, error) {
		turn++
		receivedPrompts = append(receivedPrompts, prompt)

		if turn == 1 {
			// Turn 1: Agent mistakenly assumes local tools / MCP don't exist and bails out
			return `{"result":{"summary":"操作系统专家未能完成日志取证：当前运行环境中不存在任务声明的诊断平台工具（list_directory 提示 No such tool, ToolSearch 无匹配），本地无日志数据","verdict":"insufficient","unknowns":["平台工具在当前运行环境中不存在"],"memory":"尝试调用 list_directory 报错 No such tool available"}}`, nil
		}

		if turn == 2 {
			// Verify that Turn 2 received the PROTOCOL CORRECTION prompt
			if !strings.Contains(prompt, "PROTOCOL CORRECTION") && !strings.Contains(prompt, "协议纠正警告") {
				t.Fatalf("expected Turn 2 prompt to contain PROTOCOL CORRECTION, got:\n%s", prompt)
			}
			// Turn 2: Agent now understands the protocol and emits a real JSON tool call!
			return `{"tool":{"name":"list_directory","path":""},"memory":"Listing archive files"}`, nil
		}

		// Turn 3: Agent receives tool result and provides real diagnosis
		return `{"result":{"summary":"操作系统日志分析完成：发现 I/O error 故障","verdict":"supported","memory":"Done."}}`, nil
	}

	toolCalled := false
	tool := func(ctx context.Context, req ToolRequest) (json.RawMessage, error) {
		if req.Name == "list_directory" {
			toolCalled = true
			return json.RawMessage(`{"entries":[{"name":"syslog.log","type":"file"}]}`), nil
		}
		return json.RawMessage(`{}`), nil
	}

	checkpoint := func(memory, phase string, logChunk ...string) error {
		return nil
	}

	finding, err := Execute(context.Background(), task, complete, tool, checkpoint)
	if err != nil {
		t.Fatalf("Execute failed: %v", err)
	}

	if !toolCalled {
		t.Fatal("expected tool list_directory to be called in Turn 2 after self-healing")
	}

	if finding.Verdict != "supported" {
		t.Fatalf("expected verdict 'supported', got %s", finding.Verdict)
	}

	if !strings.Contains(finding.Summary, "操作系统日志分析完成") {
		t.Fatalf("unexpected summary: %s", finding.Summary)
	}
}

func TestSquadBogusToolMissingSelfHealingInExecute(t *testing.T) {
	task := Task{
		Kind:      "squad",
		ArchiveID: "arc-1",
		JobID:     "job-squad-bogus",
		Issue:     model.DiagnosisIssue{ID: "issue-member-1", Kind: "squad_member"},
		Run:       model.DiagnosisRun{ID: "run-m1", IssueID: "issue-member-1", Deadline: time.Now().Add(time.Minute)},
		Agent:     model.DiagnosisAgent{ID: "worker", Instructions: "analyze logs"},
		Tools:     ToolCatalog(),
	}

	turn := 0
	var receivedPrompts []string

	complete := func(ctx context.Context, system, prompt string) (string, error) {
		turn++
		receivedPrompts = append(receivedPrompts, prompt)

		if turn == 1 {
			// Turn 1: Squad member bails out prematurely claiming ToolSearch/ExecuteTool returned null
			return `{"result":{"summary":"阶段分析完成","memory":"尝试检索工具","report":"本运行时中 read_log_context / register_local_evidence 平台工具实际不可用（ToolSearch 无匹配项，ExecuteTool 返回 null），因此未能登记 ev-... 形式的平台证据 ID。","workflow_action":"complete"}}`, nil
		}

		if turn == 2 {
			// Turn 2: Verify that protocol correction prompt was injected
			if !strings.Contains(prompt, "PROTOCOL CORRECTION") && !strings.Contains(prompt, "协议纠正") {
				t.Fatalf("expected Turn 2 prompt to contain PROTOCOL CORRECTION, got:\n%s", prompt)
			}
			if !strings.Contains(prompt, "register_local_evidence") && !strings.Contains(prompt, "read_log_context") {
				t.Fatalf("expected Turn 2 prompt to provide platform tool guidance, got:\n%s", prompt)
			}
			// Turn 2: Squad member uses proper JSON tool envelope
			return `{"tool":{"name":"read_log_context","file":"storage.log","start_line":10},"memory":"读取存储日志第 10 行上下文"}`, nil
		}

		// Turn 3: Squad member completes with valid deliverable
		return `{"result":{"summary":"存储专家已核验物理日志","memory":"完成核验","report":"经核查 storage.log 第 10-15 行，确认存在 I/O 阻塞超时。","workflow_action":"complete"}}`, nil
	}

	toolCalled := false
	tool := func(ctx context.Context, req ToolRequest) (json.RawMessage, error) {
		if req.Name == "read_log_context" {
			toolCalled = true
			return json.RawMessage(`{"file":"storage.log","start_line":10,"lines":["2026-11-04 10:00:00 [ERROR] disk timeout"]}`), nil
		}
		return json.RawMessage(`{}`), nil
	}

	checkpoint := func(memory, phase string, logChunk ...string) error {
		return nil
	}

	finding, err := Execute(context.Background(), task, complete, tool, checkpoint)
	if err != nil {
		t.Fatalf("Execute failed: %v", err)
	}

	if !toolCalled {
		t.Fatal("expected tool read_log_context to be called in Turn 2 after self-healing in squad mode")
	}

	if finding.WorkflowAction != "complete" {
		t.Fatalf("expected workflow_action 'complete', got %s", finding.WorkflowAction)
	}

	if !strings.Contains(finding.Summary, "存储专家已核验物理日志") {
		t.Fatalf("unexpected summary: %s", finding.Summary)
	}
}

func TestGenericSquadBogusToolNotIntercepted(t *testing.T) {
	// Generic squad with no archive attached should not be intercepted for lacking log tools
	task := Task{
		Kind:      "squad",
		ArchiveID: "", // No archive
		JobID:     "job-squad-generic",
		Issue:     model.DiagnosisIssue{ID: "issue-member-gen", Kind: "squad_member"},
		Run:       model.DiagnosisRun{ID: "run-gen", IssueID: "issue-member-gen", Deadline: time.Now().Add(time.Minute)},
		Agent:     model.DiagnosisAgent{ID: "writer", Instructions: "write release notes"},
		Tools:     SquadToolCatalog(),
	}

	turns := 0
	complete := func(ctx context.Context, system, prompt string) (string, error) {
		turns++
		return `{"result":{"summary":"发布清单完成","memory":"核对清单","report":"本任务无归档日志，已根据文档结构完成上线发布清单核对。","workflow_action":"complete"}}`, nil
	}
	tool := func(ctx context.Context, req ToolRequest) (json.RawMessage, error) {
		return json.RawMessage(`{}`), nil
	}
	checkpoint := func(memory, phase string, logChunk ...string) error {
		return nil
	}

	finding, err := Execute(context.Background(), task, complete, tool, checkpoint)
	if err != nil {
		t.Fatalf("Execute failed: %v", err)
	}
	if turns != 1 {
		t.Fatalf("expected generic squad to complete in 1 turn without bogus tool interception, got %d turns", turns)
	}
	if finding.WorkflowAction != "complete" {
		t.Fatalf("expected complete, got %s", finding.WorkflowAction)
	}
}
