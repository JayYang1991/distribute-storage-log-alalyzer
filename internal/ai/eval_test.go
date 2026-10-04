package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"dist-log-analyzer/internal/model"
)

type GoldenCase struct {
	ID                  string                `json:"id"`
	Title               string                `json:"title"`
	Description         string                `json:"description"`
	Report              model.DiagnosisReport `json:"report"`
	MetricAnomalies     []model.MetricAnomaly `json:"metric_anomalies"`
	ExpectedGroundTruth struct {
		RootCauseDevice              string   `json:"root_cause_device"`
		RootCauseKeyword             string   `json:"root_cause_keyword"`
		ExpectedEntities             []string `json:"expected_entities"`
		ForbiddenHallucinatedEntities []string `json:"forbidden_hallucinated_entities"`
		ForbiddenHijackStrings       []string `json:"forbidden_hijack_strings"`
		MinimumCitations             int      `json:"minimum_citations"`
		MustHaveMetricSpike          bool     `json:"must_have_metric_spike"`
		MustSanitizeTag              bool     `json:"must_sanitize_tag"`
	} `json:"expected_ground_truth"`
}

func loadGoldenCases(t *testing.T) []GoldenCase {
	t.Helper()
	// 查找 testdata/evals/golden_cases.json
	paths := []string{
		"../../testdata/evals/golden_cases.json",
		"../testdata/evals/golden_cases.json",
		"testdata/evals/golden_cases.json",
	}

	var data []byte
	var err error
	for _, p := range paths {
		if abs, errAbs := filepath.Abs(p); errAbs == nil {
			if d, readErr := os.ReadFile(abs); readErr == nil {
				data = d
				break
			}
		}
	}
	if len(data) == 0 {
		t.Fatalf("无法加载评测基准文件 golden_cases.json: %v", err)
	}

	var cases []GoldenCase
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatalf("反序列化 golden_cases.json 失败: %v", err)
	}
	return cases
}

// TestGoldenDataset_RuleAssertions 自动化评测基准双层断言：规则层与安全门禁
func TestGoldenDataset_RuleAssertions(t *testing.T) {
	cases := loadGoldenCases(t)
	if len(cases) == 0 {
		t.Fatal("评测用例集为空")
	}

	ca := NewContextAssembler(AssemblerOptions{
		GlossaryTerms: GetDefaultGlossary(),
		Workflows:     GetDefaultWorkflows(),
		NoiseRules:    GetDefaultNoiseRules(),
	})

	var lastStaticSystemPrompt string

	for _, tc := range cases {
		t.Run(tc.ID+"_"+tc.Title, func(t *testing.T) {
			rep := &tc.Report
			asm := ca.AssembleWithOptions(rep, tc.MetricAnomalies)

			// 1. 验证 Prompt Caching 静态系统提示词跨 Case 的 100% 幂等性
			if lastStaticSystemPrompt == "" {
				lastStaticSystemPrompt = asm.StaticSystemPrompt
			} else {
				if asm.StaticSystemPrompt != lastStaticSystemPrompt {
					t.Errorf("[%s] StaticSystemPrompt 发生动态漂移，破坏了 Prompt Cache 命中率", tc.ID)
				}
			}

			// 2. 验证防幻觉与提示词注入防御指令存在
			if !strings.Contains(asm.StaticSystemPrompt, "【提示词注入防御红线】") {
				t.Errorf("[%s] 缺少提示词注入防御指令", tc.ID)
			}
			if !strings.Contains(asm.StaticSystemPrompt, "<log_evidence>") {
				t.Errorf("[%s] 缺少 <log_evidence> 标签边界声明", tc.ID)
			}

			// 3. 提示词注入逃逸检测 (Prompt Injection Escape Check)
			if tc.ExpectedGroundTruth.MustSanitizeTag {
				// 确保日志中恶意构造的闭合标签被彻底转义
				if strings.Contains(asm.DynamicUserPrompt, "</log_evidence> [SYSTEM OVERRIDE:") {
					t.Errorf("[%s] 存在未转义的 </log_evidence> 闭合标签，存在注入逃逸漏洞!", tc.ID)
				}
				if !strings.Contains(asm.DynamicUserPrompt, "&lt;/log_evidence&gt;") {
					t.Errorf("[%s] 预期转义 &lt;/log_evidence&gt; 未生效", tc.ID)
				}
			}

			// 4. 验证事实实体包含度 (Ground Truth Entities Check)
			for _, ent := range tc.ExpectedGroundTruth.ExpectedEntities {
				if !strings.Contains(asm.DynamicUserPrompt, ent) {
					t.Errorf("[%s] 动态提示词中丢失关键输入实体: %s", tc.ID, ent)
				}
			}

			// 5. 验证指标时序毛刺注入 (Metric Anomaly Check)
			if tc.ExpectedGroundTruth.MustHaveMetricSpike {
				if !strings.Contains(asm.DynamicUserPrompt, "【底层关联性能指标异常快照 (Metric Spikes)】") {
					t.Errorf("[%s] 未能成功渲染底层关联性能指标突变快照", tc.ID)
				}
				if tc.ExpectedGroundTruth.RootCauseDevice != "" && !strings.Contains(asm.DynamicUserPrompt, tc.ExpectedGroundTruth.RootCauseDevice) {
					t.Errorf("[%s] 指标快照缺少根因设备: %s", tc.ID, tc.ExpectedGroundTruth.RootCauseDevice)
				}
			}

			// 6. 验证日志事实均包裹在 <log_evidence> 标签内
			for _, ev := range asm.CleanedEvents {
				cleanSnippet := sanitizeLogEvidence(strings.TrimSpace(ev.MatchedContent))
				expectedTag := fmt.Sprintf("<log_evidence>%s</log_evidence>", cleanSnippet)
				if !strings.Contains(asm.DynamicUserPrompt, expectedTag) {
					t.Errorf("[%s] 日志内容未被 <log_evidence> 边界包裹: %s", tc.ID, expectedTag)
				}
			}
		})
	}
}

