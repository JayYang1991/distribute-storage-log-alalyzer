package diagnosis

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"dist-log-analyzer/internal/model"
)

// SREDispatchedTask represents a specialized component task formulated by the SRE Leader.
type SREDispatchedTask struct {
	Component string   `json:"component"`
	Reason    string   `json:"reason,omitempty"`
	Focus     string   `json:"focus,omitempty"`
	DependsOn []string `json:"depends_on,omitempty"`
}

// SRETriageResult represents the structured outcome of the SRE Leader calling the LLM.
type SRETriageResult struct {
	Analysis        string              `json:"analysis"`
	DispatchedTasks []SREDispatchedTask `json:"dispatched_tasks"`
	Mode            string              `json:"mode,omitempty"`
	SystemPrompt    string              `json:"system_prompt,omitempty"`
	UserPrompt      string              `json:"user_prompt,omitempty"`
	RawOutput       string              `json:"raw_output,omitempty"`
}

// BuildSRETriagePrompt constructs the system and user prompts for the SRE Leader Agent.
func BuildSRETriagePrompt(symptom string, cfg model.DiagnosisConfig) (system string, prompt string) {
	var sreAgent model.DiagnosisAgent
	for _, a := range cfg.Agents {
		if a.ID == cfg.SREAgentID {
			sreAgent = a
			break
		}
	}

	var sysBuilder strings.Builder
	sysBuilder.WriteString("你是负责分布式存储集群的顶级 SRE 专家兼诊断总指挥（Incident Commander）。\n")
	if sreAgent.Name != "" {
		sysBuilder.WriteString(fmt.Sprintf("【当前身份】%s\n", sreAgent.Name))
	}
	if sreAgent.Instructions != "" {
		sysBuilder.WriteString("【你的专长与指导原则】\n" + sreAgent.Instructions + "\n")
	}
	if sreAgent.Knowledge != "" {
		sysBuilder.WriteString("【领域知识】\n" + sreAgent.Knowledge + "\n")
	}
	sysBuilder.WriteString(`你的核心职责是：针对用户上报的故障现象，结合系统中已注册的各组件专职专家，调用大模型分析识别故障疑点，动态决定需要唤醒编排哪些组件专家进行排查，为每个专家制定清晰精准的排查重点（focus），并编织因果依赖关系（depends_on）。
请严格以 JSON 格式输出，不得包含多余的自然语言解释。`)
	system = sysBuilder.String()

	var pBuilder strings.Builder
	pBuilder.WriteString(fmt.Sprintf("【故障现象】：\n%s\n\n", strings.TrimSpace(symptom)))
	pBuilder.WriteString("【系统候选诊断专家与组件领域】：\n")

	for _, b := range cfg.Bindings {
		comp := b.Component
		agentName := b.AgentID
		instructions := ""
		for _, a := range cfg.Agents {
			if a.ID == b.AgentID {
				agentName = a.Name
				instructions = a.Instructions
				break
			}
		}
		pBuilder.WriteString(fmt.Sprintf("- 组件名称: %s | 专职智能体: %s", comp, agentName))
		if instructions != "" {
			pBuilder.WriteString(fmt.Sprintf(" | 专业领域与职责: %s", strings.TrimSpace(instructions)))
		}
		pBuilder.WriteString("\n")
	}

	pBuilder.WriteString(`
【分诊与动态编排要求】：
1. 深入分析故障现象，识别最可能存在异常的组件（例如存储底层IO、网络连通/丢包、操作系统资源、元数据或共识状态等）。仅选择与故障相关的组件专家，无关专家请勿唤醒以节约系统资源。
2. 为每个选中的组件制定具体的排查重点（focus），指导其重点排查哪些指标、日志关键字或异常行为。
3. 编排因果依赖拓扑（depends_on）：若某组件的排查必须建立在另一组件排查结论之上（例如网络超时排查依赖先排除物理磁盘卡死），请在 depends_on 填入依赖的前置组件名；若可同时排查则留空（空数组表示可并行启动）。
4. 必须输出严格合法的单个 JSON 对象，格式如下：
{
  "analysis": "SRE 智能体对故障现象的初步因果推测与整体排查思路总结...",
  "dispatched_tasks": [
    {
      "component": "组件名（必须与候选组件名称一致）",
      "reason": "唤醒此专家的具体原因",
      "focus": "该专职专家的排查靶向重点与明确目标",
      "depends_on": []
    }
  ]
}`)
	prompt = pBuilder.String()
	return system, prompt
}

type rawSRETriage struct {
	Analysis             string          `json:"analysis"`
	TriageSummary        string          `json:"triage_summary"`
	Summary              string          `json:"summary"`
	DispatchedTasks      []rawSRETask    `json:"dispatched_tasks"`
	Tasks                []rawSRETask    `json:"tasks"`
	DispatchedComponents json.RawMessage `json:"dispatched_components"`
}

