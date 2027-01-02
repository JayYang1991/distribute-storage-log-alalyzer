package diagnosis

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"dist-log-analyzer/internal/diagnostictools"
	"dist-log-analyzer/internal/model"
)

// DesignOptions configures optional enhancements for Skill and Agent auto-generation.
type DesignOptions struct {
	MaxRepairAttempts int                   `json:"max_repair_attempts,omitempty"`
	Executor          string                `json:"executor,omitempty"`
	CreatorAgent      *model.DiagnosisAgent `json:"creator_agent,omitempty"`
	RefinementNote    string                `json:"refinement_note,omitempty"`
	SampleLog         string                `json:"sample_log,omitempty"`
	ArchiveFiles      []string              `json:"archive_files,omitempty"`
	EnableDryRun      bool                  `json:"enable_dry_run,omitempty"`
}

// DesignTokenEstimate estimates prompt footprint when a draft is activated at runtime.
type DesignTokenEstimate struct {
	CoreBytes            int    `json:"core_bytes"`
	CoreTokens           int    `json:"core_tokens"`
	InlineBytes          int    `json:"inline_bytes"`
	InlineTokens         int    `json:"inline_tokens"`
	RemainingBudgetBytes int    `json:"remaining_budget_bytes,omitempty"`
	Advisory             string `json:"advisory,omitempty"`
}

// SuggestedSkillSpec represents a missing specialized skill recommended by Agent Designer.
type SuggestedSkillSpec struct {
	Name   string `json:"name"`
	Goal   string `json:"goal"`
	Reason string `json:"reason,omitempty"`
}

// DesignReviewFinding captures a severity-graded review finding with a trackable ID.
type DesignReviewFinding struct {
	ID         string `json:"id,omitempty"`
	Severity   string `json:"severity"` // "blocker" | "warning" | "suggestion"
	Category   string `json:"category,omitempty"`
	Issue      string `json:"issue"`
	Suggestion string `json:"suggestion,omitempty"`
}

// DesignDryRunCheck captures a reviewer desktop dry-run result against an adversarial boundary scenario.
type DesignDryRunCheck struct {
	Scenario string `json:"scenario"`
	Verdict  string `json:"verdict"` // "pass" | "risk"
	Note     string `json:"note"`
}

type designStepMetaKey struct{}

// DesignStepMeta carries step role metadata across repair retries and streaming traces.
type DesignStepMeta struct {
	Round         int
	AssistantID   string
	AssistantName string
	IsRepair      bool
}

// WithDesignStepMeta attaches role metadata to ctx for accurate streaming step attribution.
func WithDesignStepMeta(ctx context.Context, meta DesignStepMeta) context.Context {
	return context.WithValue(ctx, designStepMetaKey{}, meta)
}

// DesignStepMetaFromContext extracts step role metadata if present.
func DesignStepMetaFromContext(ctx context.Context) (DesignStepMeta, bool) {
	if ctx == nil {
		return DesignStepMeta{}, false
	}
	meta, ok := ctx.Value(designStepMetaKey{}).(DesignStepMeta)
	return meta, ok
}

const (
	totalSharedSkillsBudgetBytes = model.MaxDiagnosisSkillTotalBytes
	maxDesignPromptContextBytes  = 120000
)

var (
	skillRefPathPattern      = regexp.MustCompile(`(?:references|scripts|assets|examples|templates)/[a-zA-Z0-9_./-]+`)
	yamlFrontmatterPattern   = regexp.MustCompile(`(?s)^\s*---\r?\n(?:[^\r\n]*\r?\n)*?(?:name|description)\s*:.*?\r?\n---(?:\r?\n|$)`)
	placeholderMarkers       = []string{"TODO", "FIXME", "TBD", "待补充实现", "...省略...", "...略..."}
	builtinHostCommandHints  = []string{"smartctl", "iostat -xz", "dmesg -T", "journalctl ", "systemctl ", "lsof ", "tcpdump "}
	designJSONFenceOpenRegex = regexp.MustCompile("(?i)```(?:json)?\\s*\\r?\\n?")
)

func compactDesignToolCatalog() []map[string]string {
	compact := diagnostictools.CompactToolCatalog(diagnostictools.ToolCatalog())
	out := make([]map[string]string, 0, len(compact))
	for _, t := range compact {
		out = append(out, map[string]string{
			"name":        t.Name,
			"description": t.Description,
		})
	}
	return out
}

