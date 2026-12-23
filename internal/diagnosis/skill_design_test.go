package diagnosis

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"dist-log-analyzer/internal/model"
)

func skillDraftJSON(content string) string {
	draft := SkillDesignDraft{DiagnosisSkill: model.DiagnosisSkill{ID: "disk-check", Name: "磁盘检查", Description: "磁盘延迟排查", Content: content, Files: map[string]string{"references/checklist.md": "检查证据和反证"}}}
	raw, _ := json.Marshal(draft)
	return string(raw)
}

func TestDesignSkillRewritePipeline(t *testing.T) {
	calls := 0
	result, err := DesignSkill(context.Background(), "创建磁盘检查技能", "", SkillDesignDraft{}, model.DiagnosisConfig{}, func(ctx context.Context, system, prompt string) (string, error) {
		calls++
		if !strings.Contains(prompt, "创建磁盘检查技能") {
			t.Fatal("original requirements lost")
		}
		switch calls {
		case 1:
			if !strings.Contains(system, "可复用") {
				t.Fatal("wrong creator")
			}
			return skillDraftJSON("初稿"), nil
		case 2:
			if !strings.Contains(system, "独立审核") || !strings.Contains(prompt, "检查证据和反证") {
				t.Fatal("supporting files missing from review")
			}
			return `{"approved":false,"summary":"缺少检查清单引用","issues":["正文引用附属清单"]}`, nil
		case 3:
			if !strings.Contains(prompt, "初稿") || !strings.Contains(prompt, "正文引用附属清单") {
				t.Fatal("rejection feedback missing")
			}
			return skillDraftJSON("修订稿：使用 references/checklist.md"), nil
		case 4:
			if !strings.Contains(prompt, "修订稿") || !strings.Contains(prompt, "缺少检查清单引用") {
				t.Fatal("review history missing")
			}
			return `{"approved":true,"summary":"引用和步骤完整","issues":[]}`, nil
		default:
			t.Fatal("continued after approval")
			return "", nil
		}
	})
	if err != nil || calls != 4 || !result.Review.Approved || result.StopReason != "approved" || len(result.Rounds) != 2 || result.Rounds[0].Review.Approved || !strings.Contains(result.Draft.Content, "修订稿") {
		t.Fatalf("result=%+v calls=%d err=%v", result, calls, err)
	}
}

