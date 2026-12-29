package react

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"dist-log-analyzer/internal/model"
)

// StripThinkingTags removes <think>...</think> or <thinking>...</thinking> prefixes.
func StripThinkingTags(text string) string {
	for _, endTag := range []string{"</think>", "</thinking>"} {
		if idx := strings.Index(text, endTag); idx >= 0 {
			after := strings.TrimSpace(text[idx+len(endTag):])
			if after != "" {
				return after
			}
		}
	}
	return text
}

// SanitizeJSONTrailingCommas removes invalid trailing commas before } or ] in JSON strings.
func SanitizeJSONTrailingCommas(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	inString := false
	escape := false
	runes := []rune(raw)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if inString {
			b.WriteRune(r)
			if escape {
				escape = false
			} else if r == '\\' {
				escape = true
			} else if r == '"' {
				inString = false
			}
			continue
		}
		if r == '"' {
			inString = true
			b.WriteRune(r)
			continue
		}
		if r == ',' {
			j := i + 1
			for j < len(runes) && (runes[j] == ' ' || runes[j] == '\t' || runes[j] == '\n' || runes[j] == '\r') {
				j++
			}
			if j < len(runes) && (runes[j] == '}' || runes[j] == ']') {
				continue
			}
		}
		b.WriteRune(r)
	}
	return b.String()
}

func computeBracketStack(s string) (stack []byte, inString bool) {
	escape := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inString {
			if escape {
				escape = false
			} else if c == '\\' {
				escape = true
			} else if c == '"' {
				inString = false
			}
			continue
		}
		if c == '"' {
			inString = true
		} else if c == '{' || c == '[' {
			stack = append(stack, c)
		} else if c == '}' {
			if len(stack) > 0 && stack[len(stack)-1] == '{' {
				stack = stack[:len(stack)-1]
			}
		} else if c == ']' {
			if len(stack) > 0 && stack[len(stack)-1] == '[' {
				stack = stack[:len(stack)-1]
			}
		}
	}
	return stack, inString
}

func closeBracketStack(stack []byte) string {
	var b strings.Builder
	for i := len(stack) - 1; i >= 0; i-- {
		if stack[i] == '{' {
			b.WriteByte('}')
		} else if stack[i] == '[' {
			b.WriteByte(']')
		}
	}
	return b.String()
}

// RepairTruncatedJSONDetailed attempts to auto-repair JSON that was truncated prematurely.
func RepairTruncatedJSONDetailed(raw string) ([]byte, bool) {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, false
	}

	startIdx := strings.IndexByte(trimmed, '{')
	if startIdx < 0 {
		return nil, false
	}
	candidate := trimmed[startIdx:]

	var probe map[string]json.RawMessage
	if err := json.Unmarshal([]byte(candidate), &probe); err == nil && len(probe) > 0 {
		return []byte(candidate), false
	}

	curr := candidate
	for step := 0; step < 300 && len(curr) > 0; step++ {
		stack, inString := computeBracketStack(curr)
		trimmedRight := strings.TrimRight(curr, " \t\r\n")
		for !inString && len(trimmedRight) > 0 {
			if strings.HasSuffix(trimmedRight, "{") || strings.HasSuffix(trimmedRight, "[") {
				before := strings.TrimRight(trimmedRight[:len(trimmedRight)-1], " \t\r\n")
				if strings.HasSuffix(before, ",") {
					trimmedRight = strings.TrimRight(before[:len(before)-1], " \t\r\n")
					curr = trimmedRight
					stack, inString = computeBracketStack(curr)
					continue
				}
				if strings.HasSuffix(before, "[") {
					trimmedRight = before
					curr = trimmedRight
					stack, inString = computeBracketStack(curr)
					continue
				}
			}
			if strings.HasSuffix(trimmedRight, ",") {
				trimmedRight = strings.TrimRight(trimmedRight[:len(trimmedRight)-1], " \t\r\n")
				curr = trimmedRight
				stack, inString = computeBracketStack(curr)
				continue
			}
			break
		}

		var testStr string
		if inString {
			testStr = curr + `"` + closeBracketStack(stack)
		} else {
			testStr = curr + closeBracketStack(stack)
		}

		sanitized := SanitizeJSONTrailingCommas(testStr)
		if err := json.Unmarshal([]byte(sanitized), &probe); err == nil && len(probe) > 0 {
			if probe["tool"] != nil || probe["tools"] != nil {
				return nil, false
			}
			return []byte(sanitized), true
		}
		if err := json.Unmarshal([]byte(testStr), &probe); err == nil && len(probe) > 0 {
			if probe["tool"] != nil || probe["tools"] != nil {
				return nil, false
			}
			return []byte(testStr), true
		}

		curr = strings.TrimRight(curr, " \t\r\n")
		if len(curr) == 0 {
			break
		}
		lastChar := curr[len(curr)-1]
		if lastChar == ',' || lastChar == ':' || lastChar == '"' {
			curr = curr[:len(curr)-1]
		} else {
			delIdx := strings.LastIndexAny(curr, `,:{}[]"`)
			if delIdx >= 0 {
				curr = curr[:delIdx]
			} else {
				break
			}
		}
	}
	return nil, false
}

