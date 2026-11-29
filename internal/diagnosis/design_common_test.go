package diagnosis

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestDecodeAgentDesignJSON_ProseAndNestedBraces(t *testing.T) {
	raw := "<think>some reasoning {with braces}</think>\n好的，这是生成结果：\n```json\n{\"name\":\"存储专家\",\"instructions\":\"检查 {osd} 状态\",\"skill_ids\":[]}\n```\n请查收。"
	var draft AgentDesignDraft
	if err := decodeAgentDesignJSON(raw, &draft); err != nil {
		t.Fatalf("expected resilient JSON decode to succeed, got: %v", err)
	}
	if draft.Name != "存储专家" || !strings.Contains(draft.Instructions, "{osd}") {
		t.Fatalf("unexpected decoded draft: %+v", draft)
	}

	rawNoFence := "下面是输出：{\"id\":\"disk-check\",\"name\":\"磁盘检查\",\"description\":\"排查\",\"content\":\"步骤 {a}\"}"
	var skill SkillDesignDraft
	if err := decodeAgentDesignJSON(rawNoFence, &skill); err != nil {
		t.Fatalf("expected balanced object extraction to succeed, got: %v", err)
	}
	if skill.ID != "disk-check" {
		t.Fatalf("unexpected skill ID: %s", skill.ID)
	}
}

func TestRemainingSkillBudgetBytes(t *testing.T) {
	cfg := model.DiagnosisConfig{
		Skills: []model.DiagnosisSkill{
			{ID: "s1", Name: "n1", Description: "d1", Content: strings.Repeat("a", 1000), Files: map[string]string{"references/a.md": strings.Repeat("b", 500)}},
			{ID: "s2", Name: "n2", Description: "d2", Content: strings.Repeat("c", 2000)},
		},
	}
	remNew := remainingSkillBudgetBytes(cfg, "")
	used := (2 + 2 + 1000 + len("references/a.md") + 500) + (2 + 2 + 2000)
	if remNew != totalSharedSkillsBudgetBytes-used {
		t.Fatalf("expected %d remaining, got %d", totalSharedSkillsBudgetBytes-used, remNew)
	}
	remEdit := remainingSkillBudgetBytes(cfg, "s1")
	if remEdit != totalSharedSkillsBudgetBytes-(2+2+2000) {
		t.Fatalf("editing s1 should exclude s1 bytes, got %d", remEdit)
	}
}

func TestLintSkillDesignDraft(t *testing.T) {
	cfg := model.DiagnosisConfig{}
	badDraft := SkillDesignDraft{
		DiagnosisSkill: model.DiagnosisSkill{
			ID:          "disk-check",
			Name:        "磁盘检查",
			Description: "排查延迟",
			Content:     "---\nname: disk-check\n---\n请阅读 references/missing.md\nTODO: 补充步骤",
			Files: map[string]string{
				"references/unused.md": "实际内容",
			},
		},
	}
	errs, warns := lintSkillDesignDraft(badDraft, "", cfg)
	joinedErrs := strings.Join(errs, " | ")
	if !strings.Contains(joinedErrs, "YAML frontmatter") {
		t.Fatalf("expected duplicate frontmatter error, got: %v", errs)
	}
	if !strings.Contains(joinedErrs, "references/missing.md") {
		t.Fatalf("expected broken relative reference error, got: %v", errs)
	}
	if !strings.Contains(joinedErrs, "TODO") {
		t.Fatalf("expected placeholder error, got: %v", errs)
	}
	if !strings.Contains(strings.Join(warns, " | "), "references/unused.md") {
		t.Fatalf("expected unreferenced supporting file warning, got: %v", warns)
	}

	// Token advisory when core > 8000 bytes
	largeDraft := SkillDesignDraft{
		DiagnosisSkill: model.DiagnosisSkill{
			ID:          "large-skill",
			Name:        "大技能",
			Description: "测试",
			Content:     strings.Repeat("x", 9000),
		},
	}
	errs2, warns2 := lintSkillDesignDraft(largeDraft, "", cfg)
	if len(errs2) != 0 {
		t.Fatalf("expected no hard errors for large valid skill, got: %v", errs2)
	}
	if len(warns2) == 0 || !strings.Contains(warns2[0], "8000") {
		t.Fatalf("expected progressive disclosure advisory warning, got: %v", warns2)
	}
}

