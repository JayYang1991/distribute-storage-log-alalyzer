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
		if len(j.Issues)+1 > squadMaxIssues(j) {
			return errors.New("流程节点数量已达上限")
		}
		rounds := 0
		for _, s := range j.Issues {
			if s.Kind == "squad_leader" {
				rounds++
			}
		}
		if rounds >= squadMaxRounds(j) {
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
	var knownIDs []string
	for _, c := range j.Acceptance.Criteria {
		known[c.ID] = true
		knownIDs = append(knownIDs, c.ID)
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
		if !known[c.CriterionID] {
			return fmt.Errorf("验收结论引用的标准 ID %q 无效，必须引用已固化的标准 ID（已固化标准: %s）", c.CriterionID, strings.Join(knownIDs, ", "))
		}
		if seen[c.CriterionID] {
			return fmt.Errorf("验收结论引用的标准 ID %q 重复，每个标准只能提交一次核验结论", c.CriterionID)
		}
		if strings.TrimSpace(c.Reason) == "" {
			return fmt.Errorf("验收项 %s 缺少核验理由（reason 不能为空）", c.CriterionID)
		}
		if len(c.Reason) > 4000 {
			return fmt.Errorf("验收项 %s 的理由长度超过限制（最大 4000 字符）", c.CriterionID)
		}
		if len(c.EvidenceIssueIDs) > 16 {
			return fmt.Errorf("验收项 %s 的阶段依据数量超限（最多 16 个）", c.CriterionID)
		}
		seen[c.CriterionID] = true
		if c.Status != "passed" && c.Status != "failed" && c.Status != "unknown" {
			return errors.New("验收状态只能为 passed、failed 或 unknown")
		}
		if c.Status == "passed" && len(c.EvidenceIssueIDs) == 0 {
			return fmt.Errorf("验收项 %s 判定为 passed，必须提供阶段交付依据（evidence_issue_ids 不能为空）", c.CriterionID)
		}
		if isDiagnostic && diagCfg.EnableEvidenceGate && c.Status == "passed" {

			if len(c.EvidenceIDs) == 0 {
				return fmt.Errorf("反幻觉门禁拦截：专业日志诊断流程下，通过的验收项 %s 必须提供至少一条经过平台校验的物理日志证据（EvidenceID）", c.CriterionID)
			}
			for _, evID := range c.EvidenceIDs {
				ev, ok := evMap[evID]
				if !ok {
					return fmt.Errorf("反幻觉门禁拦截：验收项 %s 引用的证据 %s 未在平台登记", c.CriterionID, evID)
				}
				// Check allowed issue IDs: current issue, explicit EvidenceIssueIDs, or dependency ancestry
				allowed := ev.IssueID == i.ID || containsString(c.EvidenceIssueIDs, ev.IssueID)
				if !allowed {
					// Check if ev.IssueID is a dependency of any cited stage
					for _, citedID := range c.EvidenceIssueIDs {
						if cited := Issue(j, citedID); cited != nil {
							if containsString(cited.Dependencies, ev.IssueID) {
								allowed = true
								break
							}
						}
					}
				}
				if !allowed {
					return fmt.Errorf("验收证据 %s 归属于阶段 %s，必须归属于引用阶段 (%v) 或当前阶段 (%s)", evID, ev.IssueID, c.EvidenceIssueIDs, i.ID)
				}
				if ev.File == "" {
					return fmt.Errorf("反幻觉门禁拦截：验收项 %s 引用的证据 %s 缺少物理日志文件信息", c.CriterionID, evID)
				}
			}
		}
		if isDiagnostic && diagCfg.EnableTemporalCausalGate && c.Status == "passed" && f.RootCauseComponent != "" && len(c.CausalLinks) == 0 {
			return errors.New("根因结论必须提供可验证因果链")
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
				if len(link.EvidenceIDs) < 2 {
					return errors.New("因果链证据不足，无法验证时序")
				}
				if len(link.EvidenceIDs) >= 2 {
					var tFrom, tTo time.Time
					var firstParsed, lastParsed time.Time
					for idx, id := range link.EvidenceIDs {
						ev := evMap[id]
						parsed := parseFirstTimestamp(ev.Content)
						if !parsed.IsZero() {
							if firstParsed.IsZero() {
								firstParsed = parsed
							}
							lastParsed = parsed
							if strings.Contains(strings.ToLower(ev.File), strings.ToLower(link.From)) && tFrom.IsZero() {
								tFrom = parsed
							}
							if strings.Contains(strings.ToLower(ev.File), strings.ToLower(link.To)) && tTo.IsZero() {
								tTo = parsed
							}
						}
						_ = idx
					}
					// Fallback to sequential evidence timestamps if component names are abstract (e.g. "Storage" vs file path)
					if tFrom.IsZero() && !firstParsed.IsZero() {
						tFrom = firstParsed
					}
					if tTo.IsZero() && !lastParsed.IsZero() {
						tTo = lastParsed
					}
					if tFrom.IsZero() || tTo.IsZero() {
						return errors.New("因果链缺少可解析的起止时间，无法验证时序")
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
				return fmt.Errorf("验收项 %s 的阶段依据 %s 重复引用", c.CriterionID, id)
			}
			refs[id] = true
			source := Issue(j, id)
			if source == nil || (source.Kind != "squad_member" && source.Kind != "squad_leader") {
				return fmt.Errorf("验收项 %s 引用的阶段依据 %s 不存在或不是本任务的有效执行阶段", c.CriterionID, id)
			}
			if id == i.ID {
				if strings.TrimSpace(f.Report) == "" {
					return errors.New("引用当前阶段时必须提供完整 report 作为交付和验证依据")
				}
			} else if source.Result == nil || strings.TrimSpace(source.Result.Report) == "" || (c.Status == "passed" && source.Status != "done") || (c.Status != "passed" && !squadTerminal(source.Status)) {
				return fmt.Errorf("验收项 %s 引用的阶段依据 %s 必须来自已完成且具有交付报告的阶段", c.CriterionID, id)
			}
		}
	}
	if f.WorkflowAction == "complete" {
		if strings.TrimSpace(f.Report) == "" {
			return errors.New("最终交付必须提供 report")
		}
		if len(seen) != len(known) {
			var missing []string
			for _, cid := range knownIDs {
				if !seen[cid] {
					missing = append(missing, cid)
				}
			}
			return fmt.Errorf("最终交付必须逐项提交全部固化验收标准的结论，缺少: %s", strings.Join(missing, ", "))
		}
		for _, c := range f.AcceptanceChecks {
			if c.Status != "passed" {
				return fmt.Errorf("验收项 %s 未通过，必须补充验证、修复或请求人工处理", c.CriterionID)
			}
		}
		allowEarlyStop := j.Squad != nil && j.Squad.SchedulingPolicy != nil && j.Squad.SchedulingPolicy.EnableEarlyStop
		cancelSet := make(map[string]bool, len(f.CancelIssueIDs))
		for _, cid := range f.CancelIssueIDs {
			cancelSet[cid] = true
		}
		if !allowEarlyStop {
			for _, s := range j.Issues {
				if s.ID != i.ID && s.Kind != "root" && !squadTerminal(s.Status) && !cancelSet[s.ID] {
					return errors.New("仍有未结束的阶段，不能交付整个任务")
				}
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
		if f.InferredTimeWindow != nil {
			wStart := strings.TrimSpace(f.InferredTimeWindow.StartTime)
			wEnd := strings.TrimSpace(f.InferredTimeWindow.EndTime)
			if (wStart != "" || wEnd != "") && ValidateTimeWindowFormat(wStart, wEnd) == nil {
				if j.WindowStart == "" && j.WindowEnd == "" {
					j.WindowStart = wStart
					j.WindowEnd = wEnd
					Event(j, i.ID, "squad.time_window_locked", fmt.Sprintf("队长模型推导并锁定分析时间窗口: %s ~ %s", wStart, wEnd))
				}
			}
		}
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