// WrapDirectFindingIfApplicable wraps an unnested finding JSON inside {"result": ...} if needed.
func WrapDirectFindingIfApplicable(data []byte) []byte {
	if len(data) == 0 {
		return data
	}
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(data, &probe); err != nil {
		return data
	}
	if probe["tool"] != nil || probe["result"] != nil || probe["tools"] != nil {
		return data
	}
	if probe["summary"] != nil && (probe["workflow_action"] != nil || probe["acceptance_checks"] != nil || probe["acceptance_criteria"] != nil || probe["verdict"] != nil || probe["report"] != nil || probe["memory"] != nil) {
		wrapped := fmt.Sprintf(`{"result":%s}`, string(data))
		var testEnv map[string]json.RawMessage
		if err := json.Unmarshal([]byte(wrapped), &testEnv); err == nil && testEnv["result"] != nil {
			return []byte(wrapped)
		}
	}
	return data
}

// ExtractBracedJSON searches for balanced JSON objects containing key ReAct words.
func ExtractBracedJSON(text string) []byte {
	targets := []string{`"tool"`, `"tools"`, `"result"`, `"workflow_action"`, `"acceptance_checks"`}
	var probe map[string]json.RawMessage

	for _, target := range targets {
		startSearchPos := 0
		for {
			idx := strings.Index(text[startSearchPos:], target)
			if idx < 0 {
				break
			}
			pos := startSearchPos + idx
			for start := pos - 1; start >= 0; start-- {
				if text[start] == '{' {
					depth := 0
					inString := false
					escape := false
					for i := start; i < len(text); i++ {
						c := text[i]
						if inString {
							if escape {
								escape = false
							} else if c == '\\' {
								escape = true
							} else if c == '"' {
								inString = false
							}
							continue
						}
						if c == '"' {
							inString = true
							continue
						}
						if c == '{' {
							depth++
						} else if c == '}' {
							depth--
							if depth == 0 {
								candidate := strings.TrimSpace(text[start : i+1])
								wrapped := WrapDirectFindingIfApplicable([]byte(candidate))
								if err := json.Unmarshal(wrapped, &probe); err == nil && (probe["tool"] != nil || probe["result"] != nil || probe["tools"] != nil) {
									return wrapped
								}
								sanitizedCand := WrapDirectFindingIfApplicable([]byte(SanitizeJSONTrailingCommas(string(wrapped))))
								if err := json.Unmarshal(sanitizedCand, &probe); err == nil && (probe["tool"] != nil || probe["result"] != nil || probe["tools"] != nil) {
									return sanitizedCand
								}
								if strings.HasPrefix(candidate, "{{") && strings.HasSuffix(candidate, "}}") {
									inner := strings.TrimSpace(candidate[1 : len(candidate)-1])
									wrappedInner := WrapDirectFindingIfApplicable([]byte(inner))
									if err := json.Unmarshal(wrappedInner, &probe); err == nil && (probe["tool"] != nil || probe["result"] != nil || probe["tools"] != nil) {
										return wrappedInner
									}
									sanitizedInner := WrapDirectFindingIfApplicable([]byte(SanitizeJSONTrailingCommas(string(wrappedInner))))
									if err := json.Unmarshal(sanitizedInner, &probe); err == nil && (probe["tool"] != nil || probe["result"] != nil || probe["tools"] != nil) {
										return sanitizedInner
									}
								}
							}
						}
					}
				}
			}
			startSearchPos = pos + len(target)
		}
	}
	return nil
}