func TestDesignSkillWithOptions_ContextAndRepair(t *testing.T) {
	cfg := model.DiagnosisConfig{
		Agents: []model.DiagnosisAgent{
			{ID: "osd-expert", Name: "OSD 专家", Instructions: "分析 OSD 磁盘延迟"},
		},
		Bindings: []model.DiagnosisBinding{
			{Component: "OSD", AgentID: "osd-expert"},
		},
		Skills: []model.DiagnosisSkill{
			{ID: "existing-s", Name: "已有", Description: "desc", Content: strings.Repeat("a", 5000)},
		},
	}
	calls := 0
	var capturedMetas []DesignStepMeta
	res, err := DesignSkillWithOptions(context.Background(), "创建磁盘延迟排查技能", "", SkillDesignDraft{}, cfg, DesignOptions{MaxRepairAttempts: 2}, func(ctx context.Context, system, prompt string) (string, error) {
		calls++
		if meta, ok := DesignStepMetaFromContext(ctx); ok {
			capturedMetas = append(capturedMetas, meta)
		}
		switch calls {
		case 1:
			// Verify enriched context was injected
			for _, term := range []string{"remaining_budget_bytes", "platform_tools", "run_log_analysis", "existing_bindings", "osd-expert"} {
				if !strings.Contains(prompt, term) {
					t.Fatalf("expected %q in skill creator prompt", term)
				}
			}
			// Broken ref triggers static preflight lint repair without invoking reviewer
			return `{"id":"io-latency","name":"IO延迟排查","description":"排查磁盘IO延迟","content":"先看 references/missing.md","files":{"references/check.md":"真实检查清单"}}`, nil
		case 2:
			if !strings.Contains(prompt, "references/missing.md") || !strings.Contains(prompt, "格式或静态检查未通过") {
				t.Fatalf("expected repair error checklist in prompt, got: %s", prompt)
			}
			return `{"id":"io-latency","name":"IO延迟排查","description":"排查磁盘IO延迟","content":"先看 references/check.md 并使用 run_log_analysis","files":{"references/check.md":"真实检查清单"},"recommended_agent_ids":["osd-expert","non-existent"]}`, nil
		case 3:
			if !strings.Contains(system, "独立审核") {
				t.Fatal("expected reviewer on call 3")
			}
			return `{"approved":true,"summary":"通过","issues":[]}`, nil
		default:
			t.Fatalf("unexpected call %d", calls)
			return "", nil
		}
	})
	if err != nil {
		t.Fatalf("expected repair to recover and succeed, got: %v", err)
	}
	if calls != 3 || res.RepairCount != 1 || !res.Review.Approved || len(res.Rounds) != 1 {
		t.Fatalf("unexpected result: calls=%d repairs=%d rounds=%d approved=%v", calls, res.RepairCount, len(res.Rounds), res.Review.Approved)
	}
	if len(res.Draft.RecommendedAgentIDs) != 1 || res.Draft.RecommendedAgentIDs[0] != "osd-expert" {
		t.Fatalf("expected sanitized recommended_agent_ids=[osd-expert], got: %v", res.Draft.RecommendedAgentIDs)
	}
	if res.TokenEstimate == nil || res.TokenEstimate.RemainingBudgetBytes <= 0 {
		t.Fatalf("expected token estimate populated, got: %+v", res.TokenEstimate)
	}
	if len(capturedMetas) != 3 || !capturedMetas[1].IsRepair || capturedMetas[2].AssistantID != "skill-reviewer" {
		t.Fatalf("unexpected step metadata attribution: %+v", capturedMetas)
	}
}

