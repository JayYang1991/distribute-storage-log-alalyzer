package ai

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func findSingleFileGoldenCasesPath(t *testing.T) (string, string) {
	t.Helper()
	candidates := []string{
		"../../testdata/evals/single_file/cases.json",
		"../testdata/evals/single_file/cases.json",
		"testdata/evals/single_file/cases.json",
	}
	for _, p := range candidates {
		if abs, err := filepath.Abs(p); err == nil {
			if _, statErr := os.Stat(abs); statErr == nil {
				return abs, filepath.Dir(abs)
			}
		}
	}
	t.Fatalf("无法定位 single_file 评测用例文件 cases.json")
	return "", ""
}

// TestSingleFile_OfflineGoldenEvaluations 将 8 场景离线黄金基准内嵌到 go test 保证防退化
func TestSingleFile_OfflineGoldenEvaluations(t *testing.T) {
	casesFile, casesDir := findSingleFileGoldenCasesPath(t)
	raw, err := os.ReadFile(casesFile)
	if err != nil {
		t.Fatalf("读取评测用例失败: %v", err)
	}

	var cases []SingleFileGoldenCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatalf("解析评测用例 JSON 失败: %v", err)
	}

	if len(cases) < 8 {
		t.Fatalf("预期至少 8 个黄金用例，实际仅加载 %d 个", len(cases))
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.ID+"_"+tc.Title, func(t *testing.T) {
			res := EvaluateSingleFileGoldenCase(casesDir, tc, false)
			if res.Status != "PASS" {
				t.Fatalf("黄金用例 [%s] 评测失败: warnings=%v", tc.Title, res.Warnings)
			}
			if !res.SpanCoveragePassed {
				t.Errorf("跨度物理覆盖未通过: %v", res.Warnings)
			}
			if !res.CitationPassed {
				t.Errorf("出处引证校验未通过: %v", res.Warnings)
			}
			if !res.NegativeChecksPassed {
				t.Errorf("负向用例拦截未通过: %v", res.Warnings)
			}
			if !res.UncertaintyVerified {
				t.Errorf("不确定性客观标注未通过: %v", res.Warnings)
			}
			if !res.ActionRiskVerified {
				t.Errorf("操作风险警示未通过: %v", res.Warnings)
			}
			if res.RetentionRecall < 1.0 {
				t.Errorf("必要证据关键词召回率未达 100%%: %.2f", res.RetentionRecall)
			}
		})
	}
}

// TestSingleFile_OfflineGoldenEvaluatorSummary 运行聚合评估并断言全案通过
func TestSingleFile_OfflineGoldenEvaluatorSummary(t *testing.T) {
	casesFile, _ := findSingleFileGoldenCasesPath(t)
	summary, err := RunSingleFileGoldenEvaluation(casesFile, false)
	if err != nil {
		t.Fatalf("运行聚合评测失败: %v", err)
	}
	if summary.OverallStatus != "PASS" {
		t.Fatalf("聚合评测结果期望 PASS, 实际为 %s (通过: %d, 失败: %d)",
			summary.OverallStatus, summary.PassedCases, summary.FailedCases)
	}
	if summary.PassedCases != summary.TotalCases {
		t.Fatalf("通过用例数 (%d) 不等于总数 (%d)", summary.PassedCases, summary.TotalCases)
	}
}
