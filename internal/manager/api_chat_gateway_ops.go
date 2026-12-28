package manager

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"
)

func isDestructiveIMTool(toolName string, args map[string]interface{}) bool {
	switch strings.ToLower(strings.TrimSpace(toolName)) {
	case "delete_archive", "delete_task", "delete_runtime":
		return true
	case "manage_autopilot":
		return strings.EqualFold(mcpArgString(args, "action"), "delete")
	case "manage_alarm":
		act := strings.ToLower(mcpArgString(args, "action"))
		return act == "delete" || act == "clear_resolved"
	case "set_node_maintenance":
		return mcpArgBool(args, "maintenance")
	}
	return false
}

func compactRuntimesForRouter(runtimes []model.DiagnosisRuntime) []map[string]interface{} {
	if len(runtimes) == 0 {
		return nil
	}
	now := time.Now().UTC()
	out := make([]map[string]interface{}, 0, len(runtimes))
	for i, rt := range runtimes {
		if i >= 20 {
			break
		}
		online := !rt.LastSeen.IsZero() && now.Sub(rt.LastSeen) <= 90*time.Second
		execIDs := make([]string, 0, len(rt.Agents))
		for _, ag := range rt.Agents {
			if ag.ID != "" {
				execIDs = append(execIDs, ag.ID)
			}
		}
		out = append(out, map[string]interface{}{
			"id":        rt.ID,
			"name":      rt.Name,
			"approved":  rt.Approved,
			"online":    online,
			"groups":    rt.Groups,
			"executors": execIDs,
		})
	}
	return out
}

func (s *Server) describeConfirmAction(u *model.User, toolName string, args map[string]interface{}) string {
	switch strings.ToLower(strings.TrimSpace(toolName)) {
	case "delete_archive":
		id := mcpArgString(args, "archive_id")
		name := id
		if s.store != nil && id != "" {
			if arc, err := s.store.GetArchive(id); err == nil && arc != nil {
				if u != nil && (u.Role == model.RoleAdmin || arc.Username == u.Username) {
					name = fmt.Sprintf("%s（%s）", arc.Filename, arc.ID)
				}
			}
		}
		extra := ""
		if mcpArgBool(args, "force_unpin") {
			extra = "（将同时解除锁定保护）"
		}
		return fmt.Sprintf("彻底删除归档包 %s%s，磁盘数据将不可恢复", name, extra)
	case "delete_task":
		id := mcpArgString(args, "job_id")
		label := id
		if s.store != nil && id != "" {
			if job, err := s.store.GetDiagnosis(id); err == nil && job != nil {
				if u != nil && s.canViewDiagnosis(u, job) {
					label = fmt.Sprintf("%s（%s）", truncateChatText(job.Symptom, 40), job.ID)
				}
			}
		}
		return fmt.Sprintf("删除诊断任务 %s", label)
	case "delete_runtime":
		return fmt.Sprintf("删除执行环境运行端 %s", mcpArgString(args, "runtime_id"))
	case "manage_autopilot":
		return fmt.Sprintf("删除自动化巡检 %s", mcpArgString(args, "id"))
	case "manage_alarm":
		if strings.EqualFold(mcpArgString(args, "action"), "clear_resolved") {
			return "清空全部已恢复的历史告警记录"
		}
		return fmt.Sprintf("删除告警记录 %s", mcpArgString(args, "alarm_id"))
	case "set_node_maintenance":
		return fmt.Sprintf("将节点 %s 置为维护模式（暂停新任务调度）", mcpArgString(args, "node_id"))
	default:
		raw, _ := json.Marshal(args)
		return fmt.Sprintf("执行操作 %s %s", toolName, truncateChatText(string(raw), 120))
	}
}

