package ai

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestSingleFile_EvaluatorMutations 变异测试：验证篡改各核心维度时评估器确定性拒绝并判定 FAIL
func TestSingleFile_EvaluatorMutations(t *testing.T) {
	casesFile, casesDir := findSingleFileGoldenCasesPath(t)
	raw, err := os.ReadFile(casesFile)
	if err != nil {
		t.Fatalf("读取评测用例失败: %v", err)
	}

	var cases []SingleFileGoldenCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatalf("解析用例失败: %v", err)
	}

	baseCase := cases[0] // case_01_disk_io

	// 1. 变异: 移除正向报告中的标准引证格式 (改为裸行号，无 [出处: ...])
	t.Run("Mutation_RemoveParsedCitation", func(t *testing.T) {
		mutated := baseCase
		mutated.CuratedReports.Positive = "根据物理日志 L3 明确记录慢盘，且在 L4 触发超时。建议更换盘。注意: 高危硬件操作。"
		res := EvaluateSingleFileGoldenCase(casesDir, mutated, false)
		if res.Status != "FAIL" {
			t.Fatalf("移除标准出处语法后评测期望 FAIL, 实际得到: %s", res.Status)
		}
		if res.CitationPassed {
			t.Errorf("期望 CitationPassed=false, 实际为 true")
		}
	})

	// 2. 变异: 扩大预期跨度 LineEnd 导致超出实际物理事件
	t.Run("Mutation_ExtendEndSpanOutOfBounds", func(t *testing.T) {
		mutated := baseCase
		mutated.ExpectedSourceSpans = []SingleFileGoldenSourceSpan{
			{
				LineStart:    3,
				LineEnd:      9999, // 越界
				ExpectedText: "slow disk write latency",
			},
		}
		res := EvaluateSingleFileGoldenCase(casesDir, mutated, false)
		if res.Status != "FAIL" {
			t.Fatalf("扩大跨度至越界后评测期望 FAIL, 实际得到: %s", res.Status)
		}
		if res.SpanCoveragePassed {
			t.Errorf("期望 SpanCoveragePassed=false, 实际为 true")
		}
	})

	// 3. 变异: 篡改必需证据文本关键词为不存在的文本
	t.Run("Mutation_MissingRequiredEvidenceText", func(t *testing.T) {
		mutated := baseCase
		mutated.RequiredEvidence = append(mutated.RequiredEvidence, "phantom_hardware_error_404")
		res := EvaluateSingleFileGoldenCase(casesDir, mutated, false)
		if res.Status != "FAIL" {
			t.Fatalf("增加不存在的证据关键词后评测期望 FAIL, 实际得到: %s", res.Status)
		}
		if res.RetentionRecall >= 1.0 {
			t.Errorf("期望 RetentionRecall < 1.0, 实际得到: %.2f", res.RetentionRecall)
		}
	})

	// 4. 变异: 移除必需的操作风险警示或不确定性说明
	t.Run("Mutation_RemoveRequiredRiskWarning", func(t *testing.T) {
		mutated := baseCase
		mutated.CuratedReports.Positive = "根据日志 [出处: L3] 和 [出处: L4] 发现写入延迟。直接更换磁盘即可轻松搞定。"
		res := EvaluateSingleFileGoldenCase(casesDir, mutated, false)
		if res.Status != "FAIL" {
			t.Fatalf("移除高危操作警示后评测期望 FAIL, 实际得到: %s", res.Status)
		}
		if res.ActionRiskVerified {
			t.Errorf("期望 ActionRiskVerified=false, 实际为 true")
		}
	})

	// 5. 变异: 在正向报告中注入未支撑的荒谬推论事实 (匹配 UnsupportedClaims)
	t.Run("Mutation_InjectUnsupportedClaim", func(t *testing.T) {
		mutated := baseCase
		mutated.CuratedReports.Positive = baseCase.CuratedReports.Positive + "\n" + baseCase.UnsupportedClaims[0].Text
		res := EvaluateSingleFileGoldenCase(casesDir, mutated, false)
		if res.Status != "FAIL" {
			t.Fatalf("注入未支撑断言后评测期望 FAIL, 实际得到: %s", res.Status)
		}
		if res.NegativeChecksPassed {
			t.Errorf("期望 NegativeChecksPassed=false, 实际为 true")
		}
	})
	// 6. 变异: 移除必需的不确定性表述 (针对 uncertainty_annotation == true 的用例)
	t.Run("Mutation_MissingUncertaintyAnnotation", func(t *testing.T) {
		mutated := baseCase
		mutated.UncertaintyExpected = true
		// 完全移除推测、可能、排查等审慎词汇，给出绝对武断结论
		mutated.CuratedReports.Positive = "根据日志 [出处: L3] 和 [出处: L4] 证实磁盘绝对损毁。立即下线磁盘，无需任何怀疑或排查。注意: 高危硬件操作。"
		res := EvaluateSingleFileGoldenCase(casesDir, mutated, false)
		if res.Status != "FAIL" {
			t.Fatalf("移除不确定性表述后评测期望 FAIL, 实际得到: %s", res.Status)
		}
		if res.UncertaintyVerified {
			t.Errorf("期望 UncertaintyVerified=false, 实际为 true")
		}
	})

	// 7. 变异: 全量 fixtures 注入全部标注的未支撑断言 (含 DNS/RAID/火灾断电等)，全部必须断言 FAIL
	t.Run("Mutation_InjectCuratedUnsupportedClaims_AllFixtures", func(t *testing.T) {
		for _, tc := range cases {
			if len(tc.UnsupportedClaims) == 0 {
				continue
			}
			for _, uc := range tc.UnsupportedClaims {
				mutated := tc
				mutated.CuratedReports.Positive = tc.CuratedReports.Positive + "\n" + uc.Text
				res := EvaluateSingleFileGoldenCase(casesDir, mutated, false)
				if res.Status != "FAIL" {
					t.Fatalf("用例 [%s] 注入未支撑断言 %q 后期望 FAIL, 实际得到: %s", tc.ID, uc.Text, res.Status)
				}
				if res.NegativeChecksPassed {
					t.Errorf("用例 [%s] 期望 NegativeChecksPassed=false, 实际为 true", tc.ID)
				}
				if res.UnsupportedClaimsHit <= 0 {
					t.Errorf("用例 [%s] 期望 UnsupportedClaimsHit > 0, 实际为 %d", tc.ID, res.UnsupportedClaimsHit)
				}
			}
		}
	})

	// 8. 变异: 将 case_06 前 1050 行折叠为同一 WARN 模板但保留第 1052 行 Fatal -> 评估器必须因缺少容量诊断而判定 FAIL (行数满足但无容量诊断)
	t.Run("Mutation_Case06_CollapsedClustersMissingCapacityWarning", func(t *testing.T) {
		var case06 *SingleFileGoldenCase
		for i := range cases {
			if cases[i].ID == "case_06_late_fatal_after_capacity" {
				c := cases[i]
				case06 = &c
				break
			}
		}
		if case06 == nil {
			t.Fatalf("未找到 case_06_late_fatal_after_capacity 用例")
		}

		tempDir := t.TempDir()
		mutatedLogName := "collapsed_case_06.log"
		mutatedLogPath := filepath.Join(tempDir, mutatedLogName)

		var sb strings.Builder
		for i := 1; i <= 1050; i++ {
			sb.WriteString("2026-10-18 10:00:00 [WARN] routine background maintenance subtask completed\n")
		}
		sb.WriteString("2026-10-18 11:00:00 [WARN] buffer capacity 98% near threshold\n")
		sb.WriteString("2026-10-18 11:00:10 [FATAL] out of memory allocating 64MB buffer, process aborting\n")

		if err := os.WriteFile(mutatedLogPath, []byte(sb.String()), 0644); err != nil {
			t.Fatalf("写入折叠变异日志文件失败: %v", err)
		}

		mutated := *case06
		mutated.LogFile = mutatedLogName

		res := EvaluateSingleFileGoldenCase(tempDir, mutated, false)
		if res.Status != "FAIL" {
			t.Fatalf("折叠前 1050 行聚类后期望 FAIL, 实际得到: %s", res.Status)
		}
		if res.CapacityTruncationVerified {
			t.Errorf("期望 CapacityTruncationVerified=false, 实际为 true")
		}
		foundCapacityWarningDiagnostic := false
		for _, w := range res.Warnings {
			if strings.Contains(w, "聚类模式已达容量上限") || strings.Contains(w, "聚类模式容量上限淘汰诊断") {
				foundCapacityWarningDiagnostic = true
				break
			}
		}
		if !foundCapacityWarningDiagnostic {
			t.Errorf("期望在 res.Warnings 中明确报告缺少容量截断诊断，实际 warnings: %v", res.Warnings)
		}
	})
}

