package diagnosis

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"dist-log-analyzer/internal/model"
)

// TestReAct_ComplexDistributedStorageRootCause 推演测试：
// 模拟典型的分布式存储跨节点超时复杂故障。
// 故障现象：客户端报告块写入超时 (vol-alpha-909 / chunk-77492)。
// 排查过程需要 4~5 步深度探索与假说辩驳：
// 1. 客户端日志发现超时 -> 锁定 Primary 节点 10.0.1.12
// 2. Primary 节点发现本地 NVMe 写成功，但复制到 Secondary 10.0.1.18 发生 30s 超时
// 3. 并行排查网络链路与 Secondary 存储日志：排除网络故障假说，锁定 Secondary 磁盘队列阻塞
// 4. 下钻排查 Secondary 内核 syslog：发现系未隔离备份服务触发 Direct Reclaim 导致内核脏页回写挂起
// 5. 组装多层时序因果链，交付权威根因与证据。
func TestReAct_ComplexDistributedStorageRootCause(t *testing.T) {
	// 1. 构造多节点拟真日志库
	virtualFS := map[string][]string{
		"client.log": {
			"2026-11-01T03:15:00Z [INFO] vol-alpha-909 write stream initiated for offset=104857600 len=4194304",
			"2026-11-01T03:15:10Z [ERROR] vol-alpha-909 chunk=chunk-77492 write block 4096 failed: IO timeout from primary 10.0.1.12:8000 after 30000ms",
			"2026-11-01T03:15:11Z [WARN] client marking volume vol-alpha-909 as degraded, retrying on alternate replica set",
		},
		"node-10-0-1-12/storage.log": {
			"2026-11-01T03:14:40Z [INFO] received client write request for chunk=chunk-77492, size=4MB",
			"2026-11-01T03:14:41Z [INFO] local write succeeded on /dev/nvme0n1 for chunk-77492 in 1.2ms (block=1024)",
			"2026-11-01T03:14:41Z [INFO] replicating 2-phase write chunk-77492 to secondary replica 10.0.1.18:8000",
			"2026-11-01T03:15:11Z [ERROR] secondary replica 10.0.1.18:8000 replication timeout (exceeded 30000ms), aborting transaction for chunk-77492",
		},
		"network/metrics.log": {
			"2026-11-01T03:14:00Z [METRIC] link 10.0.1.12 <-> 10.0.1.18: bandwidth=10Gbps, loss=0.00%, rtt=0.18ms, tcp_retrans=0",
			"2026-11-01T03:14:30Z [METRIC] link 10.0.1.12 <-> 10.0.1.18: bandwidth=10Gbps, loss=0.00%, rtt=0.19ms, tcp_retrans=0",
			"2026-11-01T03:15:00Z [METRIC] link 10.0.1.12 <-> 10.0.1.18: bandwidth=10Gbps, loss=0.00%, rtt=0.18ms, tcp_retrans=0",
			"2026-11-01T03:15:30Z [METRIC] link 10.0.1.12 <-> 10.0.1.18: bandwidth=10Gbps, loss=0.00%, rtt=0.20ms, tcp_retrans=0",
		},
		"node-10-0-1-18/storage.log": {
			"2026-11-01T03:14:41Z [INFO] begin replicate chunk-77492 from 10.0.1.12:8000",
			"2026-11-01T03:14:42Z [WARN] disk write IO queue depth saturated on /dev/sdb, queue_depth=128, pending_requests=512",
			"2026-11-01T03:15:08Z [ERROR] disk write flush to /dev/sdb blocked for 26800ms, chunk-77492 commit delayed",
			"2026-11-01T03:15:12Z [WARN] connection closed by primary 10.0.1.12:8000 due to replication timeout",
		},
		"node-10-0-1-18/syslog": {
			"2026-11-01T03:14:38Z [CRITICAL] kernel: mm/page_alloc: order:4 direct reclaim stalled for 24800ms, cgroup=/system.slice/data-backup.service",
			"2026-11-01T03:14:39Z [WARNING] kernel: alloc_pages slowpath: kswapd0 thrashing, dirty memory ratio 48% exceeded limit 20%",
			"2026-11-01T03:14:40Z [CRITICAL] kernel: oom-killer invoked on node 0: task data-backup-agent (pid 88291) consuming 58.4GB rss",
			"2026-11-01T03:14:42Z [INFO] kernel: flushing dirty pages blocked on request_queue /dev/sdb due to memory allocation stall",
		},
	}

	evidenceRegistry := map[string]model.DiagnosisEvidence{
		"ev-client-timeout": {
			ID:        "ev-client-timeout",
			File:      "client.log",
			LineStart: 2,
			LineEnd:   2,
			Content:   "2026-11-01T03:15:10Z [ERROR] vol-alpha-909 chunk=chunk-77492 write block 4096 failed: IO timeout from primary 10.0.1.12:8000 after 30000ms",
		},
		"ev-primary-repl-timeout": {
			ID:        "ev-primary-repl-timeout",
			File:      "node-10-0-1-12/storage.log",
			LineStart: 4,
			LineEnd:   4,
			Content:   "2026-11-01T03:15:11Z [ERROR] secondary replica 10.0.1.18:8000 replication timeout (exceeded 30000ms), aborting transaction for chunk-77492",
		},
		"ev-net-healthy": {
			ID:        "ev-net-healthy",
			File:      "network/metrics.log",
			LineStart: 3,
			LineEnd:   3,
			Content:   "2026-11-01T03:15:00Z [METRIC] link 10.0.1.12 <-> 10.0.1.18: bandwidth=10Gbps, loss=0.00%, rtt=0.18ms, tcp_retrans=0",
		},
		"ev-secondary-disk-stall": {
			ID:        "ev-secondary-disk-stall",
			File:      "node-10-0-1-18/storage.log",
			LineStart: 3,
			LineEnd:   3,
			Content:   "2026-11-01T03:15:08Z [ERROR] disk write flush to /dev/sdb blocked for 26800ms, chunk-77492 commit delayed",
		},
		"ev-secondary-direct-reclaim": {
			ID:        "ev-secondary-direct-reclaim",
			File:      "node-10-0-1-18/syslog",
			LineStart: 1,
			LineEnd:   1,
			Content:   "2026-11-01T03:14:38Z [CRITICAL] kernel: mm/page_alloc: order:4 direct reclaim stalled for 24800ms, cgroup=/system.slice/data-backup.service",
		},
	}

	// 2. 模拟只读诊断工具处理
	var toolExecCount int32
	toolFunc := func(ctx context.Context, req ToolRequest) (json.RawMessage, error) {
		atomic.AddInt32(&toolExecCount, 1)
		switch req.Name {
		case "list_directory":
			var files []string
			for f := range virtualFS {
				files = append(files, f)
			}
			return json.Marshal(map[string]any{"files": files, "count": len(files)})

		case "search_logs":
			lines, ok := virtualFS[req.File]
			if !ok {
				// 全局搜索
				var matches []map[string]any
				for f, content := range virtualFS {
					for idx, line := range content {
						if strings.Contains(strings.ToLower(line), strings.ToLower(req.Query)) {
							matches = append(matches, map[string]any{
								"file": f,
								"line": idx + 1,
								"text": line,
							})
						}
					}
				}
				return json.Marshal(map[string]any{"matches": matches, "match_count": len(matches)})
			}

			var matches []map[string]any
			for idx, line := range lines {
				if strings.Contains(strings.ToLower(line), strings.ToLower(req.Query)) {
					matches = append(matches, map[string]any{
						"file": req.File,
						"line": idx + 1,
						"text": line,
					})
				}
			}
			return json.Marshal(map[string]any{"matches": matches, "match_count": len(matches)})

		case "read_log_context":
			lines, ok := virtualFS[req.File]
			if !ok {
				return nil, fmt.Errorf("file %q not found", req.File)
			}
			start := req.StartLine - 1
			if start < 0 {
				start = 0
			}
			end := start + 3
			if end > len(lines) {
				end = len(lines)
			}
			slice := lines[start:end]
			return json.Marshal(map[string]any{
				"file":    req.File,
				"lines":   slice,
				"context": strings.Join(slice, "\n"),
			})

		default:
			return nil, fmt.Errorf("tool %s not implemented in fixture", req.Name)
		}
	}

	// 3. 配置智能 Agent 的 ReAct 推演思维链状态机
	// 真实反映复杂排查中思考 -> 探索 -> 发现 -> 反驳 -> 深潜 -> 闭环的全过程
	turn := 0
	var recordedThoughts []string
	var recordedPrompts []string

	completeFunc := func(ctx context.Context, system, prompt string) (string, error) {
		turn++
		recordedPrompts = append(recordedPrompts, prompt)

		switch turn {
		case 1:
			// Step 1: 看到症状报告后，首先搜索 client.log，定位故障卷和报错细节
			recordedThoughts = append(recordedThoughts, "Step 1: 探查 client.log 获取卷 vol-alpha-909 的错误详情与关联的主存储节点。")
			return `{
				"tool": {"name": "search_logs", "file": "client.log", "query": "vol-alpha-909"},
				"memory": "阶段1：在 client.log 中排查卷 vol-alpha-909 报错信息。引用已登记证据 ev-client-timeout。"
			}`, nil

		case 2:
			// Step 2: 发现主节点 10.0.1.12 超时，并发检索主节点的请求与复制日志
			// 使用新增的批量并行只读工具特性 (tools)
			recordedThoughts = append(recordedThoughts, "Step 2: 发现 chunk-77492 在 10.0.1.12 超时，并行检索主节点的本地写入与副本同步日志。")
			return `{
				"tools": [
					{"name": "search_logs", "file": "node-10-0-1-12/storage.log", "query": "chunk-77492"},
					{"name": "read_log_context", "file": "node-10-0-1-12/storage.log", "start_line": 2}
				],
				"memory": "阶段2：主节点本地 NVMe 写入成功，但复制到副节点 10.0.1.18 发生 30 秒超时。关联证据 ev-primary-repl-timeout。"
			}`, nil

		case 3:
			// Step 3: 面临分支假说（网络丢包 vs 副节点异常）。发起并行只读工具调用验证网络和副节点存储
			recordedThoughts = append(recordedThoughts, "Step 3: 并发对比网络指标日志与副节点存储日志，以排除或证实跨节点网络拥塞假说。")
			return `{
				"tools": [
					{"name": "search_logs", "file": "network/metrics.log", "query": "loss="},
					{"name": "search_logs", "file": "node-10-0-1-18/storage.log", "query": "flush"}
				],
				"memory": "阶段3：网络丢包率为 0.00%（反证排除网络故障 ev-net-healthy）；但副节点 10.0.1.18 上 /dev/sdb 发生长达 26.8 秒的阻塞（ev-secondary-disk-stall）。"
			}`, nil

		case 4:
			// Step 4: 磁盘长时间阻塞，需要深潜系统内核日志查看是否物理坏道还是系统资源枯竭
			recordedThoughts = append(recordedThoughts, "Step 4: 下钻排查副节点内核 syslog，确定究竟是物理坏道还是操作系统资源受阻。")
			return `{
				"tool": {"name": "search_logs", "file": "node-10-0-1-18/syslog", "query": "reclaim"},
				"memory": "阶段4：syslog 证实后台 data-backup.service 耗尽内存，内核触发严重 Direct Reclaim 导致脏页回写队列被挂起 24.8 秒（ev-secondary-direct-reclaim）。"
			}`, nil

		case 5:
			// Step 5: 综合所有证据，形成完整因果链闭环，提交最终裁决
			recordedThoughts = append(recordedThoughts, "Step 5: 所有环节证据确凿且形成完整时序因果链，交付 supported 最终诊断。")
			return `{
				"result": {
					"summary": "业务卷写入超时根因系副节点 10.0.1.18 部署的备份进程过度消耗内存引发内核 Direct Reclaim 停顿，导致磁盘写入队列阻塞，连锁引发主副本同步超时与客户端超时",
					"verdict": "supported",
					"root_cause_component": "storage-secondary-os",
					"observations": [
						{
							"statement": "客户端在 03:15:10 报告 vol-alpha-909 写入 chunk-77492 达到 30s 超时",
							"evidence_ids": ["ev-client-timeout"]
						},
						{
							"statement": "主节点 10.0.1.12 本地 NVMe 写入正常，但向副节点 10.0.1.18 复制发生超时",
							"evidence_ids": ["ev-primary-repl-timeout"]
						},
						{
							"statement": "主副节点间 10Gbps 网络通信正常，无丢包与重传，排除网络拥塞",
							"evidence_ids": ["ev-net-healthy"]
						},
						{
							"statement": "副节点 10.0.1.18 的 /dev/sdb 磁盘写入被阻塞长达 26.8 秒",
							"evidence_ids": ["ev-secondary-disk-stall"]
						},
						{
							"statement": "副节点内核因 data-backup.service 突发占用大内存导致 Direct Reclaim 挂起 24.8 秒并阻塞脏页回写队列",
							"evidence_ids": ["ev-secondary-direct-reclaim"]
						}
					],
					"hypotheses": [],
					"unknowns": [],
					"causal_links": [
						{
							"from": "storage-secondary-os",
							"to": "storage-secondary-disk",
							"explanation": "内核直接内存回收阻塞导致磁盘回写队列挂起",
							"evidence_ids": ["ev-secondary-direct-reclaim", "ev-secondary-disk-stall"]
						},
						{
							"from": "storage-secondary-disk",
							"to": "storage-primary",
							"explanation": "副节点磁盘写入延迟超时导致主节点副本复制失败",
							"evidence_ids": ["ev-secondary-disk-stall", "ev-primary-repl-timeout"]
						},
						{
							"from": "storage-primary",
							"to": "storage-client",
							"explanation": "主节点副本同步超时导致客户端写入最终超时",
							"evidence_ids": ["ev-primary-repl-timeout", "ev-client-timeout"]
						}
					],
					"suggested_actions": [
						{
							"title": "限制后台备份服务 cgroup 内存",
							"action": "为 data-backup.service 设置 MemoryMax=8G 隔离保障",
							"risk_level": "medium"
						}
					],
					"memory": "全链条因果确凿，物理日志证据已全部登记并交叉核验。"
				}
			}`, nil

		default:
			return `{"result":{"summary":"完成","verdict":"insufficient","memory":"已完成"}}`, nil
		}
	}

	checkpointCalls := 0
	checkpointFunc := func(memory, phase string, logChunk ...string) error {
		checkpointCalls++
		return nil
	}

	// 4. 构建任务并注入 ReAct 优化引擎策略
	policy := model.DefaultReActEnginePolicy()
	policy.MaxStepsPerSlice = 15
	policy.MaxParallelTools = 4
	policy.ObsMaskHotTurns = 2
	policy.ObsMaskThresholdBytes = 300 // 测试折叠敏感度

	task := Task{
		JobID: "job-storage-rca-001",
		Run:   model.DiagnosisRun{ID: "run-rca-001"},
		Issue: model.DiagnosisIssue{
			ID:        "issue-root-cause",
			Kind:      "synthesis",
			Component: "storage-system",
		},
		Agent: model.DiagnosisAgent{
			ID:           "sre-storage-architect",
			Name:         "存储首席 SRE",
			Instructions: "进行分布式存储端到端深度因果推演，严格基于物理证据定位根因，排除虚假假说并闭环因果关系。",
			Executor:     "builtin",
		},
		ReActPolicy: &policy,
		ValidateResult: func(f model.DiagnosisFinding) error {
			if f.Verdict == "supported" && len(f.CausalLinks) == 0 {
				return fmt.Errorf("supported verdict must supply causal_links")
			}
			if len(f.Observations) < 3 {
				return fmt.Errorf("insufficient evidence observations: %d < 3", len(f.Observations))
			}
			return nil
		},
	}

	// 装载已核验真实证据池到任务
	for _, ev := range evidenceRegistry {
		task.Evidence = append(task.Evidence, ev)
	}

	// 5. 启动 ReAct 多步推理引擎执行
	finding, err := Execute(context.Background(), task, completeFunc, toolFunc, checkpointFunc)
	if err != nil {
		t.Fatalf("ReAct complex execution failed: %v", err)
	}

	// 6. 深度断言校验：验证多步推演能力与机制成效
	execCount := atomic.LoadInt32(&toolExecCount)
	t.Logf("推演轮次统计: 模型交互轮次 = %d, 工具执行调用 = %d, 检查点记录 = %d", turn, execCount, checkpointCalls)
	for i, thought := range recordedThoughts {
		t.Logf("  [%d] %s", i+1, thought)
	}

	// 验证经过了完整的 5 轮深度闭环推演
	if turn != 5 {
		t.Errorf("expected exactly 5 ReAct turns for complex reasoning, got %d", turn)
	}

	// 验证工具至少执行了 5 次（其中第 2 轮和第 3 轮各为 2 次批量并行调用）
	if execCount < 5 {
		t.Errorf("expected at least 5 tool executions (with batch parallels), got %d", execCount)
	}

	// 验证最终裁决的权威性与完整性
	if finding.Verdict != "supported" {
		t.Errorf("expected verdict 'supported', got %q", finding.Verdict)
	}
	if !strings.Contains(finding.Summary, "Direct Reclaim") && !strings.Contains(finding.Summary, "备份进程") {
		t.Errorf("expected summary to identify Direct Reclaim / backup root cause, got: %s", finding.Summary)
	}
	if len(finding.CausalLinks) != 3 {
		t.Errorf("expected 3 cascading causal links, got %d", len(finding.CausalLinks))
	}
	if len(finding.Observations) != 5 {
		t.Errorf("expected 5 solid observations with evidence, got %d", len(finding.Observations))
	}

	// 验证常驻证据账本：检查最后一次交互的 Prompt 是否在折叠后保留了已确认证据账本
	lastPrompt := recordedPrompts[len(recordedPrompts)-1]
	if !strings.Contains(lastPrompt, "VERIFIED EVIDENCE LEDGER") && !strings.Contains(lastPrompt, "已确认有效证据账本") {
		t.Errorf("expected last prompt to retain permanent evidence ledger")
	}
	for _, expectedEv := range []string{"ev-client-timeout", "ev-primary-repl-timeout", "ev-net-healthy", "ev-secondary-disk-stall"} {
		if !strings.Contains(lastPrompt, expectedEv) {
			t.Errorf("expected permanent evidence ledger in prompt to retain %s", expectedEv)
		}
	}

	// 验证反证法排除有效性：确认排除网络假说的证据生效
	netObsFound := false
	for _, obs := range finding.Observations {
		if strings.Contains(obs.Statement, "排除网络") || strings.Contains(obs.Statement, "网络通信正常") {
			netObsFound = true
			if len(obs.EvidenceIDs) == 0 || obs.EvidenceIDs[0] != "ev-net-healthy" {
				t.Errorf("expected network hypothesis refutation to cite ev-net-healthy, got: %+v", obs.EvidenceIDs)
			}
		}
	}
	if !netObsFound {
		t.Errorf("expected observation refuting network congestion hypothesis")
	}

	t.Logf("✔ 分布式存储复杂根因推演与 ReAct 多步状态机校验 100%% 通过！")
}