type rawSRETask struct {
	Component    string   `json:"component"`
	Reason       string   `json:"reason"`
	Focus        string   `json:"focus"`
	Task         string   `json:"task"`
	DependsOn    []string `json:"depends_on"`
	Dependencies []string `json:"dependencies"`
}

// extractJSONBlock extracts valid JSON payload from text that may contain markdown or surrounding text.
func extractJSONBlock(raw string) []byte {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}
	if json.Valid([]byte(trimmed)) {
		return []byte(trimmed)
	}

	// Try extracting from markdown fence ```json ... ```
	for _, fence := range []string{"```json", "```JSON", "```"} {
		idx := strings.Index(trimmed, fence)
		if idx >= 0 {
			after := trimmed[idx+len(fence):]
			if endIdx := strings.Index(after, "```"); endIdx >= 0 {
				candidate := strings.TrimSpace(after[:endIdx])
				if json.Valid([]byte(candidate)) {
					return []byte(candidate)
				}
				if inner := extractBracedJSONGeneral(candidate); len(inner) > 0 {
					return inner
				}
			}
		}
	}

	return extractBracedJSONGeneral(trimmed)
}

func extractBracedJSONGeneral(text string) []byte {
	firstBrace := strings.Index(text, "{")
	lastBrace := strings.LastIndex(text, "}")
	if firstBrace >= 0 && lastBrace > firstBrace {
		candidate := strings.TrimSpace(text[firstBrace : lastBrace+1])
		if json.Valid([]byte(candidate)) {
			return []byte(candidate)
		}
	}
	return nil
}

// ParseSRETriageResult parses model output into a validated SRETriageResult.
func ParseSRETriageResult(raw string, cfg model.DiagnosisConfig) (*SRETriageResult, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, fmt.Errorf("empty model output")
	}

	extracted := extractJSONBlock(raw)
	if len(extracted) == 0 {
		return nil, fmt.Errorf("no json structure found in output")
	}

	var parsed rawSRETriage
	d := json.NewDecoder(bytes.NewReader(extracted))
	if err := d.Decode(&parsed); err != nil {
		return nil, fmt.Errorf("failed to decode json: %w", err)
	}

	analysis := parsed.Analysis
	if analysis == "" {
		analysis = parsed.TriageSummary
	}
	if analysis == "" {
		analysis = parsed.Summary
	}

	rawTasks := parsed.DispatchedTasks
	if len(rawTasks) == 0 {
		rawTasks = parsed.Tasks
	}

	// Also handle dispatched_components if tasks are empty
	if len(rawTasks) == 0 && len(parsed.DispatchedComponents) > 0 {
		// Can be []string or []rawSRETask
		var compStrings []string
		if err := json.Unmarshal(parsed.DispatchedComponents, &compStrings); err == nil {
			for _, cs := range compStrings {
				rawTasks = append(rawTasks, rawSRETask{Component: cs})
			}
		} else {
			var compTasks []rawSRETask
			if err := json.Unmarshal(parsed.DispatchedComponents, &compTasks); err == nil {
				rawTasks = compTasks
			}
		}
	}

	validComponents := make(map[string]string) // lower -> canonical
	for _, b := range cfg.Bindings {
		validComponents[strings.ToLower(b.Component)] = b.Component
	}

	var tasks []SREDispatchedTask
	seenComp := make(map[string]bool)

	for _, rt := range rawTasks {
		compName := strings.TrimSpace(rt.Component)
		if compName == "" {
			continue
		}
		canonical, exists := validComponents[strings.ToLower(compName)]
		if !exists {
			// If not strictly in bindings, but matches any substring or binding is empty
			if len(validComponents) == 0 {
				canonical = compName
			} else {
				for l, orig := range validComponents {
					if strings.Contains(strings.ToLower(compName), l) || strings.Contains(l, strings.ToLower(compName)) {
						canonical = orig
						exists = true
						break
					}
				}
				if !exists {
					continue
				}
			}
		}
		if seenComp[canonical] {
			continue
		}
		seenComp[canonical] = true

		focus := rt.Focus
		if focus == "" {
			focus = rt.Task
		}
		if focus == "" {
			focus = fmt.Sprintf("排查 %s 异常指标与关键错误日志", canonical)
		}

		reason := rt.Reason
		if reason == "" {
			reason = "SRE 智能体识别该组件可能存在故障风险"
		}

		deps := rt.DependsOn
		if len(deps) == 0 {
			deps = rt.Dependencies
		}

		tasks = append(tasks, SREDispatchedTask{
			Component: canonical,
			Reason:    reason,
			Focus:     focus,
			DependsOn: deps,
		})
	}

	if len(tasks) == 0 {
		return nil, fmt.Errorf("no valid configured components identified in model output")
	}

	// Canonicalize and prune dependencies
	taskCompSet := make(map[string]bool)
	for _, t := range tasks {
		taskCompSet[t.Component] = true
	}

	for i := range tasks {
		var validDeps []string
		for _, dep := range tasks[i].DependsOn {
			depCanonical, ok := validComponents[strings.ToLower(strings.TrimSpace(dep))]
			if !ok {
				depCanonical = dep
			}
			// Don't depend on self, and only depend on components in the task set
			if depCanonical != tasks[i].Component && taskCompSet[depCanonical] {
				validDeps = append(validDeps, depCanonical)
			}
		}
		tasks[i].DependsOn = validDeps
	}

	// Cycle breaking
	tasks = breakCycles(tasks)

	if analysis == "" {
		analysis = fmt.Sprintf("SRE 智能体已完成大模型故障分析，动态编排了 %d 个专职排查任务", len(tasks))
	}

	return &SRETriageResult{
		Analysis:        analysis,
		DispatchedTasks: tasks,
	}, nil
}