func TestDesignAgentWithOptions_ExecutorBindingsAndRepair(t *testing.T) {
	cfg := model.DiagnosisConfig{
		Agents: []model.DiagnosisAgent{{ID: "net-expert", Name: "网络专家", Instructions: "排查网络丢包"}},
		Bindings: []model.DiagnosisBinding{
			{Component: "Network", AgentID: "net-expert", FileAccess: &model.ComponentFileAccess{Include: []string{"**/messages"}}},
		},
	}
	calls := 0
	res, err := DesignAgentWithOptions(context.Background(), "分析存储节点丢包和磁盘卡顿", AgentDesignDraft{}, cfg, DesignOptions{
		MaxRepairAttempts: 2,
		Executor:          "remote",
	}, func(ctx context.Context, system, prompt string) (string, error) {
		calls++
		switch calls {
		case 1:
			for _, term := range []string{`"executor":"remote"`, "$TASK_INPUTS", "existing_bindings", "Network"} {
				if !strings.Contains(prompt, term) {
					t.Fatalf("expected %q in remote agent prompt", term)
				}
			}
			return "invalid json output", nil
		case 2:
			if !strings.Contains(prompt, "格式或静态检查未通过") {
				t.Fatalf("expected repair prompt on call 2, got: %s", prompt)
			}
			draft := AgentDesignDraft{
				Name:         "宿主机存储专家",
				Instructions: "使用 $TASK_LOG_ANALYZER 分析本地输入，若网络异常转交 Network 组件",
				SuggestedNewSkills: []SuggestedSkillSpec{
					{Name: "磁盘队列深度分析", Goal: "统计队列堆积", Reason: "当前无对应 Skill"},
				},
			}
			b, _ := json.Marshal(draft)
			return string(b), nil
		case 3:
			// Malformed reviewer JSON also repaired in-loop
			return "{broken review", nil
		case 4:
			return `{"approved":true,"summary":"远程模式职责完整","issues":[]}`, nil
		default:
			t.Fatalf("unexpected call %d", calls)
			return "", nil
		}
	})
	if err != nil {
		t.Fatalf("expected agent repair to recover, got: %v", err)
	}
	if calls != 4 || res.RepairCount != 2 || !res.Review.Approved {
		t.Fatalf("unexpected result: calls=%d repairs=%d approved=%v", calls, res.RepairCount, res.Review.Approved)
	}
	if len(res.Draft.SuggestedNewSkills) != 1 || res.Draft.SuggestedNewSkills[0].Name != "磁盘队列深度分析" {
		t.Fatalf("expected suggested_new_skills preserved, got: %+v", res.Draft.SuggestedNewSkills)
	}
}

func TestParseDesignReviewRubricGrading(t *testing.T) {
	// Approved with non-blocker warnings and suggestions is valid!
	rawApproved := `{"approved":true,"summary":"核心步骤完备","resolved_issue_ids":["ISS-R1-1"],"findings":[{"id":"ISS-R2-1","severity":"warning","category":"token","issue":"正文略长"},{"id":"ISS-R2-2","severity":"suggestion","category":"style","issue":"可补充示例"}],"issues":[]}`
	r1, err := parseDesignReviewForRound(rawApproved, 2)
	if err != nil || !r1.Approved || len(r1.Findings) != 2 || len(r1.ResolvedIssueIDs) != 1 || r1.ResolvedIssueIDs[0] != "ISS-R1-1" {
		t.Fatalf("expected approved rubric review with warnings to pass, got: %+v err=%v", r1, err)
	}

	// Approved with blocker finding must fail closed
	rawContradiction := `{"approved":true,"summary":"ok","findings":[{"severity":"blocker","issue":"存在致命漏洞"}],"issues":[]}`
	if _, err := parseDesignReviewForRound(rawContradiction, 1); err == nil {
		t.Fatal("expected approved review containing blocker finding to fail closed")
	}

	// Rejected with blocker finding synthesizes issues when issues omitted
	rawRejected := `{"approved":false,"summary":"需补充反证","findings":[{"severity":"blocker","issue":"缺少反证步骤","suggestion":"补充排查网络链路"}]}`
	r2, err := parseDesignReviewForRound(rawRejected, 3)
	if err != nil || r2.Approved || len(r2.Issues) != 1 || !strings.Contains(r2.Issues[0], "ISS-R3-1") || !strings.Contains(r2.Issues[0], "补充排查网络链路") {
		t.Fatalf("expected synthesized blocker issue with round ID, got: %+v err=%v", r2, err)
	}
}

