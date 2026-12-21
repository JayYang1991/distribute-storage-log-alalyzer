package diagnosis

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"dist-log-analyzer/internal/model"
)

var (
	distillIPv4Pattern   = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}(?::\d+)?\b`)
	distillIPv6Pattern   = regexp.MustCompile(`(?i)\b(?:[0-9a-f]{1,4}:){2,7}[0-9a-f]{1,4}\b`)
	distillSecretPattern = regexp.MustCompile(`(?i)(bearer\s+|token["'=:\s]+|api[_-]?key["'=:\s]+|password["'=:\s]+|secret["'=:\s]+)[A-Za-z0-9._~+/=-]{8,}`)
	distillHostPattern   = regexp.MustCompile(`(?i)\b(?:[a-z0-9-]+\.)+(?:internal|local|lan|corp|cluster|svc)\b`)
)

// SanitizeDistillationText redacts IPs, internal hostnames, and credential-like tokens
// before feeding completed diagnosis artifacts into the skill design workflow.
func SanitizeDistillationText(s string) string {
	out := distillSecretPattern.ReplaceAllString(s, "${1}<REDACTED_SECRET>")
	out = distillIPv4Pattern.ReplaceAllString(out, "<NODE_IP>")
	out = distillIPv6Pattern.ReplaceAllString(out, "<NODE_IPV6>")
	out = distillHostPattern.ReplaceAllString(out, "<NODE_HOST>")
	return out
}

// BuildSkillDistillationRequest extracts structured troubleshooting knowledge from a
// completed diagnosis, squad, or solo job so DesignSkillWithOptions can crystallize it
// into a reusable shared skill.
func BuildSkillDistillationRequest(job *model.DiagnosisJob, goalHint string) (description string, sampleLog string, suggestedComponents []string) {
	if job == nil {
		return "", "", nil
	}
	compSet := make(map[string]bool)
	addComp := func(c string) {
		for _, part := range strings.Split(c, ",") {
			trimmed := strings.TrimSpace(part)
			if trimmed != "" {
				compSet[trimmed] = true
			}
		}
	}
	if job.DirectComponent != "" {
		addComp(job.DirectComponent)
	}

	var b strings.Builder
	b.WriteString("请根据以下已完成的真实排障任务记录，提炼并沉淀为一个可跨集群复用的共享诊断 Skill。\n")
	if hint := strings.TrimSpace(goalHint); hint != "" {
		fmt.Fprintf(&b, "\n【管理员补充目标】:\n%s\n", SanitizeDistillationText(boundedText(hint, 1000)))
	}
	fmt.Fprintf(&b, "\n【原始故障现象 / 任务标题】:\n%s\n", SanitizeDistillationText(boundedText(job.Symptom, 600)))
	if strings.TrimSpace(job.TaskDescription) != "" && job.TaskDescription != job.Symptom {
		fmt.Fprintf(&b, "任务说明: %s\n", SanitizeDistillationText(boundedText(job.TaskDescription, 800)))
	}

	var rootCauses, obsLines, hypLines, causalLines, memLines []string
	for _, iss := range job.Issues {
		if iss.Component != "" {
			addComp(iss.Component)
		}
		if iss.Result == nil {
			continue
		}
		if iss.Result.RootCauseComponent != "" {
			addComp(iss.Result.RootCauseComponent)
			rootCauses = append(rootCauses, fmt.Sprintf("- 根因组件: %s | 摘要: %s", iss.Result.RootCauseComponent, SanitizeDistillationText(boundedText(iss.Result.Summary, 240))))
		} else if iss.Kind == "synthesis" || iss.Kind == "squad_leader" || iss.Kind == "solo_expert" {
			if strings.TrimSpace(iss.Result.Summary) != "" {
				rootCauses = append(rootCauses, fmt.Sprintf("- 阶段(%s)结论: %s", iss.Kind, SanitizeDistillationText(boundedText(iss.Result.Summary, 240))))
			}
		}
		for _, o := range iss.Result.Observations {
			if len(obsLines) < 8 && strings.TrimSpace(o.Statement) != "" {
				obsLines = append(obsLines, "- "+SanitizeDistillationText(boundedText(o.Statement, 220)))
			}
		}
		for _, h := range iss.Result.Hypotheses {
			if len(hypLines) < 6 && strings.TrimSpace(h.Statement) != "" {
				hypLines = append(hypLines, "- "+SanitizeDistillationText(boundedText(h.Statement, 220)))
			}
		}
		for _, link := range iss.Result.CausalLinks {
			if len(causalLines) < 6 {
				causalLines = append(causalLines, fmt.Sprintf("- %s -> %s: %s", link.From, link.To, SanitizeDistillationText(boundedText(link.Explanation, 180))))
			}
		}
		for _, rec := range iss.MemoryRecords {
			if len(memLines) < 6 && (rec.Kind == "fact" || rec.Kind == "decision" || rec.Kind == "excluded") {
				memLines = append(memLines, fmt.Sprintf("- [%s] %s", rec.Kind, SanitizeDistillationText(boundedText(rec.Content, 200))))
			}
		}
	}

	if len(rootCauses) > 0 {
		b.WriteString("\n【最终结论】:\n" + strings.Join(rootCauses, "\n") + "\n")
	}
	if len(obsLines) > 0 {
		b.WriteString("\n【关键可观测事实】:\n" + strings.Join(obsLines, "\n") + "\n")
	}
	if len(hypLines) > 0 {
		b.WriteString("\n【已验证/排查假设】:\n" + strings.Join(hypLines, "\n") + "\n")
	}
	if len(causalLines) > 0 {
		b.WriteString("\n【因果链条】:\n" + strings.Join(causalLines, "\n") + "\n")
	}
	if len(memLines) > 0 {
		b.WriteString("\n【有效记忆与排除项】:\n" + strings.Join(memLines, "\n") + "\n")
	}
	b.WriteString("\n【提炼要求】:\n请去敏并泛化具体节点 IP/主机名，输出清晰的触发条件、排查步骤、反证排除方法、推荐适用组件和验收标准；将冗长正则或检查清单下沉至 references/。\n")

	var logBuf strings.Builder
	for i, ev := range job.Evidence {
		if i >= 6 || logBuf.Len() > 6000 {
			break
		}
		snippet := SanitizeDistillationText(boundedText(ev.Content, 900))
		fmt.Fprintf(&logBuf, "[%s:%d-%d]\n%s\n", ev.File, ev.LineStart, ev.LineEnd, snippet)
	}

	suggestedComponents = make([]string, 0, len(compSet))
	for c := range compSet {
		suggestedComponents = append(suggestedComponents, c)
	}
	sort.Strings(suggestedComponents)

	return boundedText(b.String(), 7800), boundedText(logBuf.String(), 7800), suggestedComponents
}