// breakCycles performs cycle detection and removes offending edges to ensure a strict DAG.
func breakCycles(tasks []SREDispatchedTask) []SREDispatchedTask {
	idxMap := make(map[string]int)
	for i, t := range tasks {
		idxMap[t.Component] = i
	}

	visited := make(map[string]int) // 0: unvisited, 1: visiting, 2: visited

	var dfs func(u string)
	dfs = func(u string) {
		visited[u] = 1
		uIdx := idxMap[u]
		var cleanDeps []string
		for _, v := range tasks[uIdx].DependsOn {
			if visited[v] == 1 {
				// Cycle detected! Break this dependency edge.
				continue
			}
			if visited[v] == 0 {
				dfs(v)
			}
			cleanDeps = append(cleanDeps, v)
		}
		tasks[uIdx].DependsOn = cleanDeps
		visited[u] = 2
	}

	for _, t := range tasks {
		if visited[t.Component] == 0 {
			dfs(t.Component)
		}
	}
	return tasks
}

// fallbackSRETriage provides deterministic fallback matching when model calls fail or offline.
func fallbackSRETriage(symptom string, cfg model.DiagnosisConfig) *SRETriageResult {
	if len(cfg.Bindings) == 0 {
		return &SRETriageResult{
			Analysis: "未配置组件绑定，启用通用兜底排查任务",
			DispatchedTasks: []SREDispatchedTask{
				{
					Component: "General",
					Reason:    "默认通用排查专家",
					Focus:     "全面分析日志与错误事件",
				},
			},
		}
	}

	symptomLower := strings.ToLower(symptom)
	var matched []string
	for _, b := range cfg.Bindings {
		comp := b.Component
		if strings.Contains(symptomLower, strings.ToLower(comp)) {
			matched = append(matched, comp)
		}
	}

	if len(matched) == 0 {
		// Include all components if unspecific
		for _, b := range cfg.Bindings {
			matched = append(matched, b.Component)
		}
	}

	var tasks []SREDispatchedTask
	for _, comp := range matched {
		tasks = append(tasks, SREDispatchedTask{
			Component: comp,
			Reason:    "基于故障关键字命中或全量兜底规则",
			Focus:     fmt.Sprintf("排查 %s 关键指标与异常日志", comp),
		})
	}

	return &SRETriageResult{
		Analysis:        fmt.Sprintf("基于故障特征的规则分诊与编排（SRE 兜底模式，调度 %d 个组件）", len(tasks)),
		DispatchedTasks: tasks,
	}
}

// TriageWithSREAgent invokes the SRE Leader Agent's bound LLM to perform dynamic triage and orchestration.
// If the model call fails, times out, or returns invalid results, it smoothly falls back to rule matching.
func TriageWithSREAgent(ctx context.Context, complete CompleteFunc, symptom string, cfg model.DiagnosisConfig) *SRETriageResult {
	symptom = strings.TrimSpace(symptom)
	sysPrompt, userPrompt := BuildSRETriagePrompt(symptom, cfg)
	if symptom == "" {
		res := fallbackSRETriage(symptom, cfg)
		res.SystemPrompt = sysPrompt
		res.UserPrompt = userPrompt
		res.Mode = "fallback_rules"
		return res
	}

	if complete != nil {
		resp, err := complete(ctx, sysPrompt, userPrompt)
		if err == nil && strings.TrimSpace(resp) != "" {
			if result, parseErr := ParseSRETriageResult(resp, cfg); parseErr == nil && len(result.DispatchedTasks) > 0 {
				result.SystemPrompt = sysPrompt
				result.UserPrompt = userPrompt
				result.RawOutput = resp
				result.Mode = "llm"
				return result
			}
		}
	}

	res := fallbackSRETriage(symptom, cfg)
	res.SystemPrompt = sysPrompt
	res.UserPrompt = userPrompt
	res.Mode = "fallback_rules"
	return res
}