// ExtractEnvelopeJSONDetailed extracts structured JSON payload from raw model responses.
func ExtractEnvelopeJSONDetailed(raw string) ([]byte, bool) {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) == 0 {
		return []byte(trimmed), false
	}

	trimmed = StripThinkingTags(trimmed)

	var probe map[string]json.RawMessage
	candidate := WrapDirectFindingIfApplicable([]byte(trimmed))
	if err := json.Unmarshal(candidate, &probe); err == nil && (probe["tool"] != nil || probe["result"] != nil || probe["tools"] != nil) {
		return candidate, false
	}
	sanitized := WrapDirectFindingIfApplicable([]byte(SanitizeJSONTrailingCommas(string(candidate))))
	if err := json.Unmarshal(sanitized, &probe); err == nil && (probe["tool"] != nil || probe["result"] != nil || probe["tools"] != nil) {
		return sanitized, false
	}

	var strippedCandidate string
	for _, fence := range []string{"```json", "```JSON", "```"} {
		idx := strings.Index(trimmed, fence)
		if idx >= 0 {
			after := trimmed[idx+len(fence):]
			cand := after
			if endIdx := strings.Index(after, "```"); endIdx >= 0 {
				cand = after[:endIdx]
			}
			cand = strings.TrimSpace(cand)
			if strippedCandidate == "" && cand != "" {
				strippedCandidate = cand
			}
			wrappedCand := WrapDirectFindingIfApplicable([]byte(cand))
			if err := json.Unmarshal(wrappedCand, &probe); err == nil && (probe["tool"] != nil || probe["result"] != nil || probe["tools"] != nil) {
				return wrappedCand, false
			}
			sanitizedCand := WrapDirectFindingIfApplicable([]byte(SanitizeJSONTrailingCommas(string(wrappedCand))))
			if err := json.Unmarshal(sanitizedCand, &probe); err == nil && (probe["tool"] != nil || probe["result"] != nil || probe["tools"] != nil) {
				return sanitizedCand, false
			}
			if extracted := ExtractBracedJSON(cand); len(extracted) > 0 {
				return WrapDirectFindingIfApplicable(extracted), false
			}
			if extracted := ExtractBracedJSON(string(sanitizedCand)); len(extracted) > 0 {
				return WrapDirectFindingIfApplicable(extracted), false
			}
			if repaired, wasTrunc := RepairTruncatedJSONDetailed(cand); len(repaired) > 0 {
				wrappedRep := WrapDirectFindingIfApplicable(repaired)
				if err := json.Unmarshal(wrappedRep, &probe); err == nil && (probe["tool"] != nil || probe["result"] != nil || probe["tools"] != nil) {
					return wrappedRep, wasTrunc
				}
			}
		}
	}

	if extracted := ExtractBracedJSON(trimmed); len(extracted) > 0 {
		return WrapDirectFindingIfApplicable(extracted), false
	}
	if extracted := ExtractBracedJSON(string(sanitized)); len(extracted) > 0 {
		return WrapDirectFindingIfApplicable(extracted), false
	}

	targetForRepair := trimmed
	if strippedCandidate != "" {
		targetForRepair = strippedCandidate
	}
	if repaired, wasTrunc := RepairTruncatedJSONDetailed(targetForRepair); len(repaired) > 0 {
		wrappedRep := WrapDirectFindingIfApplicable(repaired)
		if err := json.Unmarshal(wrappedRep, &probe); err == nil && (probe["tool"] != nil || probe["result"] != nil || probe["tools"] != nil) {
			return wrappedRep, wasTrunc
		}
	}

	if strippedCandidate != "" {
		sanitizedCand := WrapDirectFindingIfApplicable([]byte(SanitizeJSONTrailingCommas(strippedCandidate)))
		if err := json.Unmarshal(sanitizedCand, &probe); err == nil {
			return sanitizedCand, false
		}
		return sanitizedCand, false
	}

	return sanitized, false
}

