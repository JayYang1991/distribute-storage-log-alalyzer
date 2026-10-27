package main

import (
	"dist-log-analyzer/internal/console"
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"dist-log-analyzer/internal/ai"
)

var consoleOut = console.NewWriter(os.Stdout)

func main() {
	flag.CommandLine.SetOutput(console.NewWriter(os.Stderr))
	casesPathFlag := flag.String("cases", "testdata/evals/single_file/cases.json", "Path to golden cases JSON")
	outFileFlag := flag.String("out", "", "Optional path to write JSON evaluation output")
	liveFlag := flag.Bool("live", false, "Unsupported: live evaluation is not implemented (always returns error)")
	quietFlag := flag.Bool("quiet", false, "Only output JSON summary, suppress banner")
	flag.Parse()

	summary, err := ai.RunSingleFileGoldenEvaluation(*casesPathFlag, *liveFlag)
	if err != nil {
		fmt.Fprintf(console.NewWriter(os.Stderr), "❌ 评测执行失败: %v\n", err)
		os.Exit(1)
	}

	jsonBytes, err := json.MarshalIndent(summary, "", "  ")
	if err != nil {
		fmt.Fprintf(console.NewWriter(os.Stderr), "❌ 序列化评测报告失败: %v\n", err)
		os.Exit(1)
	}

	if *outFileFlag != "" {
		if err := os.WriteFile(*outFileFlag, jsonBytes, 0644); err != nil {
			fmt.Fprintf(console.NewWriter(os.Stderr), "❌ 写入输出文件失败: %v\n", err)
			os.Exit(1)
		}
	}

	if !*quietFlag {
		fmt.Fprintln(consoleOut, "\n========================================================")
		fmt.Fprintln(consoleOut, "📊 单文件 AI 离线确定性特征初筛与引证溯源金标准评测报告")
		fmt.Fprintln(consoleOut, "========================================================")
		fmt.Fprintf(consoleOut, "评测时间: %s\n", summary.EvaluatedAt)
		fmt.Fprintf(consoleOut, "运行模式: %s\n", summary.ExecutionMode)
		fmt.Fprintf(consoleOut, "总用例数: %d | 通过: %d | 失败: %d | 耗时: %dms\n",
			summary.TotalCases, summary.PassedCases, summary.FailedCases, summary.DurationMs)
		fmt.Fprintf(consoleOut, "总体验收结果: [%s]\n", summary.OverallStatus)
		fmt.Fprintln(consoleOut, "--------------------------------------------------------")
		for _, c := range summary.Cases {
			mark := "✔ PASS"
			if c.Status != "PASS" {
				mark = "✖ FAIL"
			}
			fmt.Fprintf(consoleOut, " [%s] %s: 召回率=%.1f%%, 跨度覆盖=%v, 引证校验=%v, 负向拦截=%v\n",
				mark, c.Title, c.RetentionRecall*100, c.SpanCoveragePassed, c.CitationPassed, c.NegativeChecksPassed)
			for _, w := range c.Warnings {
				fmt.Fprintf(consoleOut, "    ⚠️ %s\n", w)
			}
		}
		fmt.Fprintln(consoleOut, "--------------------------------------------------------")
		fmt.Fprintf(consoleOut, "说明: %s\n", summary.Disclaimer)
		fmt.Fprintln(consoleOut, "========================================================")
	}

	// 始终输出最终标准 JSON 至 stdout 供自动化流水线解析
	fmt.Println(string(jsonBytes))

	if summary.OverallStatus != "PASS" {
		os.Exit(1)
	}
}
