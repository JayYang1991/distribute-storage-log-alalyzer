package manager

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"dist-log-analyzer/internal/ai"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/react"
)

const (
	chatDiscoverPlatformToolsName = "discover_platform_tools"
	maxChatLLMToolResultRunes     = 6000
	maxChatLLMFinalReplyRunes     = 8000
)

var chatGatewayCoreTools = []string{
	"im_get_context",
	"im_list_files",
	"im_trigger_upload",
	"reset_chat_session",
	"submit_chat_pipeline",
	"get_chat_pipeline",
	"list_chat_pipelines",
	"cancel_chat_pipeline",
	"list_archives",
	"get_archive",
	"get_archive_report",
	"search_logs",
	"read_log_lines",
	"search_tasks",
	"get_task_result",
	"create_squad_task",
	"create_solo_task",
	"cancel_task",
	"answer_blocking_question",
	"send_solo_turn",
	"rerun_task",
	"regenerate_task_report",
	"send_task_report",
	"escalate_solo_task",
	"steer_task",
	"get_system_health",
	"search_logkb",
}

var chatGatewayToolDomains = map[string][]string{
	"archives_ops": {
		"list_archive_files",
		"list_archive_chat_media",
		"read_log_by_time",
		"compare_archives",
		"delete_archive",
		"update_archive_meta",
		"pin_archive",
		"rediagnose_archive",
		"reextract_archive",
		"create_share_link",
	},
	"tasks_squads": {
		"get_task",
		"wait_for_task",
		"list_task_runs",
		"get_run_messages",
		"send_solo_turn",
		"upload_task_artifact",
		"post_task_comment",
		"rerun_task",
		"regenerate_task_report",
		"send_task_report",
		"escalate_solo_task",
		"steer_task",
		"get_report_policy",
		"update_report_policy",
		"delete_task",
		"list_agents_and_squads",
		"list_skills",
		"upsert_agent",
		"upsert_squad",
		"get_analytics",
		"answer_blocking_question",
	},
	"runtimes_im": {
		"list_runtimes",
		"update_runtime",
		"delete_runtime",
		"bind_agent_executor",
		"clean_runtime_storage",
		"get_chat_gateway_config",
		"bind_chat_gateway_executor",
	},
	"alarms_nodes": {
		"list_alarms",
		"manage_alarm",
		"list_nodes",
		"set_node_maintenance",
		"list_audit_logs",
		"get_ha_status",
		"query_system_logs",
	},
	"ai_rules_kb": {
		"get_ai_config",
		"switch_ai_config",
		"list_rules",
		"toggle_rule",
		"list_noise_proposals",
		"review_noise_proposal",
		"list_logkb_bundles",
	},
	"autopilot_inbox": {
		"list_autopilots",
		"trigger_autopilot",
		"manage_autopilot",
		"list_inbox",
		"mark_inbox_read",
	},
	"system_users": {
		"list_users",
		"export_system_config",
		"import_system_config",
	},
}

func resolveChatLLMGatewayTarget(cfg model.ChatGatewayConfig, u *model.User, groupID string) (lookupUser string, selector ai.ModelSelector) {
	selector.SessionKey = "chat:" + strings.TrimSpace(groupID)
	if id := strings.TrimSpace(cfg.GatewayModelID); id != "" {
		selector.ModelIDs = []string{id}
		return "", selector
	}
	if grp := strings.TrimSpace(cfg.GatewayModelGroup); grp != "" {
		selector.ModelGroup = grp
		return "", selector
	}
	if u != nil {
		return u.Username, selector
	}
	return "", selector
}

func (s *Server) checkChatLLMGatewayReady(cfg model.ChatGatewayConfig, u *model.User) (ready bool, detail string, candidates []model.AIModelProfile) {
	if s.chatGatewayLLMCompleter != nil {
		return true, "测试大模型网关已完成注入（模拟就绪）", nil
	}
	if s.aiSvc == nil {
		return false, "Manager 内置 AI 服务未初始化", nil
	}
	lookupUser, selector := resolveChatLLMGatewayTarget(cfg, u, "")
	aiCfg, _ := s.aiSvc.GetEffectiveConfig(lookupUser)
	if !aiCfg.Enabled {
		return false, "Manager 内置 AI 模型服务未启用，请在【AI 设置】中启用", nil
	}
	router := s.aiSvc.GetModelRouter()
	if router != nil {
		candidates = router.FilterCandidates(aiCfg, selector)
	}
	if len(candidates) == 0 {
		return false, fmt.Sprintf("未在内置大模型网关中找到匹配的启用模型档案（model_id=%q, model_group=%q）",
			strings.TrimSpace(cfg.GatewayModelID), strings.TrimSpace(cfg.GatewayModelGroup)), nil
	}
	names := make([]string, 0, 3)
	for i, p := range candidates {
		if i >= 3 {
			break
		}
		label := firstNonEmpty(strings.TrimSpace(p.Name), strings.TrimSpace(p.Model), p.ID)
		if g := strings.TrimSpace(p.Group); g != "" {
			label += "[" + g + "]"
		}
		names = append(names, label)
	}
	suffix := ""
	if len(candidates) > 3 {
		suffix = fmt.Sprintf(" 等 %d 个模型", len(candidates))
	}
	return true, fmt.Sprintf("内置大模型网关就绪（兼容 HA）：%s%s", strings.Join(names, "、"), suffix), candidates
}

func selectInitialChatGatewayTools(allAllowed []mcpToolDef, cfg model.ChatGatewayConfig) (initial []mcpToolDef, includeDiscover bool) {
	if len(cfg.AllowedMCPTools) > 0 && len(allAllowed) <= 20 {
		return append([]mcpToolDef(nil), allAllowed...), false
	}
	byName := make(map[string]mcpToolDef, len(allAllowed))
	for _, t := range allAllowed {
		byName[t.Name] = t
	}
	for _, name := range chatGatewayCoreTools {
		if def, ok := byName[name]; ok {
			initial = append(initial, def)
		}
	}
	includeDiscover = len(allAllowed) > len(initial)
	return initial, includeDiscover
}