func normalizeDesignExecutor(executor string) string {
	switch strings.ToLower(strings.TrimSpace(executor)) {
	case "remote":
		return "remote"
	default:
		return "builtin"
	}
}

func buildDesignRuntimeContext(targetKind, executor string) string {
	execMode := normalizeDesignExecutor(executor)
	switch targetKind {
	case "skill":
		return "平台契约：本平台是面向已上传归档日志的事后诊断平台。共享 Skill 支持两种运行形态：\n" +
			"1. Manager 内置执行器（builtin）：平台将 SKILL.md 正文及全部附属文件直接内联注入系统提示词，无法执行 scripts/ 下的脚本，仅可使用平台内置只读日志工具（platform_tools）；因此 SKILL.md 核心决策流应精炼（建议 <= 8KB），长参考手册或正则表放入 references/ 实现渐进式披露。\n" +
			"2. 宿主机远程客户端（remote）：平台将 Skill 落盘至私有任务工作区 $TASK_SKILLS/<skill_id>/，正文中引用的相对路径（references/...、scripts/...）相对于该 Skill 目录；宿主机可执行本地只读分析脚本（配合 $TASK_INPUTS 与 $TASK_LOG_ANALYZER）并通过 register_local_evidence 登记平台证据。\n" +
			"严禁虚构不存在的平台工具、权限或声称未经执行的脚本已完成测试；若缺少特定业务前置假设，请写入 assumptions 或 missing 并同步在正文中说明。"
	default:
		if execMode == "remote" {
			return "平台契约：当前 Agent 运行于【宿主机远程客户端（remote）】模式。支持零日志下载的 Worker 隔离 Docker 沙箱（`/inputs` 只读挂载归档日志目录，通过 `$TASK_LOG_ANALYZER sandbox-push/exec/pull` 或平台工具 `sandbox_push/exec/pull` + `register_remote_evidence` 完成计算下推与证据核验），也兼容预物化到本地 `$TASK_INPUTS`（../inputs/）与 `$TASK_LOG_ANALYZER` 分析模式。Agent 专注于在本地源码与授权归档日志间进行双域深度诊断与因果推演，严禁直连生产业务节点或无授权采集；登记证据必须基于真实日志物理行号。"
		}
		return "平台契约：当前 Agent 运行于【Manager 内置执行（builtin）】模式，是面向已上传归档日志的事后诊断平台。平台在任务启动时自动提供只读日志检索工具（run_log_analysis、search_logs、read_log_context 等）、标准判定状态枚举（supported/refuted/partial/insufficient）、跨组件协作追问（followups）及结构化报告容器。Agent 专注于本组件的日志诊断逻辑与因果推演，不负责日志采集、宿主机检测命令（如 smartctl）或系统权限；若无特殊领域待确认项，skill_ids、assumptions 与 missing 均保持为空数组 []，严禁在其中声明日志采集、系统工具或权限等伪依赖。"
	}
}

func remainingSkillBudgetBytes(cfg model.DiagnosisConfig, editingID string) int {
	used := 0
	for _, s := range cfg.Skills {
		if editingID != "" && s.ID == editingID {
			continue
		}
		used += len(s.Content) + len(s.Name) + len(s.Description)
		for name, content := range s.Files {
			used += len(name) + len(content)
		}
	}
	rem := totalSharedSkillsBudgetBytes - used
	if rem < 0 {
		return 0
	}
	return rem
}

func approxTokenCount(byteLen int) int {
	if byteLen <= 0 {
		return 0
	}
	return (byteLen + 2) / 3
}

func estimateSkillTokenFootprint(draft SkillDesignDraft, remainingBudget int) *DesignTokenEstimate {
	coreBytes := len(draft.Content)
	inlineBytes := len(draft.Name) + len(draft.Description) + len(draft.Content)
	for name, content := range draft.Files {
		inlineBytes += len(name) + len(content)
	}
	coreTokens := approxTokenCount(coreBytes)
	inlineTokens := approxTokenCount(inlineBytes)
	var advisories []string
	if coreBytes > 8000 {
		advisories = append(advisories, fmt.Sprintf("SKILL.md 正文约 %d 字节（建议 <= 8000 字节），可将细节清单下沉至 references/ 实现渐进式披露", coreBytes))
	}
	if inlineTokens > 4000 {
		advisories = append(advisories, fmt.Sprintf("内置模式下全量内联约占 %d Tokens，可能挤压单轮日志分析窗口", inlineTokens))
	}
	if remainingBudget > 0 && inlineBytes > remainingBudget {
		advisories = append(advisories, fmt.Sprintf("当前草稿共 %d 字节，超出剩余共享预算 %d 字节", inlineBytes, remainingBudget))
	}
	return &DesignTokenEstimate{
		CoreBytes:            coreBytes,
		CoreTokens:           coreTokens,
		InlineBytes:          inlineBytes,
		InlineTokens:         inlineTokens,
		RemainingBudgetBytes: remainingBudget,
		Advisory:             strings.Join(advisories, "；"),
	}
}