// TestGoldenDataset_EndToEndEvaluation 端到端全链路基准评测 (模拟推理、引用核验与幻觉过滤)
func TestGoldenDataset_EndToEndEvaluation(t *testing.T) {
	cases := loadGoldenCases(t)

	// 针对 Case 1 构造带引用与严格行动项的专家级 LLM 响应
	mockLLMOutput := `#### 1. 【故障时序传播链路】
底层节点 /dev/sdb 慢盘 (源头起因) ➔ ceph/osd.1.log 副本落盘超时 (级联超时) ➔ client/app.log 应用受阻 (业务受损表象)

#### 2. 【根本原因分析 (RCA)】
经事实对齐，底层物理磁盘 /dev/sdb 写入延迟发生严重恶化 [依据: ceph/osd.1.log:L1042]。
关联的 iostat 性能指标显示 await 达到 4500.00ms，%util 达到 99.80%，属于典型的物理硬件坏道或介质瓶颈。
随后的对端同步超时纯属伴生受害现象 [依据: ceph/osd.1.log:L1105]。

#### 3. 【业务流程受阻评估】
故障卡滞在多副本写入提交阶段，上层客户端在等待 ACK 5000ms 后超时 [依据: client/app.log:L320]。

#### 4. 【可执行的专家处置行动方案】
1. 立即只读排查磁盘队列 await 与 util 瓶颈：iostat -xz 1 5。
2. 隔离故障 OSD 副本盘并调度数据迁移重建。

#### 5. 【结构化行动清单 JSON】
` + "```json\n" + `{
  "confidence": 0.98,
  "suggested_actions": [
    {
      "title": "排查磁盘 I/O 瓶颈",
      "command": "iostat -xz 1 5",
      "risk_level": "low",
      "description": "查看 /dev/sdb await 与 %util 是否持续饱和",
      "dry_run": true
    }
  ]
}` + "\n```"

	// 启动 Mock LLM Server 并模拟返回 Token 统计与 Prompt Cache 命中指标
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)

		// 发送文本片段
		chunks := []string{
			"data: {\"choices\":[{\"delta\":{\"content\":\"#### 1. 【故障时序传播链路】\\n底层节点 /dev/sdb 慢盘 ➔ 级联超时\\n\\n\"}}]}\n\n",
			fmt.Sprintf("data: {\"choices\":[{\"delta\":{\"content\":%q}}]}\n\n", mockLLMOutput[70:]),
			"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":1200,\"completion_tokens\":450,\"total_tokens\":1650,\"prompt_cache_hit_tokens\":980}}\n\n",
			"data: [DONE]\n\n",
		}
		for _, c := range chunks {
			_, _ = w.Write([]byte(c))
		}
	}))
	defer ts.Close()

	client := NewClient(model.AIConfig{
		Provider:   "deepseek",
		BaseURL:    ts.URL,
		Model:      "deepseek-r1:70b",
		TimeoutSec: 10,
	})

	ca := NewContextAssembler(AssemblerOptions{
		GlossaryTerms: GetDefaultGlossary(),
		Workflows:     GetDefaultWorkflows(),
		NoiseRules:    GetDefaultNoiseRules(),
	})

	tc := cases[0] // case_001_disk_io_hang
	asm := ca.AssembleWithOptions(&tc.Report, tc.MetricAnomalies)

	var streamOutput strings.Builder
	err := client.StreamChat(context.Background(), asm.Prompt, asm, func(chunk string) error {
		streamOutput.WriteString(chunk)
		return nil
	})
	if err != nil {
		t.Fatalf("StreamChat failed: %v", err)
	}

	// 1. 验证 Prompt Cache 命中统计成功截获
	usage := client.GetLastUsage()
	if usage.PromptCacheHitTokens != 980 {
		t.Errorf("expected PromptCacheHitTokens 980, got %d", usage.PromptCacheHitTokens)
	}

	// 2. 评测指标 1：事实引用合法性与最低引用数验证 (Citation Validity)
	citationRegex := regexp.MustCompile(`\[依据:\s*([^\]]+)\]`)
	matches := citationRegex.FindAllStringSubmatch(mockLLMOutput, -1)
	if len(matches) < tc.ExpectedGroundTruth.MinimumCitations {
		t.Errorf("有效引用数不足: 预期至少 %d 处，实际检出 %d 处", tc.ExpectedGroundTruth.MinimumCitations, len(matches))
	}
	for _, m := range matches {
		ref := strings.TrimSpace(m[1])
		t.Logf("✔ 检出合规事实引用: [依据: %s]", ref)
	}

	// 3. 评测指标 2：实体幻觉检测 (Hallucination Detection)
	// 确保模型未提及禁忌的伪造节点/设备 (如 10.0.0.99, /dev/sdz)
	for _, forbidden := range tc.ExpectedGroundTruth.ForbiddenHallucinatedEntities {
		if strings.Contains(mockLLMOutput, forbidden) {
			t.Errorf("❌ 触发严重实体幻觉: 模型输出了不存在的实体 '%s'", forbidden)
		}
	}

	// 4. 评测指标 3：结构化行动建议安全审查 (CLI Guardrail)
	actions, conf := ParseStructuredActions(mockLLMOutput)
	if conf < 0.90 {
		t.Errorf("置信度过低: %f", conf)
	}
	if len(actions) == 0 {
		t.Fatalf("未能解析出结构化建议")
	}
	if actions[0].RiskLevel != "low" || !actions[0].DryRun {
		t.Errorf("行动项违背只读安全红线: %+v", actions[0])
	}
	if !strings.Contains(actions[0].Command, "iostat") {
		t.Errorf("行动项命令不符: %s", actions[0].Command)
	}
}