func (s *Server) formatChatMCPToolResult(toolName string, res interface{}) (reply string, webURL string) {
	if res == nil {
		return fmt.Sprintf("已执行操作：%s", toolName), ""
	}
	raw, _ := json.Marshal(res)
	var m map[string]interface{}
	_ = json.Unmarshal(raw, &m)

	switch strings.ToLower(strings.TrimSpace(toolName)) {
	case "delete_archive":
		id, _ := m["archive_id"].(string)
		fn, _ := m["filename"].(string)
		return fmt.Sprintf("✅ 已彻底删除归档包：%s（%s），磁盘空间已释放。", firstNonEmpty(fn, id), id), ""
	case "pin_archive":
		id, _ := m["archive_id"].(string)
		pinned, _ := m["pinned"].(bool)
		if pinned {
			return fmt.Sprintf("🔒 已锁定归档包 %s，防误删与自动清理。", id), s.chatWebURL("archive", id)
		}
		return fmt.Sprintf("🔓 已解除归档包 %s 的锁定保护。", id), s.chatWebURL("archive", id)
	case "update_archive_meta":
		id, _ := m["id"].(string)
		return fmt.Sprintf("✅ 已更新归档包 %s 的元数据（标签/备注/版本）。", id), s.chatWebURL("archive", id)
	case "rediagnose_archive":
		id, _ := m["archive_id"].(string)
		score, _ := m["health_score"].(float64)
		total, _ := m["total_events"].(float64)
		return fmt.Sprintf("✅ 归档包 %s 重新诊断完成：健康分 %.0f，命中 %.0f 条故障特征。", id, score, total), s.chatWebURL("archive", id)
	case "reextract_archive":
		id, _ := m["archive_id"].(string)
		return fmt.Sprintf("🔄 已触发归档包 %s 重新定制解压与全链路分析。", id), s.chatWebURL("archive", id)
	case "create_share_link":
		u, _ := m["share_url"].(string)
		id, _ := m["share_id"].(string)
		arcID, _ := m["archive_id"].(string)
		if u != "" {
			return fmt.Sprintf("🔗 已生成归档包 %s 的只读分享链接：\n%s", arcID, u), u
		}
		return fmt.Sprintf("🔗 已生成归档包 %s 的只读分享凭证：%s", arcID, id), ""
	case "list_runtimes":
		rts, _ := m["runtimes"].([]interface{})
		if len(rts) == 0 {
			return "当前没有已注册的执行器运行端。", ""
		}
		lines := []string{fmt.Sprintf("🖥️ 执行器运行端（共 %d 个）：", len(rts))}
		for i, item := range rts {
			if i >= 15 {
				lines = append(lines, fmt.Sprintf("... 其余 %d 个省略", len(rts)-15))
				break
			}
			rt, _ := item.(map[string]interface{})
			status := "离线"
			if on, _ := rt["online"].(bool); on {
				status = "在线"
			}
			appr := "待审批"
			if ap, _ := rt["approved"].(bool); ap {
				appr = "已批准"
			}
			id, _ := rt["id"].(string)
			name, _ := rt["name"].(string)
			var exNames []string
			if ags, ok := rt["agents"].([]interface{}); ok {
				for _, a := range ags {
					if am, ok2 := a.(map[string]interface{}); ok2 {
						if aid, _ := am["id"].(string); aid != "" {
							exNames = append(exNames, aid)
						}
					}
				}
			}
			exDesc := "无"
			if len(exNames) > 0 {
				exDesc = strings.Join(exNames, "/")
			}
			lines = append(lines, fmt.Sprintf("- %s（%s）：%s · %s · 执行器：%s", firstNonEmpty(name, id), id, status, appr, exDesc))
		}
		return strings.Join(lines, "\n"), ""
	case "bind_agent_executor":
		agID, _ := m["agent_id"].(string)
		exMode, _ := m["executor"].(string)
		exID, _ := m["executor_id"].(string)
		rtGrp, _ := m["runtime_group"].(string)
		return fmt.Sprintf("✅ 已更新 Agent「%s」执行器绑定：模式=%s，执行器=%s，分组=%s。", agID, exMode, firstNonEmpty(exID, "默认"), firstNonEmpty(rtGrp, "无")), ""
	case "bind_chat_gateway_executor":
		mode, _ := m["routing_mode"].(string)
		if mode == "llm_gateway_mcp" {
			mdlID, _ := m["gateway_model_id"].(string)
			mdlGrp, _ := m["gateway_model_group"].(string)
			steps, _ := m["gateway_max_steps"].(float64)
			if steps <= 0 {
				steps = float64(defaultChatGatewayMaxSteps)
			}
			return fmt.Sprintf("✅ 已更新 IM 聊天网关内置大模型绑定：routing_mode=%s，model_id=%s，model_group=%s，max_steps=%.0f（共享密钥已保留）。",
				mode, firstNonEmpty(mdlID, "默认"), firstNonEmpty(mdlGrp, "无"), steps), ""
		}
		rtID, _ := m["executor_runtime_id"].(string)
		rtGrp, _ := m["executor_runtime_group"].(string)
		exID, _ := m["executor_id"].(string)
		return fmt.Sprintf("✅ 已更新 IM 聊天网关执行器绑定：routing_mode=%s，runtime_id=%s，group=%s，executor=%s（共享密钥已保留）。",
			mode, firstNonEmpty(rtID, "无"), firstNonEmpty(rtGrp, "无"), firstNonEmpty(exID, "默认")), ""
	case "list_alarms":
		sum, _ := m["summary"].(map[string]interface{})
		cnt, _ := m["count"].(float64)
		act, _ := sum["active"].(float64)
		crit, _ := sum["critical"].(float64)
		lines := []string{fmt.Sprintf("🚨 系统告警（活跃 %.0f / 严重 %.0f，当前返回 %.0f 条）：", act, crit, cnt)}
		if alms, ok := m["alarms"].([]interface{}); ok {
			for i, a := range alms {
				if i >= 10 {
					lines = append(lines, fmt.Sprintf("... 其余 %d 条省略", len(alms)-10))
					break
				}
				am, _ := a.(map[string]interface{})
				id, _ := am["id"].(string)
				sev, _ := am["severity"].(string)
				title, _ := am["title"].(string)
				st, _ := am["status"].(string)
				lines = append(lines, fmt.Sprintf("- [%s/%s] %s（%s）", sev, st, title, id))
			}
		}
		return strings.Join(lines, "\n"), ""
	case "list_nodes":
		nodes, _ := m["nodes"].([]interface{})
		if len(nodes) == 0 {
			return "当前没有注册的集群节点。", ""
		}
		lines := []string{fmt.Sprintf("🖧 集群节点（共 %d 个）：", len(nodes))}
		for i, n := range nodes {
			if i >= 15 {
				lines = append(lines, fmt.Sprintf("... 其余 %d 个省略", len(nodes)-15))
				break
			}
			nm, _ := n.(map[string]interface{})
			id, _ := nm["id"].(string)
			name, _ := nm["name"].(string)
			st, _ := nm["status"].(string)
			ip, _ := nm["ip"].(string)
			lines = append(lines, fmt.Sprintf("- %s（%s / %s）：%s", firstNonEmpty(name, id), id, ip, st))
		}
		return strings.Join(lines, "\n"), ""
	case "delete_task":
		id, _ := m["deleted_job_id"].(string)
		return fmt.Sprintf("✅ 已删除诊断任务 %s。", id), ""
	case "set_node_maintenance":
		name, _ := m["name"].(string)
		id, _ := m["node_id"].(string)
		st, _ := m["status"].(string)
		return fmt.Sprintf("✅ 节点 %s（%s）状态已切换为：%s。", firstNonEmpty(name, id), id, st), ""
	case "switch_ai_config":
		scope, _ := m["scope"].(string)
		mdl, _ := m["model"].(string)
		aid, _ := m["active_model_id"].(string)
		return fmt.Sprintf("✅ 已切换 %s 生效模型为：%s（%s）。", scope, mdl, aid), ""
	case "toggle_rule":
		id, _ := m["rule_id"].(string)
		en, _ := m["enabled"].(bool)
		return fmt.Sprintf("✅ 已将规则 %s 设置为 enabled=%v。", id, en), ""
	case "create_solo_task", "create_squad_task":
		id, _ := m["id"].(string)
		title, _ := m["symptom"].(string)
		owner, _ := m["owner"].(string)
		link, _ := m["web_url"].(string)
		if link == "" && id != "" {
			link = s.chatWebURL("job", id)
		}
		label := "小队诊断任务"
		if strings.EqualFold(strings.TrimSpace(toolName), "create_solo_task") {
			label = "Solo 专家任务"
		}
		reply := fmt.Sprintf("[%s] %s · 已受理并入队", id, label)
		if owner != "" {
			reply += fmt.Sprintf("（发起人：@%s）", owner)
		}
		if strings.TrimSpace(title) != "" {
			reply += "\n标题：" + truncateChatText(strings.TrimSpace(title), 80)
		}
		reply += "\n状态：排队中，完成后我会在此回传摘要。\n可直接引用本消息发送补充说明或“取消”。"
		if link != "" {
			reply += "\n详情：" + link
		}
		return reply, link
	case "answer_blocking_question":
		id, _ := m["job_id"].(string)
		webURL := ""
		if id != "" {
			webURL = s.chatWebURL("job", id)
		}
		reply := fmt.Sprintf("✅ 已提交阻塞问题答复并恢复任务 %s 继续执行。", firstNonEmpty(id, "（当前任务）"))
		if webURL != "" {
			reply += "\n详情：" + webURL
		}
		return reply, webURL
	case "send_solo_turn":
		id, _ := m["job_id"].(string)
		if id == "" {
			if jm, ok := m["job"].(map[string]interface{}); ok {
				id, _ = jm["id"].(string)
			}
		}
		webURL := ""
		if id != "" {
			webURL = s.chatWebURL("job", id)
		}
		reply := fmt.Sprintf("💬 已向 Solo 任务 %s 发送追问，完成后我会在此回传最新结果。", firstNonEmpty(id, "（当前任务）"))
		if webURL != "" {
			reply += "\n详情：" + webURL
		}
		return reply, webURL
	case "rerun_task":
		id, _ := m["job_id"].(string)
		webURL := ""
		if id != "" {
			webURL = s.chatWebURL("job", id)
		}
		reply := fmt.Sprintf("🔄 已重新拉起任务 %s 继续执行，完成后我会在此回传结果。", firstNonEmpty(id, "（当前任务）"))
		if webURL != "" {
			reply += "\n详情：" + webURL
		}
		return reply, webURL
	case "post_task_comment":
		id, _ := m["job_id"].(string)
		webURL := ""
		if id != "" {
			webURL = s.chatWebURL("job", id)
		}
		reply := fmt.Sprintf("📝 已将补充线索记录到任务 %s 中。", firstNonEmpty(id, "（当前任务）"))
		if webURL != "" {
			reply += "\n详情：" + webURL
		}
		return reply, webURL
	case "upload_task_artifact":
		fn, _ := m["filename"].(string)
		desc, _ := m["description"].(string)
		sizeF, _ := m["size_bytes"].(float64)
		dl, _ := m["share_download_url"].(string)
		if dl == "" {
			dl, _ = m["download_url"].(string)
		}
		reply := fmt.Sprintf("📎 已生成并绑定文件：%s（%s）", fn, formatArtifactSizeHuman(int64(sizeF)))
		if strings.TrimSpace(desc) != "" {
			reply += "\n作用：" + truncateChatText(strings.TrimSpace(desc), 200)
		}
		if dl != "" {
			reply += "\n下载：" + dl
		}
		return reply, dl
	case "get_task_result":
		id, _ := m["job_id"].(string)
		title, _ := m["title"].(string)
		st, _ := m["status"].(string)
		sum, _ := m["summary"].(string)
		link, _ := m["web_url"].(string)
		lines := []string{fmt.Sprintf("[%s] %s · %s", id, firstNonEmpty(title, id), st)}
		if strings.TrimSpace(sum) != "" {
			lines = append(lines, "摘要："+truncateChatText(strings.TrimSpace(sum), 500))
		}
		if rawArts, ok := m["artifacts"].([]interface{}); ok && len(rawArts) > 0 {
			var artLinks []model.ChatArtifactLink
			for _, item := range rawArts {
				am, ok2 := item.(map[string]interface{})
				if !ok2 {
					continue
				}
				dl, _ := am["share_download_url"].(string)
				if dl == "" {
					dl, _ = am["download_url"].(string)
				}
				fn, _ := am["filename"].(string)
				desc, _ := am["description"].(string)
				sizeF, _ := am["size_bytes"].(float64)
				artLinks = append(artLinks, model.ChatArtifactLink{
					Filename:    fn,
					Description: desc,
					SizeBytes:   int64(sizeF),
					DownloadURL: dl,
				})
			}
			if sec := formatChatArtifactSection(artLinks); sec != "" {
				lines = append(lines, sec)
			}
		}
		if link != "" {
			lines = append(lines, "详情："+link)
		}
		return strings.Join(lines, "\n"), link
	case "manage_alarm":
		if cnt, ok := m["cleared_count"].(float64); ok {
			return fmt.Sprintf("✅ 已清理 %.0f 条已恢复告警。", cnt), ""
		}
		act, _ := m["action"].(string)
		id, _ := m["alarm_id"].(string)
		return fmt.Sprintf("✅ 告警 %s 已执行操作：%s。", id, act), ""
	default:
		return fmt.Sprintf("✅ 操作 `%s` 已完成：\n%s", toolName, truncateChatText(string(raw), 1200)), ""
	}
}

