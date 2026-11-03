package diagnosis

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestDesignAgentReviewPipeline(t *testing.T) {
	cfg := model.DiagnosisConfig{Skills: []model.DiagnosisSkill{{ID: "disk", Name: "磁盘分析", Description: "分析日志", Content: "private skill content"}}}
	draft := AgentDesignDraft{Name: "磁盘专家", Instructions: "分析延迟并提供日志证据", SkillIDs: []string{"disk"}}
	encoded, _ := json.Marshal(draft)
	for _, approved := range []bool{true, false} {
		t.Run(map[bool]string{true: "approved", false: "rejected"}[approved], func(t *testing.T) {
			calls := 0
			result, err := DesignAgent(context.Background(), "分析磁盘慢", AgentDesignDraft{}, cfg, func(ctx context.Context, system, prompt string) (string, error) {
				calls++
				if strings.Contains(prompt, "private skill content") {
					t.Fatal("unnecessary skill content exposed")
				}
				if calls%2 == 1 {
					if !strings.Contains(system, "设计") || !strings.Contains(prompt, "分析磁盘慢") {
						t.Fatal("designer did not receive requirements")
					}
					return "<think>分析需求</think>\n```json\n" + string(encoded) + "\n```", nil
				}
				if !strings.Contains(system, "独立审核") || !strings.Contains(prompt, draft.Instructions) || !strings.Contains(prompt, "分析磁盘慢") {
					t.Fatal("reviewer did not receive original request and exact draft")
				}
				if approved {
					return `{"approved":true,"summary":"职责和技能匹配","issues":[]}`, nil
				}
				return `{"approved":false,"summary":"缺少反证步骤","issues":["补充排除链路故障的步骤"]}`, nil
			})
			expectedRounds, reason := 1, "approved"
			if !approved {
				expectedRounds, reason = MaxAgentDesignRounds, "max_rounds"
			}
			if err != nil || calls != 2*expectedRounds || len(result.Rounds) != expectedRounds || result.StopReason != reason || result.Review.Approved != approved || result.Draft.Instructions != draft.Instructions {
				t.Fatalf("pipeline result: %+v, calls=%d, err=%v", result, calls, err)
			}
		})
	}
}

func TestDesignAgentRewritesUntilApproved(t *testing.T) {
	calls := 0
	result, err := DesignAgent(context.Background(), "分析磁盘慢", AgentDesignDraft{Name: "原名称"}, model.DiagnosisConfig{}, func(ctx context.Context, system, prompt string) (string, error) {
		calls++
		if !strings.Contains(prompt, "分析磁盘慢") || !strings.Contains(prompt, "原名称") {
			t.Fatal("original requirements lost during revision")
		}
		switch calls {
		case 1:
			return `{"name":"专家","instructions":"初稿"}`, nil
		case 2:
			return `{"approved":false,"summary":"缺少证据","issues":["补充反证步骤"]}`, nil
		case 3:
			if !strings.Contains(prompt, "初稿") || !strings.Contains(prompt, "补充反证步骤") || !strings.Contains(system, "不得通过删除目标") {
				t.Fatal("rewrite missing rejected draft or review feedback")
			}
			return `{"name":"专家","instructions":"修订稿：补充反证步骤"}`, nil
		case 4:
			if !strings.Contains(prompt, "修订稿：补充反证步骤") || !strings.Contains(prompt, "缺少证据") {
				t.Fatal("review missing revised draft or earlier findings")
			}
			return `{"approved":true,"summary":"已补充反证，满足要求","issues":[]}`, nil
		default:
			t.Fatal("continued after approval")
			return "", nil
		}
	})
	if err != nil || calls != 4 || !result.Review.Approved || result.StopReason != "approved" || len(result.Rounds) != 2 || result.Rounds[0].Review.Approved || !strings.Contains(result.Draft.Instructions, "修订稿") {
		t.Fatalf("rewrite pipeline: %+v calls=%d err=%v", result, calls, err)
	}
}