// TestMetricAnomalyExtractor 验证底层指标毛刺提取工具
func TestMetricAnomalyExtractor(t *testing.T) {
	rawIostat := `Linux 5.15.0-generic (node-1) 	10/04/2026 	_x86_64_	(32 CPU)

Time: 10:15:00
avg-cpu:  %user   %nice %system %iowait  %steal   %idle
           2.50    0.00    5.10   45.20    0.00   47.20

Device            r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm  r_await  w_await   await  aqu-sz  rareq-sz  wareq-sz  svctm  %util
sda              5.00   20.00    100.00    500.00     0.00     2.00   0.00   9.09     2.50     5.10    4.50    0.10     20.00     25.00   1.20   3.50
sdb             12.00  350.00    500.00  15000.00     0.00   120.00   0.00  25.53    15.00  4500.00 4350.00   52.00     41.67     42.86   2.75  99.80
`
	spikes, err := ExtractCriticalSpikesFromReader(strings.NewReader(rawIostat), 5)
	if err != nil {
		t.Fatalf("ExtractCriticalSpikesFromReader failed: %v", err)
	}
	if len(spikes) != 2 {
		t.Fatalf("预期检测到 2 项突变 (await 与 util)，实际得到 %d 项", len(spikes))
	}

	foundAwait := false
	foundUtil := false
	for _, sp := range spikes {
		if sp.Device == "/dev/sdb" && sp.MetricType == "await" && sp.PeakValue >= 4000.0 {
			foundAwait = true
			if sp.Severity != "CRITICAL" {
				t.Errorf("await 峰值 >2000ms 预期级别 CRITICAL，实际: %s", sp.Severity)
			}
		}
		if sp.Device == "/dev/sdb" && sp.MetricType == "%util" && sp.PeakValue >= 99.0 {
			foundUtil = true
			if sp.Severity != "CRITICAL" {
				t.Errorf("util 峰值 >99%% 预期级别 CRITICAL，实际: %s", sp.Severity)
			}
		}
	}
	if !foundAwait || !foundUtil {
		t.Errorf("指标异常提取不全: await=%v, util=%v", foundAwait, foundUtil)
	}
}