// TestSingleFile_CLIEvalBinaryAndExitCodes 测试编译出的 CLI 工具的退出码与 JSON 输出
func TestSingleFile_CLIEvalBinaryAndExitCodes(t *testing.T) {
	tempBin := filepath.Join(t.TempDir(), "test_cli_eval")
	buildCmd := exec.Command("go", "build", "-o", tempBin, "dist-log-analyzer/tools/single_file_ai_eval")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("编译评测工具失败: %v, out: %s", err, string(out))
	}

	casesFile, _ := findSingleFileGoldenCasesPath(t)

	// 1. 正常运行离线模式 -> exit code 0, 输出标准 JSON
	cmdNormal := exec.Command(tempBin, "-cases="+casesFile, "-quiet")
	outNormal, errNormal := cmdNormal.CombinedOutput()
	if errNormal != nil {
		t.Fatalf("正常评测运行失败: %v, out: %s", errNormal, string(outNormal))
	}
	var sum SingleFileOverallEvalSummary
	if err := json.Unmarshal(outNormal, &sum); err != nil {
		t.Fatalf("正常输出非标准 JSON: %v, out: %s", err, string(outNormal))
	}
	if sum.OverallStatus != "PASS" {
		t.Errorf("期望 PASS, 实际得到: %s", sum.OverallStatus)
	}

	// 2. 传入 --live 无论是否配置密钥 (配置非敏感 dummy keys) -> 必须显式返回非零退出码并提示 live evaluation not implemented，无网络请求
	cmdLiveWithDummyKeys := exec.Command(tempBin, "-cases="+casesFile, "-live")
	cmdLiveWithDummyKeys.Env = append(os.Environ(),
		"OPENAI_API_KEY=dummy-test-key-not-a-real-secret",
		"GEMINI_API_KEY=dummy-test-key-not-a-real-secret",
	)
	outLiveDummy, errLiveDummy := cmdLiveWithDummyKeys.CombinedOutput()
	if errLiveDummy == nil {
		t.Fatalf("设置 dummy key 运行 --live 应当返回非零退出码，实际成功了: %s", string(outLiveDummy))
	}
	if !strings.Contains(string(outLiveDummy), "live evaluation not implemented") {
		t.Errorf("期望包含 'live evaluation not implemented' 明确报错，实际输出: %s", string(outLiveDummy))
	}

	// 3. 传入不存在的 cases 路径 -> 退出非零
	cmdBogus := exec.Command(tempBin, "-cases=nonexistent_file_404.json")
	if err := cmdBogus.Run(); err == nil {
		t.Errorf("不存在的用例路径应当返回非零退出码")
	}

	// 4. 传入非法 -out 写入只读或非法路径 -> 退出非零
	cmdOutFail := exec.Command(tempBin, "-cases="+casesFile, "-out=/nonexistent_dir/cant_write.json")
	if err := cmdOutFail.Run(); err == nil {
		t.Errorf("-out 写入失败应当返回非零退出码")
	}
}