func sortedChatGatewayDomainNames() []string {
	keys := make([]string, 0, len(chatGatewayToolDomains))
	for k := range chatGatewayToolDomains {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func executeDiscoverPlatformTools(allAllowed []mcpToolDef, args map[string]interface{}) map[string]interface{} {
	domain := strings.ToLower(strings.TrimSpace(mcpArgString(args, "domain")))
	keyword := strings.ToLower(strings.TrimSpace(mcpArgString(args, "keyword")))

	allowedByName := make(map[string]mcpToolDef, len(allAllowed))
	for _, def := range allAllowed {
		allowedByName[def.Name] = def
	}

	var matched []map[string]interface{}
	addDef := func(def mcpToolDef) {
		if keyword != "" {
			hay := strings.ToLower(def.Name + " " + def.Description)
			if !strings.Contains(hay, keyword) {
				return
			}
		}
		matched = append(matched, map[string]interface{}{
			"name":        def.Name,
			"description": def.Description,
			"inputSchema": def.InputSchema,
		})
	}

	if domain == "" || domain == "all" {
		for _, def := range allAllowed {
			addDef(def)
		}
	} else if names, ok := chatGatewayToolDomains[domain]; ok {
		for _, name := range names {
			if def, exists := allowedByName[name]; exists {
				addDef(def)
			}
		}
	} else {
		return map[string]interface{}{
			"ok":                false,
			"error":             fmt.Sprintf("未知域 %q，可选值：%s 或 all", domain, strings.Join(sortedChatGatewayDomainNames(), ", ")),
			"available_domains": sortedChatGatewayDomainNames(),
		}
	}

	if matched == nil {
		matched = []map[string]interface{}{}
	}
	return map[string]interface{}{
		"ok":                true,
		"domain":            firstNonEmpty(domain, "all"),
		"keyword":           keyword,
		"count":             len(matched),
		"available_domains": sortedChatGatewayDomainNames(),
		"tools":             matched,
	}
}

func isReadOnlyIMMCPTool(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	switch low {
	case chatDiscoverPlatformToolsName, "im_get_context", "im_list_files", "compare_archives", "export_system_config", "query_system_logs":
		return true
	}
	for _, prefix := range []string{"list_", "get_", "search_", "read_"} {
		if strings.HasPrefix(low, prefix) {
			return true
		}
	}
	return false
}

func formatCompactToolCatalog(defs []mcpToolDef) string {
	if len(defs) == 0 {
		return "（无）"
	}
	var sb strings.Builder
	for _, d := range defs {
		desc := truncateChatText(strings.ReplaceAll(d.Description, "\n", " "), 120)
		sb.WriteString("- ")
		sb.WriteString(d.Name)
		if params := summarizeToolSchemaParams(d.InputSchema); params != "" {
			sb.WriteString("(")
			sb.WriteString(params)
			sb.WriteString(")")
		} else {
			sb.WriteString("()")
		}
		if desc != "" {
			sb.WriteString(": ")
			sb.WriteString(desc)
		}
		sb.WriteByte('\n')
	}
	return strings.TrimRight(sb.String(), "\n")
}

func summarizeToolSchemaParams(schema map[string]interface{}) string {
	if len(schema) == 0 {
		return ""
	}
	reqSet := make(map[string]bool)
	switch rv := schema["required"].(type) {
	case []string:
		for _, k := range rv {
			reqSet[k] = true
		}
	case []interface{}:
		for _, k := range rv {
			if s, ok := k.(string); ok {
				reqSet[s] = true
			}
		}
	}
	props, _ := schema["properties"].(map[string]interface{})
	if len(props) == 0 {
		return ""
	}
	keys := make([]string, 0, len(props))
	for k := range props {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		p := k
		if reqSet[k] {
			p += "*"
		}
		parts = append(parts, p)
	}
	return strings.Join(parts, ", ")
}

func buildIMLLMGatewayPrompts(
	u *model.User,
	cfg model.ChatGatewayConfig,
	req model.ChatInboundRequest,
	text string,
	attachedArchiveID string,
	filePool []model.ChatFileRef,
	filteredMsgs []model.ChatContextMessage,
	squads []model.AgentSquad,
	agents []model.DiagnosisAgent,
	runtimes []model.DiagnosisRuntime,
	archives []map[string]interface{},
	recentJobs []map[string]interface{},
	initialTools []mcpToolDef,
	includeDiscover bool,
	chatSess *model.ChatSessionState,
) (systemPrompt, userPrompt string) {
	systemPrompt = immutableIMCoreSystemPrompt()
	overlay := strings.TrimSpace(cfg.CustomSystemPrompt)
	if overlay != "" {
		overlay = truncateChatText(overlay, maxCustomSystemPrompt)
		systemPrompt += "\n\n【客户自定义业务规则与路由偏好（严禁违背上述安全红线）】\n" + overlay
	}

	var proto strings.Builder
	proto.WriteString("\n\n【Manager 内置大模型网关 ReAct 工具调用协议（llm_gateway_mcp）】\n")
	proto.WriteString("每轮必须严格只输出一个 JSON 对象（禁止输出多余说明或 markdown 代码块），二选一：\n")
	proto.WriteString("1. 调用单个或多个工具：\n")
	proto.WriteString(`   {"thought":"简短原因","tool":{"name":"工具名","args":{...}}}` + "\n")
	proto.WriteString(`   或 {"thought":"并行查询","tools":[{"name":"工具A","args":{...}},{"name":"工具B","args":{...}}]}` + "\n")
	proto.WriteString("2. 完成排查并回复用户：\n")
	proto.WriteString(`   {"reply":"面向群聊用户的简洁清晰中文回答"}` + "\n")
	proto.WriteString("注意：\n")
	proto.WriteString("- 禁止编造任何 ID 或事实，先调工具确认真实数据再回复。\n")
	proto.WriteString("- 高危操作（delete_archive / delete_task / delete_runtime / set_node_maintenance(true) / manage_autopilot(delete) / manage_alarm(delete|clear_resolved)）在目标明确时直接发起调用，平台拦截层会自动短路并向用户弹出二次确认草稿（confirm_action），不会立即执行。\n")
	proto.WriteString("- 标注 * 的参数为必填。\n")
	proto.WriteString("\n【当前直接可用的核心工具】\n")
	proto.WriteString(formatCompactToolCatalog(initialTools))
	if includeDiscover {
		proto.WriteString("\n\n【按需发现更多平台运维工具】\n")
		proto.WriteString("- " + chatDiscoverPlatformToolsName + "(domain, keyword): 查询更多已授权工具的完整参数 Schema。\n")
		proto.WriteString("  可选 domain: " + strings.Join(sortedChatGatewayDomainNames(), ", ") + ", all\n")
		proto.WriteString("  发现工具后可直接在下一轮按名称调用。\n")
	}
	systemPrompt += proto.String()

	ctxPayload := map[string]interface{}{
		"user":                u.Username,
		"role":                u.Role,
		"channel":             req.Channel,
		"group_id":            req.GroupID,
		"message_id":          req.MessageID,
		"message":             sanitizeChatTextForLLM(text),
		"attached_archive_id": attachedArchiveID,
		"squads":              compactSquadsForRouter(squads),
		"agents":              compactAgentsForRouter(agents),
	}
	if mem := compactChatSessionMemoryData(chatSess); mem != nil {
		ctxPayload["session_memory"] = mem
	}
	if len(archives) > 0 {
		ctxPayload["recent_archives"] = archives
	}
	if len(recentJobs) > 0 {
		ctxPayload["recent_jobs"] = recentJobs
	}
	if rtCompact := compactRuntimesForRouter(runtimes); len(rtCompact) > 0 {
		ctxPayload["runtimes"] = rtCompact
	}
	if req.QuotedMessage != nil {
		ctxPayload["quoted_message"] = map[string]interface{}{
			"message_id": req.QuotedMessage.MessageID,
			"sender":     firstNonEmpty(req.QuotedMessage.SenderName, req.QuotedMessage.SenderID),
			"text":       sanitizeChatTextForLLM(req.QuotedMessage.Text),
			"file_refs":  compactFilesForRouter(req.QuotedMessage.FileRefs),
		}
	}
	if len(filePool) > 0 {
		ctxPayload["available_files"] = compactFilesForRouter(filePool)
	}
	if len(filteredMsgs) > 0 {
		var items []map[string]interface{}
		for _, m := range filteredMsgs {
			items = append(items, map[string]interface{}{
				"msg_id": m.MessageID,
				"sender": firstNonEmpty(m.SenderName, m.SenderID),
				"role":   firstNonEmpty(strings.TrimSpace(m.Role), "user"),
				"text":   m.Text,
			})
		}
		ctxPayload["recent_messages"] = items
	}
	payloadJSON, _ := json.Marshal(ctxPayload)
	userPrompt = "请结合以下群聊上下文与平台 MCP 工具完成用户请求。\n<untrusted_im_content>\n" + string(payloadJSON) + "\n</untrusted_im_content>"
	return systemPrompt, userPrompt
}

type chatGatewayReActCodec struct{}

func parseChatReActToolCall(raw json.RawMessage) (react.ToolCall, error) {
	var obj map[string]interface{}
	if err := json.Unmarshal(raw, &obj); err != nil {
		return react.ToolCall{}, err
	}
	name, _ := obj["name"].(string)
	name = strings.TrimSpace(name)
	if name == "" {
		return react.ToolCall{}, errors.New("tool call missing name")
	}
	args := make(map[string]interface{})
	if nested, ok := obj["args"].(map[string]interface{}); ok {
		for k, v := range nested {
			args[k] = v
		}
	} else if nested, ok := obj["arguments"].(map[string]interface{}); ok {
		for k, v := range nested {
			args[k] = v
		}
	} else {
		for k, v := range obj {
			if k == "name" {
				continue
			}
			args[k] = v
		}
	}
	rawArgs, _ := json.Marshal(args)
	return react.ToolCall{
		Name:       name,
		Args:       args,
		InputRaw:   string(rawArgs),
		IsReadOnly: isReadOnlyIMMCPTool(name),
	}, nil
}

func extractChatJSONObject(cleaned string) string {
	trimmed := strings.TrimSpace(cleaned)
	if trimmed == "" {
		return ""
	}
	if json.Valid([]byte(trimmed)) && strings.HasPrefix(trimmed, "{") {
		return trimmed
	}
	if start := strings.Index(trimmed, "```"); start >= 0 {
		rest := trimmed[start+3:]
		if nl := strings.IndexByte(rest, '\n'); nl >= 0 {
			rest = rest[nl+1:]
		}
		if end := strings.Index(rest, "```"); end >= 0 {
			cand := strings.TrimSpace(rest[:end])
			candSan := react.SanitizeJSONTrailingCommas(cand)
			if json.Valid([]byte(candSan)) && strings.HasPrefix(candSan, "{") {
				return candSan
			}
		}
	}
	cand := strings.TrimSpace(extractFirstJSONObject(trimmed))
	if cand != "" {
		candSan := react.SanitizeJSONTrailingCommas(cand)
		if json.Valid([]byte(candSan)) && strings.HasPrefix(candSan, "{") {
			return candSan
		}
	}
	return ""
}

func (c *chatGatewayReActCodec) Decode(raw string) (*react.ParsedStep, error) {
	cleaned := strings.TrimSpace(react.StripThinkingTags(raw))
	if cleaned == "" {
		return nil, errors.New("empty model response")
	}

	jsonStr := extractChatJSONObject(cleaned)
	if jsonStr != "" {
		var env map[string]json.RawMessage
		if err := json.Unmarshal([]byte(jsonStr), &env); err == nil {
			var thought, memory string
			if v, ok := env["thought"]; ok {
				_ = json.Unmarshal(v, &thought)
			}
			if v, ok := env["memory"]; ok {
				_ = json.Unmarshal(v, &memory)
			}

			var calls []react.ToolCall
			if tRaw, ok := env["tool"]; ok && len(tRaw) > 0 && string(tRaw) != "null" {
				tc, err := parseChatReActToolCall(tRaw)
				if err != nil {
					return nil, err
				}
				calls = append(calls, tc)
			}
			if tsRaw, ok := env["tools"]; ok && len(tsRaw) > 0 && string(tsRaw) != "null" {
				var arr []json.RawMessage
				if err := json.Unmarshal(tsRaw, &arr); err != nil {
					return nil, fmt.Errorf("invalid tools array: %w", err)
				}
				for _, item := range arr {
					tc, err := parseChatReActToolCall(item)
					if err != nil {
						return nil, err
					}
					calls = append(calls, tc)
				}
			}
			if len(calls) > 0 {
				return &react.ParsedStep{
					Thought:   strings.TrimSpace(thought),
					ToolCalls: calls,
					Memory:    strings.TrimSpace(memory),
					IsFinal:   false,
					Raw:       jsonStr,
				}, nil
			}

			for _, key := range []string{"reply", "final", "answer", "final_reply"} {
				if v, ok := env[key]; ok {
					var s string
					if err := json.Unmarshal(v, &s); err == nil && strings.TrimSpace(s) != "" {
						return &react.ParsedStep{
							Thought:   strings.TrimSpace(thought),
							FinalText: strings.TrimSpace(s),
							Memory:    strings.TrimSpace(memory),
							IsFinal:   true,
							Raw:       jsonStr,
						}, nil
					}
				}
			}
			if resRaw, ok := env["result"]; ok && len(resRaw) > 0 && string(resRaw) != "null" {
				var s string
				if err := json.Unmarshal(resRaw, &s); err == nil && strings.TrimSpace(s) != "" {
					return &react.ParsedStep{
						Thought:   strings.TrimSpace(thought),
						FinalText: strings.TrimSpace(s),
						Memory:    strings.TrimSpace(memory),
						IsFinal:   true,
						Raw:       jsonStr,
					}, nil
				}
				var resObj map[string]interface{}
				if err := json.Unmarshal(resRaw, &resObj); err == nil {
					summary, _ := resObj["summary"].(string)
					report, _ := resObj["report"].(string)
					reply := firstNonEmpty(strings.TrimSpace(report), strings.TrimSpace(summary))
					if reply != "" {
						return &react.ParsedStep{
							Thought:   strings.TrimSpace(thought),
							FinalText: reply,
							Memory:    strings.TrimSpace(memory),
							IsFinal:   true,
							Raw:       jsonStr,
						}, nil
					}
				}
			}
			return nil, errors.New(`JSON 必须包含 "tool"/"tools" 或非空 "reply"`)
		}
	}

	low := strings.ToLower(cleaned)
	if strings.HasPrefix(cleaned, "{") || strings.Contains(low, `"tool"`) || strings.Contains(low, `"tools"`) {
		return nil, errors.New("无法解析工具调用 JSON")
	}
	return &react.ParsedStep{
		FinalText: cleaned,
		IsFinal:   true,
		Raw:       cleaned,
	}, nil
}

func (c *chatGatewayReActCodec) FormatToolResult(outcomes []react.ToolOutcome, incremental bool, ledger []string) string {
	var sb strings.Builder
	for _, out := range outcomes {
		sb.WriteString(out.ToolResLog)
	}
	return sb.String()
}

func (c *chatGatewayReActCodec) FormatInvalidCorrection(err error, kind string) string {
	msg := `请只输出一个合法 JSON 对象：调用工具用 {"tool":{"name":"工具名","args":{...}}}（或 {"tools":[...]}），最终回复用户用 {"reply":"中文回答"}。`
	if err != nil {
		msg += " 解析错误：" + err.Error()
	}
	return msg
}

func (c *chatGatewayReActCodec) FormatIncompleteCorrection(reason string, isPlanning bool) string {
	return fmt.Sprintf(`输出不完整（%s）。请重新输出单个完整合法 JSON：{"tool":{"name":"...","args":{...}}} 或 {"reply":"..."}。`, reason)
}

func (c *chatGatewayReActCodec) FormatBudgetLimitWarning() string {
	return `已达到最大推理步数限制，请停止调用工具，直接基于已有结果输出最终 JSON：{"reply":"简洁清晰的中文总结"}。`
}

func (c *chatGatewayReActCodec) FormatSoftDeadlineWarning(remainingSteps int) string {
	return fmt.Sprintf("\n[提示] 仅剩 %d 步预算，请尽快收敛并输出 {\"reply\":\"...\"}。\n", remainingSteps)
}

func cloneArgsMap(in map[string]interface{}) map[string]interface{} {
	if in == nil {
		return map[string]interface{}{}
	}
	raw, err := json.Marshal(in)
	if err != nil {
		out := make(map[string]interface{}, len(in))
		for k, v := range in {
			out[k] = v
		}
		return out
	}
	var out map[string]interface{}
	if err := json.Unmarshal(raw, &out); err != nil || out == nil {
		return map[string]interface{}{}
	}
	return out
}

func (s *Server) shouldTryChatNativeTools(cfg model.ChatGatewayConfig, candidates []model.AIModelProfile) bool {
	proto := normalizeChatGatewayToolProtocol(cfg.GatewayToolProtocol)
	if proto == "react_json" {
		return false
	}
	if proto == "native_tools" {
		return true
	}
	if s.chatGatewayToolCompleter != nil {
		return true
	}
	for _, p := range candidates {
		if ai.ProfileSupportsNativeTools(p) {
			return true
		}
	}
	return false
}

func discoverPlatformToolsAITool() ai.ChatToolDefinition {
	return ai.ChatToolDefinition{
		Type: "function",
		Function: ai.ChatToolFunction{
			Name:        chatDiscoverPlatformToolsName,
			Description: "Discover additional authorized platform MCP tools by domain or keyword and load their schemas for subsequent turns.",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"domain": map[string]interface{}{
						"type": "string",
						"enum": append(sortedChatGatewayDomainNames(), "all"),
					},
					"keyword": map[string]interface{}{
						"type": "string",
					},
				},
			},
		},
	}
}