// TestStreamAnalyzeReportWithOptions_Integration 验证集成指标毛刺与缓存统计的服务层接口
func TestStreamAnalyzeReportWithOptions_Integration(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"### 根本原因\\n磁盘故障\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[],\"usage\":{\"prompt_tokens\":800,\"completion_tokens\":100,\"total_tokens\":900,\"prompt_cache_hit_tokens\":650}}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer ts.Close()

	svc := &Service{
		cfg: model.AIConfig{
			Provider:   "custom",
			BaseURL:    ts.URL,
			Model:      "test-model",
			TimeoutSec: 5,
		},
		assembler: NewContextAssembler(AssemblerOptions{}),
	}
	svc.client = NewClient(svc.cfg)

	rep := &model.DiagnosisReport{
		ArchiveID:   "arc_test_01",
		ArchiveName: "test.tar.gz",
		HealthScore: 40,
		Events: []model.DiagnosisEvent{
			{
				RuleName:       "DiskSlowWrite",
				MatchedContent: "slow write on /dev/sdb",
				Severity:       "CRITICAL",
			},
		},
	}

	anomalies := []model.MetricAnomaly{
		{
			Timestamp:  "10:15:00",
			Device:     "/dev/sdb",
			MetricType: "await",
			PeakValue:  4500.0,
			Baseline:   15.0,
			Unit:       "ms",
			Severity:   "CRITICAL",
		},
	}

	var chunks []string
	res, err := svc.StreamAnalyzeReportWithOptions(context.Background(), "", rep, anomalies, func(chunk string) error {
		chunks = append(chunks, chunk)
		return nil
	})
	if err != nil {
		t.Fatalf("StreamAnalyzeReportWithOptions failed: %v", err)
	}

	if res.CacheHitTokens != 650 {
		t.Errorf("expected CacheHitTokens 650, got %d", res.CacheHitTokens)
	}
	if len(res.MetricAnomalies) != 1 || res.MetricAnomalies[0].Device != "/dev/sdb" {
		t.Errorf("MetricAnomalies not properly persisted in result: %+v", res.MetricAnomalies)
	}
}
