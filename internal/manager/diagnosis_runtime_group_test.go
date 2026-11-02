package manager

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/ai"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

func TestRemoteAgent_RuntimeGroupDispatchAndAntiAffinity(t *testing.T) {
	s, _ := diagnosisServer(t)

	h1 := sha256.Sum256([]byte("token-1"))
	h2 := sha256.Sum256([]byte("token-2"))

	rt1 := model.DiagnosisRuntime{
		ID:        "client-node-1",
		Group:     "storage-pool",
		Approved:  true,
		LastSeen:  time.Now(),
		TokenHash: hex.EncodeToString(h1[:]),
		Agents: []model.DiagnosisCapability{
			{ID: "py-tool", Available: true},
		},
		HostCapability: &model.HostExecutionCapability{MaxConcurrency: 2},
	}
	rt2 := model.DiagnosisRuntime{
		ID:        "client-node-2",
		Group:     "storage-pool",
		Approved:  true,
		LastSeen:  time.Now(),
		TokenHash: hex.EncodeToString(h2[:]),
		Agents: []model.DiagnosisCapability{
			{ID: "py-tool", Available: true},
		},
		HostCapability: &model.HostExecutionCapability{MaxConcurrency: 2},
	}
	if err := s.store.SaveDiagnosisRuntime(rt1); err != nil {
		t.Fatalf("failed saving rt1: %v", err)
	}
	if err := s.store.SaveDiagnosisRuntime(rt2); err != nil {
		t.Fatalf("failed saving rt2: %v", err)
	}

	cfg := model.DiagnosisConfig{
		Agents: []model.DiagnosisAgent{
			{
				ID:           "sre-lead",
				Name:         "SRE Leader",
				Instructions: "synthesis",
				Executor:     "builtin",
			},
			{
				ID:           "storage-expert",
				Name:         "Storage Specialist",
				Instructions: "analyze disks",
				Executor:     "remote",
				RuntimeGroup: "storage-pool",
				ExecutorID:   "py-tool",
			},
		},
		SREAgentID: "sre-lead",
		Bindings: []model.DiagnosisBinding{
			{Component: "storage-a", AgentID: "storage-expert"},
			{Component: "storage-b", AgentID: "storage-expert"},
		},
	}

	job, err := diagnosis.NewJob("admin", "archive", "storage cluster slow", cfg)
	if err != nil {
		t.Fatalf("failed creating job: %v", err)
	}
	if err := s.store.CreateDiagnosis(job); err != nil {
		t.Fatalf("failed saving job: %v", err)
	}

	// 1. 测试同组多客户端并发认领同一 Agent 的多个任务
	task1, err := s.claimDiagnosis("client-node-1")
	if err != nil || task1 == nil {
		t.Fatalf("expected task1 claimed by client-node-1: task=%v, err=%v", task1, err)
	}
	if task1.Run.RuntimeID != "client-node-1" {
		t.Fatalf("expected runtime client-node-1, got %s", task1.Run.RuntimeID)
	}

	// 第二个节点 client-node-2 应该能同时认领同属于 storage-expert 的另一个组件任务
	task2, err := s.claimDiagnosis("client-node-2")
	if err != nil || task2 == nil {
		t.Fatalf("expected task2 claimed concurrently by client-node-2: task=%v, err=%v", task2, err)
	}
	if task2.Run.RuntimeID != "client-node-2" {
		t.Fatalf("expected runtime client-node-2, got %s", task2.Run.RuntimeID)
	}

	// 2. 测试故障重试反亲和性（Anti-Affinity）：
	// 假设 task1 在 client-node-1 上执行失败了
	_ = s.updateDiagnosisWithProblems(job.ID, func(j *model.DiagnosisJob) error {
		return diagnosis.Fail(j, task1.Run.ID, "client-node-1", "sandbox crash", time.Now())
	})

	// 重新获取 job 并触发重新入队
	freshJob, _ := s.store.GetDiagnosis(job.ID)
	issue := diagnosis.Issue(freshJob, task1.Issue.ID)
	issue.Status = "todo"
	issue.QueuedAt = time.Now()
	_ = s.store.UpdateDiagnosis(job.ID, func(j *model.DiagnosisJob) error {
		iss := diagnosis.Issue(j, task1.Issue.ID)
		iss.Status = "todo"
		iss.QueuedAt = time.Now()
		return nil
	})

	// 此时 client-node-1 刚失败，在反亲和保护期内，client-node-1 认领该 issue 应被跳过
	now := time.Now()
	jobSnapshot, _ := s.store.GetDiagnosis(job.ID)
	retryClaimSame, err := diagnosis.ClaimWithConcurrencyAndGroup(jobSnapshot, "client-node-1", "storage-pool", now, 2, []string{"py-tool"})
	if err != nil {
		t.Fatalf("claim check error: %v", err)
	}
	if retryClaimSame != nil && retryClaimSame.IssueID == task1.Issue.ID {
		t.Fatalf("anti-affinity violated: failed issue immediately claimed by same failing runtime client-node-1")
	}

	// 而同组健康的 client-node-2 应该可以优先成功认领重试任务！
	retryClaimOther, err := diagnosis.ClaimWithConcurrencyAndGroup(jobSnapshot, "client-node-2", "storage-pool", now, 2, []string{"py-tool"})
	if err != nil {
		t.Fatalf("claim check error: %v", err)
	}
	if retryClaimOther == nil || retryClaimOther.IssueID != task1.Issue.ID {
		t.Fatalf("expected failing issue to be claimed by healthy peer client-node-2, got: %+v", retryClaimOther)
	}
}