func estimateAgentTokenFootprint(draft AgentDesignDraft) *DesignTokenEstimate {
	coreBytes := len(draft.Instructions)
	inlineBytes := len(draft.Name) + len(draft.Instructions) + len(draft.Knowledge)
	coreTokens := approxTokenCount(coreBytes)
	inlineTokens := approxTokenCount(inlineBytes)
	advisory := ""
	if inlineBytes > 16000 {
		advisory = fmt.Sprintf("Agent 职责与知识快照总计约 %d 字节（~%d Tokens），建议将通用步骤抽离为共享 Skill 以降低常驻上下文开销", inlineBytes, inlineTokens)
	}
	return &DesignTokenEstimate{
		CoreBytes:    coreBytes,
		CoreTokens:   coreTokens,
		InlineBytes:  inlineBytes,
		InlineTokens: inlineTokens,
		Advisory:     advisory,
	}
}

func summarizeBindingsForDesign(bindings []model.DiagnosisBinding) []map[string]interface{} {
	out := make([]map[string]interface{}, 0, len(bindings))
	for _, b := range bindings {
		item := map[string]interface{}{
			"component": b.Component,
			"agent_id":  b.AgentID,
		}
		if b.FallbackAgentID != "" {
			item["fallback_agent_id"] = b.FallbackAgentID
		}
		if b.FileAccess != nil && len(b.FileAccess.Include) > 0 {
			patterns := b.FileAccess.Include
			if len(patterns) > 6 {
				patterns = patterns[:6]
			}
			item["include_patterns"] = patterns
		}
		out = append(out, item)
	}
	return out
}

// ExtractFirstJSONObject returns the first balanced JSON object in raw, respecting strings and escapes.
func ExtractFirstJSONObject(raw string) (string, bool) {
	start := strings.IndexByte(raw, '{')
	if start < 0 {
		return "", false
	}
	inString := false
	escaped := false
	depth := 0
	for i := start; i < len(raw); i++ {
		ch := raw[i]
		if escaped {
			escaped = false
			continue
		}
		if inString {
			if ch == '\\' {
				escaped = true
			} else if ch == '"' {
				inString = false
			}
			continue
		}
		switch ch {
		case '"':
			inString = true
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return strings.TrimSpace(raw[start : i+1]), true
			}
		}
	}
	return "", false
}

func decodeAgentDesignJSON(raw string, out interface{}) error {
	raw = strings.TrimSpace(raw)
	// Reasoning providers may stream a separate thought block before JSON.
	// Some reasoning providers omit the opening tag but still return a closing
	// </think> before their final answer. Never interpret the reasoning as JSON.
	if end := strings.LastIndex(raw, "</think>"); end >= 0 {
		raw = strings.TrimSpace(raw[end+len("</think>"):])
	}
	if len(raw) > 100000 {
		return errors.New("模型输出过长")
	}
	if strings.HasPrefix(raw, "```") {
		if n := strings.IndexByte(raw, '\n'); n >= 0 && strings.HasSuffix(raw, "```") {
			raw = strings.TrimSpace(raw[n+1 : len(raw)-3])
		}
	}
	if err := json.Unmarshal([]byte(raw), out); err == nil {
		return nil
	} else {
		// Try extracting from an embedded markdown code block or first balanced JSON object.
		if loc := designJSONFenceOpenRegex.FindStringIndex(raw); loc != nil {
			after := raw[loc[1]:]
			if endFence := strings.Index(after, "```"); endFence >= 0 {
				fenced := strings.TrimSpace(after[:endFence])
				if json.Unmarshal([]byte(fenced), out) == nil {
					return nil
				}
			}
		}
		if obj, ok := ExtractFirstJSONObject(raw); ok {
			if json.Unmarshal([]byte(obj), out) == nil {
				return nil
			}
		}
		return err
	}
}