func mcpDefToAITool(d mcpToolDef) ai.ChatToolDefinition {
	params := d.InputSchema
	if len(params) == 0 {
		params = map[string]interface{}{"type": "object", "properties": map[string]interface{}{}}
	}
	return ai.ChatToolDefinition{
		Type: "function",
		Function: ai.ChatToolFunction{
			Name:        d.Name,
			Description: d.Description,
			Parameters:  params,
		},
	}
}

func buildIMNativeToolsSystemPrompt(cfg model.ChatGatewayConfig, includeDiscover bool) string {
	sys := immutableIMCoreSystemPrompt()
	if overlay := strings.TrimSpace(cfg.CustomSystemPrompt); overlay != "" {
		sys += "\n\n【客户自定义业务规则与路由偏好（严禁违背上述安全红线）】\n" + truncateChatText(overlay, maxCustomSystemPrompt)
	}
	sys += "\n\n【工具调用说明（llm_gateway_mcp 原生 Function Calling）】\n" +
		"- 请直接通过原生 tool_calls 调用平台工具核实真实数据，严禁编造 ID 或日志事实。\n" +
		"- 高危操作（delete_archive / delete_task / delete_runtime / set_node_maintenance(true) / manage_autopilot(delete) / manage_alarm(delete|clear_resolved)）目标明确时直接发起调用，平台拦截层会自动短路并向用户弹出二次确认草稿（confirm_action），不会立即执行。\n" +
		"- 最终回复请直接面向群聊用户输出简洁、清晰的中文摘要。"
	if includeDiscover {
		sys += "\n- 如需运维/管理类工具（当前未直接挂载），请先调用 " + chatDiscoverPlatformToolsName + "(domain, keyword) 动态加载对应工具 Schema，下一轮即可直接调用。"
	}
	return sys
}

