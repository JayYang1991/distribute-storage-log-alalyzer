package diagnosis

import (
	"context"
	"errors"
	"strings"
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestBuildSRETriagePrompt(t *testing.T) {
	cfg := model.DiagnosisConfig{
		SREAgentID: "sre-leader",
		Agents: []model.DiagnosisAgent{
			{ID: "sre-leader", Name: "SRE 总指挥", Instructions: "全局因果分析与调度"},
			{ID: "storage-agent", Name: "Storage Expert", Instructions: "排查存储介质与IO"},
			{ID: "net-agent", Name: "Network Expert", Instructions: "排查网络拥塞与RPC超时"},
		},
		Bindings: []model.DiagnosisBinding{
			{Component: "Storage", AgentID: "storage-agent"},
			{Component: "Network", AgentID: "net-agent"},
		},
	}

	sys, user := BuildSRETriagePrompt("大量写入操作发生 504 Gateway Timeout，磁盘写入延迟增加", cfg)
	if !strings.Contains(sys, "SRE 总指挥") || !strings.Contains(sys, "全局因果分析与调度") {
		t.Fatalf("expected SRE instructions in system prompt, got: %s", sys)
	}
	if !strings.Contains(user, "504 Gateway Timeout") {
		t.Fatalf("expected symptom in user prompt, got: %s", user)
	}
	if !strings.Contains(user, "Storage") || !strings.Contains(user, "Network") {
		t.Fatalf("expected candidate components in user prompt, got: %s", user)
	}
}

func TestParseSRETriageResult_Standard(t *testing.T) {
	cfg := model.DiagnosisConfig{
		Bindings: []model.DiagnosisBinding{
			{Component: "Storage", AgentID: "storage-agent"},
			{Component: "Network", AgentID: "net-agent"},
			{Component: "Consensus", AgentID: "raft-agent"},
		},
	}

	rawJSON := `{
		"analysis": "客户端大量写入超时，疑似底层存储 IO 瓶颈引发 Raft 选主波动",
		"dispatched_tasks": [
			{
				"component": "Storage",
				"reason": "物理 IO 延迟激增",
				"focus": "排查 /data 盘 fsync 延迟与坏道告警",
				"depends_on": []
			},
			{
				"component": "Consensus",
				"reason": "心跳延缓导致选主震荡",
				"focus": "核查 Raft Term 切换日志",
				"depends_on": ["Storage"]
			}
		]
	}`

	res, err := ParseSRETriageResult(rawJSON, cfg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(res.Analysis, "存储 IO 瓶颈") {
		t.Fatalf("unexpected analysis: %s", res.Analysis)
	}
	if len(res.DispatchedTasks) != 2 {
		t.Fatalf("expected 2 tasks, got %d", len(res.DispatchedTasks))
	}
	if res.DispatchedTasks[0].Component != "Storage" {
		t.Fatalf("expected first component Storage, got: %s", res.DispatchedTasks[0].Component)
	}
	if res.DispatchedTasks[1].Component != "Consensus" {
		t.Fatalf("expected second component Consensus, got: %s", res.DispatchedTasks[1].Component)
	}
	if len(res.DispatchedTasks[1].DependsOn) != 1 || res.DispatchedTasks[1].DependsOn[0] != "Storage" {
		t.Fatalf("expected Consensus depends on Storage, got: %v", res.DispatchedTasks[1].DependsOn)
	}
}

func TestParseSRETriageResult_MarkdownAndLooseFields(t *testing.T) {
	cfg := model.DiagnosisConfig{
		Bindings: []model.DiagnosisBinding{
			{Component: "Storage", AgentID: "storage-agent"},
			{Component: "Network", AgentID: "net-agent"},
		},
	}

	rawMarkdown := "根据对上报现象的分析，以下是编排计划：\n```json\n" + `{
		"summary": "网络丢包引发重试风暴",
		"tasks": [
			{
				"component": "network",
				"task": "排查网卡 drop 指标与 TCP 重传率"
			}
		]
	}` + "\n```\n请尽快处理。"

	res, err := ParseSRETriageResult(rawMarkdown, cfg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(res.DispatchedTasks) != 1 {
		t.Fatalf("expected 1 task, got %d", len(res.DispatchedTasks))
	}
	// Component should be canonicalized to "Network"
	if res.DispatchedTasks[0].Component != "Network" {
		t.Fatalf("expected canonical component Network, got: %s", res.DispatchedTasks[0].Component)
	}
	if !strings.Contains(res.DispatchedTasks[0].Focus, "TCP 重传率") {
		t.Fatalf("expected focus from task field, got: %s", res.DispatchedTasks[0].Focus)
	}
}

func TestParseSRETriageResult_CyclePruning(t *testing.T) {
	cfg := model.DiagnosisConfig{
		Bindings: []model.DiagnosisBinding{
			{Component: "Storage", AgentID: "storage-agent"},
			{Component: "Network", AgentID: "net-agent"},
		},
	}

	// Storage depends on Network, and Network depends on Storage (cycle!)
	rawCycle := `{
		"analysis": "循环依赖测试",
		"dispatched_tasks": [
			{
				"component": "Storage",
				"focus": "排查存储",
				"depends_on": ["Network", "Storage"]
			},
			{
				"component": "Network",
				"focus": "排查网络",
				"depends_on": ["Storage"]
			}
		]
	}`

	res, err := ParseSRETriageResult(rawCycle, cfg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(res.DispatchedTasks) != 2 {
		t.Fatalf("expected 2 tasks, got %d", len(res.DispatchedTasks))
	}
	// Self-dependency on Storage should be removed
	// And the cycle between Storage and Network must be broken
	hasStorageDep := false
	for _, dep := range res.DispatchedTasks[1].DependsOn {
		if dep == "Storage" {
			hasStorageDep = true
		}
	}
	hasNetworkDep := false
	for _, dep := range res.DispatchedTasks[0].DependsOn {
		if dep == "Network" {
			hasNetworkDep = true
		}
	}
	if hasStorageDep && hasNetworkDep {
		t.Fatalf("expected cycle to be broken, but both still depend on each other: %+v", res.DispatchedTasks)
	}
}

func TestTriageWithSREAgent_SuccessAndFallback(t *testing.T) {
	cfg := model.DiagnosisConfig{
		SREAgentID: "sre-leader",
		Agents: []model.DiagnosisAgent{
			{ID: "sre-leader", Name: "SRE Leader"},
			{ID: "storage-agent", Name: "Storage Expert"},
			{ID: "net-agent", Name: "Network Expert"},
		},
		Bindings: []model.DiagnosisBinding{
			{Component: "Storage", AgentID: "storage-agent"},
			{Component: "Network", AgentID: "net-agent"},
		},
	}

	// 1. LLM success
	mockCompleteSuccess := func(ctx context.Context, system, prompt string) (string, error) {
		return `{
			"analysis": "智能体通过 LLM 分析判定：核心怀疑点在 Storage",
			"dispatched_tasks": [
				{
					"component": "Storage",
					"reason": "IO latency spike",
					"focus": "重点审查 /var/log/storage/io_err.log"
				}
			]
		}`, nil
	}

	res := TriageWithSREAgent(context.Background(), mockCompleteSuccess, "写入超时严重", cfg)
	if res == nil || len(res.DispatchedTasks) != 1 || res.DispatchedTasks[0].Component != "Storage" {
		t.Fatalf("expected 1 Storage task from LLM triage, got: %+v", res)
	}
	if !strings.Contains(res.DispatchedTasks[0].Focus, "io_err.log") {
		t.Fatalf("expected focus preserved, got: %s", res.DispatchedTasks[0].Focus)
	}

	// 2. LLM failure fallback
	mockCompleteFail := func(ctx context.Context, system, prompt string) (string, error) {
		return "", errors.New("ai model rate limit")
	}

	fallbackRes := TriageWithSREAgent(context.Background(), mockCompleteFail, "Storage 磁盘写入卡死", cfg)
	if fallbackRes == nil || len(fallbackRes.DispatchedTasks) != 1 || fallbackRes.DispatchedTasks[0].Component != "Storage" {
		t.Fatalf("expected fallback to match Storage keyword, got: %+v", fallbackRes)
	}
	if !strings.Contains(fallbackRes.Analysis, "SRE 兜底模式") {
		t.Fatalf("expected fallback analysis note, got: %s", fallbackRes.Analysis)
	}
}

func TestNewJobWithTriage_DynamicReverseDAG(t *testing.T) {
	cfg := model.DiagnosisConfig{
		SREAgentID: "sre-lead",
		Agents: []model.DiagnosisAgent{
			{ID: "sre-lead", Name: "SRE Lead", Instructions: "SRE Leader instructions", Executor: "builtin"},
			{ID: "storage-lead", Name: "Storage Lead", Instructions: "Storage instructions", Executor: "builtin"},
			{ID: "net-lead", Name: "Net Lead", Instructions: "Network instructions", Executor: "builtin"},
		},
		Bindings: []model.DiagnosisBinding{
			{Component: "Storage", AgentID: "storage-lead"},
			{Component: "Network", AgentID: "net-lead"},
		},
	}

	triage := &SRETriageResult{
		Analysis: "根据日志，网络重试由底层磁盘写入挂起引发",
		DispatchedTasks: []SREDispatchedTask{
			{
				Component: "Storage",
				Reason:    "排查底层 IO 挂起",
				Focus:     "深入检查磁盘 iostat 与超时事件",
			},
			{
				Component: "Network",
				Reason:    "排查 RPC 堆积",
				Focus:     "审查 RPC 队列与连接池耗尽",
				DependsOn: []string{"Storage"}, // Network depends on Storage!
			},
		},
	}

	job, err := NewJobWithTriage("alice", "arch-1", "系统大量写入挂起", cfg, triage)
	if err != nil {
		t.Fatalf("failed to create job with triage: %v", err)
	}

	if len(job.Issues) != 4 {
		// Root + Storage + Network + Synthesis = 4
		t.Fatalf("expected 4 issues (root, 2 components, synthesis), got: %d", len(job.Issues))
	}

	root := job.Issues[0]
	if root.Kind != "root" || root.Memory != triage.Analysis {
		t.Fatalf("expected root memory to contain triage analysis, got: %s", root.Memory)
	}

	var storageIssue, netIssue, synthesisIssue *model.DiagnosisIssue
	for i := range job.Issues {
		iss := &job.Issues[i]
		if iss.Component == "Storage" {
			storageIssue = iss
		} else if iss.Component == "Network" {
			netIssue = iss
		} else if iss.Kind == "synthesis" {
			synthesisIssue = iss
		}
	}

	if storageIssue == nil || netIssue == nil || synthesisIssue == nil {
		t.Fatalf("missing required issues in job: %+v", job.Issues)
	}

	// Storage has no dependencies, should be queued
	if len(storageIssue.Dependencies) != 0 || storageIssue.Phase != "queued" {
		t.Fatalf("expected Storage to be queued with 0 deps, got deps=%v phase=%s", storageIssue.Dependencies, storageIssue.Phase)
	}

	// Network depends on Storage, should be waiting_dependencies and contain Storage's issue ID!
	if len(netIssue.Dependencies) != 1 || netIssue.Dependencies[0] != storageIssue.ID {
		t.Fatalf("expected Network to depend on Storage issue %s, got: %v", storageIssue.ID, netIssue.Dependencies)
	}
	if netIssue.Phase != "waiting_dependencies" {
		t.Fatalf("expected Network phase waiting_dependencies, got: %s", netIssue.Phase)
	}

	// Synthesis depends on both component issues
	if len(synthesisIssue.Dependencies) != 2 {
		t.Fatalf("expected Synthesis to depend on both component issues, got: %v", synthesisIssue.Dependencies)
	}

	// Check root question / memory
	if root.Question != triage.Analysis {
		t.Fatalf("expected root question to contain triage analysis, got: %s", root.Question)
	}

	// Check job events
	if len(job.Events) == 0 || !strings.Contains(job.Events[0].Message, "动态分发") {
		t.Fatalf("expected job created event to mention dynamic dispatch, got: %+v", job.Events)
	}
}