// SanitizeFindingArrays filters incomplete or empty criteria/checks/assignments from a finding.
func SanitizeFindingArrays(f *model.DiagnosisFinding) int {
	if f == nil {
		return 0
	}
	droppedCriteria := 0
	if len(f.AcceptanceCriteria) > 0 {
		valid := f.AcceptanceCriteria[:0]
		for _, c := range f.AcceptanceCriteria {
			if strings.TrimSpace(c.ID) == "" && strings.TrimSpace(c.Description) == "" && strings.TrimSpace(c.Verification) == "" {
				droppedCriteria++
				continue
			}
			valid = append(valid, c)
		}
		f.AcceptanceCriteria = valid
	}
	if len(f.AcceptanceChecks) > 0 {
		valid := f.AcceptanceChecks[:0]
		for _, c := range f.AcceptanceChecks {
			if strings.TrimSpace(c.CriterionID) == "" && strings.TrimSpace(c.Reason) == "" {
				continue
			}
			valid = append(valid, c)
		}
		f.AcceptanceChecks = valid
	}
	if len(f.Assignments) > 0 {
		valid := f.Assignments[:0]
		for _, a := range f.Assignments {
			if strings.TrimSpace(a.RequestID) == "" && strings.TrimSpace(a.Title) == "" && strings.TrimSpace(a.Instructions) == "" {
				continue
			}
			valid = append(valid, a)
		}
		f.Assignments = valid
	}
	return droppedCriteria
}

// JSONEnvelopeCodec implements ProtocolCodec using standard JSON envelope schema.
type JSONEnvelopeCodec struct {
	IsSquad bool
}

type toolEnvelope struct {
	Name string `json:"name"`
	// support arbitrary args
}

type jsonEnvelope struct {
	Tool   *json.RawMessage        `json:"tool"`
	Tools  []json.RawMessage       `json:"tools"`
	Result *model.DiagnosisFinding `json:"result"`
	Memory string                  `json:"memory"`
}

func (c *JSONEnvelopeCodec) Decode(raw string) (*ParsedStep, error) {
	rawBytes, wasTruncated := ExtractEnvelopeJSONDetailed(raw)
	if len(rawBytes) == 0 {
		return nil, errors.New("empty JSON output")
	}

	var env jsonEnvelope
	if err := json.Unmarshal(rawBytes, &env); err != nil {
		return nil, fmt.Errorf("JSON decode error: %w", err)
	}

	var calls []ToolCall
	parseToolCall := func(rawMsg json.RawMessage) (ToolCall, error) {
		var probe map[string]any
		if err := json.Unmarshal(rawMsg, &probe); err != nil {
			return ToolCall{}, err
		}
		name, _ := probe["name"].(string)
		tc := ToolCall{
			Name:     name,
			InputRaw: string(rawMsg),
			Args:     probe,
		}
		return tc, nil
	}

	if env.Tool != nil {
		tc, err := parseToolCall(*env.Tool)
		if err != nil {
			return nil, fmt.Errorf("invalid tool call: %w", err)
		}
		if strings.TrimSpace(tc.Name) == "" {
			return nil, errors.New("invalid tool call: missing tool.name")
		}
		calls = append(calls, tc)
	}
	for idx, tRaw := range env.Tools {
		tc, err := parseToolCall(tRaw)
		if err != nil {
			return nil, fmt.Errorf("invalid tools[%d] entry: %w", idx, err)
		}
		if strings.TrimSpace(tc.Name) == "" {
			return nil, fmt.Errorf("invalid tools[%d] entry: missing tool.name", idx)
		}
		calls = append(calls, tc)
	}

	// Exclusive check: must have either tool(s) or result, not both and not neither
	if (len(calls) == 0) == (env.Result == nil) {
		return nil, errors.New("must specify either tool(s) or result")
	}

	step := &ParsedStep{
		ToolCalls:     calls,
		ResultFinding: env.Result,
		IsFinal:       env.Result != nil,
		Memory:        env.Memory,
		WasTruncated:  wasTruncated,
		Raw:           string(rawBytes),
	}

	if env.Result != nil {
		if step.ResultFinding.Memory == "" && env.Memory != "" {
			step.ResultFinding.Memory = env.Memory
		}
		dropped := SanitizeFindingArrays(step.ResultFinding)
		if dropped > 0 {
			step.WasTruncated = true
		}
	}

	return step, nil
}