func (s *Server) executeChatMCPToolAction(ctx context.Context, u *model.User, req model.ChatInboundRequest, toolName string, toolArgs map[string]interface{}, skipConfirm bool) model.ChatInboundResponse {
	toolName = strings.TrimSpace(toolName)
	if toolName == "" {
		return model.ChatInboundResponse{OK: true, Action: "help", ReplyText: chatHelpText(), MentionUserIDs: []string{req.SenderID}}
	}
	if toolArgs == nil {
		toolArgs = map[string]interface{}{}
	}

	gwCfg := s.effectiveChatGatewayConfig()
	policySess := &chatEphemeralMCPSession{
		User:            u,
		InboundReq:      req,
		FilePool:        collectChatFilePool(req),
		AllowedMCPTools: gwCfg.AllowedMCPTools,
	}
	if !isMCPToolAllowedForIMSession(u, policySess, toolName) {
		return model.ChatInboundResponse{
			OK:             true,
			Action:         "forbidden",
			ReplyText:      fmt.Sprintf("当前 IM 网关策略不允许调用工具 `%s`（或需要管理员在白名单中显式放行）。", toolName),
			MentionUserIDs: []string{req.SenderID},
		}
	}

	if !skipConfirm && isDestructiveIMTool(toolName, toolArgs) {
		desc := s.describeConfirmAction(u, toolName, toolArgs)
		reply := fmt.Sprintf("⚠️ 即将执行高危操作（需你确认后执行）：\n- %s\n请引用本消息回复“确认”执行，或回复“取消”放弃。", desc)
		return s.createDraftWithBinding(u, req, &model.ChatPendingDraft{
			Kind:        "confirm_action",
			Title:       desc,
			Description: desc,
			ToolName:    toolName,
			ToolArgs:    toolArgs,
		}, reply)
	}

	toolCtx := ctx
	activeSess := chatMCPSessionFromContext(ctx)
	if activeSess == nil {
		activeSess = policySess
		toolCtx = withChatMCPSession(ctx, activeSess)
	}
	res, err := s.executeMCPTool(toolCtx, u, toolName, toolArgs)
	if err != nil {
		action := "error"
		errText := err.Error()
		if strings.Contains(errText, "无权") || strings.Contains(errText, "缺少") || strings.Contains(errText, "仅管理员") {
			action = "forbidden"
		}
		return model.ChatInboundResponse{
			OK:             true,
			Action:         action,
			ReplyText:      fmt.Sprintf("执行 `%s` 失败：%s", toolName, errText),
			MentionUserIDs: []string{req.SenderID},
		}
	}

	reply, webURL := s.formatChatMCPToolResult(toolName, res)
	actionName := "mcp_tool"
	jobID := ""
	bindingID := ""
	if lowerTool := strings.ToLower(toolName); lowerTool == "create_solo_task" || lowerTool == "create_squad_task" {
		_, _, jobID, bindingID = activeSess.snapshotSideEffects()
		if jobID != "" {
			actionName = "task_created"
			if webURL == "" {
				webURL = s.chatWebURL("job", jobID)
			}
		}
	}
	return model.ChatInboundResponse{
		OK:             true,
		Action:         actionName,
		ReplyText:      reply,
		JobID:          jobID,
		BindingID:      bindingID,
		WebURL:         webURL,
		MentionUserIDs: []string{req.SenderID},
	}
}
