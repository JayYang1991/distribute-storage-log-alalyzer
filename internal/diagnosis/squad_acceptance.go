package diagnosis

import (
	"crypto/sha256"
	"dist-log-analyzer/internal/model"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

var acceptanceID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

func isOutOfScopeEvidence(reason string) bool {
	normalized := strings.ToLower(reason)
	keywords := []string{
		"evidence_out_of_scope",
		"out_of_scope",
		"超出授权",
		"外部设备",
		"外部依赖",
		"外部日志",
		"缺少外部",
		"第三方",
		"超出组件",
		"超出范围",
		"无权访问",
		"非授权",
	}
	for _, kw := range keywords {
		if strings.Contains(normalized, kw) {
			return true
		}
	}
	return false
}

func validateSquadAcceptance(j *model.DiagnosisJob, i *model.DiagnosisIssue, f *model.DiagnosisFinding) error {
	if i.Kind != "squad_leader" {
		if f.WorkflowAction == "plan" || len(f.AcceptanceCriteria) > 0 || len(f.AcceptanceChecks) > 0 {
			return errors.New("只有队长可以生成标准或提交任务验收")
		}
		return nil
	}
	if j.Acceptance == nil {
		if f.WorkflowAction == "plan" || len(f.AcceptanceCriteria) > 0 || len(f.AcceptanceChecks) > 0 {
			return errors.New("历史任务不支持修改验收协议，请新建任务")
		}
		return nil
	}
	if len(j.Acceptance.Criteria) == 0 {
		if f.WorkflowAction == "blocked" && len(f.AcceptanceCriteria) == 0 && len(f.AcceptanceChecks) == 0 {
			return nil
		}
		if f.WorkflowAction != "plan" || len(f.AcceptanceCriteria) == 0 || len(f.AcceptanceCriteria) > 12 || len(f.AcceptanceChecks) > 0 {
			return errors.New("首次执行必须使用 plan 生成 1..12 条验收标准，不能直接分派或完成")
		}
		if len(j.Issues)+1 > maxSquadIssues {
			return errors.New("流程节点数量已达上限")
		}
		rounds := 0
		for _, s := range j.Issues {
			if s.Kind == "squad_leader" {
				rounds++
			}
		}
		if rounds >= maxSquadRounds {
			return errors.New("流程轮次已达上限")
		}
		seen := map[string]bool{}
		for _, c := range f.AcceptanceCriteria {
			if !acceptanceID.MatchString(c.ID) || seen[c.ID] || strings.TrimSpace(c.Description) == "" || len(c.Description) > 2000 || strings.TrimSpace(c.Verification) == "" || len(c.Verification) > 2000 {
				return errors.New("验收标准需要唯一 ID、具体可观察目标及验证方法，并符合长度限制")
			}
			seen[c.ID] = true
		}
		return nil
	}
	if f.WorkflowAction == "plan" || len(f.AcceptanceCriteria) > 0 {
		return errors.New("验收标准已经固化，不能修改或降低；目标变化请新建任务")
	}
	known := map[string]bool{}
	for _, c := range j.Acceptance.Criteria {
		known[c.ID] = true
	}
	isDiagnostic := j.EffectiveWorkflowType() == "diagnostic"
	diagCfg := j.EffectiveDiagnosticConfig()
	evMap := map[string]*model.DiagnosisEvidence{}
	for idx := range j.Evidence {
		evMap[j.Evidence[idx].ID] = &j.Evidence[idx]
	}
	seen := map[string]bool{}
	for idx := range f.AcceptanceChecks {
		c := &f.AcceptanceChecks[idx]
		if !known[c.CriterionID] || seen[c.CriterionID] || strings.TrimSpace(c.Reason) == "" || len(c.Reason) > 4000 || len(c.EvidenceIssueIDs) > 16 {
			return errors.New("验收结论必须引用有效且不重复的标准 ID、提供理由并符合长度限制")
		}
		seen[c.CriterionID] = true
		if c.Status != "passed" && c.Status != "failed" && c.Status != "unknown" {
			return errors.New("验收状态只能为 passed、failed 或 unknown")
		}
		if c.Status == "passed" && len(c.EvidenceIssueIDs) == 0 {
			if !isOutOfScopeEvidence(c.Reason) {
				return errors.New("通过的验收项必须提供阶段交付依据")
			}
		}
		if isDiagnostic && diagCfg.EnableEvidenceGate && c.Status == "passed" {
			if len(c.EvidenceIDs) == 0 {
				// Inherit verified log evidence from cited completed stages and/or leader issue
				for _, issueID := range c.EvidenceIssueIDs {
					for _, ev := range j.Evidence {
						if ev.IssueID == issueID && ev.ID != "" && ev.File != "" {
							if !containsString(c.EvidenceIDs, ev.ID) {
								c.EvidenceIDs = append(c.EvidenceIDs, ev.ID)
							}
						}
					}
				}
				for _, ev := range j.Evidence {
					if ev.IssueID == i.ID && ev.ID != "" && ev.File != "" {
						if !containsString(c.EvidenceIDs, ev.ID) {
							c.EvidenceIDs = append(c.EvidenceIDs, ev.ID)
						}
					}
				}
			}
			if len(c.EvidenceIDs) == 0 {
				if !isOutOfScopeEvidence(c.Reason) {
					return fmt.Errorf("反幻觉门禁拦截：专业日志诊断流程下，通过的验收项 %s 必须提供至少一条经过平台校验的物理日志证据（EvidenceID）", c.CriterionID)
				}
			}
			for _, evID := range c.EvidenceIDs {
				ev, ok := evMap[evID]
				if !ok {
					return fmt.Errorf("反幻觉门禁拦截：验收项 %s 引用的证据 %s 未在平台登记", c.CriterionID, evID)
				}
				if ev.File == "" {
					return fmt.Errorf("反幻觉门禁拦截：验收项 %s 引用的证据 %s 缺少物理日志文件信息", c.CriterionID, evID)
				}
			}
		}
		if isDiagnostic && diagCfg.EnableTemporalCausalGate && len(c.CausalLinks) > 0 {
			for _, link := range c.CausalLinks {
				if link.From == "" || link.To == "" {
					return errors.New("因果链必须明确起点与终点组件")
				}
				if link.From == link.To {
					return errors.New("因果链的起止组件必须不同")
				}
				for _, evID := range link.EvidenceIDs {
					if _, ok := evMap[evID]; !ok {
						return fmt.Errorf("因果链引用的证据 %s 未在平台登记", evID)
					}
				}
				if len(link.EvidenceIDs) >= 2 {
					var tFrom, tTo time.Time
					for _, id := range link.EvidenceIDs {
						ev := evMap[id]
						parsed := parseFirstTimestamp(ev.Content)
						if !parsed.IsZero() {
							if strings.Contains(strings.ToLower(ev.File), strings.ToLower(link.From)) && tFrom.IsZero() {
								tFrom = parsed
							}
							if strings.Contains(strings.ToLower(ev.File), strings.ToLower(link.To)) && tTo.IsZero() {
								tTo = parsed
							}
						}
					}
					tolerance := time.Duration(diagCfg.ClockSkewToleranceSec) * time.Second
					if !tFrom.IsZero() && !tTo.IsZero() && tFrom.After(tTo.Add(tolerance)) {
						return fmt.Errorf("因果时序审查未通过：因果链 [%s -> %s] 存在逆时序违例（原因时间 %s 晚于结果时间 %s，容差 %v）",
							link.From, link.To, tFrom.Format(time.RFC3339), tTo.Format(time.RFC3339), tolerance)
					}
				}
			}
		}
		refs := map[string]bool{}
		for _, id := range c.EvidenceIssueIDs {
			if refs[id] {
				return errors.New("验收依据不能重复")
			}
			refs[id] = true
			source := Issue(j, id)
			if source == nil || (source.Kind != "squad_member" && source.Kind != "squad_leader") {
				return errors.New("验收依据必须来自本任务的有效执行阶段")
			}
			if id == i.ID {
				if strings.TrimSpace(f.Report) == "" {
					return errors.New("引用当前阶段时必须提供完整 report 作为交付和验证依据")
				}
			} else if source.Status != "done" || source.Result == nil || strings.TrimSpace(source.Result.Report) == "" {
				return errors.New("验收依据必须来自已完成且具有交付报告的阶段")
			}
		}
	}
	if f.WorkflowAction == "complete" {
		if strings.TrimSpace(f.Report) == "" {
			return errors.New("最终交付必须提供 report")
		}
		if len(seen) != len(known) {
			return errors.New("最终交付必须逐项提交全部固化验收标准的结论")
		}
		for _, c := range f.AcceptanceChecks {
			if c.Status != "passed" {
				if c.Status == "unknown" && isOutOfScopeEvidence(c.Reason) {
					continue
				}
				return fmt.Errorf("验收项 %s 未通过，必须补充验证、修复或请求人工处理", c.CriterionID)
			}
		}
		for _, s := range j.Issues {
			if s.ID != i.ID && s.Kind != "root" && !squadTerminal(s.Status) {
				return errors.New("仍有未结束的阶段，不能交付整个任务")
			}
		}
	}
	return nil
}

func applySquadAcceptance(j *model.DiagnosisJob, i *model.DiagnosisIssue, f *model.DiagnosisFinding) {
	if j.Acceptance == nil || i.Kind != "squad_leader" {
		return
	}
	if f.WorkflowAction == "plan" {
		j.Acceptance.Criteria = append([]model.SquadAcceptanceCriterion{}, f.AcceptanceCriteria...)
		j.Acceptance.Status = "pending"
	}
	for _, incoming := range f.AcceptanceChecks {
		check := incoming
		check.EvidenceHashes = map[string]string{}
		for _, id := range check.EvidenceIssueIDs {
			report := f.Report
			if id != i.ID {
				report = Issue(j, id).Result.Report
			}
			sum := sha256.Sum256([]byte(report))
			check.EvidenceHashes[id] = hex.EncodeToString(sum[:])
		}
		updated := false
		for n, old := range j.Acceptance.Checks {
			if old.CriterionID == check.CriterionID {
				j.Acceptance.Checks[n] = check
				updated = true
				break
			}
		}
		if !updated {
			j.Acceptance.Checks = append(j.Acceptance.Checks, check)
		}
	}
	if f.WorkflowAction == "complete" {
		j.Acceptance.Status = "passed"
	} else if len(j.Acceptance.Criteria) > 0 {
		j.Acceptance.Status = "pending"
		for _, c := range j.Acceptance.Checks {
			if c.Status == "failed" {
				j.Acceptance.Status = "failed"
			}
		}
	}
}