func TestDesignAgentWithOptions_RefinementNote(t *testing.T) {
	calls := 0
	res, err := DesignAgentWithOptions(context.Background(), "分析存储慢", AgentDesignDraft{Name: "存储专家", Instructions: "初稿"}, model.DiagnosisConfig{}, DesignOptions{
		MaxRepairAttempts: 1,
		RefinementNote:    "补充时钟偏移校验",
	}, func(ctx context.Context, system, prompt string) (string, error) {
		calls++
		if calls == 1 {
			if !strings.Contains(prompt, "用户增量微调指令") || !strings.Contains(prompt, "补充时钟偏移校验") {
				t.Fatalf("expected refinement note in prompt, got: %s", prompt)
			}
			return `{"name":"存储专家","instructions":"补充时钟偏移校验后的职责","skill_ids":[]}`, nil
		}
		return `{"approved":true,"summary":"已补充","issues":[]}`, nil
	})
	if err != nil || !res.Review.Approved || calls != 2 {
		t.Fatalf("refinement failed: %+v err=%v calls=%d", res, err, calls)
	}
}

func TestDesignWithOptions_SampleArchiveAndDryRun(t *testing.T) {
	calls := 0
	res, err := DesignSkillWithOptions(context.Background(), "创建 OSD 慢请求技能", "", SkillDesignDraft{}, model.DiagnosisConfig{}, DesignOptions{
		MaxRepairAttempts: 1,
		SampleLog:         "2026-11-29T10:00:00Z osd.3 slow_ops 12.4s",
		ArchiveFiles:      []string{"var/log/ceph/ceph-osd.3.log"},
		EnableDryRun:      true,
	}, func(ctx context.Context, system, prompt string) (string, error) {
		calls++
		if calls == 1 {
			if !strings.Contains(prompt, "sample_log_untrusted_data") || !strings.Contains(prompt, "ceph-osd.3.log") {
				t.Fatalf("expected sample_log and archive_files in creator prompt, got: %s", prompt)
			}
			return `{"id":"osd-slow","name":"OSD慢请求","description":"排查慢请求","content":"使用 run_log_analysis 检查 slow_ops","files":{}}`, nil
		}
		if !strings.Contains(system, "dry_run_checks") {
			t.Fatalf("expected dry-run requirement in reviewer system prompt, got: %s", system)
		}
		return `{"approved":true,"summary":"通过边界干跑","issues":[],"dry_run_checks":[{"scenario":"日志被截断","verdict":"pass","note":"要求返回 insufficient"},{"scenario":"网络干扰","verdict":"risk","note":"需跨节点确认"}]}`, nil
	})
	if err != nil || !res.Review.Approved || len(res.Review.DryRunChecks) != 2 {
		t.Fatalf("dry-run skill design failed: %+v err=%v", res, err)
	}
	if res.Review.DryRunChecks[0].Verdict != "pass" || res.Review.DryRunChecks[1].Verdict != "risk" {
		t.Fatalf("unexpected dry run verdicts: %+v", res.Review.DryRunChecks)
	}
}
