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
				if calls == 1 {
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
			if err != nil || calls != 2 || result.Review.Approved != approved || result.Draft.Instructions != draft.Instructions {
				t.Fatalf("pipeline result: %+v, calls=%d, err=%v", result, calls, err)
			}
		})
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