func TestDesignSkillRejectsInvalidDraft(t *testing.T) {
	for _, tc := range []struct {
		name, raw string
		cfg       model.DiagnosisConfig
		current   SkillDesignDraft
		editingID string
	}{
		{name: "malformed", raw: "invalid JSON"},
		{name: "empty", raw: `{}`},
		{name: "unsafe path", raw: `{"id":"disk-check","name":"skill","description":"scope","content":"steps","files":{"../escape.sh":"text"}}`},
		{name: "duplicate", raw: skillDraftJSON("steps"), cfg: model.DiagnosisConfig{Skills: []model.DiagnosisSkill{{ID: "disk-check", Name: "existing", Content: "existing"}}}},
		{name: "changed ID", raw: skillDraftJSON("steps"), current: SkillDesignDraft{DiagnosisSkill: model.DiagnosisSkill{ID: "fixed-id"}}},
		{name: "changed existing ID", raw: skillDraftJSON("steps"), editingID: "fixed-id", current: SkillDesignDraft{DiagnosisSkill: model.DiagnosisSkill{ID: "fixed-id"}}, cfg: model.DiagnosisConfig{Skills: []model.DiagnosisSkill{{ID: "fixed-id", Name: "existing", Content: "existing"}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			_, err := DesignSkill(context.Background(), "create", tc.editingID, tc.current, tc.cfg, func(context.Context, string, string) (string, error) { calls++; return tc.raw, nil })
			if err == nil || calls != 1 {
				t.Fatalf("invalid draft accepted: calls=%d err=%v", calls, err)
			}
		})
	}
}

func TestDesignSkillEditingAndLimits(t *testing.T) {
	cfg := model.DiagnosisConfig{Skills: []model.DiagnosisSkill{{ID: "disk-check", Name: "existing", Content: "existing"}}}
	current := SkillDesignDraft{DiagnosisSkill: cfg.Skills[0]}
	calls := 0
	result, err := DesignSkill(context.Background(), "改进现有技能", current.ID, current, cfg, func(context.Context, string, string) (string, error) {
		calls++
		if calls%2 == 1 {
			return skillDraftJSON("修订正文"), nil
		}
		return `{"approved":false,"summary":"步骤不足","issues":["补充验证步骤"]}`, nil
	})
	if err != nil || calls != MaxSkillDesignRounds*2 || result.StopReason != "max_rounds" || result.Review.Approved || result.Draft.ID != current.ID || len(result.Rounds) != MaxSkillDesignRounds {
		t.Fatalf("limits: %+v %v calls=%d", result, err, calls)
	}
	if cfg.Skills[0].Content != "existing" {
		t.Fatal("configuration mutated")
	}
	for _, description := range []string{" ", strings.Repeat("a", 8001)} {
		_, err := DesignSkill(context.Background(), description, "", SkillDesignDraft{}, cfg, func(context.Context, string, string) (string, error) {
			t.Fatal("invalid input reached model")
			return "", nil
		})
		if err == nil {
			t.Fatal("invalid requirement accepted")
		}
	}
}

func TestSkillDraftUsesWholeLibraryBudget(t *testing.T) {
	cfg := model.DiagnosisConfig{}
	for n := 0; n < model.MaxDiagnosisSkillsCount; n++ {
		cfg.Skills = append(cfg.Skills, model.DiagnosisSkill{ID: fmt.Sprintf("skill-%d", n), Name: "existing", Content: "steps"})
	}
	draft := SkillDesignDraft{DiagnosisSkill: model.DiagnosisSkill{ID: "new-skill", Name: "new", Description: "scope", Content: "steps"}}
	if err := validateSkillDesignDraft(draft, "", cfg); err == nil {
		t.Fatalf("%dth skill accepted", model.MaxDiagnosisSkillsCount+1)
	}
	draft.ID = "skill-0"
	if err := validateSkillDesignDraft(draft, "skill-0", cfg); err != nil {
		t.Fatalf("editing a full library must replace, not append: %v", err)
	}
	files := map[string]string{}
	remaining := model.MaxDiagnosisSkillTotalBytes - 1000
	idx := 0
	for remaining > 0 {
		chunk := 60000
		if chunk > remaining {
			chunk = remaining
		}
		files[fmt.Sprintf("references/part-%d.md", idx)] = strings.Repeat("x", chunk)
		remaining -= chunk
		idx++
	}
	// Distribute across multiple skills so each stays under per-skill file count limits.
	cfg.Skills = nil
	bytesLeft := model.MaxDiagnosisSkillTotalBytes - 1000
	for sIdx := 0; bytesLeft > 0; sIdx++ {
		chunk := 60000
		if chunk > bytesLeft {
			chunk = bytesLeft
		}
		cfg.Skills = append(cfg.Skills, model.DiagnosisSkill{ID: fmt.Sprintf("large-%d", sIdx), Name: "existing", Content: strings.Repeat("x", chunk)})
		bytesLeft -= chunk
	}
	draft.ID, draft.Content = "new-skill", strings.Repeat("x", 2000)
	if err := validateSkillDesignDraft(draft, "", cfg); err == nil {
		t.Fatal("combined library byte budget ignored")
	}
}

type skillDesignDeadlineContext struct {
	context.Context
	err error
}

func (c *skillDesignDeadlineContext) Err() error { return c.err }

func TestDesignSkillDeadlineAndBadReview(t *testing.T) {
	ctx := &skillDesignDeadlineContext{Context: context.Background()}
	calls := 0
	result, err := DesignSkill(ctx, "create", "", SkillDesignDraft{}, model.DiagnosisConfig{}, func(context.Context, string, string) (string, error) {
		calls++
		if calls == 1 {
			return skillDraftJSON("最后已审核草稿"), nil
		}
		if calls == 2 {
			return `{"approved":false,"summary":"缺少步骤","issues":["补充步骤"]}`, nil
		}
		ctx.err = context.DeadlineExceeded
		return skillDraftJSON("未审核草稿"), context.DeadlineExceeded
	})
	if err != nil || result.StopReason != "timeout" || result.Review.Approved || result.Draft.Content != "最后已审核草稿" || len(result.Rounds) != 1 {
		t.Fatalf("timeout: %+v %v", result, err)
	}
	for _, raw := range []string{`{"summary":"ok"}`, `{"approved":true,"summary":"ok","issues":["unresolved"]}`, "unavailable"} {
		calls = 0
		_, err := DesignSkill(context.Background(), "create", "", SkillDesignDraft{}, model.DiagnosisConfig{}, func(context.Context, string, string) (string, error) {
			calls++
			if calls == 1 {
				return skillDraftJSON("steps"), nil
			}
			if raw == "unavailable" {
				return "", errors.New("model unavailable")
			}
			return raw, nil
		})
		if err == nil || calls != 2 {
			t.Fatalf("invalid review accepted: %s %v", raw, err)
		}
	}
}

func TestDesignSkillWithCreatorAgentContext(t *testing.T) {
	creator := model.DiagnosisAgent{
		ID:           "osd-expert",
		Name:         "OSD 专家",
		Executor:     "remote",
		ExecutorID:   "claude-local",
		Instructions: "专注 Ceph OSD 慢请求与 BlueStore WAL/DB 分析",
		Knowledge:    "op_latency > 500ms 重点核查 nvme ioctl",
	}
	var seenMeta DesignStepMeta
	var seenSystem, seenPrompt string
	calls := 0
	res, err := DesignSkillWithOptions(context.Background(), "沉淀慢盘排查技能", "", SkillDesignDraft{}, model.DiagnosisConfig{Agents: []model.DiagnosisAgent{creator}}, DesignOptions{
		CreatorAgent: &creator,
	}, func(ctx context.Context, system, prompt string) (string, error) {
		calls++
		if calls == 1 {
			seenMeta, _ = DesignStepMetaFromContext(ctx)
			seenSystem = system
			seenPrompt = prompt
			return skillDraftJSON("使用 references/checklist.md 检查慢盘"), nil
		}
		return `{"approved":true,"summary":"ok","issues":[]}`, nil
	})
	if err != nil {
		t.Fatalf("DesignSkillWithOptions failed: %v", err)
	}
	if res.CreatorAgentID != "osd-expert" || res.CreatorAgentName != "OSD 专家" {
		t.Fatalf("unexpected creator metadata: %+v", res)
	}
	if seenMeta.AssistantID != "skill-creator" || !strings.Contains(seenMeta.AssistantName, "OSD 专家") {
		t.Fatalf("unexpected creator step meta: %+v", seenMeta)
	}
	if !strings.Contains(seenPrompt, "OSD 专家") || !strings.Contains(seenPrompt, "BlueStore") || !strings.Contains(seenPrompt, "claude-local") {
		t.Fatalf("expected creator_expert context in prompt, got %s", seenPrompt)
	}
	if !strings.Contains(seenPrompt, "宿主机") || !strings.Contains(seenSystem, "指定专家代写与全员共享约束") {
		t.Fatalf("expected remote runtime context and shared authoring guidance")
	}
}