func TestExecutionModelProxy_RuntimeGroupLoadBalancing(t *testing.T) {
	s, _ := diagnosisServer(t)

	h1 := sha256.Sum256([]byte("token-p1"))
	h2 := sha256.Sum256([]byte("token-p2"))

	rt1 := model.DiagnosisRuntime{
		ID:         "proxy-node-1",
		Group:      "proxy-group",
		Approved:   true,
		ModelProxy: true,
		LastSeen:   time.Now(),
		TokenHash:  hex.EncodeToString(h1[:]),
		Agents: []model.DiagnosisCapability{
			{ID: "llm-exec", Available: true},
		},
		HostCapability: &model.HostExecutionCapability{MaxConcurrency: 1},
	}
	rt2 := model.DiagnosisRuntime{
		ID:         "proxy-node-2",
		Group:      "proxy-group",
		Approved:   true,
		ModelProxy: true,
		LastSeen:   time.Now(),
		TokenHash:  hex.EncodeToString(h2[:]),
		Agents: []model.DiagnosisCapability{
			{ID: "llm-exec", Available: true},
		},
		HostCapability: &model.HostExecutionCapability{MaxConcurrency: 1},
	}
	_ = s.store.SaveDiagnosisRuntime(rt1)
	_ = s.store.SaveDiagnosisRuntime(rt2)

	cfg := model.AIConfig{
		Provider:     model.AIProviderExecutionClient,
		RuntimeGroup: "proxy-group",
		ExecutorID:   "llm-exec",
	}

	// 校验配置合法性
	if err := s.executionRuntime(cfg, true); err != nil {
		t.Fatalf("expected valid executionRuntime for group: %v", err)
	}

	// 发起异步模型代理请求
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	errChan := make(chan error, 1)
	go func() {
		_, _, err := s.streamExecutionModel(ctx, cfg, model.ExecutionModelRequest{
			Prompt: "test prompt",
		}, nil)
		errChan <- err
	}()

	// 稍等请求入队
	time.Sleep(30 * time.Millisecond)

	// proxy-node-1 认领该组请求
	claimedTask := s.claimExecutionModel(rt1)
	if claimedTask == nil {
		t.Fatalf("expected proxy-node-1 to claim group model proxy task")
	}
	if claimedTask.Run.RuntimeID != "proxy-node-1" {
		t.Fatalf("expected claimed task runtimeID to be proxy-node-1, got %s", claimedTask.Run.RuntimeID)
	}

	// 模拟完成响应
	raw, _ := json.Marshal(map[string]any{
		"request_id": claimedTask.Run.ID,
		"text":       "Hello from proxy-node-1",
		"usage":      ai.TokenUsage{TotalTokens: 5},
	})
	respW := httptest.NewRecorder()
	s.handleExecutionModelComplete(respW, httptest.NewRequest("POST", "/", strings.NewReader(string(raw))), rt1)
	if respW.Code != 200 {
		t.Fatalf("model complete response failed: %d, body: %s", respW.Code, respW.Body.String())
	}

	select {
	case err := <-errChan:
		if err != nil {
			t.Fatalf("unexpected streamExecutionModel error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("streamExecutionModel timed out waiting for proxy response")
	}
}

func TestRemoteAgent_RuntimeMultipleGroupsDispatch(t *testing.T) {
	s, _ := diagnosisServer(t)

	h := sha256.Sum256([]byte("token-multi"))

	// 注册一个同时属于 storage-pool 和 gpu-pool 两个分组的执行节点
	rtMulti := model.DiagnosisRuntime{
		ID:        "client-node-multi",
		Group:     "storage-pool",
		Groups:    []string{"storage-pool", "gpu-pool"},
		Approved:  true,
		LastSeen:  time.Now(),
		TokenHash: hex.EncodeToString(h[:]),
		Agents: []model.DiagnosisCapability{
			{ID: "universal-tool", Available: true},
		},
		HostCapability: &model.HostExecutionCapability{MaxConcurrency: 4},
	}
	if err := s.store.SaveDiagnosisRuntime(rtMulti); err != nil {
		t.Fatalf("failed saving rtMulti: %v", err)
	}

	cfg := model.DiagnosisConfig{
		Agents: []model.DiagnosisAgent{
			{
				ID:           "sre-lead",
				Name:         "SRE Leader",
				Instructions: "synthesis",
				Executor:     "builtin",
			},
			{
				ID:           "storage-agent",
				Name:         "Storage Agent",
				Instructions: "storage checks",
				Executor:     "remote",
				RuntimeGroup: "storage-pool",
				ExecutorID:   "universal-tool",
			},
			{
				ID:           "gpu-agent",
				Name:         "GPU Agent",
				Instructions: "gpu analysis",
				Executor:     "remote",
				RuntimeGroup: "gpu-pool",
				ExecutorID:   "universal-tool",
			},
		},
		SREAgentID: "sre-lead",
		Bindings: []model.DiagnosisBinding{
			{Component: "comp-storage", AgentID: "storage-agent"},
			{Component: "comp-gpu", AgentID: "gpu-agent"},
		},
	}

	job, err := diagnosis.NewJob("admin", "archive", "cluster storage and gpu issue", cfg)
	if err != nil {
		t.Fatalf("failed creating job: %v", err)
	}
	if err := s.store.CreateDiagnosis(job); err != nil {
		t.Fatalf("failed saving job: %v", err)
	}

	// 验证：同一个节点 client-node-multi 能够认领指定 storage-pool 的任务
	taskStorage, err := s.claimDiagnosis("client-node-multi")
	if err != nil || taskStorage == nil {
		t.Fatalf("expected storage task claimed by client-node-multi: task=%v, err=%v", taskStorage, err)
	}
	if taskStorage.Run.RuntimeID != "client-node-multi" {
		t.Fatalf("expected runtime client-node-multi, got %s", taskStorage.Run.RuntimeID)
	}

	// 验证：同一个节点 client-node-multi 也能够同时认领指定 gpu-pool 的任务！
	taskGPU, err := s.claimDiagnosis("client-node-multi")
	if err != nil || taskGPU == nil {
		t.Fatalf("expected gpu task claimed concurrently by client-node-multi: task=%v, err=%v", taskGPU, err)
	}
	if taskGPU.Run.RuntimeID != "client-node-multi" {
		t.Fatalf("expected runtime client-node-multi, got %s", taskGPU.Run.RuntimeID)
	}

	// 两个任务的 Issue 属于不同分组的 Agent
	if taskStorage.Issue.AgentID == taskGPU.Issue.AgentID {
		t.Fatalf("expected distinct agent tasks from different runtime groups")
	}

	t.Logf("✔ 单执行环境多分组跨池调度与任务认领测试通过！")
}