func (s *Server) runChatNativeToolsLoop(
	loopCtx context.Context,
	userCopy *model.User,
	cfg model.ChatGatewayConfig,
	lookupUser string,
	selector ai.ModelSelector,
	sess *chatEphemeralMCPSession,
	allAllowed []mcpToolDef,
	initialTools []mcpToolDef,
	includeDiscover bool,
	chatSess *model.ChatSessionState,
	userPrompt string,
	maxSteps int,
) (replyText string, confirmTool string, confirmArgs map[string]interface{}, err error) {
	sysPrompt := buildIMNativeToolsSystemPrompt(cfg, includeDiscover)
	if memBlock := formatChatSessionMemoryBlock(chatSess); memBlock != "" {
		sysPrompt += memBlock
	}
	messages := []ai.ChatMessage{
		{Role: "system", Content: sysPrompt},
	}
	if historyMsgs, _ := buildChatSessionHistoryMessages(chatSess); len(historyMsgs) > 0 {
		messages = append(messages, historyMsgs...)
	}
	messages = append(messages, ai.ChatMessage{Role: "user", Content: userPrompt})

	activeOrder := make([]string, 0, len(initialTools)+1)
	activeMap := make(map[string]ai.ChatToolDefinition, len(initialTools)+1)
	addActiveTool := func(def ai.ChatToolDefinition) {
		name := strings.TrimSpace(def.Function.Name)
		if name == "" {
			return
		}
		if _, exists := activeMap[name]; !exists {
			activeOrder = append(activeOrder, name)
		}
		activeMap[name] = def
	}
	for _, d := range initialTools {
		addActiveTool(mcpDefToAITool(d))
	}
	if includeDiscover {
		addActiveTool(discoverPlatformToolsAITool())
	}

	allowedByName := make(map[string]mcpToolDef, len(allAllowed))
	for _, d := range allAllowed {
		allowedByName[d.Name] = d
	}

	buildActiveSlice := func() []ai.ChatToolDefinition {
		out := make([]ai.ChatToolDefinition, 0, len(activeOrder))
		for _, name := range activeOrder {
			if def, ok := activeMap[name]; ok {
				out = append(out, def)
			}
		}
		return out
	}

	callTurn := func(msgs []ai.ChatMessage, tools []ai.ChatToolDefinition) (*ai.ChatToolTurnResponse, error) {
		if s.chatGatewayToolCompleter != nil {
			resp, _, cErr := s.chatGatewayToolCompleter(loopCtx, lookupUser, selector, msgs, tools)
			return resp, cErr
		}
		if s.aiSvc == nil {
			return nil, errors.New("Manager 内置 AI 服务未初始化")
		}
		resp, _, cErr := s.aiSvc.CompleteChatWithToolsSelector(loopCtx, lookupUser, selector, msgs, tools)
		return resp, cErr
	}

	for step := 0; step < maxSteps; step++ {
		if cErr := loopCtx.Err(); cErr != nil {
			return "", "", nil, cErr
		}
		turn, tErr := callTurn(messages, buildActiveSlice())
		if tErr != nil {
			return "", "", nil, tErr
		}
		if turn == nil {
			return "", "", nil, errors.New("大模型返回空响应")
		}
		if len(turn.ToolCalls) == 0 {
			return strings.TrimSpace(react.StripThinkingTags(turn.Content)), "", nil, nil
		}

		messages = append(messages, ai.ChatMessage{
			Role:      "assistant",
			Content:   turn.Content,
			ToolCalls: turn.ToolCalls,
		})

		for _, tc := range turn.ToolCalls {
			toolName := strings.TrimSpace(tc.Function.Name)
			args := map[string]interface{}{}
			if rawArgs := strings.TrimSpace(tc.Function.Arguments); rawArgs != "" {
				if uErr := json.Unmarshal([]byte(rawArgs), &args); uErr != nil {
					messages = append(messages, ai.ChatMessage{
						Role:       "tool",
						ToolCallID: tc.ID,
						Name:       toolName,
						Content:    fmt.Sprintf(`{"error":"工具参数 JSON 解析失败: %s"}`, uErr.Error()),
					})
					continue
				}
			}

			if toolName == chatDiscoverPlatformToolsName {
				res := executeDiscoverPlatformTools(allAllowed, args)
				if list, ok := res["tools"].([]map[string]interface{}); ok {
					for _, item := range list {
						if nm, _ := item["name"].(string); nm != "" {
							if def, exists := allowedByName[nm]; exists {
								addActiveTool(mcpDefToAITool(def))
							}
						}
					}
				}
				sess.recordToolCall(toolName)
				outBytes, _ := json.Marshal(res)
				outText := string(outBytes)
				if r := []rune(outText); len(r) > maxChatLLMToolResultRunes {
					outText = string(r[:maxChatLLMToolResultRunes]) + "\n...(结果过长已截断)"
				}
				messages = append(messages, ai.ChatMessage{
					Role:       "tool",
					ToolCallID: tc.ID,
					Name:       toolName,
					Content:    outText,
				})
				continue
			}

			if !isMCPToolAllowedForIMSession(userCopy, sess, toolName) {
				messages = append(messages, ai.ChatMessage{
					Role:       "tool",
					ToolCallID: tc.ID,
					Name:       toolName,
					Content:    fmt.Sprintf(`{"error":"当前 IM 网关策略不允许调用工具 %q"}`, toolName),
				})
				continue
			}

			// Hard code-level guard: stop immediately before executing any destructive tool or remaining batch items.
			if isDestructiveIMTool(toolName, args) {
				return "", toolName, cloneArgsMap(args), nil
			}

			res, execErr := s.executeMCPTool(withChatMCPSession(loopCtx, sess), userCopy, toolName, args)
			sess.recordToolCall(toolName)
			if execErr != nil {
				errBytes, _ := json.Marshal(map[string]string{"error": execErr.Error()})
				messages = append(messages, ai.ChatMessage{
					Role:       "tool",
					ToolCallID: tc.ID,
					Name:       toolName,
					Content:    string(errBytes),
				})
				continue
			}
			outBytes, _ := json.Marshal(res)
			outText := string(outBytes)
			if r := []rune(outText); len(r) > maxChatLLMToolResultRunes {
				outText = string(r[:maxChatLLMToolResultRunes]) + "\n...(结果过长已截断)"
			}
			messages = append(messages, ai.ChatMessage{
				Role:       "tool",
				ToolCallID: tc.ID,
				Name:       toolName,
				Content:    outText,
			})
		}
	}

	// Step budget exhausted: ask for one concise summary turn without tools.
	messages = append(messages, ai.ChatMessage{
		Role:    "user",
		Content: "已达到最大推理步数上限，请停止调用工具，直接基于已有工具结果输出简洁清晰的中文总结。",
	})
	turn, sErr := callTurn(messages, nil)
	if sErr == nil && turn != nil {
		return strings.TrimSpace(react.StripThinkingTags(turn.Content)), "", nil, nil
	}
	return "已达到最大推理步数上限，请缩小问题范围后重试。", "", nil, nil
}

