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
	case "regenerate_task_report":
		id, _ := m["job_id"].(string)
		agName, _ := m["reporter_agent_name"].(string)
		link := ""
		if id != "" {
			link = s.chatWebURL("job", id)
		}
		if async, _ := m["async"].(bool); async {
			reply := fmt.Sprintf("📝 [%s] 已触发专职报告员【%s】基于既有诊断结论异步重新生成报告（不会触发重新诊断），完成后将自动推送至群聊。", id, firstNonEmpty(agName, "默认报告员"))
			if link != "" {
				reply += "\n详情：" + link
			}
			return reply, link
		}
		cnt := 0
		if arts, ok := m["artifacts"].([]interface{}); ok {
			cnt = len(arts)
		}
		reply := fmt.Sprintf("📝 [%s] 报告已由【%s】重新生成（共 %d 个文件，未重新诊断）。", id, firstNonEmpty(agName, "默认报告员"), cnt)
		if link != "" {
			reply += "\n详情：" + link
		}
		return reply, link
	case "send_task_report":
		id, _ := m["job_id"].(string)
		msg, _ := m["message"].(string)
		link, _ := m["web_url"].(string)
		if link == "" && id != "" {
			link = s.chatWebURL("job", id)
		}
		if strings.TrimSpace(msg) != "" {
			return msg, link
		}
		reply := fmt.Sprintf("📤 [%s] 正式报告已就绪。", id)
		if link != "" {
			reply += "\n详情：" + link
		}
		return reply, link
	case "escalate_solo_task":
		id, _ := m["job_id"].(string)
		src, _ := m["source_job_id"].(string)
		sqName, _ := m["squad_name"].(string)
		sqID, _ := m["squad_id"].(string)
		link, _ := m["web_url"].(string)
		reply := fmt.Sprintf("⬆️ 已将 Solo 任务 %s 升级为小队协同任务 [%s]（小队：%s）。完成后我会在此回传结果。", src, id, firstNonEmpty(sqName, sqID))
		if link != "" {
			reply += "\n详情：" + link
		}
		return reply, link
	case "steer_task":
		id, _ := m["job_id"].(string)
		stID, _ := m["stage_id"].(string)
		mode, _ := m["mode"].(string)
		link, _ := m["web_url"].(string)
		label := "已追加引导线索"
		if mode == "preempt" {
			label = "已抢占纠偏并重启阶段"
		} else if mode == "inject" {
			label = "已注入定向排查阶段"
		}
		reply := fmt.Sprintf("🎯 [%s] %s（阶段：%s）。", id, label, firstNonEmpty(stID, "根阶段"))
		if link != "" {
			reply += "\n详情：" + link
		}
		return reply, link
	case "list_archive_chat_media":
		arcID, _ := m["archive_id"].(string)
		total, _ := m["total"].(float64)
		items, _ := m["items"].([]interface{})
		if len(items) == 0 {
			return fmt.Sprintf("归档 %s 中未包含群聊截图附件。", arcID), s.chatWebURL("archive", arcID)
		}
		lines := []string{fmt.Sprintf("🖼️ 归档 %s 群聊截图（共 %.0f 张）：", arcID, total)}
		for i, rawIt := range items {
			if i >= 10 {
				lines = append(lines, fmt.Sprintf("... 其余 %d 张省略", len(items)-10))
				break
			}
			it, _ := rawIt.(map[string]interface{})
			name, _ := it["original_name"].(string)
			imgID, _ := it["image_id"].(string)
			vis, _ := it["vision_summary"].(string)
			line := fmt.Sprintf("- %s（%s）", firstNonEmpty(name, imgID), imgID)
			if strings.TrimSpace(vis) != "" {
				line += "：" + truncateChatText(strings.TrimSpace(vis), 80)
			}
			lines = append(lines, line)
		}
		return strings.Join(lines, "\n"), s.chatWebURL("archive", arcID)
	case "get_report_policy":
		rp, _ := m["report_policy"].(map[string]interface{})
		if len(rp) == 0 {
			return "当前未配置自定义全局报告策略（使用系统默认值）。", ""
		}
		lines := []string{"📋 全局报告交付策略："}
		for _, pair := range [][2]string{{"solo_delivery", "独立专家默认"}, {"squad_delivery", "小队默认"}} {
			if d, ok := rp[pair[0]].(map[string]interface{}); ok && len(d) > 0 {
				en, _ := d["enabled"].(bool)
				repID, _ := d["reporter_agent_id"].(string)
				imMode, _ := d["im_delivery_mode"].(string)
				lines = append(lines, fmt.Sprintf("- %s：启用=%v，报告员=%s，IM 投递=%s", pair[1], en, firstNonEmpty(repID, "未绑定"), firstNonEmpty(imMode, "link_only")))
			}
		}
		if maxC, ok := rp["summary_max_chars"].(float64); ok && maxC > 0 {
			lines = append(lines, fmt.Sprintf("- IM 摘要字数上限：%.0f", maxC))
		}
		return strings.Join(lines, "\n"), ""
	case "update_report_policy":
		return "✅ 已更新全局报告交付策略。", ""
	case "upsert_agent":
		ag, _ := m["agent"].(map[string]interface{})
		id, _ := ag["id"].(string)
		name, _ := ag["name"].(string)
		upd, _ := m["updated"].(bool)
		verb := "创建"
		if upd {
			verb = "更新"
		}
		return fmt.Sprintf("✅ 已%s智能体：%s（%s）。", verb, firstNonEmpty(name, id), id), ""
	case "upsert_squad":
		sq, _ := m["squad"].(map[string]interface{})
		id, _ := sq["id"].(string)
		name, _ := sq["name"].(string)
		upd, _ := m["updated"].(bool)
		verb := "创建"
		if upd {
			verb = "更新"
		}
		return fmt.Sprintf("✅ 已%s专家小队：%s（%s）。", verb, firstNonEmpty(name, id), id), ""
	case "list_agents_and_squads":
		ags, _ := m["agents"].([]interface{})
		sqs, _ := m["squads"].([]interface{})
		lines := []string{fmt.Sprintf("👥 智能体 %d 个 / 专家小队 %d 个：", len(ags), len(sqs))}
		for i, rawSq := range sqs {
			if i >= 10 {
				break
			}
			sq, _ := rawSq.(map[string]interface{})
			lines = append(lines, fmt.Sprintf("- [小队] %s（%s）", sq["name"], sq["id"]))
		}
		for i, rawAg := range ags {
			if i >= 10 {
				break
			}
			ag, _ := rawAg.(map[string]interface{})
			lines = append(lines, fmt.Sprintf("- [专家] %s（%s）", ag["name"], ag["id"]))
		}
		return strings.Join(lines, "\n"), ""
	case "get_ha_status":
		mode, _ := m["mode"].(string)
		role, _ := m["role"].(string)
		peer, _ := m["peer_url"].(string)
		peerAlive, hasPeer := m["peer_alive"].(bool)
		lines := []string{fmt.Sprintf("🛡️ HA 状态：模式=%s，当前角色=%s", firstNonEmpty(mode, "standalone"), firstNonEmpty(role, "active"))}
		if peer != "" {
			lines = append(lines, fmt.Sprintf("- 对端节点：%s（存活=%v）", peer, hasPeer && peerAlive))
		}
		if reason, _ := m["last_role_reason"].(string); strings.TrimSpace(reason) != "" {
			lines = append(lines, "- 最近状态原因："+reason)
		}
		return strings.Join(lines, "\n"), ""
	case "query_system_logs":
		cnt, _ := m["count"].(float64)
		entries, _ := m["entries"].([]interface{})
		if len(entries) == 0 {
			return "未查到匹配的系统运行日志。", ""
		}
		lines := []string{fmt.Sprintf("📜 系统运行日志（返回 %.0f 条）：", cnt)}
		for i, rawE := range entries {
			if i >= 12 {
				lines = append(lines, fmt.Sprintf("... 其余 %d 条省略", len(entries)-12))
				break
			}
			em, _ := rawE.(map[string]interface{})
			lvl, _ := em["level"].(string)
			comp, _ := em["component"].(string)
			msg, _ := em["message"].(string)
			lines = append(lines, fmt.Sprintf("- [%s/%s] %s", lvl, firstNonEmpty(comp, "sys"), truncateChatText(msg, 120)))
		}
		return strings.Join(lines, "\n"), ""
	case "list_noise_proposals":
		cnt, _ := m["count"].(float64)
		props, _ := m["proposals"].([]interface{})
		if len(props) == 0 {
			return "当前没有匹配的误报消噪提案。", ""
		}
		lines := []string{fmt.Sprintf("🧹 误报消噪提案（共 %.0f 条）：", cnt)}
		for i, rawP := range props {
			if i >= 10 {
				lines = append(lines, fmt.Sprintf("... 其余 %d 条省略", len(props)-10))
				break
			}
			pm, _ := rawP.(map[string]interface{})
			id, _ := pm["id"].(string)
			st, _ := pm["status"].(string)
			pat := ""
			if rule, ok := pm["rule"].(map[string]interface{}); ok {
				pat, _ = rule["pattern"].(string)
			}
			lines = append(lines, fmt.Sprintf("- [%s] %s：%s", st, id, truncateChatText(pat, 80)))
		}
		return strings.Join(lines, "\n"), ""
	case "review_noise_proposal":
		id, _ := m["id"].(string)
		act, _ := m["action"].(string)
		label := "已驳回"
		if act == "approve" {
			label = "已批准生效"
		}
		return fmt.Sprintf("✅ 误报消噪提案 %s %s。", id, label), ""
	case "compare_archives":
		summary, _ := m["summary"].(string)
		if strings.TrimSpace(summary) != "" {
			return "📊 双归档对比摘要：\n" + truncateChatText(summary, 1200), ""
		}
		return "📊 双归档对比已完成：\n" + truncateChatText(string(raw), 1000), ""
	case "list_autopilots":
		var list []interface{}
		_ = json.Unmarshal(raw, &list)
		if len(list) == 0 {
			return "当前没有已配置的自动化巡检任务。", ""
		}
		lines := []string{fmt.Sprintf("⏱️ 自动化巡检任务（共 %d 个）：", len(list))}
		for i, item := range list {
			if i >= 12 {
				break
			}
			am, _ := item.(map[string]interface{})
			en, _ := am["enabled"].(bool)
			lines = append(lines, fmt.Sprintf("- %s（%s）：启用=%v", am["name"], am["id"], en))
		}
		return strings.Join(lines, "\n"), ""
	case "trigger_autopilot":
		id, _ := m["autopilot_id"].(string)
		if id == "" {
			id, _ = m["id"].(string)
		}
		return fmt.Sprintf("🚀 已手动触发自动化巡检 %s。", id), ""
	case "list_inbox":
		var list []interface{}
		if items, ok := m["items"].([]interface{}); ok {
			list = items
		} else {
			_ = json.Unmarshal(raw, &list)
		}
		if len(list) == 0 {
			return "📬 当前收件箱没有通知消息。", ""
		}
		lines := []string{fmt.Sprintf("📬 站内信通知（共 %d 条）：", len(list))}
		for i, item := range list {
			if i >= 10 {
				break
			}
			im, _ := item.(map[string]interface{})
			title, _ := im["title"].(string)
			id, _ := im["id"].(string)
			lines = append(lines, fmt.Sprintf("- %s（%s）", firstNonEmpty(title, id), id))
		}
		return strings.Join(lines, "\n"), ""
	case "get_analytics":
		total, _ := m["total_jobs"].(float64)
		done, _ := m["done_jobs"].(float64)
		rate, _ := m["success_rate"].(float64)
		tokens, _ := m["total_tokens"].(float64)
		rng, _ := m["range"].(string)
		return fmt.Sprintf("📈 诊断分析统计（%s）：总任务 %.0f，完成 %.0f，成功率 %.1f%%，总 Token %.0f。", firstNonEmpty(rng, "7d"), total, done, rate*100, tokens), ""
	case "list_skills":
		sks, _ := m["skills"].([]interface{})
		lines := []string{fmt.Sprintf("🧰 共享诊断技能（共 %d 个）：", len(sks))}
		for i, item := range sks {
			if i >= 15 {
				break
			}
			sm, _ := item.(map[string]interface{})
			lines = append(lines, fmt.Sprintf("- %s（%s）", sm["name"], sm["id"]))
		}
		return strings.Join(lines, "\n"), ""
	case "list_rules":
		cnt, _ := m["count"].(float64)
		return fmt.Sprintf("📏 故障特征规则查询完成，共匹配 %.0f 条规则。", cnt), ""
	case "list_logkb_bundles":
		var list []interface{}
		if b, ok := m["bundles"].([]interface{}); ok {
			list = b
		}
		return fmt.Sprintf("📚 已加载 LogKB 源码知识包：%d 个。", len(list)), ""
	case "list_audit_logs":
		logs, _ := m["logs"].([]interface{})
		if len(logs) == 0 {
			return "未查到匹配的平台审计日志。", ""
		}
		lines := []string{fmt.Sprintf("🧾 平台审计日志（返回 %d 条）：", len(logs))}
		for i, item := range logs {
			if i >= 10 {
				break
			}
			lm, _ := item.(map[string]interface{})
			lines = append(lines, fmt.Sprintf("- [%s] %s %s/%s（%s）", lm["status"], lm["username"], lm["module"], lm["action"], lm["target_name"]))
		}
		return strings.Join(lines, "\n"), ""
	case "get_ai_config":
		sysProf, _ := m["system_active_model_id"].(string)
		usrProf, _ := m["user_active_model_id"].(string)
		return fmt.Sprintf("🤖 当前 AI 模型配置：系统生效=%s，个人生效=%s（密钥已脱敏）。", firstNonEmpty(sysProf, "默认"), firstNonEmpty(usrProf, "跟随系统")), ""
	case "list_users":
		cnt, _ := m["count"].(float64)
		users, _ := m["users"].([]interface{})
		lines := []string{fmt.Sprintf("👤 平台用户（共 %.0f 人）：", cnt)}
		for i, item := range users {
			if i >= 15 {
				break
			}
			um, _ := item.(map[string]interface{})
			lines = append(lines, fmt.Sprintf("- %s（角色：%s，状态：%s）", um["username"], um["role"], um["status"]))
		}
		return strings.Join(lines, "\n"), ""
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
	lowerTool := strings.ToLower(toolName)
	switch lowerTool {
	case "create_solo_task", "create_squad_task", "escalate_solo_task":
		_, _, jobID, bindingID = activeSess.snapshotSideEffects()
		if jobID == "" {
			if rm, ok := res.(map[string]interface{}); ok {
				jobID, _ = rm["job_id"].(string)
			}
		}
		if jobID != "" {
			actionName = "task_created"
			if webURL == "" {
				webURL = s.chatWebURL("job", jobID)
			}
		}
	case "regenerate_task_report", "send_task_report", "steer_task":
		_, _, jobID, bindingID = activeSess.snapshotSideEffects()
		if jobID == "" {
			if rm, ok := res.(map[string]interface{}); ok {
				jobID, _ = rm["job_id"].(string)
			}
		}
		switch lowerTool {
		case "regenerate_task_report":
			actionName = "report_regenerating"
		case "send_task_report":
			actionName = "send_report"
		case "steer_task":
			actionName = "task_steered"
		}
		if webURL == "" && jobID != "" {
			webURL = s.chatWebURL("job", jobID)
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