func containsPlaceholderMarker(s string) (string, bool) {
	upper := strings.ToUpper(s)
	for _, marker := range placeholderMarkers {
		idx := strings.Index(upper, strings.ToUpper(marker))
		if idx < 0 {
			continue
		}
		// Avoid false positives when "TODO" appears inside explanatory prose like "避免使用 TODO".
		if marker == "TODO" || marker == "FIXME" || marker == "TBD" {
			prefix := ""
			if idx > 0 {
				prefix = upper[maxInt(0, idx-12):idx]
			}
			if strings.Contains(prefix, "无") || strings.Contains(prefix, "禁止") || strings.Contains(prefix, "不含") || strings.Contains(prefix, "NO ") {
				continue
			}
		}
		return marker, true
	}
	return "", false
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func lintSkillDesignDraft(draft SkillDesignDraft, editingID string, cfg model.DiagnosisConfig) (hardErrors []string, warnings []string) {
	if err := validateSkillDesignDraft(draft, editingID, cfg); err != nil {
		hardErrors = append(hardErrors, err.Error())
	}
	if yamlFrontmatterPattern.MatchString(draft.Content) {
		hardErrors = append(hardErrors, "SKILL.md 正文顶部不得重复包含 name/description YAML frontmatter 元数据块")
	}
	if marker, found := containsPlaceholderMarker(draft.Content); found {
		hardErrors = append(hardErrors, fmt.Sprintf("SKILL.md 正文包含未完成的占位标记 %q，请补齐实际可执行内容", marker))
	}
	fileNames := make([]string, 0, len(draft.Files))
	for name := range draft.Files {
		fileNames = append(fileNames, name)
	}
	sort.Strings(fileNames)
	for _, name := range fileNames {
		content := draft.Files[name]
		if strings.TrimSpace(content) == "" {
			hardErrors = append(hardErrors, fmt.Sprintf("附属文件 %s 内容为空", name))
		} else if marker, found := containsPlaceholderMarker(content); found {
			hardErrors = append(hardErrors, fmt.Sprintf("附属文件 %s 包含未完成的占位标记 %q", name, marker))
		}
	}
	refs := skillRefPathPattern.FindAllString(draft.Content, -1)
	seenBroken := map[string]bool{}
	for _, ref := range refs {
		cleaned := strings.TrimRight(ref, ".,;:)>`'\"")
		if cleaned == "" {
			continue
		}
		if _, ok := draft.Files[cleaned]; !ok && !seenBroken[cleaned] {
			seenBroken[cleaned] = true
			hardErrors = append(hardErrors, fmt.Sprintf("正文引用了不存在的附属文件 %s，请在 files 中提供完整内容或移除该引用", cleaned))
		}
	}
	for _, name := range fileNames {
		if !strings.Contains(draft.Content, name) {
			warnings = append(warnings, fmt.Sprintf("附属文件 %s 未在 SKILL.md 正文中被引用，可能导致执行阶段被忽略", name))
		}
	}
	est := estimateSkillTokenFootprint(draft, remainingSkillBudgetBytes(cfg, editingID))
	if est.Advisory != "" {
		warnings = append(warnings, est.Advisory)
	}
	var boundAgents []model.DiagnosisAgent
	if editingID != "" {
		for _, ag := range cfg.Agents {
			for _, sid := range ag.SkillIDs {
				if sid == editingID {
					boundAgents = append(boundAgents, ag)
					break
				}
			}
		}
	}
	checkRes := CheckSkillSecurityAndSyntax(draft.DiagnosisSkill, boundAgents)
	for _, f := range checkRes.Findings {
		msg := f.Message
		if f.Path != "" {
			msg = fmt.Sprintf("[%s] %s", f.Path, msg)
		}
		if f.Severity == "blocker" {
			hardErrors = append(hardErrors, msg)
		} else {
			warnings = append(warnings, msg)
		}
	}
	return hardErrors, warnings
}

func lintAgentDesignDraft(draft AgentDesignDraft, cfg model.DiagnosisConfig, executor string) (hardErrors []string, warnings []string) {
	if err := validateAgentDesignDraft(draft, cfg, true); err != nil {
		hardErrors = append(hardErrors, err.Error())
	}
	if marker, found := containsPlaceholderMarker(draft.Instructions); found {
		hardErrors = append(hardErrors, fmt.Sprintf("职责描述包含未完成的占位标记 %q", marker))
	}
	if marker, found := containsPlaceholderMarker(draft.Knowledge); found {
		hardErrors = append(hardErrors, fmt.Sprintf("参考知识包含未完成的占位标记 %q", marker))
	}
	if normalizeDesignExecutor(executor) != "remote" {
		lowerInst := strings.ToLower(draft.Instructions)
		for _, cmd := range builtinHostCommandHints {
			if strings.Contains(lowerInst, cmd) && !strings.Contains(lowerInst, "不负责") && !strings.Contains(lowerInst, "严禁") && !strings.Contains(lowerInst, "仅提供") {
				warnings = append(warnings, fmt.Sprintf("当前为 builtin 内置执行器，职责中提及宿主机命令 %q，请确认仅作为人工采集建议而非 Agent 直接执行步骤", strings.TrimSpace(cmd)))
				break
			}
		}
	}
	est := estimateAgentTokenFootprint(draft)
	if est.Advisory != "" {
		warnings = append(warnings, est.Advisory)
	}
	return hardErrors, warnings
}

func sanitizeRecommendedAgentIDs(ids []string, agents []model.DiagnosisAgent) []string {
	if len(ids) == 0 || len(agents) == 0 {
		return nil
	}
	known := make(map[string]bool, len(agents))
	for _, a := range agents {
		known[a.ID] = true
	}
	seen := make(map[string]bool, len(ids))
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id != "" && known[id] && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

func sanitizeSuggestedNewSkills(specs []SuggestedSkillSpec) []SuggestedSkillSpec {
	if len(specs) == 0 {
		return nil
	}
	out := make([]SuggestedSkillSpec, 0, minInt(len(specs), 5))
	seen := map[string]bool{}
	for _, spec := range specs {
		name := strings.TrimSpace(spec.Name)
		goal := strings.TrimSpace(spec.Goal)
		reason := strings.TrimSpace(spec.Reason)
		if name == "" || goal == "" || len(name) > 100 || len(goal) > 1000 {
			continue
		}
		key := strings.ToLower(name)
		if seen[key] {
			continue
		}
		seen[key] = true
		if len(reason) > 500 {
			reason = string([]rune(reason)[:200])
		}
		out = append(out, SuggestedSkillSpec{Name: name, Goal: goal, Reason: reason})
		if len(out) >= 5 {
			break
		}
	}
	return out
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func compactDesignReviewHistory(rounds []AgentDesignRound, maxRounds int) []AgentDesignRound {
	if maxRounds <= 0 || len(rounds) <= maxRounds {
		return rounds
	}
	return append([]AgentDesignRound{}, rounds[len(rounds)-maxRounds:]...)
}

func buildChecklistDesignerPrompt(designInput []byte, history []AgentDesignRound, repairErrors []string, refinementNote string) string {
	var b strings.Builder
	hasPrefix := false
	if len(repairErrors) > 0 {
		hasPrefix = true
		b.WriteString("【格式或静态检查未通过，请原位修复以下确定性问题后重新输出完整 JSON（保留其余有效内容）】:\n")
		for i, errMsg := range repairErrors {
			b.WriteString(fmt.Sprintf("%d. %s\n", i+1, errMsg))
		}
		b.WriteByte('\n')
	}
	if strings.TrimSpace(refinementNote) != "" {
		hasPrefix = true
		b.WriteString("【用户增量微调指令（请在保留现有草稿优点的基础上重点落实）】:\n")
		b.WriteString(strings.TrimSpace(refinementNote))
		b.WriteString("\n\n")
	}
	if len(history) > 0 {
		lastReview := history[len(history)-1].Review
		if len(lastReview.Issues) > 0 {
			hasPrefix = true
			b.WriteString("【待解决的审核修改意见清单（本轮必须逐项修改落实，去重并理顺标点，切勿原样返回旧草稿）】:\n")
			for i, issue := range lastReview.Issues {
				b.WriteString(fmt.Sprintf("%d. %s\n", i+1, issue))
			}
			b.WriteByte('\n')
		}
	}
	if !hasPrefix {
		return string(designInput)
	}
	b.WriteString("【完整设计上下文与历史】:\n")
	b.Write(designInput)
	return b.String()
}

func sanitizeArchiveFilesForDesign(files []string) []string {
	if len(files) == 0 {
		return nil
	}
	out := make([]string, 0, minInt(len(files), 60))
	for _, f := range files {
		f = strings.TrimSpace(f)
		if f == "" || utf8.RuneCountInString(f) > 240 {
			continue
		}
		out = append(out, f)
		if len(out) >= 60 {
			break
		}
	}
	return out
}