func (c *JSONEnvelopeCodec) FormatToolResult(outcomes []ToolOutcome, incremental bool, ledger []string) string {
	var sb strings.Builder
	for _, out := range outcomes {
		sb.WriteString(out.ToolResLog)
	}
	return sb.String()
}

func (c *JSONEnvelopeCodec) FormatInvalidCorrection(err error, kind string) string {
	correction := "Return valid JSON with either a tool call ({\"tool\":{...}} or {\"tools\":[...]}) or final result ({\"result\":{...}}). Use exact parameter names from task.tools."
	if err != nil {
		correction += " Decoder error: " + err.Error()
	}
	if c.IsSquad {
		correction += ` Member response: {"result":{"summary":"stage result","memory":"checkpoint","report":"deliverable","workflow_action":"complete"}}. Members must not submit acceptance_checks, acceptance_criteria or assignments.`
	}
	return correction
}

func (c *JSONEnvelopeCodec) FormatIncompleteCorrection(reason string, isPlanning bool) string {
	correction := fmt.Sprintf("【输出被截断或缺少必要字段 / INCOMPLETE OR TRUNCATED RESPONSE】\n检测到模型输出不完整: %s。\n请重新输出完整合法的单个 JSON 对象，确保包含完整的 summary、memory、workflow_action 以及当前阶段所需字段，严禁在输出中途中断或遗漏字段。", reason)
	if c.IsSquad {
		if isPlanning {
			correction += "\n【首轮 plan 格式提示】首轮必须制定 1..12 条具体可观测的验收标准（包含 id、description、verification），并完整提供 summary 与 memory（建议在 JSON 中将 summary 与 memory 置于 acceptance_criteria 之前，以防条目过长截断尾部字段）。\n" +
				`参考示例: {"result":{"summary":"制定验收标准","memory":"规划中","workflow_action":"plan","acceptance_criteria":[{"id":"C1","description":"具体目标","verification":"验证方法"}]}}`
		} else {
			correction += "\n【小队复核阶段格式提示】请直接返回包含 'result' 外层的合法 JSON 对象（在 acceptance_checks 中逐项核对任务上下文中已固化的标准 ID），若报告较长请注意控制篇幅避免截断。参考示例:\n" +
				`{"result":{"summary":"复核总结","memory":"完成复核","workflow_action":"complete","acceptance_checks":[{"criterion_id":"C1","status":"passed","reason":"验证通过","evidence_issue_ids":["<stage_id>"]}],"report":"交付与复核详情"}}`
		}
	}
	return correction
}

func (c *JSONEnvelopeCodec) FormatBudgetLimitWarning() string {
	return "⚠️【步数预算耗尽 / HARD STEP LIMIT REACHED】本轮执行片段已达最大步数限制（已耗尽所有探索步数）。严禁继续发起工具调用！请立即根据已有排查结论和证据输出最终 {\"result\": {...}}。"
}

func (c *JSONEnvelopeCodec) FormatSoftDeadlineWarning(remainingSteps int) string {
	return fmt.Sprintf("\n⚠️【预算警示 / BUDGET DEADLINE WARNING】当前执行片段仅剩 %d 步！禁止发起新的发散探索工具调用。必须在下一步整理已有证据并返回最终 {\"result\": {...}}。若证据不足请明确给出 verdict=\"insufficient\" 并在 unknowns 中陈述。\n", remainingSteps)
}