// TestReAct_ComplexHypothesisFalsificationAndSelfHealing 对抗性复杂推演测试：
// 模拟专家在排查过程中产生错误假说 -> 通过并行取证反驳证伪 -> 触发原位自愈校验并成功收敛交付。
func TestReAct_ComplexHypothesisFalsificationAndSelfHealing(t *testing.T) {
	step := 0
	var receivedPromptAtHealing string

	completeFunc := func(ctx context.Context, system, prompt string) (string, error) {
		step++
		switch step {
		case 1:
			// Step 1: 提出网络丢包假说，发起网络日志查询
			return `{
				"tool": {"name": "search_logs", "query": "packet loss"},
				"memory": "怀疑网络丢包导致心跳断连，验证假说 H1。"
			}`, nil

		case 2:
			// Step 2: 收到网络正常结果，放弃 H1，转向磁盘与配置检查（并行调用）
			return `{
				"tools": [
					{"name": "search_logs", "query": "disk write slow"},
					{"name": "read_log_context", "file": "osd.log", "start_line": 100}
				],
				"memory": "H1(网络丢包)被事实反驳。H2(磁盘慢)获得初步证据 ev-osd-slow。"
			}`, nil

		case 3:
			// Step 3: 尝试提交结果，但故意遗漏因果链 (触发 ValidateResult 拦截)
			return `{
				"result": {
					"summary": "OSD 磁盘变慢导致心跳超时",
					"verdict": "supported",
					"observations": [
						{"statement": "网络正常无丢包", "evidence_ids": ["ev-net-ok"]},
						{"statement": "OSD 磁盘写入延迟 5000ms", "evidence_ids": ["ev-osd-slow"]}
					],
					"causal_links": [],
					"memory": "尝试提交初步报告"
				}
			}`, nil

		case 4:
			// Step 4: 原位自愈！收到校验驳回反馈后，在当前上下文补全因果链
			receivedPromptAtHealing = prompt
			return `{
				"result": {
					"summary": "已核验：OSD 磁盘变慢导致心跳超时，已排除网络丢包",
					"verdict": "supported",
					"observations": [
						{"statement": "网络正常无丢包", "evidence_ids": ["ev-net-ok"]},
						{"statement": "OSD 磁盘写入延迟 5000ms", "evidence_ids": ["ev-osd-slow"]}
					],
					"causal_links": [
						{
							"from": "disk",
							"to": "heartbeat",
							"explanation": "磁盘I/O排队阻塞导致心跳回复线程超时",
							"evidence_ids": ["ev-osd-slow"]
						}
					],
					"memory": "根据驳回指引原地补齐因果链，完成自愈"
				}
			}`, nil

		default:
			return `{"result":{"summary":"收尾","verdict":"insufficient","memory":"mem"}}`, nil
		}
	}

	toolFunc := func(ctx context.Context, req ToolRequest) (json.RawMessage, error) {
		if req.Query == "packet loss" {
			return json.RawMessage(`{"matches":[{"text":"loss=0.00% retrans=0"}],"match_count":1,"evidence_id":"ev-net-ok"}`), nil
		}
		return json.RawMessage(`{"matches":[{"text":"disk /dev/sdb write latency 5200ms"}],"match_count":1,"evidence_id":"ev-osd-slow"}`), nil
	}

	checkpointFunc := func(memory, phase string, logChunk ...string) error {
		return nil
	}

	policy := model.DefaultReActEnginePolicy()
	policy.InLoopValidationRetries = 2

	task := Task{
		JobID:       "job-healing-001",
		Run:         model.DiagnosisRun{ID: "run-001"},
		Issue:       model.DiagnosisIssue{ID: "issue-001", Kind: "synthesis"},
		Agent:       model.DiagnosisAgent{ID: "sre-agent", Executor: "builtin"},
		ReActPolicy: &policy,
		ValidateResult: func(f model.DiagnosisFinding) error {
			if f.Verdict == "supported" && len(f.CausalLinks) == 0 {
				return fmt.Errorf("supported 判定必须提供明确的因果链路 causal_links")
			}
			return nil
		},
	}

	finding, err := Execute(context.Background(), task, completeFunc, toolFunc, checkpointFunc)
	if err != nil {
		t.Fatalf("Execute failed: %v", err)
	}

	if step != 4 {
		t.Errorf("expected 4 steps including 1 in-loop self-healing retry, got %d", step)
	}
	if len(finding.CausalLinks) != 1 {
		t.Errorf("expected self-healed finding to contain causal link, got %+v", finding.CausalLinks)
	}
	if !strings.Contains(receivedPromptAtHealing, "IN-LOOP VALIDATION FAILED") && !strings.Contains(receivedPromptAtHealing, "因果链路") {
		t.Errorf("expected model to receive in-loop validation rejection guidance")
	}

	t.Logf("✔ 假说证伪与循环内原位自愈（In-Loop Self-Healing）对抗测试 100%% 通过！")
}