func TestDesignAgentInterruptedRevision(t *testing.T) {
	for _, timeout := range []bool{true, false} {
		ctx, cancel := context.WithCancel(context.Background())
		calls := 0
		result, err := DesignAgent(ctx, "分析磁盘慢", AgentDesignDraft{}, model.DiagnosisConfig{}, func(context.Context, string, string) (string, error) {
			calls++
			switch calls {
			case 1:
				return `{"name":"专家","instructions":"已审核的初稿"}`, nil
			case 2:
				return `{"approved":false,"summary":"不完整","issues":["补充步骤"]}`, nil
			default:
				cancel()
				return "", context.Canceled
			}
		})
		cancel()
		if !errors.Is(err, context.Canceled) || calls != 3 || result.Review.Approved {
			t.Fatalf("cancellation: %+v %v calls=%d", result, err, calls)
		}
		if timeout {
			// Deadline interruption preserves the last reviewed draft, never a revision in progress.
			preserved, err := agentDesignInterrupted(result, context.DeadlineExceeded)
			if err != nil || preserved.StopReason != "timeout" || preserved.Draft.Instructions != "已审核的初稿" || preserved.Review.Approved {
				t.Fatalf("deadline: %+v %v", preserved, err)
			}
		}
	}
}

func TestDesignAgentFailsClosed(t *testing.T) {
	valid := `{"name":"专家","instructions":"检查证据","skill_ids":[]}`
	for _, tc := range []struct {
		name, draft, review string
		calls               int
	}{
		{"malformed draft", "not JSON", "", 1},
		{"empty draft", `{}`, "", 1},
		{"unknown skill", `{"name":"专家","instructions":"检查证据","skill_ids":["invented"]}`, "", 1},
		{"missing approval", valid, `{"summary":"ok"}`, 2},
		{"contradictory review", valid, `{"approved":true,"summary":"ok","issues":["missing tools"]}`, 2},
		{"unexplained rejection", valid, `{"approved":false,"summary":"bad","issues":[]}`, 2},
		{"review failure", valid, "", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			_, err := DesignAgent(context.Background(), "分析", AgentDesignDraft{}, model.DiagnosisConfig{}, func(context.Context, string, string) (string, error) {
				calls++
				if calls == 1 {
					return tc.draft, nil
				}
				if tc.review == "" {
					return "", errors.New("model unavailable")
				}
				return tc.review, nil
			})
			if err == nil || calls != tc.calls {
				t.Fatalf("invalid output accepted: calls=%d err=%v", calls, err)
			}
		})
	}
	calls := 0
	_, err := DesignAgent(context.Background(), " ", AgentDesignDraft{}, model.DiagnosisConfig{}, func(context.Context, string, string) (string, error) {
		calls++
		return "", nil
	})
	if err == nil || calls != 0 {
		t.Fatal("empty request reached model")
	}
}

func TestDesignReviewReasoningWithoutOpeningTag(t *testing.T) {
	raw := "We need review the draft. A rejected result must remain rejected.\n</think>" + `{"approved":false,"summary":"缺少具体证据步骤","issues":["补充路径和行号检查"]}`
	review, err := parseDesignReview(raw)
	if err != nil || review.Approved || len(review.Issues) != 1 {
		t.Fatalf("reasoning-prefixed rejection lost: %+v, %v", review, err)
	}
	_, err = parseDesignReview("We need output JSON, but no final answer was produced")
	if err == nil {
		t.Fatal("accepted reasoning without a final review")
	}
	_, err = parseDesignReview("analysis</think>" + `{"summary":"missing decision","issues":[]}`)
	if err == nil {
		t.Fatal("missing explicit approval was accepted")
	}
}

func TestDesignReviewStructuredFindings(t *testing.T) {
	raw := `{"approved":false,"summary":"需要补充证据","issues":[{"category":"证据","severity":"high","issue":"未核对行号","suggestion":"使用 read_log_context 核验"}]}`
	review, err := parseDesignReview(raw)
	if err != nil || review.Approved || len(review.Issues) != 1 || !strings.Contains(review.Issues[0], "read_log_context") {
		t.Fatalf("structured rejection lost: %+v %v", review, err)
	}
	for _, invalid := range []string{
		`{"approved":true,"summary":"contradictory","issues":[{"issue":"must fix"}]}`,
		`{"approved":false,"summary":"empty issue","issues":[{}]}`,
		`{"approved":false,"summary":"number","issues":[1]}`,
	} {
		if _, err := parseDesignReview(invalid); err == nil {
			t.Fatalf("accepted invalid review: %s", invalid)
		}
	}
}