// Regexes for HybridReActCodec (AgentRunner)
var (
	reactActionRegex      = regexp.MustCompile(`(?i)(?:^|\n)Action:\s*([A-Za-z0-9_\-]+)`)
	reactActionInputRegex = regexp.MustCompile(`(?is)Action\s*Input:\s*(.+?)(?:\n\s*(?:Observation:|Thought:|Final\s*Answer:|最终结论:|最终诊断:|最终报告:|排障结论:)|$)`)
	reactThoughtRegex     = regexp.MustCompile(`(?is)Thought:\s*(.+?)(?:\n\s*(?:Action:|Final\s*Answer:|最终结论:|最终诊断:|最终报告:|排障结论:)|$)`)
	reactFinalAnswerRegex = regexp.MustCompile(`(?is)(?:Final\s*Answer|最终结论|最终诊断|最终报告|排障结论):\s*(.+)`)
)

// HybridReActCodec implements ProtocolCodec for text/tag-based ReAct interactions.
type HybridReActCodec struct{}

func (c *HybridReActCodec) Decode(raw string) (*ParsedStep, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, errors.New("empty response")
	}

	step := &ParsedStep{
		Raw: trimmed,
	}

	if tm := reactThoughtRegex.FindStringSubmatch(trimmed); len(tm) > 1 {
		step.Thought = strings.TrimSpace(tm[1])
	}

	// Check for final answer first or if no action exists
	famIdx := reactFinalAnswerRegex.FindStringSubmatchIndex(trimmed)
	amIdx := reactActionRegex.FindStringSubmatchIndex(trimmed)

	if len(amIdx) > 0 && (len(famIdx) == 0 || amIdx[0] < famIdx[0]) {
		am := reactActionRegex.FindStringSubmatch(trimmed)
		actionName := strings.TrimSpace(am[1])
		actionInput := ""
		if aim := reactActionInputRegex.FindStringSubmatch(trimmed); len(aim) > 1 {
			actionInput = strings.TrimSpace(aim[1])
		} else {
			idx := strings.Index(trimmed, "Action Input:")
			if idx >= 0 {
				sub := strings.TrimSpace(trimmed[idx+len("Action Input:"):])
				if end := strings.Index(sub, "\n"); end >= 0 {
					actionInput = strings.TrimSpace(sub[:end])
				} else {
					actionInput = sub
				}
			}
		}
		if actionInput == "" {
			actionInput = "{}"
		}

		var args map[string]any
		if strings.HasPrefix(actionInput, "{") && strings.HasSuffix(actionInput, "}") {
			_ = json.Unmarshal([]byte(actionInput), &args)
		}

		step.ToolCalls = []ToolCall{{
			Name:     actionName,
			InputRaw: actionInput,
			Args:     args,
		}}
		step.IsFinal = false
		return step, nil
	}

	// Final answer or direct text
	step.IsFinal = true
	fam := reactFinalAnswerRegex.FindStringSubmatch(trimmed)
	if len(fam) > 1 {
		step.FinalText = strings.TrimSpace(fam[1])
	} else {
		step.FinalText = trimmed
	}
	step.ResultFinding = &model.DiagnosisFinding{
		Summary: step.FinalText,
		Report:  step.FinalText,
	}

	return step, nil
}

func (c *HybridReActCodec) FormatToolResult(outcomes []ToolOutcome, incremental bool, ledger []string) string {
	var sb strings.Builder
	for _, out := range outcomes {
		sb.WriteString(fmt.Sprintf("\nObservation: %s\n", out.OutputText))
	}
	return sb.String()
}

func (c *HybridReActCodec) FormatInvalidCorrection(err error, kind string) string {
	return "Please provide either Thought/Action/Action Input to call a tool, or Final Answer to provide the conclusion."
}