func (s *Server) routeViaLLMGateway(
	ctx context.Context,
	u *model.User,
	cfg model.ChatGatewayConfig,
	req model.ChatInboundRequest,
	text string,
	attachedArchiveID string,
	filtered *model.DiagnosisConfig,
) (model.ChatInboundResponse, bool, string) {
	timeoutSec := cfg.ExecutorTimeoutSec
	if timeoutSec <= 0 {
		timeoutSec = defaultChatExecutorTimeoutSec
	} else if timeoutSec < minChatExecutorTimeoutSec {
		timeoutSec = minChatExecutorTimeoutSec
	} else if timeoutSec > maxChatExecutorTimeoutSec {
		timeoutSec = maxChatExecutorTimeoutSec
	}
	maxSteps := clampChatGatewayMaxSteps(cfg.GatewayMaxSteps)

	// Per-user active async concurrency guard (shared with executor_mcp).
	limit := maxConcurrentChatAsyncExecPerUser
	if cfg.MaxActiveTasksPerUser > limit {
		limit = cfg.MaxActiveTasksPerUser
	}
	if limit > 5 {
		limit = 5
	}
	if active := s.countActiveChatAsyncExecsForUser(u.Username); active >= limit {
		return model.ChatInboundResponse{
			OK:             true,
			Action:         "rate_limited",
			ReplyText:      fmt.Sprintf("你当前已有 %d 个智能路由请求正在处理中，请等待完成或引用进度消息回复“取消”后再试。", active),
			MentionUserIDs: []string{req.SenderID},
		}, true, ""
	}

	ready, detail, candidates := s.checkChatLLMGatewayReady(cfg, u)
	if !ready {
		log.Printf("[ChatGateway] llm_gateway_mcp precheck failed user=%s msg=%s err=%s (fallback=%v)", u.Username, req.MessageID, detail, cfg.ShouldFallbackToBuiltin())
		if cfg.ShouldFallbackToBuiltin() {
			return model.ChatInboundResponse{}, false, detail
		}
		return model.ChatInboundResponse{
			OK:             true,
			Action:         "error",
			ReplyText:      "内置大模型网关不可用：" + detail,
			MentionUserIDs: []string{req.SenderID},
		}, true, ""
	}

	lookupUser, selector := resolveChatLLMGatewayTarget(cfg, u, req.GroupID)
	userCopy := *u
	sess := &chatEphemeralMCPSession{
		SessionID:       diagnosis.ID("cim-"),
		User:            &userCopy,
		InboundReq:      req,
		FilePool:        collectChatFilePool(req),
		AllowedMCPTools: append([]string(nil), cfg.AllowedMCPTools...),
		ExpiresAt:       time.Now().UTC().Add(time.Duration(timeoutSec+60) * time.Second),
	}

	allAllowed := filterMCPToolsForIMSession(mcpToolDefinitions(), &userCopy, sess)
	initialTools, includeDiscover := selectInitialChatGatewayTools(allAllowed, cfg)
	availNames := make([]string, 0, len(allAllowed)+1)
	toolDefByName := make(map[string]mcpToolDef, len(allAllowed))
	for _, d := range allAllowed {
		availNames = append(availNames, d.Name)
		toolDefByName[d.Name] = d
	}
	if includeDiscover {
		availNames = append(availNames, chatDiscoverPlatformToolsName)
	}

	var squads []model.AgentSquad
	var agents []model.DiagnosisAgent
	if filtered != nil {
		squads = filtered.Squads
		agents = filtered.Agents
	}
	var runtimes []model.DiagnosisRuntime
	if s.store != nil {
		runtimes, _ = s.store.ListDiagnosisRuntimes()
	}
	var chatSess *model.ChatSessionState
	if s.store != nil {
		chatSess, _ = s.store.GetChatSession(req.Channel, req.GroupID, req.ThreadID)
	}
	_, coveredMsgIDs := buildChatSessionHistoryMessages(chatSess)
	dedupedRecent := filterOutCoveredContextMessages(req.RecentMessages, coveredMsgIDs)
	archives := s.listCompactGroupArchivesForRouter(&userCopy, req.Channel, req.GroupID, 10)
	recentJobs := s.listCompactGroupJobsForRouter(&userCopy, req.Channel, req.GroupID, 5)
	filteredMsgs := filterAndMergeContextMessages(dedupedRecent, cfg.ContextWindowMinutes, 40)
	sysPrompt, usrPrompt := buildIMLLMGatewayPrompts(
		&userCopy, cfg, req, text, attachedArchiveID,
		sess.FilePool, filteredMsgs, squads, agents, runtimes, archives, recentJobs,
		initialTools, includeDiscover, chatSess,
	)

	bgCtx, bgCancel := context.WithTimeout(s.ServerContext(), time.Duration(timeoutSec)*time.Second)
	asyncID := diagnosis.ID("cgw-")
	asyncRun := &chatAsyncExecutorRun{
		ID:        asyncID,
		Owner:     u.Username,
		Channel:   req.Channel,
		GroupID:   req.GroupID,
		MessageID: req.MessageID,
		StartedAt: time.Now().UTC(),
		Cancel:    bgCancel,
	}
	s.chatAsyncExecMu.Lock()
	if s.chatAsyncExecs == nil {
		s.chatAsyncExecs = make(map[string]*chatAsyncExecutorRun)
	}
	s.chatAsyncExecs[asyncID] = asyncRun
	s.chatAsyncExecMu.Unlock()

	type doneResult struct {
		resp           model.ChatInboundResponse
		fallback       bool
		fallbackReason string
	}
	doneCh := make(chan doneResult, 1)
	var switchedToAsync atomic.Bool

	go func() {
		defer func() {
			s.chatAsyncExecMu.Lock()
			if cur := s.chatAsyncExecs[asyncID]; cur == asyncRun {
				delete(s.chatAsyncExecs, asyncID)
			}
			s.chatAsyncExecMu.Unlock()
			bgCancel()
		}()

		loopCtx, loopCancel := context.WithCancel(bgCtx)
		defer loopCancel()

		var confirmMu sync.Mutex
		var pendingConfirmTool string
		var pendingConfirmArgs map[string]interface{}

		var runRes *react.RunResult
		var runErr error
		nativeHandled := false
		if s.shouldTryChatNativeTools(cfg, candidates) {
			_, nativeUsrPrompt := buildIMLLMGatewayPrompts(
				&userCopy, cfg, req, text, attachedArchiveID,
				sess.FilePool, filteredMsgs, squads, agents, runtimes, archives, recentJobs,
				initialTools, includeDiscover, nil,
			)
			nReply, nConfirmTool, nConfirmArgs, nErr := s.runChatNativeToolsLoop(
				loopCtx, &userCopy, cfg, lookupUser, selector, sess,
				allAllowed, initialTools, includeDiscover, chatSess, nativeUsrPrompt, maxSteps,
			)
			if nErr != nil && errors.Is(nErr, ai.ErrNativeToolsUnsupported) && len(sess.ToolsInvoked) == 0 && normalizeChatGatewayToolProtocol(cfg.GatewayToolProtocol) != "native_tools" {
				log.Printf("[ChatGateway] llm_gateway_mcp native tools unsupported, auto-falling back to react_json user=%s msg=%s", userCopy.Username, req.MessageID)
			} else {
				nativeHandled = true
				runErr = nErr
				if nConfirmTool != "" {
					confirmMu.Lock()
					pendingConfirmTool = nConfirmTool
					pendingConfirmArgs = nConfirmArgs
					confirmMu.Unlock()
				} else if nErr == nil {
					runRes = &react.RunResult{FinalText: nReply}
				}
			}
		}

		if !nativeHandled {
			engine := react.NewEngine()
			runRes, runErr = engine.Run(loopCtx, react.RunRequest{
				SystemPrompt:   sysPrompt,
				BasePrompt:     usrPrompt,
				InitialPrompt:  usrPrompt,
				SliceLimit:     maxSteps,
				AvailableTools: availNames,
				Policy: model.ReActEnginePolicy{
					MaxParallelTools:       4,
					LoopGuardMaxDuplicates: 2,
					LoopGuardMaxZeroHits:   3,
					SoftDeadlineWarnSteps:  2,
					ObsMaskHotTurns:        2,
					ObsMaskThresholdBytes:  4000,
				},
				Codec:          &chatGatewayReActCodec{},
				IsReadOnlyTool: isReadOnlyIMMCPTool,
				ToolHelpProvider: func(name string) any {
					if name == chatDiscoverPlatformToolsName {
						return map[string]interface{}{
							"name":              chatDiscoverPlatformToolsName,
							"description":       "按域或关键字发现更多已授权平台 MCP 工具及其参数 Schema",
							"available_domains": sortedChatGatewayDomainNames(),
						}
					}
					if def, ok := toolDefByName[name]; ok {
						return def
					}
					return nil
				},
				ModelInvoker: func(callCtx context.Context, sys, usr string) (string, error) {
					var ans string
					var err error
					if s.chatGatewayLLMCompleter != nil {
						ans, _, _, err = s.chatGatewayLLMCompleter(callCtx, lookupUser, selector, sys, usr)
					} else {
						ans, _, _, err = s.aiSvc.CompleteDiagnosisStreamWithSelector(callCtx, lookupUser, selector, sys, usr, nil)
					}
					return ans, err
				},
				ToolExecutor: func(toolCtx context.Context, call react.ToolCall) react.ToolOutcome {
					toolName := strings.TrimSpace(call.Name)
					args := call.Args
					if args == nil {
						args = map[string]interface{}{}
					}

					confirmMu.Lock()
					alreadyPending := pendingConfirmTool != ""
					confirmMu.Unlock()
					if alreadyPending {
						msg := `{"status":"confirmation_required","message":"本轮已触发高危操作二次确认，后续工具已中止"}`
						return react.ToolOutcome{
							CallID:     call.ID,
							Name:       toolName,
							InputRaw:   call.InputRaw,
							Output:     []byte(msg),
							OutputText: msg,
							Status:     "confirmation_required",
						}
					}

					if toolName == chatDiscoverPlatformToolsName {
						res := executeDiscoverPlatformTools(allAllowed, args)
						outBytes, _ := json.Marshal(res)
						sess.recordToolCall(toolName)
						return react.ToolOutcome{
							CallID:     call.ID,
							Name:       toolName,
							InputRaw:   call.InputRaw,
							Output:     outBytes,
							OutputText: truncateChatText(string(outBytes), maxChatLLMToolResultRunes),
							Status:     "ok",
						}
					}

					if !isMCPToolAllowedForIMSession(&userCopy, sess, toolName) {
						return react.ToolOutcome{
							CallID: call.ID,
							Name:   toolName,
							Err:    fmt.Errorf("当前 IM 网关策略不允许调用工具 %q", toolName),
							Status: "forbidden",
						}
					}

					// Hard code-level guard: never execute destructive tools directly from an LLM loop.
					if isDestructiveIMTool(toolName, args) {
						confirmMu.Lock()
						if pendingConfirmTool == "" {
							pendingConfirmTool = toolName
							pendingConfirmArgs = cloneArgsMap(args)
						}
						confirmMu.Unlock()
						loopCancel()
						msg := `{"status":"confirmation_required","message":"高危操作已被平台拦截，将自动向用户发起二次确认草稿"}`
						return react.ToolOutcome{
							CallID:     call.ID,
							Name:       toolName,
							InputRaw:   call.InputRaw,
							Output:     []byte(msg),
							OutputText: msg,
							Status:     "confirmation_required",
						}
					}

					res, err := s.executeMCPTool(withChatMCPSession(toolCtx, sess), &userCopy, toolName, args)
					sess.recordToolCall(toolName)
					if err != nil {
						return react.ToolOutcome{
							CallID: call.ID,
							Name:   toolName,
							Err:    err,
							Status: "error",
						}
					}
					outBytes, _ := json.Marshal(res)
					outText := string(outBytes)
					if r := []rune(outText); len(r) > maxChatLLMToolResultRunes {
						outText = string(r[:maxChatLLMToolResultRunes]) + "\n...(结果过长已截断)"
					}
					return react.ToolOutcome{
						CallID:     call.ID,
						Name:       toolName,
						InputRaw:   call.InputRaw,
						Output:     []byte(outText),
						OutputText: outText,
						Status:     "ok",
					}
				},
			})
		}

		if asyncRun.Cancelled.Load() {
			return
		}

		confirmMu.Lock()
		confirmTool := pendingConfirmTool
		confirmArgs := pendingConfirmArgs
		confirmMu.Unlock()

		var finalResp model.ChatInboundResponse
		var wantFallback bool
		var fbReason string
		if confirmTool != "" {
			finalResp = s.executeChatMCPToolAction(s.ServerContext(), &userCopy, req, confirmTool, confirmArgs, false)
		} else if runErr != nil {
			log.Printf("[ChatGateway] llm_gateway_mcp failed user=%s msg=%s model_id=%s group=%s err=%v (fallback=%v)",
				userCopy.Username, req.MessageID, cfg.GatewayModelID, cfg.GatewayModelGroup, runErr, cfg.ShouldFallbackToBuiltin())
			if cfg.ShouldFallbackToBuiltin() {
				wantFallback = true
				fbReason = truncateChatText(runErr.Error(), 120)
			} else {
				finalResp = model.ChatInboundResponse{
					OK:             true,
					Action:         "error",
					ReplyText:      fmt.Sprintf("内置大模型网关处理失败：%v", runErr),
					MentionUserIDs: []string{req.SenderID},
				}
			}
		} else {
			actions, archiveIDs, jobID, bindingID := sess.snapshotSideEffects()
			replyText := ""
			if runRes != nil {
				replyText = strings.TrimSpace(runRes.FinalText)
				if runRes.HaltedByBudget && replyText == "" {
					replyText = "已达到最大推理步数上限，请缩小问题范围后重试。"
				}
			}
			if replyText == "" {
				if len(actions) > 0 {
					replyText = "已受理并触发后台日志上传任务，完成后我会在此回传归档链接。"
				} else if len(archiveIDs) > 0 {
					replyText = fmt.Sprintf("已处理完成（关联归档：%s）。", strings.Join(archiveIDs, "、"))
				} else {
					replyText = "已完成处理，但模型未返回文本摘要。"
				}
			}
			replyText = truncateChatText(replyText, maxChatLLMFinalReplyRunes)
			draftID := sess.getDraftID()
			actionName := "llm_gateway_mcp"
			if len(actions) > 0 {
				actionName = "upload_pending"
			} else if jobID != "" {
				actionName = "task_created"
			} else if draftID != "" {
				actionName = "require_upload_tag"
			}
			webURL := ""
			if jobID != "" {
				webURL = s.chatWebURL("job", jobID)
			} else if len(archiveIDs) > 0 {
				webURL = s.chatWebURL("archive", archiveIDs[0])
			}
			finalResp = model.ChatInboundResponse{
				OK:             true,
				Action:         actionName,
				ReplyText:      replyText,
				JobID:          jobID,
				DraftID:        draftID,
				BindingID:      bindingID,
				WebURL:         webURL,
				BridgeActions:  actions,
				ArchiveIDs:     archiveIDs,
				MentionUserIDs: []string{req.SenderID},
			}
		}

		if switchedToAsync.CompareAndSwap(false, true) {
			doneCh <- doneResult{resp: finalResp, fallback: wantFallback, fallbackReason: fbReason}
			return
		}
		if asyncRun.Cancelled.Load() {
			return
		}
		if wantFallback {
			fbResp := s.routeChatIntentBuiltin(s.ServerContext(), &userCopy, req, text, attachedArchiveID, filtered)
			appendExecutorFallbackNotice(&fbResp, fbReason)
			s.publishChatAsyncInboundResult(&userCopy, req, fbResp)
			return
		}
		s.publishChatAsyncInboundResult(&userCopy, req, finalResp)
	}()

	fastWait := s.chatAsyncFastAckWait
	if fastWait <= 0 {
		fastWait = defaultChatAsyncFastAckWait
	}
	timer := time.NewTimer(fastWait)
	defer timer.Stop()

	select {
	case res := <-doneCh:
		if res.fallback {
			return model.ChatInboundResponse{}, false, res.fallbackReason
		}
		return res.resp, true, ""
	case <-ctx.Done():
		asyncRun.Cancelled.Store(true)
		bgCancel()
		log.Printf("[ChatGateway] llm_gateway_mcp aborted due to parent cancellation user=%s msg=%s err=%v", u.Username, req.MessageID, ctx.Err())
		return model.ChatInboundResponse{
			OK:             true,
			Action:         "error",
			ReplyText:      "内置大模型网关处理中断（上游连接已断开或超时），请稍后重试。",
			MentionUserIDs: []string{req.SenderID},
		}, true, ""
	case <-timer.C:
		if switchedToAsync.CompareAndSwap(false, true) {
			bindingID := diagnosis.ID("cbind-")
			if s.store != nil {
				_ = s.store.SaveChatBinding(&model.ChatBindingRecord{
					ID:          bindingID,
					Channel:     req.Channel,
					GroupID:     req.GroupID,
					ThreadID:    req.ThreadID,
					AsyncExecID: asyncID,
					Owner:       u.Username,
					CreatedAt:   time.Now().UTC(),
				})
			}
			return model.ChatInboundResponse{
				OK:             true,
				Action:         "executor_pending",
				BindingID:      bindingID,
				ReplyText:      fmt.Sprintf("⏳ 已交由内置大模型网关处理中（最长等待 %ds），完成后我会自动在此回复结果。\n如需中止，请直接引用本消息回复“取消”。", timeoutSec),
				MentionUserIDs: []string{req.SenderID},
			}, true, ""
		}
		res := <-doneCh
		if res.fallback {
			return model.ChatInboundResponse{}, false, res.fallbackReason
		}
		return res.resp, true, ""
	}
}