func TestCleanDraftInstructions(t *testing.T) {
	input := "职责要求（原文如此）：核对日志。previous 非空时，必须根据审核意见逐项重写，保留原始需求和已满足的要求，不得通过删除目标、降低标准或虚构能力来规避问题。输出完整证据[原文如此]。"
	cleaned := cleanDraftInstructions(input)
	if strings.Contains(cleaned, "原文如此") {
		t.Errorf("expected review annotations removed, got: %s", cleaned)
	}
	if strings.Contains(cleaned, "previous 非空时") {
		t.Errorf("expected meta directive removed, got: %s", cleaned)
	}
	if !strings.Contains(cleaned, "职责要求：核对日志。输出完整证据。") && !strings.Contains(cleaned, "职责要求") {
		t.Errorf("unexpected content lost, got: %s", cleaned)
	}

	extended := "职责定义。previous 非空时，必须根据审核意见逐项重写，保留原始需求和已满足的要求，不得通过删除目标、降低标准或虚构能力来规避问题。若审核指出条款重复或语病长句，允许且必须直接删除/合并冗余条款、补充清晰标点；若指出状态定义或报告结构不全，在对应步骤中补齐状态判定标准与输出格式规范。最终要求。"
	cleanedExt := cleanDraftInstructions(extended)
	if strings.Contains(cleanedExt, "previous 非空时") || strings.Contains(cleanedExt, "若审核指出") {
		t.Errorf("expected extended meta directives removed, got: %s", cleanedExt)
	}
	if !strings.Contains(cleanedExt, "职责定义。最终要求。") {
		t.Errorf("expected content preserved, got: %s", cleanedExt)
	}
}

func TestAgentDesignAssistantsPlatformBoundaries(t *testing.T) {
	assistants := AgentDesignAssistants()
	if len(assistants) != 2 {
		t.Fatalf("expected 2 assistants, got %d", len(assistants))
	}
	designer := assistants[0]
	reviewer := assistants[1]

	// Designer must focus on log diagnosis, not collection/commands/permissions
	for _, term := range []string{"日志采集", "smartctl", "运行权限", "只读日志检索工具"} {
		if !strings.Contains(designer.Instructions, term) {
			t.Errorf("designer instructions missing boundary term: %s", term)
		}
	}

	// Reviewer must guard against requiring pseudo-dependencies or handshake mechanisms
	for _, term := range []string{"日志采集", "接收方确认机制", "skill_ids", "missing 为空完全合规"} {
		if !strings.Contains(reviewer.Instructions, term) {
			t.Errorf("reviewer instructions missing convergence rule: %s", term)
		}
	}
}

func TestBuildDesignerPromptChecklist(t *testing.T) {
	designInput := []byte(`{"request":"some_request"}`)

	// No history
	p0 := buildDesignerPrompt(designInput, nil)
	if p0 != string(designInput) {
		t.Fatalf("expected raw input when no history, got: %s", p0)
	}

	// With history issues
	history := []AgentDesignRound{
		{
			Round: 1,
			Review: AgentDesignReview{
				Approved: false,
				Summary:  "有缺陷",
				Issues:   []string{"去重条款13与19", "补充交接信息清单"},
			},
		},
	}
	p1 := buildDesignerPrompt(designInput, history)
	if !strings.Contains(p1, "待解决的审核修改意见清单") {
		t.Fatal("expected checklist header in multi-round prompt")
	}
	if !strings.Contains(p1, "1. 去重条款13与19") || !strings.Contains(p1, "2. 补充交接信息清单") {
		t.Fatal("expected numbered checklist items in multi-round prompt")
	}
	if !strings.Contains(p1, string(designInput)) {
		t.Fatal("expected original designInput preserved in prompt")
	}
}

func TestSummarizePeerInstructions(t *testing.T) {
	short := "这是简短的专家描述"
	if got := summarizePeerInstructions(short, 50); got != short {
		t.Fatalf("expected short text unmodified, got: %s", got)
	}

	long := strings.Repeat("长长长长", 100)
	got := summarizePeerInstructions(long, 50)
	runes := []rune(got)
	if len(runes) > 53 || !strings.HasSuffix(got, "...") {
		t.Fatalf("expected truncated text with ellipsis, got len=%d: %s", len(runes), got)
	}
}