func (c *HybridReActCodec) FormatIncompleteCorrection(reason string, isPlanning bool) string {
	return fmt.Sprintf("Response was incomplete: %s. Please provide a complete response.", reason)
}

func (c *HybridReActCodec) FormatBudgetLimitWarning() string {
	return "[System Directive: 探查步数预算已耗尽。请综合上述全部步骤获取的客观 [Observation] 证据，直接给出最终结论与操作建议，必须以 Final Answer: 开头，切勿再次调用工具。]"
}

func (c *HybridReActCodec) FormatSoftDeadlineWarning(remainingSteps int) string {
	return fmt.Sprintf("\n[Warning: 探查步数仅剩 %d 步，请尽快基于已有观测证据给出 Final Answer。]\n", remainingSteps)
}

// IsFinalAnswer 检查文本是否包含 ReAct 最终答复标识
func IsFinalAnswer(output string) bool {
	lower := strings.ToLower(output)
	return strings.Contains(lower, "final answer:") ||
		strings.Contains(output, "最终结论:") ||
		strings.Contains(output, "最终诊断:") ||
		strings.Contains(output, "最终报告:") ||
		strings.Contains(output, "排障结论:")
}

// ExtractReActFinalReport 从模型输出中提取 Final Answer 后的纯净文本
func ExtractReActFinalReport(output string) string {
	if fam := reactFinalAnswerRegex.FindStringSubmatch(output); len(fam) > 1 && strings.TrimSpace(fam[1]) != "" {
		return strings.TrimSpace(fam[1])
	}
	for _, marker := range []string{"Final Answer:", "final answer:", "最终结论:", "最终诊断:", "最终报告:", "排障结论:"} {
		if idx := strings.Index(output, marker); idx >= 0 {
			sub := strings.TrimSpace(output[idx+len(marker):])
			if sub != "" {
				return sub
			}
		}
	}
	return strings.TrimSpace(output)
}

// ExtractReActAction 从文本中解析 ReAct 格式的 Action 与 Action Input
func ExtractReActAction(text string) (string, string) {
	if IsFinalAnswer(text) {
		return "", ""
	}
	mAction := reactActionRegex.FindStringSubmatch(text)
	if len(mAction) < 2 {
		return "", ""
	}
	actionName := strings.TrimSpace(mAction[1])
	return actionName, ExtractReActActionInput(text)
}

// ExtractReActActionInput 从文本中提取 Action Input 内容
func ExtractReActActionInput(text string) string {
	if mInput := reactActionInputRegex.FindStringSubmatch(text); len(mInput) > 1 {
		return strings.TrimSpace(mInput[1])
	}
	idx := strings.Index(text, "Action Input:")
	if idx >= 0 {
		sub := strings.TrimSpace(text[idx+len("Action Input:"):])
		if end := strings.Index(sub, "\n"); end >= 0 {
			return strings.TrimSpace(sub[:end])
		}
		return sub
	}
	return "{}"
}

// ExtractReActThought 从文本中提取 ReAct 思考过程 Thought
func ExtractReActThought(text string) string {
	if m := reactThoughtRegex.FindStringSubmatch(text); len(m) > 1 {
		return strings.TrimSpace(m[1])
	}
	return ""
}

// IsReActActionMatch 快速判断是否包含 Action 声明
func IsReActActionMatch(text string) bool {
	return reactActionRegex.MatchString(text)
}

// IsIncompleteToolJSON 检查工具调用的 JSON 入参是否存在物理截断或不完整
func IsIncompleteToolJSON(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return false
	}
	trimmed = strings.TrimPrefix(trimmed, "```json")
	trimmed = strings.TrimPrefix(trimmed, "```")
	trimmed = strings.TrimSuffix(trimmed, "```")
	trimmed = strings.TrimSpace(trimmed)
	if strings.HasPrefix(trimmed, "{") || strings.Contains(trimmed, "{") {
		if !strings.HasSuffix(trimmed, "}") {
			return true
		}
		var js json.RawMessage
		if err := json.Unmarshal([]byte(trimmed), &js); err != nil {
			return true
		}
	}
	return false
}
