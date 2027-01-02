package manager

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/loghub"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/worker"
)

func platformMCPToolDefinitions() []mcpToolDef {
	return []mcpToolDef{
		// ===== Archives =====
		{
			Name:        "delete_archive",
			Description: "Permanently delete a log archive and its stored files (admin or archive owner only). Pinned archives require force_unpin=true.",
			InputSchema: map[string]interface{}{
				"type":     "object",
				"required": []string{"archive_id"},
				"properties": map[string]interface{}{
					"archive_id":  map[string]interface{}{"type": "string"},
					"force_unpin": map[string]interface{}{"type": "boolean"},
				},
			},
		},
		{
			Name:        "update_archive_meta",
			Description: "Update tags, remark, or software_version of a log archive (admin or owner only).",
			InputSchema: map[string]interface{}{
				"type":     "object",
				"required": []string{"archive_id"},
				"properties": map[string]interface{}{
					"archive_id":       map[string]interface{}{"type": "string"},
					"tags":             map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}},
					"remark":           map[string]interface{}{"type": "string"},
					"software_version": map[string]interface{}{"type": "string"},
				},
			},
		},
		{
			Name:        "pin_archive",
			Description: "Lock (pinned=true) or unlock (pinned=false) a log archive to protect it from deletion and retention cleanup.",
			InputSchema: map[string]interface{}{
				"type":     "object",
				"required": []string{"archive_id", "pinned"},
				"properties": map[string]interface{}{
					"archive_id": map[string]interface{}{"type": "string"},
					"pinned":     map[string]interface{}{"type": "boolean"},
				},
			},
		},
		{
			Name:        "rediagnose_archive",
			Description: "Re-run rule diagnosis on a ready log archive and update its automated report (admin or owner).",
			InputSchema: map[string]interface{}{
				"type":     "object",
				"required": []string{"archive_id"},
				"properties": map[string]interface{}{
					"archive_id": map[string]interface{}{"type": "string"},
				},
			},
		},
		{
			Name:        "reextract_archive",
			Description: "Re-extract and re-analyze a log archive using the latest custom extraction rules (admin only).",
			InputSchema: map[string]interface{}{
				"type":     "object",
				"required": []string{"archive_id"},
				"properties": map[string]interface{}{
					"archive_id": map[string]interface{}{"type": "string"},
				},
			},
		},
		{
			Name:        "create_share_link",
			Description: "Create a read-only share link for a log archive (optional file_path and job_id).",
			InputSchema: map[string]interface{}{
				"type":     "object",
				"required": []string{"archive_id"},
				"properties": map[string]interface{}{
					"archive_id": map[string]interface{}{"type": "string"},
					"file_path":  map[string]interface{}{"type": "string"},
					"job_id":     map[string]interface{}{"type": "string"},
				},
			},
		},

		// ===== Runtimes, Executors & IM Gateway Binding =====
		{
			Name:        "list_runtimes",
			Description: "List registered agent execution runtimes, approval/online status, groups, and available CLI/API executors (secrets redacted).",
			InputSchema: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"online_only": map[string]interface{}{"type": "boolean"},
					"group":       map[string]interface{}{"type": "string"},
				},
			},
		},
		{
			Name:        "update_runtime",
			Description: "Approve/revoke a diagnosis runtime or update its display name, groups, and tags (requires runtime:manage).",
			InputSchema: map[string]interface{}{
				"type":     "object",
				"required": []string{"runtime_id"},
				"properties": map[string]interface{}{
					"runtime_id": map[string]interface{}{"type": "string"},
					"approved":   map[string]interface{}{"type": "boolean"},
					"name":       map[string]interface{}{"type": "string"},
					"groups":     map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}},
					"tags":       map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}},
				},
			},
		},
		{
			Name:        "delete_runtime",
			Description: "Delete an unreferenced diagnosis runtime (requires runtime:manage).",
			InputSchema: map[string]interface{}{
				"type":     "object",
				"required": []string{"runtime_id"},
				"properties": map[string]interface{}{
					"runtime_id": map[string]interface{}{"type": "string"},
				},
			},
		},
		{
			Name:        "bind_agent_executor",
			Description: "Bind or update a DiagnosisAgent's execution mode (builtin|remote), executor_id, runtime_ids, or runtime_group (requires diagnosis:manage).",
			InputSchema: map[string]interface{}{
				"type":     "object",
				"required": []string{"agent_id"},
				"properties": map[string]interface{}{
					"agent_id":              map[string]interface{}{"type": "string"},
					"executor":              map[string]interface{}{"type": "string", "enum": []string{"builtin", "remote"}},
					"executor_id":           map[string]interface{}{"type": "string"},
					"runtime_ids":           map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}},
					"runtime_group":         map[string]interface{}{"type": "string"},
					"clear_runtime_binding": map[string]interface{}{"type": "boolean"},
				},
			},
		},
		{
			Name:        "clean_runtime_storage",
			Description: "Queue a workspace cleanup command on an online diagnosis runtime (requires runtime:manage).",
			InputSchema: map[string]interface{}{
				"type":     "object",
				"required": []string{"runtime_id"},
				"properties": map[string]interface{}{
					"runtime_id": map[string]interface{}{"type": "string"},
					"older_than": map[string]interface{}{"type": "string", "description": "Duration such as 24h, 72h, 168h"},
					"job_key":    map[string]interface{}{"type": "string"},
					"dry_run":    map[string]interface{}{"type": "boolean"},
				},
			},
		},
		{
			Name:        "get_chat_gateway_config",
			Description: "Inspect the current IM Chat Gateway configuration and bound executor settings with secrets masked (admin only).",
			InputSchema: map[string]interface{}{"type": "object"},
		},
		{
			Name:        "bind_chat_gateway_executor",
			Description: "Configure IM Chat Gateway routing mode (builtin|llm_gateway_mcp|executor_mcp), built-in gateway model/group binding, ReAct max steps/protocol, bound runtime/group/executor, timeout, fallback, custom prompt, allowed MCP tools, and group allowlist (admin only, preserves existing secret).",
			InputSchema: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"routing_mode":                 map[string]interface{}{"type": "string", "enum": []string{"builtin", "llm_gateway_mcp", "executor_mcp"}},
					"gateway_model_id":             map[string]interface{}{"type": "string"},
					"gateway_model_group":          map[string]interface{}{"type": "string"},
					"gateway_max_steps":            map[string]interface{}{"type": "integer", "minimum": 2, "maximum": 16},
					"gateway_tool_protocol":        map[string]interface{}{"type": "string", "enum": []string{"auto", "react_json", "native_tools"}},
					"executor_runtime_id":          map[string]interface{}{"type": "string"},
					"executor_runtime_group":       map[string]interface{}{"type": "string"},
					"executor_id":                  map[string]interface{}{"type": "string"},
					"executor_timeout_sec":         map[string]interface{}{"type": "integer"},
					"executor_fallback_to_builtin": map[string]interface{}{"type": "boolean"},
					"custom_system_prompt":         map[string]interface{}{"type": "string"},
					"allowed_mcp_tools":            map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}},
					"enabled":                      map[string]interface{}{"type": "boolean"},
					"allowed_groups":               map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}},
				},
			},
		},

		// ===== Tasks, Skills, Squads & Analytics =====
		{
			Name:        "delete_task",
			Description: "Delete a completed, failed, or cancelled diagnosis task (admin or task owner). Active tasks must be cancelled first.",
			InputSchema: map[string]interface{}{
				"type":     "object",
				"required": []string{"job_id"},
				"properties": map[string]interface{}{
					"job_id": map[string]interface{}{"type": "string"},
				},
			},
		},
		{
			Name:        "list_skills",
			Description: "List shared diagnosis skills registered on the platform.",
			InputSchema: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"keyword": map[string]interface{}{"type": "string"},
				},
			},
		},
		{
			Name:        "upsert_squad",
			Description: "Create or update an AgentSquad definition (requires diagnosis:manage).",
			InputSchema: map[string]interface{}{
				"type":     "object",
				"required": []string{"id", "name", "leader_agent_id", "member_ids"},
				"properties": map[string]interface{}{
					"id":                     map[string]interface{}{"type": "string"},
					"name":                   map[string]interface{}{"type": "string"},
					"leader_agent_id":        map[string]interface{}{"type": "string"},
					"member_ids":             map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}},
					"description":            map[string]interface{}{"type": "string"},
					"instructions":           map[string]interface{}{"type": "string"},
					"workflow_type":          map[string]interface{}{"type": "string", "enum": []string{"generic", "diagnostic"}},
					"max_concurrent_members": map[string]interface{}{"type": "integer"},
					"max_concurrent_jobs":    map[string]interface{}{"type": "integer"},
					"member_profiles":        map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "object"}},
					"dispatch_policy":        map[string]interface{}{"type": "object"},
					"routing_rules":          map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "object"}},
					"stage_blueprints":       map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "object"}},
					"report_template":        map[string]interface{}{"type": "string", "description": "Optional Markdown report template override for this squad"},
					"report_delivery_mode":   map[string]interface{}{"type": "string", "enum": []string{"", "inherit", "custom", "disabled"}, "description": "Report delivery mode: inherit (default), custom, or disabled"},
					"report_delivery":        map[string]interface{}{"type": "object", "description": "Custom ReportDeliveryPolicy when report_delivery_mode=custom (enabled, reporter_agent_id, formats, include_evidence, include_chat_images, im_delivery_mode, max_im_file_size_mb, writer_instructions)"},
				},
			},
		},
		{
			Name:        "get_analytics",
			Description: "Summarize diagnosis task metrics (counts, success rate, tokens, avg duration) over 7d, 30d, or 90d.",
			InputSchema: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"range": map[string]interface{}{"type": "string", "enum": []string{"7d", "30d", "90d"}},
					"scope": map[string]interface{}{"type": "string", "enum": []string{"all", "mine"}},
				},
			},
		},

		// ===== Alarms, Cluster Nodes & Audit =====
		{
			Name:        "list_alarms",
			Description: "List system alarms and global alarm summary counters.",
			InputSchema: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"status": map[string]interface{}{"type": "string"},
					"limit":  map[string]interface{}{"type": "integer"},
				},
			},
		},
		{
			Name:        "manage_alarm",
			Description: "Acknowledge, resolve, delete a single alarm, or clear all resolved alarms (requires alarm:manage).",
			InputSchema: map[string]interface{}{
				"type":     "object",
				"required": []string{"action"},
				"properties": map[string]interface{}{
					"action":   map[string]interface{}{"type": "string", "enum": []string{"ack", "resolve", "delete", "clear_resolved"}},
					"alarm_id": map[string]interface{}{"type": "string"},
				},
			},
		},
		{
			Name:        "list_nodes",
			Description: "List cluster nodes and their online/maintenance status.",
			InputSchema: map[string]interface{}{"type": "object"},
		},
		{
			Name:        "set_node_maintenance",
			Description: "Put a worker node into maintenance mode (drain) or restore it online (admin only).",
			InputSchema: map[string]interface{}{
				"type":     "object",
				"required": []string{"node_id", "maintenance"},
				"properties": map[string]interface{}{
					"node_id":     map[string]interface{}{"type": "string"},
					"maintenance": map[string]interface{}{"type": "boolean"},
				},
			},
		},
		{
			Name:        "list_audit_logs",
			Description: "Query platform audit logs with optional filters (requires admin or audit:view).",
			InputSchema: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"module":   map[string]interface{}{"type": "string"},
					"action":   map[string]interface{}{"type": "string"},
					"username": map[string]interface{}{"type": "string"},
					"status":   map[string]interface{}{"type": "string"},
					"keyword":  map[string]interface{}{"type": "string"},
					"limit":    map[string]interface{}{"type": "integer"},
				},
			},
		},

		// ===== AI Config, Rules, LogKB, Autopilots, Inbox & Users =====
		{
			Name:        "get_ai_config",
			Description: "Inspect active system and user AI model profiles (API keys strictly redacted).",
			InputSchema: map[string]interface{}{"type": "object"},
		},
		{
			Name:        "switch_ai_config",
			Description: "Switch the active AI model profile (scope=system requires ai:manage; scope=user switches caller's custom profile).",
			InputSchema: map[string]interface{}{
				"type":     "object",
				"required": []string{"model_id"},
				"properties": map[string]interface{}{
					"model_id": map[string]interface{}{"type": "string"},
					"scope":    map[string]interface{}{"type": "string", "enum": []string{"system", "user"}},
				},
			},
		},
		{
			Name:        "list_rules",
			Description: "List fault detection rules with optional keyword, severity, and enabled_only filters (requires rule:view).",
			InputSchema: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"keyword":      map[string]interface{}{"type": "string"},
					"severity":     map[string]interface{}{"type": "string"},
					"enabled_only": map[string]interface{}{"type": "boolean"},
				},
			},
		},
		{
			Name:        "toggle_rule",
			Description: "Enable or disable a fault detection rule (requires rule:edit).",
			InputSchema: map[string]interface{}{
				"type":     "object",
				"required": []string{"rule_id", "enabled"},
				"properties": map[string]interface{}{
					"rule_id": map[string]interface{}{"type": "string"},
					"enabled": map[string]interface{}{"type": "boolean"},
				},
			},
		},
		{
			Name:        "list_logkb_bundles",
			Description: "List installed LogKB source knowledge bundles.",
			InputSchema: map[string]interface{}{"type": "object"},
		},
		{
			Name:        "manage_autopilot",
			Description: "Enable, disable, or delete a scheduled/webhook autopilot.",
			InputSchema: map[string]interface{}{
				"type":     "object",
				"required": []string{"id", "action"},
				"properties": map[string]interface{}{
					"id":     map[string]interface{}{"type": "string"},
					"action": map[string]interface{}{"type": "string", "enum": []string{"enable", "disable", "delete"}},
				},
			},
		},
		{
			Name:        "mark_inbox_read",
			Description: "Mark an inbox notification as read or unread for the current user.",
			InputSchema: map[string]interface{}{
				"type":     "object",
				"required": []string{"id"},
				"properties": map[string]interface{}{
					"id":   map[string]interface{}{"type": "string"},
					"read": map[string]interface{}{"type": "boolean"},
				},
			},
		},
		{
			Name:        "list_users",
			Description: "List platform users with roles, status, and permissions (admin only, password hashes redacted).",
			InputSchema: map[string]interface{}{"type": "object"},
		},
		{
			Name:        "get_report_policy",
			Description: "Inspect global report output templates, style instructions, IM summary cap, and default solo_delivery / squad_delivery reporter policies.",
			InputSchema: map[string]interface{}{"type": "object"},
		},
		{
			Name:        "update_report_policy",
			Description: "Update global report output templates, style instructions, IM summary cap, and default solo_delivery / squad_delivery reporter policies (partial merge; requires diagnosis:manage).",
			InputSchema: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"style_instructions":    map[string]interface{}{"type": "string"},
					"solo_prompt_override":  map[string]interface{}{"type": "string"},
					"solo_report_template":  map[string]interface{}{"type": "string"},
					"squad_leader_template": map[string]interface{}{"type": "string"},
					"squad_leader_style":    map[string]interface{}{"type": "string"},
					"squad_member_template": map[string]interface{}{"type": "string"},
					"summary_guidance":      map[string]interface{}{"type": "string"},
					"summary_max_chars":     map[string]interface{}{"type": "integer"},
					"solo_delivery":         map[string]interface{}{"type": "object"},
					"squad_delivery":        map[string]interface{}{"type": "object"},
				},
			},
		},
		{
			Name:        "upsert_agent",
			Description: "Create or update a DiagnosisAgent (including dedicated reporter agents, report_template, model_group, skills, and executor settings; partial merge; requires diagnosis:manage).",
			InputSchema: map[string]interface{}{
				"type":     "object",
				"required": []string{"id", "name"},
				"properties": map[string]interface{}{
					"id":                  map[string]interface{}{"type": "string"},
					"name":                map[string]interface{}{"type": "string"},
					"instructions":        map[string]interface{}{"type": "string", "description": "Required when creating a new agent"},
					"report_template":     map[string]interface{}{"type": "string"},
					"knowledge":           map[string]interface{}{"type": "string"},
					"executor":            map[string]interface{}{"type": "string", "enum": []string{"builtin", "remote"}},
					"executor_id":         map[string]interface{}{"type": "string"},
					"runtime_group":       map[string]interface{}{"type": "string"},
					"runtime_ids":         map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}},
					"model_group":         map[string]interface{}{"type": "string"},
					"model_ids":           map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}},
					"skill_ids":           map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}},
					"max_concurrent_runs": map[string]interface{}{"type": "integer"},
					"a2a_policy":          map[string]interface{}{"type": "string", "enum": []string{"", "any_agent", "squad_leaders", "specific_agents", "disabled"}},
				},
			},
		},
		{
			Name:        "get_ha_status",
			Description: "Inspect detailed Active-Standby HA status (role, mode, peer connectivity, last sync time, split-brain state).",
			InputSchema: map[string]interface{}{"type": "object"},
		},
		{
			Name:        "query_system_logs",
			Description: "Query recent structured Manager/system/executor runtime logs (requires admin or audit:view).",
			InputSchema: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"level":      map[string]interface{}{"type": "string", "enum": []string{"DEBUG", "INFO", "WARN", "ERROR"}},
					"component":  map[string]interface{}{"type": "string"},
					"source":     map[string]interface{}{"type": "string"},
					"job_id":     map[string]interface{}{"type": "string"},
					"runtime_id": map[string]interface{}{"type": "string"},
					"q":          map[string]interface{}{"type": "string"},
					"limit":      map[string]interface{}{"type": "integer"},
				},
			},
		},
		{
			Name:        "list_noise_proposals",
			Description: "List AI noise-shield whitelist proposals (reviewers see all; regular users see their own).",
			InputSchema: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"status": map[string]interface{}{"type": "string", "enum": []string{"pending", "approved", "rejected"}},
					"limit":  map[string]interface{}{"type": "integer"},
				},
			},
		},
		{
			Name:        "review_noise_proposal",
			Description: "Approve or reject a pending AI noise-shield proposal (requires admin or noise:review).",
			InputSchema: map[string]interface{}{
				"type":     "object",
				"required": []string{"id", "action"},
				"properties": map[string]interface{}{
					"id":      map[string]interface{}{"type": "string"},
					"action":  map[string]interface{}{"type": "string", "enum": []string{"approve", "reject"}},
					"comment": map[string]interface{}{"type": "string"},
				},
			},
		},
	}
}

func dedupCleanStrings(raw []string, maxLen, maxCount int) []string {
	out := make([]string, 0, len(raw))
	seen := make(map[string]bool)
	for _, item := range raw {
		t := strings.TrimSpace(item)
		if t == "" {
			continue
		}
		if maxLen > 0 && len(t) > maxLen {
			t = t[:maxLen]
		}
		low := strings.ToLower(t)
		if seen[low] {
			continue
		}
		seen[low] = true
		out = append(out, t)
		if maxCount > 0 && len(out) >= maxCount {
			break
		}
	}
	return out
}

func sanitizeAIProfileSummary(cfg model.AIConfig) map[string]interface{} {
	profiles := make([]map[string]interface{}, 0, len(cfg.Models))
	for _, m := range cfg.Models {
		profiles = append(profiles, map[string]interface{}{
			"id":            m.ID,
			"name":          m.Name,
			"provider":      m.Provider,
			"model":         m.Model,
			"base_url":      m.BaseURL,
			"runtime_id":    m.RuntimeID,
			"runtime_group": m.RuntimeGroup,
			"executor_id":   m.ExecutorID,
			"has_api_key":   strings.TrimSpace(m.APIKey) != "",
		})
	}
	return map[string]interface{}{
		"active_model_id": cfg.ActiveModelID,
		"provider":        cfg.Provider,
		"model":           cfg.Model,
		"profiles":        profiles,
	}
}

func (s *Server) executePlatformMCPTool(ctx context.Context, u *model.User, name string, args map[string]interface{}) (interface{}, bool, error) {
	switch name {
	// ===== Archives =====
	case "delete_archive":
		arcID := mcpArgString(args, "archive_id")
		if arcID == "" {
			return nil, true, errors.New("archive_id is required")
		}
		arc, err := s.store.GetArchive(arcID)
		if err != nil || arc == nil {
			return nil, true, errors.New("归档包不存在")
		}
		if !u.CanDeleteArchive(arc.Username) {
			return nil, true, errors.New("无权删除该日志归档包（仅管理员或上传者本人可删除）")
		}
		forceUnpin := mcpArgBool(args, "force_unpin")
		if arc.Pinned && !forceUnpin {
			return nil, true, errors.New("该日志包处于保护锁定状态，如需删除请先解除锁定或传入 force_unpin=true")
		}
		if arc.Pinned && forceUnpin {
			if _, err := s.store.SetArchivePinned(arc.ID, false); err != nil {
				return nil, true, err
			}
			arc.Pinned = false
		}
		if err := s.DeleteArchiveStorageAndMeta(arc); err != nil {
			s.RecordAuditLog(nil, u, "archive", "delete", arc.ID, arc.Filename, "MCP 删除归档包失败: "+err.Error(), "failed", err.Error(), 0)
			return nil, true, fmt.Errorf("清理失败: %v", err)
		}
		s.RecordAuditLog(nil, u, "archive", "delete", arc.ID, arc.Filename, fmt.Sprintf("MCP 彻底清理归档包 (大小: %d 字节)", arc.Size), "success", "", 0)
		return map[string]interface{}{
			"ok":         true,
			"archive_id": arc.ID,
			"filename":   arc.Filename,
			"message":    "日志包及占用磁盘空间已彻底清理",
		}, true, nil

	case "update_archive_meta":
		arcID := mcpArgString(args, "archive_id")
		if arcID == "" {
			return nil, true, errors.New("archive_id is required")
		}
		arc, err := s.store.GetArchive(arcID)
		if err != nil || arc == nil {
			return nil, true, errors.New("归档包不存在")
		}
		if u.Role != model.RoleAdmin && arc.Username != u.Username {
			return nil, true, errors.New("无权修改该日志包的标签与备注")
		}
		if _, hasTags := args["tags"]; hasTags {
			tags := dedupCleanStrings(mcpArgStringSlice(args, "tags"), 64, 20)
			if len(tags) == 0 {
				return nil, true, errors.New("日志归档标签不能为空，标签为归档唯一标识")
			}
			if dupTag, matched := s.findDuplicateTag(tags, arc.ID); dupTag != "" {
				return nil, true, fmt.Errorf("标签 “%s” 已被归档包 [%s] 占用，归档标签必须保持全系统唯一", dupTag, matched.Filename)
			}
			arc.Tags = tags
		}
		if _, hasRemark := args["remark"]; hasRemark {
			arc.Remark = strings.TrimSpace(mcpArgString(args, "remark"))
		}
		if _, hasVer := args["software_version"]; hasVer {
			ver := strings.TrimSpace(mcpArgString(args, "software_version"))
			arc.SoftwareVersion = ver
			if ver != "" {
				arc.SoftwareVersionSource = "manual"
			} else {
				arc.SoftwareVersionSource = ""
			}
		}
		if err := s.store.SaveArchive(arc); err != nil {
			return nil, true, err
		}
		s.RecordAuditLog(nil, u, "archive", "update", arc.ID, arc.Filename,
			fmt.Sprintf("MCP 更新标签: %s, 备注: %s, 软件版本: %s", strings.Join(arc.Tags, ","), arc.Remark, arc.SoftwareVersion),
			"success", "", 0)
		return arc, true, nil

	case "pin_archive":
		arcID := mcpArgString(args, "archive_id")
		if arcID == "" {
			return nil, true, errors.New("archive_id is required")
		}
		pinnedPtr := mcpArgBoolPtr(args, "pinned")
		if pinnedPtr == nil {
			return nil, true, errors.New("pinned (boolean) is required")
		}
		arc, err := s.store.GetArchive(arcID)
		if err != nil || arc == nil {
			return nil, true, errors.New("归档包不存在")
		}
		if u.Role != model.RoleAdmin && arc.Username != u.Username {
			return nil, true, errors.New("无权修改该日志包的保护状态")
		}
		updated, err := s.store.SetArchivePinned(arcID, *pinnedPtr)
		if err != nil {
			return nil, true, err
		}
		desc := "MCP 锁定日志包(防自动清理与防误删)"
		if !*pinnedPtr {
			desc = "MCP 解除日志包锁定保护"
		}
		s.RecordAuditLog(nil, u, "archive", "pin", arc.ID, arc.Filename, desc, "success", "", 0)
		return map[string]interface{}{
			"ok":         true,
			"archive_id": updated.ID,
			"pinned":     updated.Pinned,
			"filename":   updated.Filename,
		}, true, nil

	case "rediagnose_archive":
		arcID := mcpArgString(args, "archive_id")
		if arcID == "" {
			return nil, true, errors.New("archive_id is required")
		}
		arc, err := s.store.GetArchive(arcID)
		if err != nil || arc == nil {
			return nil, true, errors.New("归档包不存在")
		}
		if u.Role != model.RoleAdmin && arc.Username != u.Username {
			return nil, true, errors.New("无权重新诊断该日志归档包")
		}
		if isArchiveNonReadyStatus(arc) || strings.TrimSpace(arc.ExtractPath) == "" {
			return nil, true, errors.New("归档尚未就绪，请等待解压与索引完成后再重新诊断")
		}
		report, err := s.ReDiagnoseArchive(arc)
		if err != nil {
			return nil, true, fmt.Errorf("重新诊断失败: %v", err)
		}
		s.RecordAuditLog(nil, u, "report", "rediagnose", arc.ID, arc.Filename, "MCP 触发重新诊断", "success", "", 0)
		crit, errCnt, warnCnt := 0, 0, 0
		for _, m := range report.Events {
			switch strings.ToLower(m.Severity) {
			case "critical", "fatal":
				crit++
			case "error":
				errCnt++
			case "warning", "warn":
				warnCnt++
			}
		}
		return map[string]interface{}{
			"ok":             true,
			"archive_id":     arc.ID,
			"health_score":   report.HealthScore,
			"total_events":   report.TotalEvents,
			"critical_count": crit,
			"error_count":    errCnt,
			"warning_count":  warnCnt,
		}, true, nil

	case "reextract_archive":
		if u.Role != model.RoleAdmin {
			return nil, true, errors.New("仅管理员可触发重新定制解压操作")
		}
		arcID := mcpArgString(args, "archive_id")
		if arcID == "" {
			return nil, true, errors.New("archive_id is required")
		}
		arc, err := s.store.GetArchive(arcID)
		if err != nil || arc == nil {
			return nil, true, errors.New("归档包不存在")
		}
		if arc.Status == "extracting" || arc.Status == "analyzing" || arc.Status == "merging" {
			return nil, true, fmt.Errorf("该归档当前正处于 %s 状态，请等待完成后再触发重新解压", arc.Status)
		}
		arc.Status = "extracting"
		arc.ErrorMsg = ""
		arc.ExtractStartTime = time.Now()
		if retCfg, _ := s.store.GetRetentionConfig(); retCfg != nil {
			arc.CustomMergePrefixes = retCfg.DefaultMergePrefixes
		}
		if err := s.store.SaveArchive(arc); err != nil {
			return nil, true, err
		}
		uname := firstNonEmpty(arc.Username, arc.UserID, "default")
		_ = worker.RemoveExtractLogs(s.store.GetDataDir(), uname, arc.ID)
		if s.scheduler != nil {
			go s.scheduler.DispatchAnalyzeTask(arc)
		}
		s.RecordAuditLog(nil, u, "archive", "re-extract", arc.ID, arc.Filename, "MCP 管理员触发重新定制解压与全链路诊断", "success", "", 0)
		return map[string]interface{}{
			"ok":         true,
			"archive_id": arc.ID,
			"status":     "extracting",
			"message":    "已触发重新定制解包与全链路分析任务",
		}, true, nil

	case "create_share_link":
		if u.Role == "guest" || !u.HasPermission(model.PermArchiveView) {
			return nil, true, errors.New("无权创建分享链接（需要 archive:view 权限且非访客）")
		}
		arcID := strings.TrimSpace(mcpArgString(args, "archive_id"))
		filePath := strings.TrimSpace(mcpArgString(args, "file_path"))
		jobID := strings.TrimSpace(mcpArgString(args, "job_id"))
		if arcID == "" && jobID == "" {
			return nil, true, errors.New("archive_id or job_id is required")
		}
		var arcName string
		if jobID != "" {
			job, err := s.store.GetDiagnosis(jobID)
			if err != nil || job == nil {
				return nil, true, errors.New("诊断任务不存在")
			}
			if !s.canViewDiagnosis(u, job) {
				return nil, true, errors.New("无任务访问权限")
			}
			if arcID == "" {
				arcID = strings.TrimSpace(job.ArchiveID)
			}
		}
		if arcID != "" {
			arc, err := s.store.GetArchive(arcID)
			if err != nil || arc == nil {
				return nil, true, errors.New("归档日志不存在")
			}
			arcName = arc.Filename
		}
		tokenBytes := make([]byte, 16)
		_, _ = rand.Read(tokenBytes)
		shareID := "sh_" + hex.EncodeToString(tokenBytes)
		share := &model.ShareLink{
			ID:        shareID,
			ArchiveID: arcID,
			FilePath:  filePath,
			JobID:     jobID,
			CreatedBy: u.Username,
			CreatedAt: time.Now(),
		}
		if err := s.store.SaveShareLink(share); err != nil {
			return nil, true, err
		}
		base := s.effectiveChatGatewayConfig().PublicWebURL
		shareURL := ""
		if base != "" {
			var parts []string
			if arcID != "" {
				parts = append(parts, "archive_id="+url.QueryEscape(arcID))
			}
			if filePath != "" {
				parts = append(parts, "file="+url.QueryEscape(filePath))
			}
			if jobID != "" {
				parts = append(parts, "job_id="+url.QueryEscape(jobID))
			}
			parts = append(parts, "share="+url.QueryEscape(shareID))
			shareURL = base + "/?" + strings.Join(parts, "&")
		}
		resp := map[string]interface{}{
			"ok":           true,
			"share_id":     shareID,
			"share_url":    shareURL,
			"web_url":      shareURL,
			"archive_id":   arcID,
			"archive_name": arcName,
		}
		if filePath != "" {
			resp["file_path"] = filePath
		}
		if jobID != "" {
			resp["job_id"] = jobID
			if shareURL != "" {
				resp["report_url"] = shareURL
			}
		}
		return resp, true, nil

	// ===== Runtimes, Executors & IM Gateway Binding =====
	case "list_runtimes":
		if u.Role == "guest" {
			return nil, true, errors.New("访客无权查看运行端列表")
		}
		onlineOnly := mcpArgBool(args, "online_only")
		groupFilter := strings.TrimSpace(mcpArgString(args, "group"))
		runtimes, err := s.store.ListDiagnosisRuntimes()
		if err != nil {
			return nil, true, err
		}
		now := time.Now().UTC()
		out := make([]model.DiagnosisRuntime, 0, len(runtimes))
		for _, rt := range runtimes {
			rt.Online = !rt.LastSeen.IsZero() && now.Sub(rt.LastSeen) <= 90*time.Second
			if onlineOnly && !rt.Online {
				continue
			}
			if groupFilter != "" && !rt.HasGroup(groupFilter) {
				continue
			}
			out = append(out, sanitizeRuntimeForAdmin(rt))
		}
		return map[string]interface{}{"count": len(out), "runtimes": out}, true, nil

	case "update_runtime":
		if !u.HasPermission(model.PermRuntimeManage) {
			return nil, true, errors.New("缺少管理执行环境权限 (runtime:manage)")
		}
		rtID := mcpArgString(args, "runtime_id")
		if rtID == "" {
			return nil, true, errors.New("runtime_id is required")
		}
		s.diagnosisMu.Lock()
		defer s.diagnosisMu.Unlock()
		rt, err := s.store.GetDiagnosisRuntime(rtID)
		if err != nil {
			return nil, true, errors.New("运行环境不存在: " + rtID)
		}
		if approvedPtr := mcpArgBoolPtr(args, "approved"); approvedPtr != nil {
			rt.Approved = *approvedPtr
			if *approvedPtr && rt.TokenHash == "" {
				tok := diagnosis.ID("rt-key-")
				h := sha256.Sum256([]byte(tok))
				rt.TokenHash = hex.EncodeToString(h[:])
				rt.ApprovedToken = tok
			}
		}
		if _, hasGroups := args["groups"]; hasGroups {
			cleaned := dedupCleanStrings(mcpArgStringSlice(args, "groups"), 64, 20)
			rt.Groups = cleaned
			if len(cleaned) > 0 {
				rt.Group = cleaned[0]
			} else {
				rt.Group = ""
			}
		}
		if _, hasTags := args["tags"]; hasTags {
			rt.Tags = dedupCleanStrings(mcpArgStringSlice(args, "tags"), 32, 20)
		}
		if newName := mcpArgString(args, "name"); newName != "" {
			if len(newName) > 64 {
				newName = newName[:64]
			}
			rt.Name = newName
		}
		if err := s.store.SaveDiagnosisRuntime(rt); err != nil {
			return nil, true, err
		}
		s.invalidateRuntimeAuthCache()
		s.notifyTaskAvailable()
		rt.Online = !rt.LastSeen.IsZero() && time.Now().UTC().Sub(rt.LastSeen) <= 90*time.Second
		s.RecordAuditLog(nil, u, "diagnosis", "update_runtime", rt.ID, rt.Name,
			fmt.Sprintf("MCP 更新运行端 (approved=%v, groups=%v, tags=%v)", rt.Approved, rt.Groups, rt.Tags), "success", "", 0)
		return sanitizeRuntimeForAdmin(rt), true, nil

	case "delete_runtime":
		if !u.HasPermission(model.PermRuntimeManage) {
			return nil, true, errors.New("缺少管理执行环境权限 (runtime:manage)")
		}
		rtID := mcpArgString(args, "runtime_id")
		if rtID == "" {
			return nil, true, errors.New("runtime_id is required")
		}
		s.diagnosisMu.Lock()
		defer s.diagnosisMu.Unlock()
		if _, err := s.store.GetDiagnosisRuntime(rtID); err != nil {
			return nil, true, errors.New("运行环境不存在: " + rtID)
		}
		if cfg, err := s.store.GetDiagnosisConfig(); err == nil {
			for _, a := range cfg.Agents {
				for _, rid := range a.RuntimeIDs {
					if rid == rtID {
						return nil, true, fmt.Errorf("运行环境已被 Agent 专家「%s」引用，请先解除绑定", a.Name)
					}
				}
			}
		}
		if err := s.store.DeleteDiagnosisRuntime(rtID); err != nil {
			return nil, true, err
		}
		s.invalidateRuntimeAuthCache()
		s.RecordAuditLog(nil, u, "diagnosis", "delete_runtime", rtID, rtID, "MCP 删除运行环境", "success", "", 0)
		return map[string]interface{}{"ok": true, "status": "deleted", "runtime_id": rtID}, true, nil

	case "bind_agent_executor":
		if !u.HasPermission(model.PermDiagnosisManage) {
			return nil, true, errors.New("缺少管理 Agent 与小队配置权限 (diagnosis:manage)")
		}
		agentID := mcpArgString(args, "agent_id")
		if agentID == "" {
			return nil, true, errors.New("agent_id is required")
		}
		s.diagnosisMu.Lock()
		defer s.diagnosisMu.Unlock()
		cfg, err := s.store.GetDiagnosisConfig()
		if err != nil {
			return nil, true, err
		}
		idx := -1
		for i := range cfg.Agents {
			if cfg.Agents[i].ID == agentID {
				idx = i
				break
			}
		}
		if idx < 0 {
			return nil, true, fmt.Errorf("未找到 Agent 专家: %s", agentID)
		}
		ag := &cfg.Agents[idx]
		if mcpArgBool(args, "clear_runtime_binding") {
			ag.RuntimeIDs = nil
			ag.RuntimeGroup = ""
			ag.ExecutorID = ""
		}
		if execMode := mcpArgString(args, "executor"); execMode != "" {
			if execMode != "builtin" && execMode != "remote" {
				return nil, true, errors.New("executor 仅支持 builtin 或 remote")
			}
			ag.Executor = execMode
		}
		if _, hasExecID := args["executor_id"]; hasExecID {
			ag.ExecutorID = mcpArgString(args, "executor_id")
		}
		if _, hasRTGroup := args["runtime_group"]; hasRTGroup {
			ag.RuntimeGroup = mcpArgString(args, "runtime_group")
		}
		if _, hasRTIDs := args["runtime_ids"]; hasRTIDs {
			ag.RuntimeIDs = dedupCleanStrings(mcpArgStringSlice(args, "runtime_ids"), 128, 50)
		}
		if len(ag.RuntimeIDs) > 0 || ag.RuntimeGroup != "" || ag.ExecutorID != "" {
			if _, hasExec := args["executor"]; !hasExec && !mcpArgBool(args, "clear_runtime_binding") {
				ag.Executor = "remote"
			}
		}
		runtimes, err := s.store.ListDiagnosisRuntimes()
		if err != nil {
			return nil, true, err
		}
		for _, rid := range ag.RuntimeIDs {
			found := false
			for _, rt := range runtimes {
				if rt.ID != rid || !rt.Approved {
					continue
				}
				if ag.ExecutorID == "" {
					found = true
					break
				}
				for _, cap := range rt.Agents {
					if cap.ID == ag.ExecutorID && cap.Available {
						found = true
						break
					}
				}
			}
			if !found {
				return nil, true, fmt.Errorf("运行环境未批准或未注册可用执行器 (%s / %s)", rid, ag.ExecutorID)
			}
		}
		if err := diagnosis.ValidateConfig(cfg); err != nil {
			return nil, true, err
		}
		if err := s.store.SaveDiagnosisConfig(cfg); err != nil {
			return nil, true, err
		}
		s.notifyTaskAvailable()
		s.RecordAuditLog(nil, u, "diagnosis", "bind_agent_executor", ag.ID, ag.Name,
			fmt.Sprintf("MCP 绑定执行器 (executor=%s, executor_id=%s, runtime_ids=%v, runtime_group=%s)", ag.Executor, ag.ExecutorID, ag.RuntimeIDs, ag.RuntimeGroup),
			"success", "", 0)
		return map[string]interface{}{
			"ok":            true,
			"agent_id":      ag.ID,
			"name":          ag.Name,
			"executor":      ag.Executor,
			"executor_id":   ag.ExecutorID,
			"runtime_ids":   ag.RuntimeIDs,
			"runtime_group": ag.RuntimeGroup,
		}, true, nil

	case "clean_runtime_storage":
		if !u.HasPermission(model.PermRuntimeManage) {
			return nil, true, errors.New("缺少管理执行环境权限 (runtime:manage)")
		}
		rtID := mcpArgString(args, "runtime_id")
		if rtID == "" {
			return nil, true, errors.New("runtime_id is required")
		}
		olderThan := mcpArgString(args, "older_than")
		if olderThan != "" {
			if _, err := time.ParseDuration(olderThan); err != nil {
				return nil, true, fmt.Errorf("无效的时间格式（如 24h, 72h, 168h）: %v", err)
			}
		}
		s.diagnosisMu.Lock()
		defer s.diagnosisMu.Unlock()
		rt, err := s.store.GetDiagnosisRuntime(rtID)
		if err != nil {
			return nil, true, errors.New("运行环境不存在: " + rtID)
		}
		now := time.Now().UTC()
		if rt.LastSeen.IsZero() || now.Sub(rt.LastSeen) > 90*time.Second {
			return nil, true, errors.New("运行环境离线，无法下发清理指令")
		}
		cleanReq := model.RuntimeCleanRequest{
			RequestID: diagnosis.ID("clean-"),
			CreatedAt: now,
			OlderThan: olderThan,
			JobKey:    mcpArgString(args, "job_key"),
			DryRun:    mcpArgBool(args, "dry_run"),
		}
		rt.CleanRequest = &cleanReq
		if err := s.store.SaveDiagnosisRuntime(rt); err != nil {
			return nil, true, err
		}
		s.RecordAuditLog(nil, u, "diagnosis", "clean_runtime_storage", rt.ID, rt.Name,
			fmt.Sprintf("MCP 下发运行端清理 (older_than=%s, job_key=%s, dry_run=%v)", cleanReq.OlderThan, cleanReq.JobKey, cleanReq.DryRun), "success", "", 0)
		return map[string]interface{}{"ok": true, "runtime_id": rt.ID, "request": cleanReq}, true, nil

	case "get_chat_gateway_config":
		if u.Role != model.RoleAdmin {
			return nil, true, errors.New("仅管理员可查看 IM 聊天网关配置")
		}
		return s.buildChatGatewayConfigResponse(s.effectiveChatGatewayConfigMeta()), true, nil

	case "bind_chat_gateway_executor":
		if u.Role != model.RoleAdmin {
			return nil, true, errors.New("仅管理员可修改 IM 聊天网关执行器绑定")
		}
		prevMeta := s.effectiveChatGatewayConfigMeta()
		next := prevMeta.Config
		if prevMeta.Stored != nil {
			next.Secret = strings.TrimSpace(prevMeta.Stored.Secret)
		} else if s.cfg != nil {
			next.Secret = strings.TrimSpace(s.cfg.ChatGateway.Secret)
		}
		if mode := strings.ToLower(mcpArgString(args, "routing_mode")); mode != "" {
			if mode != "builtin" && mode != "llm_gateway_mcp" && mode != "executor_mcp" {
				return nil, true, errors.New("routing_mode 仅支持 builtin、llm_gateway_mcp 或 executor_mcp")
			}
			next.RoutingMode = mode
		}
		if _, ok := args["gateway_model_id"]; ok {
			next.GatewayModelID = mcpArgString(args, "gateway_model_id")
		}
		if _, ok := args["gateway_model_group"]; ok {
			next.GatewayModelGroup = mcpArgString(args, "gateway_model_group")
		}
		if _, ok := args["gateway_max_steps"]; ok {
			next.GatewayMaxSteps = clampChatGatewayMaxSteps(mcpArgInt(args, "gateway_max_steps", defaultChatGatewayMaxSteps))
		}
		if _, ok := args["gateway_tool_protocol"]; ok {
			proto := strings.ToLower(mcpArgString(args, "gateway_tool_protocol"))
			if proto != "" && proto != "auto" && proto != "react_json" && proto != "native_tools" {
				return nil, true, errors.New("gateway_tool_protocol 仅支持 auto、react_json 或 native_tools")
			}
			next.GatewayToolProtocol = normalizeChatGatewayToolProtocol(proto)
		}
		if _, ok := args["executor_runtime_id"]; ok {
			next.ExecutorRuntimeID = mcpArgString(args, "executor_runtime_id")
		}
		if _, ok := args["executor_runtime_group"]; ok {
			next.ExecutorRuntimeGroup = mcpArgString(args, "executor_runtime_group")
		}
		if _, ok := args["executor_id"]; ok {
			next.ExecutorID = mcpArgString(args, "executor_id")
		}
		if _, ok := args["executor_timeout_sec"]; ok {
			to := mcpArgInt(args, "executor_timeout_sec", defaultChatExecutorTimeoutSec)
			if to < minChatExecutorTimeoutSec {
				to = minChatExecutorTimeoutSec
			} else if to > maxChatExecutorTimeoutSec {
				to = maxChatExecutorTimeoutSec
			}
			next.ExecutorTimeoutSec = to
		}
		if fb := mcpArgBoolPtr(args, "executor_fallback_to_builtin"); fb != nil {
			next.ExecutorFallbackToBuiltin = fb
		}
		if _, ok := args["custom_system_prompt"]; ok {
			cp := mcpArgString(args, "custom_system_prompt")
			if runes := []rune(cp); len(runes) > maxCustomSystemPrompt {
				cp = string(runes[:maxCustomSystemPrompt])
			}
			next.CustomSystemPrompt = cp
		}
		if _, ok := args["allowed_mcp_tools"]; ok {
			next.AllowedMCPTools = dedupCleanStrings(mcpArgStringSlice(args, "allowed_mcp_tools"), 64, 100)
		}
		if en := mcpArgBoolPtr(args, "enabled"); en != nil {
			next.Enabled = *en
		}
		if _, ok := args["allowed_groups"]; ok {
			next.AllowedGroups = dedupCleanStrings(mcpArgStringSlice(args, "allowed_groups"), 128, 100)
		}
		if next.RoutingMode == "executor_mcp" && strings.TrimSpace(next.ExecutorRuntimeID) == "" && strings.TrimSpace(next.ExecutorRuntimeGroup) == "" {
			return nil, true, errors.New("启用 executor_mcp 路由模式时必须指定 executor_runtime_id 或 executor_runtime_group")
		}
		if err := s.store.SaveChatGatewayConfig(&next); err != nil {
			return nil, true, err
		}
		s.RecordAuditLog(nil, u, "系统配置", "更新 IM 聊天网关", "chat_gateway",
			fmt.Sprintf("MCP 绑定 IM 路由 (mode=%s, gw_model=%s, gw_group=%s, gw_steps=%d, runtime_id=%s, group=%s, executor=%s)",
				next.RoutingMode, next.GatewayModelID, next.GatewayModelGroup, next.GatewayMaxSteps, next.ExecutorRuntimeID, next.ExecutorRuntimeGroup, next.ExecutorID),
			"密钥保持不变", "success", "", 0)
		return s.buildChatGatewayConfigResponse(s.effectiveChatGatewayConfigMeta()), true, nil

	// ===== Tasks, Skills, Squads & Analytics =====
	case "delete_task":
		jobID := mcpArgString(args, "job_id")
		if jobID == "" {
			return nil, true, errors.New("job_id is required")
		}
		job, err := s.store.GetDiagnosis(jobID)
		if err != nil {
			return nil, true, err
		}
		if u.Role != model.RoleAdmin && job.Owner != u.Username {
			return nil, true, errors.New("仅管理员和任务创建者可以删除任务")
		}
		st, _ := jobRootStatusPhase(job)
		if st == "todo" || st == "in_progress" {
			return nil, true, errors.New("运行中或排队中的任务禁止直接删除，请先取消任务")
		}
		if err := s.store.DeleteDiagnosis(jobID); err != nil {
			return nil, true, err
		}
		s.cleanupDiagnosisArtifactFiles(job)
		s.RecordAuditLog(nil, u, "diagnosis", "delete_task", jobID, job.Symptom, "MCP 删除诊断任务", "success", "", 0)
		return map[string]interface{}{"ok": true, "deleted_job_id": jobID}, true, nil

	case "list_skills":
		skills, err := s.store.ListDiagnosisSkills()
		if err != nil {
			return nil, true, err
		}
		kw := strings.ToLower(mcpArgString(args, "keyword"))
		out := make([]map[string]interface{}, 0, len(skills))
		for _, sk := range skills {
			if kw != "" &&
				!strings.Contains(strings.ToLower(sk.ID), kw) &&
				!strings.Contains(strings.ToLower(sk.Name), kw) &&
				!strings.Contains(strings.ToLower(sk.Description), kw) {
				continue
			}
			out = append(out, map[string]interface{}{
				"id":            sk.ID,
				"name":          sk.Name,
				"description":   sk.Description,
				"version":       sk.Version,
				"status":        sk.Status,
				"global_shared": sk.GlobalShared,
			})
		}
		return map[string]interface{}{"count": len(out), "skills": out}, true, nil

	case "upsert_squad":
		if !u.HasPermission(model.PermDiagnosisManage) {
			return nil, true, errors.New("缺少管理 Agent 与小队配置权限 (diagnosis:manage)")
		}
		sqID := mcpArgString(args, "id")
		sqName := mcpArgString(args, "name")
		leader := mcpArgString(args, "leader_agent_id")
		members := dedupCleanStrings(mcpArgStringSlice(args, "member_ids"), 128, 50)
		if sqID == "" || sqName == "" || leader == "" || len(members) == 0 {
			return nil, true, errors.New("id, name, leader_agent_id, and member_ids are required")
		}
		s.diagnosisMu.Lock()
		defer s.diagnosisMu.Unlock()
		cfg, err := s.store.GetDiagnosisConfig()
		if err != nil {
			return nil, true, err
		}
		sq := model.AgentSquad{
			ID:            sqID,
			Name:          sqName,
			Description:   mcpArgString(args, "description"),
			LeaderAgentID: leader,
			MemberIDs:     members,
			WorkflowType:  mcpArgString(args, "workflow_type"),
			Owner:         u.Username,
		}
		replaced := false
		for i := range cfg.Squads {
			if cfg.Squads[i].ID == sqID {
				old := cfg.Squads[i]
				if old.Owner != "" {
					sq.Owner = old.Owner
				}
				if sq.Description == "" {
					sq.Description = old.Description
				}
				if sq.WorkflowType == "" {
					sq.WorkflowType = old.WorkflowType
				}
				sq.Instructions = old.Instructions
				sq.SkillIDs = old.SkillIDs
				sq.Visibility = old.Visibility
				sq.AllowedUsers = old.AllowedUsers
				sq.DiagnosticCfg = old.DiagnosticCfg
				sq.SchedulingPolicy = old.SchedulingPolicy
				sq.MaxConcurrentMembers = old.MaxConcurrentMembers
				sq.MaxConcurrentJobs = old.MaxConcurrentJobs
				sq.MemberProfiles = old.MemberProfiles
				sq.DispatchPolicy = old.DispatchPolicy
				sq.RoutingRules = old.RoutingRules
				sq.StageBlueprints = old.StageBlueprints
				sq.ReportTemplate = old.ReportTemplate
				sq.ReportDeliveryMode = old.ReportDeliveryMode
				sq.ReportDelivery = old.ReportDelivery.Clone()
				replaced = true
				break
			}
		}
		if _, ok := args["instructions"]; ok {
			sq.Instructions = mcpArgString(args, "instructions")
		}
		if _, ok := args["report_template"]; ok {
			sq.ReportTemplate = mcpArgString(args, "report_template")
		}
		if _, ok := args["report_delivery_mode"]; ok {
			sq.ReportDeliveryMode = mcpArgString(args, "report_delivery_mode")
		}
		if _, ok := args["max_concurrent_members"]; ok {
			sq.MaxConcurrentMembers = mcpArgInt(args, "max_concurrent_members", sq.MaxConcurrentMembers)
		}
		if _, ok := args["max_concurrent_jobs"]; ok {
			sq.MaxConcurrentJobs = mcpArgInt(args, "max_concurrent_jobs", sq.MaxConcurrentJobs)
		}
		decodeArg := func(key string, dst interface{}) error {
			rawVal, ok := args[key]
			if !ok {
				return nil
			}
			b, e := json.Marshal(rawVal)
			if e != nil {
				return fmt.Errorf("invalid %s: %w", key, e)
			}
			if e := json.Unmarshal(b, dst); e != nil {
				return fmt.Errorf("invalid %s: %w", key, e)
			}
			return nil
		}
		if err := decodeArg("member_profiles", &sq.MemberProfiles); err != nil {
			return nil, true, err
		}
		if err := decodeArg("dispatch_policy", &sq.DispatchPolicy); err != nil {
			return nil, true, err
		}
		if err := decodeArg("routing_rules", &sq.RoutingRules); err != nil {
			return nil, true, err
		}
		if err := decodeArg("stage_blueprints", &sq.StageBlueprints); err != nil {
			return nil, true, err
		}
		if rawRD, hasRD := args["report_delivery"]; hasRD {
			if rawRD == nil {
				sq.ReportDelivery = nil
			} else if err := decodeArg("report_delivery", &sq.ReportDelivery); err != nil {
				return nil, true, err
			}
		}
		if replaced {
			for i := range cfg.Squads {
				if cfg.Squads[i].ID == sqID {
					cfg.Squads[i] = sq
					break
				}
			}
		} else {
			cfg.Squads = append(cfg.Squads, sq)
		}
		if err := diagnosis.ValidateConfig(cfg); err != nil {
			return nil, true, err
		}
		if err := s.store.SaveDiagnosisConfig(cfg); err != nil {
			return nil, true, err
		}
		s.notifyTaskAvailable()
		s.RecordAuditLog(nil, u, "diagnosis", "upsert_squad", sq.ID, sq.Name, "MCP 新增/更新专家小队", "success", "", 0)
		return map[string]interface{}{"ok": true, "updated": replaced, "squad": sq}, true, nil

	case "get_analytics":
		rangeKey, days := parseAnalyticsRange(mcpArgString(args, "range"))
		scope := strings.ToLower(mcpArgString(args, "scope"))
		if scope == "" {
			scope = "all"
		}
		since := time.Now().UTC().Add(-time.Duration(days) * 24 * time.Hour)
		jobs, err := s.store.ListDiagnoses()
		if err != nil {
			return nil, true, err
		}
		total, done, failed, blocked, running, cancelled := 0, 0, 0, 0, 0, 0
		var totalTokens int64
		var totalDurMs int64
		durCount := 0
		for i := range jobs {
			j := &jobs[i]
			if !s.canViewDiagnosis(u, j) {
				continue
			}
			if scope == "mine" && j.Owner != u.Username {
				continue
			}
			if !j.CreatedAt.IsZero() && j.CreatedAt.Before(since) {
				continue
			}
			total++
			st, _ := jobRootStatusPhase(j)
			switch st {
			case "done":
				done++
			case "failed":
				failed++
			case "blocked":
				blocked++
			case "cancelled":
				cancelled++
			default:
				running++
			}
			if (st == "done" || st == "failed" || st == "cancelled") && !j.UpdatedAt.IsZero() && !j.CreatedAt.IsZero() && j.UpdatedAt.After(j.CreatedAt) {
				totalDurMs += j.UpdatedAt.Sub(j.CreatedAt).Milliseconds()
				durCount++
			}
			for _, run := range j.Runs {
				totalTokens += int64(run.Usage.TotalTokens)
			}
		}
		successRate := 0.0
		if done+failed > 0 {
			successRate = float64(done) * 100.0 / float64(done+failed)
		}
		avgDur := int64(0)
		if durCount > 0 {
			avgDur = totalDurMs / int64(durCount)
		}
		return map[string]interface{}{
			"range":           rangeKey,
			"scope":           scope,
			"total_jobs":      total,
			"done_jobs":       done,
			"failed_jobs":     failed,
			"blocked_jobs":    blocked,
			"running_jobs":    running,
			"cancelled_jobs":  cancelled,
			"success_rate":    successRate,
			"total_tokens":    totalTokens,
			"avg_duration_ms": avgDur,
		}, true, nil

	// ===== Alarms, Cluster Nodes & Audit =====
	case "list_alarms":
		statusFilter := mcpArgString(args, "status")
		limit := mcpArgInt(args, "limit", 50)
		if limit <= 0 || limit > 200 {
			limit = 50
		}
		list, err := s.store.ListAlarms(statusFilter)
		if err != nil {
			return nil, true, err
		}
		if len(list) > limit {
			list = list[:limit]
		}
		return map[string]interface{}{
			"summary": s.store.GetAlarmSummary(),
			"count":   len(list),
			"alarms":  list,
		}, true, nil

	case "manage_alarm":
		if !u.HasPermission(model.PermAlarmManage) {
			return nil, true, errors.New("缺少处理系统告警权限 (alarm:manage)")
		}
		act := strings.ToLower(mcpArgString(args, "action"))
		alarmID := mcpArgString(args, "alarm_id")
		switch act {
		case "clear_resolved":
			cnt, err := s.store.ClearResolvedAlarms()
			if err != nil {
				return nil, true, err
			}
			s.RecordAuditLog(nil, u, "alarm", "clear_resolved", "all_resolved", "已恢复告警", fmt.Sprintf("MCP 清理 %d 条已恢复告警", cnt), "success", "", 0)
			return map[string]interface{}{"ok": true, "cleared_count": cnt}, true, nil
		case "ack":
			if alarmID == "" {
				return nil, true, errors.New("alarm_id is required")
			}
			if err := s.store.AcknowledgeAlarm(alarmID); err != nil {
				return nil, true, err
			}
			s.RecordAuditLog(nil, u, "alarm", "ack", alarmID, "", "MCP 确认系统告警", "success", "", 0)
			return map[string]interface{}{"ok": true, "action": "ack", "alarm_id": alarmID}, true, nil
		case "resolve":
			if alarmID == "" {
				return nil, true, errors.New("alarm_id is required")
			}
			if err := s.store.ManualResolveAlarm(alarmID); err != nil {
				return nil, true, err
			}
			s.RecordAuditLog(nil, u, "alarm", "resolve", alarmID, "", "MCP 解除系统告警", "success", "", 0)
			return map[string]interface{}{"ok": true, "action": "resolve", "alarm_id": alarmID}, true, nil
		case "delete":
			if alarmID == "" {
				return nil, true, errors.New("alarm_id is required")
			}
			if err := s.store.DeleteAlarm(alarmID); err != nil {
				return nil, true, err
			}
			s.RecordAuditLog(nil, u, "alarm", "delete", alarmID, "", "MCP 删除系统告警", "success", "", 0)
			return map[string]interface{}{"ok": true, "action": "delete", "alarm_id": alarmID}, true, nil
		default:
			return nil, true, errors.New("action 仅支持 ack、resolve、delete 或 clear_resolved")
		}

	case "list_nodes":
		nodes, err := s.store.ListNodes()
		if err != nil {
			return nil, true, err
		}
		return map[string]interface{}{"count": len(nodes), "nodes": nodes}, true, nil

	case "set_node_maintenance":
		if u.Role != model.RoleAdmin {
			return nil, true, errors.New("仅管理员可调整节点维护状态")
		}
		nodeID := mcpArgString(args, "node_id")
		if nodeID == "" {
			return nil, true, errors.New("node_id is required")
		}
		maintPtr := mcpArgBoolPtr(args, "maintenance")
		if maintPtr == nil {
			return nil, true, errors.New("maintenance (boolean) is required")
		}
		node, err := s.store.GetNode(nodeID)
		if err != nil || node == nil {
			return nil, true, errors.New("目标节点不存在")
		}
		if *maintPtr {
			node.Status = "maintenance"
		} else {
			node.Status = "online"
		}
		if err := s.store.SaveNode(node); err != nil {
			return nil, true, err
		}
		s.RecordAuditLog(nil, u, "node", "maintenance", node.ID, node.Name, fmt.Sprintf("MCP 设置节点状态为 %s", node.Status), "success", "", 0)
		return map[string]interface{}{"ok": true, "node_id": node.ID, "name": node.Name, "status": node.Status}, true, nil

	case "list_audit_logs":
		if u.Role != model.RoleAdmin && !u.HasPermission(model.PermAuditView) {
			return nil, true, errors.New("缺少查看审计日志权限 (audit:view)")
		}
		limit := mcpArgInt(args, "limit", 30)
		if limit <= 0 || limit > 200 {
			limit = 30
		}
		logs, total, err := s.store.GetAuditLogs(model.AuditLogFilter{
			Module:   mcpArgString(args, "module"),
			Action:   mcpArgString(args, "action"),
			Username: mcpArgString(args, "username"),
			Status:   mcpArgString(args, "status"),
			Keyword:  mcpArgString(args, "keyword"),
			Page:     1,
			PageSize: limit,
		})
		if err != nil {
			return nil, true, err
		}
		return map[string]interface{}{"total": total, "logs": logs}, true, nil

	// ===== AI Config, Rules, LogKB, Autopilots, Inbox & Users =====
	case "get_ai_config":
		if s.aiSvc == nil {
			return nil, true, errors.New("AI 服务未初始化")
		}
		sysCfg := s.aiSvc.GetConfig()
		sysCfg.EnsureModelProfiles()
		userCfg, hasCustom := s.aiSvc.GetEffectiveConfig(u.Username)
		userCfg.EnsureModelProfiles()
		return map[string]interface{}{
			"system":      sanitizeAIProfileSummary(sysCfg),
			"user_custom": hasCustom,
			"effective":   sanitizeAIProfileSummary(userCfg),
		}, true, nil

	case "switch_ai_config":
		if s.aiSvc == nil {
			return nil, true, errors.New("AI 服务未初始化")
		}
		modelID := mcpArgString(args, "model_id")
		if modelID == "" {
			return nil, true, errors.New("model_id is required")
		}
		scope := strings.ToLower(mcpArgString(args, "scope"))
		if scope == "" {
			scope = "system"
		}
		if scope == "system" {
			if !u.HasPermission(model.PermAIManage) {
				return nil, true, errors.New("缺少管理系统 AI 配置权限 (ai:manage)")
			}
			sysCfg := s.aiSvc.GetConfig()
			if !sysCfg.SetActiveModel(modelID) {
				return nil, true, errors.New("未找到指定的系统模型配置")
			}
			if err := s.aiSvc.UpdateConfig(sysCfg); err != nil {
				return nil, true, err
			}
			s.RecordAuditLog(nil, u, "AI知识库", "切换生效模型", "system", "系统全局AI模型配置", fmt.Sprintf("MCP 切换全局模型为 %s (%s)", modelID, sysCfg.Model), "success", "", 0)
			return map[string]interface{}{"ok": true, "scope": "system", "active_model_id": sysCfg.ActiveModelID, "model": sysCfg.Model, "provider": sysCfg.Provider}, true, nil
		}
		userCfg, custom := s.aiSvc.GetEffectiveConfig(u.Username)
		if !custom {
			return nil, true, errors.New("当前继承系统全局默认配置，请先配置个人专属模型再切换")
		}
		if !userCfg.SetActiveModel(modelID) {
			return nil, true, errors.New("未找到指定的个人模型配置")
		}
		if err := s.aiSvc.UpdateUserConfig(u.Username, userCfg); err != nil {
			return nil, true, err
		}
		s.RecordAuditLog(nil, u, "AI知识库", "切换生效模型", u.Username, "个人专属AI模型配置", fmt.Sprintf("MCP 切换个人模型为 %s (%s)", modelID, userCfg.Model), "success", "", 0)
		return map[string]interface{}{"ok": true, "scope": "user", "active_model_id": userCfg.ActiveModelID, "model": userCfg.Model, "provider": userCfg.Provider}, true, nil

	case "list_rules":
		if u.Role != model.RoleAdmin && !u.HasPermission(model.PermRuleView) {
			return nil, true, errors.New("缺少查询规则权限 (rule:view)")
		}
		allRules, err := s.store.ListRules()
		if err != nil {
			return nil, true, err
		}
		kw := strings.ToLower(mcpArgString(args, "keyword"))
		sev := strings.ToLower(mcpArgString(args, "severity"))
		enabledOnly := mcpArgBool(args, "enabled_only")
		out := make([]map[string]interface{}, 0, len(allRules))
		for _, r := range allRules {
			if enabledOnly && !r.Enabled {
				continue
			}
			if sev != "" && strings.ToLower(r.Severity) != sev {
				continue
			}
			if kw != "" &&
				!strings.Contains(strings.ToLower(r.ID), kw) &&
				!strings.Contains(strings.ToLower(r.Name), kw) &&
				!strings.Contains(strings.ToLower(r.Description), kw) {
				continue
			}
			out = append(out, map[string]interface{}{
				"id":           r.ID,
				"name":         r.Name,
				"severity":     r.Severity,
				"storage_type": r.StorageType,
				"enabled":      r.Enabled,
				"description":  r.Description,
			})
		}
		return map[string]interface{}{"count": len(out), "rules": out}, true, nil

	case "toggle_rule":
		if u.Role != model.RoleAdmin && !u.HasPermission(model.PermRuleEdit) {
			return nil, true, errors.New("缺少修改规则权限 (rule:edit)")
		}
		ruleID := mcpArgString(args, "rule_id")
		if ruleID == "" {
			return nil, true, errors.New("rule_id is required")
		}
		enabledPtr := mcpArgBoolPtr(args, "enabled")
		if enabledPtr == nil {
			return nil, true, errors.New("enabled (boolean) is required")
		}
		rule, err := s.store.GetRule(ruleID)
		if err != nil || rule == nil {
			return nil, true, errors.New("规则不存在: " + ruleID)
		}
		rule.Enabled = *enabledPtr
		if err := s.store.SaveRule(rule); err != nil {
			return nil, true, err
		}
		s.RecordAuditLog(nil, u, "故障规则", "修改规则", rule.ID, rule.Name, fmt.Sprintf("MCP 设置规则启用状态为 %v", rule.Enabled), "success", "", 0)
		return map[string]interface{}{"ok": true, "rule_id": rule.ID, "name": rule.Name, "enabled": rule.Enabled}, true, nil

	case "list_logkb_bundles":
		bundles, err := s.store.ListLogKBBundles()
		if err != nil {
			return nil, true, err
		}
		return map[string]interface{}{"count": len(bundles), "bundles": bundles}, true, nil

	case "manage_autopilot":
		apID := mcpArgString(args, "id")
		act := strings.ToLower(mcpArgString(args, "action"))
		if apID == "" || act == "" {
			return nil, true, errors.New("id and action are required")
		}
		existing, err := s.store.GetAutopilot(apID)
		if err != nil || existing == nil {
			return nil, true, errors.New("自动化巡检不存在: " + apID)
		}
		if !canManageAutopilot(u, *existing) {
			return nil, true, errors.New("无权管理此自动化巡检")
		}
		switch act {
		case "enable", "disable":
			enabled := act == "enable"
			if err := s.store.UpdateAutopilot(apID, func(ap *model.Autopilot) error {
				ap.Enabled = enabled
				return nil
			}); err != nil {
				return nil, true, err
			}
			s.RecordAuditLog(nil, u, "diagnosis", "manage_autopilot", apID, existing.Name, fmt.Sprintf("MCP 设置巡检 enabled=%v", enabled), "success", "", 0)
			return map[string]interface{}{"ok": true, "id": apID, "enabled": enabled}, true, nil
		case "delete":
			if err := s.store.DeleteAutopilot(apID); err != nil {
				return nil, true, err
			}
			s.RecordAuditLog(nil, u, "diagnosis", "delete_autopilot", apID, existing.Name, "MCP 删除自动化巡检", "success", "", 0)
			return map[string]interface{}{"ok": true, "id": apID, "deleted": true}, true, nil
		default:
			return nil, true, errors.New("action 仅支持 enable、disable 或 delete")
		}

	case "mark_inbox_read":
		id := mcpArgString(args, "id")
		if id == "" {
			return nil, true, errors.New("id is required")
		}
		read := true
		if rp := mcpArgBoolPtr(args, "read"); rp != nil {
			read = *rp
		}
		if err := s.store.MarkInboxRead(u.Username, id, read); err != nil {
			return nil, true, err
		}
		return map[string]interface{}{"ok": true, "id": id, "read": read}, true, nil

	case "list_users":
		if u.Role != model.RoleAdmin {
			return nil, true, errors.New("仅管理员可查看用户列表")
		}
		users, err := s.store.ListUsers()
		if err != nil {
			return nil, true, err
		}
		out := make([]map[string]interface{}, 0, len(users))
		for _, usr := range users {
			out = append(out, map[string]interface{}{
				"id":                usr.ID,
				"username":          usr.Username,
				"role":              usr.Role,
				"status":            usr.Status,
				"permissions":       usr.Permissions,
				"space_quota_bytes": usr.SpaceQuotaBytes,
			})
		}
		return map[string]interface{}{"count": len(out), "users": out}, true, nil

	case "get_report_policy":
		cfg, err := s.store.GetDiagnosisConfig()
		if err != nil {
			return nil, true, err
		}
		pol := cfg.ReportPolicy
		if pol == nil {
			pol = &model.ReportOutputPolicy{}
		}
		return map[string]interface{}{"report_policy": pol}, true, nil

	case "update_report_policy":
		if !u.HasPermission(model.PermDiagnosisManage) {
			return nil, true, errors.New("缺少管理 Agent 与小队配置权限 (diagnosis:manage)")
		}
		s.diagnosisMu.Lock()
		defer s.diagnosisMu.Unlock()
		cfg, err := s.store.GetDiagnosisConfig()
		if err != nil {
			return nil, true, err
		}
		pol := &model.ReportOutputPolicy{}
		if cfg.ReportPolicy != nil {
			cp := *cfg.ReportPolicy
			cp.SoloDelivery = cfg.ReportPolicy.SoloDelivery.Clone()
			cp.SquadDelivery = cfg.ReportPolicy.SquadDelivery.Clone()
			pol = &cp
		}
		if _, ok := args["style_instructions"]; ok {
			pol.StyleInstructions = mcpArgString(args, "style_instructions")
		}
		if _, ok := args["solo_prompt_override"]; ok {
			pol.SoloPromptOverride = mcpArgString(args, "solo_prompt_override")
		}
		if _, ok := args["solo_report_template"]; ok {
			pol.SoloReportTemplate = mcpArgString(args, "solo_report_template")
		}
		if _, ok := args["squad_leader_template"]; ok {
			pol.SquadLeaderTemplate = mcpArgString(args, "squad_leader_template")
		}
		if _, ok := args["squad_leader_style"]; ok {
			pol.SquadLeaderStyle = mcpArgString(args, "squad_leader_style")
		}
		if _, ok := args["squad_member_template"]; ok {
			pol.SquadMemberTemplate = mcpArgString(args, "squad_member_template")
		}
		if _, ok := args["summary_guidance"]; ok {
			pol.SummaryGuidance = mcpArgString(args, "summary_guidance")
		}
		if _, ok := args["summary_max_chars"]; ok {
			pol.SummaryMaxChars = mcpArgInt(args, "summary_max_chars", pol.SummaryMaxChars)
		}
		decodeDelivery := func(key string, dst **model.ReportDeliveryPolicy) error {
			rawVal, ok := args[key]
			if !ok {
				return nil
			}
			if rawVal == nil {
				*dst = nil
				return nil
			}
			b, e := json.Marshal(rawVal)
			if e != nil {
				return fmt.Errorf("invalid %s: %w", key, e)
			}
			var next model.ReportDeliveryPolicy
			if e := json.Unmarshal(b, &next); e != nil {
				return fmt.Errorf("invalid %s: %w", key, e)
			}
			*dst = &next
			return nil
		}
		if err := decodeDelivery("solo_delivery", &pol.SoloDelivery); err != nil {
			return nil, true, err
		}
		if err := decodeDelivery("squad_delivery", &pol.SquadDelivery); err != nil {
			return nil, true, err
		}
		cfg.ReportPolicy = pol
		if err := diagnosis.ValidateConfig(cfg); err != nil {
			return nil, true, err
		}
		if err := s.store.SaveDiagnosisConfig(cfg); err != nil {
			return nil, true, err
		}
		s.RecordAuditLog(nil, u, "diagnosis", "update_report_policy", "report_policy", "报告策略", "MCP 更新全局报告交付策略", "success", "", 0)
		return map[string]interface{}{"ok": true, "report_policy": cfg.ReportPolicy}, true, nil

	case "upsert_agent":
		if !u.HasPermission(model.PermDiagnosisManage) {
			return nil, true, errors.New("缺少管理 Agent 与小队配置权限 (diagnosis:manage)")
		}
		agID := mcpArgString(args, "id")
		agName := mcpArgString(args, "name")
		if agID == "" || agName == "" {
			return nil, true, errors.New("id and name are required")
		}
		s.diagnosisMu.Lock()
		defer s.diagnosisMu.Unlock()
		cfg, err := s.store.GetDiagnosisConfig()
		if err != nil {
			return nil, true, err
		}
		ag := model.DiagnosisAgent{
			ID:       agID,
			Name:     agName,
			Executor: "builtin",
			Owner:    u.Username,
		}
		replaced := false
		for i := range cfg.Agents {
			if cfg.Agents[i].ID == agID {
				ag = cfg.Agents[i]
				ag.Name = agName
				if ag.Owner == "" {
					ag.Owner = u.Username
				}
				replaced = true
				break
			}
		}
		if _, ok := args["instructions"]; ok {
			ag.Instructions = mcpArgString(args, "instructions")
		}
		if _, ok := args["report_template"]; ok {
			ag.ReportTemplate = mcpArgString(args, "report_template")
		}
		if _, ok := args["knowledge"]; ok {
			ag.Knowledge = mcpArgString(args, "knowledge")
		}
		if _, ok := args["executor"]; ok {
			ex := mcpArgString(args, "executor")
			if ex != "" && ex != "builtin" && ex != "remote" {
				return nil, true, errors.New("executor 仅支持 builtin 或 remote")
			}
			if ex != "" {
				ag.Executor = ex
			}
		}
		if _, ok := args["executor_id"]; ok {
			ag.ExecutorID = mcpArgString(args, "executor_id")
		}
		if _, ok := args["runtime_group"]; ok {
			ag.RuntimeGroup = mcpArgString(args, "runtime_group")
		}
		if _, ok := args["runtime_ids"]; ok {
			ag.RuntimeIDs = dedupCleanStrings(mcpArgStringSlice(args, "runtime_ids"), 128, 50)
		}
		if _, ok := args["model_group"]; ok {
			ag.ModelGroup = mcpArgString(args, "model_group")
		}
		if _, ok := args["model_ids"]; ok {
			ag.ModelIDs = dedupCleanStrings(mcpArgStringSlice(args, "model_ids"), 128, 50)
		}
		if _, ok := args["skill_ids"]; ok {
			ag.SkillIDs = dedupCleanStrings(mcpArgStringSlice(args, "skill_ids"), 128, 50)
		}
		if _, ok := args["max_concurrent_runs"]; ok {
			ag.MaxConcurrentRuns = mcpArgInt(args, "max_concurrent_runs", ag.MaxConcurrentRuns)
		}
		if _, ok := args["a2a_policy"]; ok {
			ag.A2APolicy = mcpArgString(args, "a2a_policy")
		}
		if replaced {
			for i := range cfg.Agents {
				if cfg.Agents[i].ID == agID {
					cfg.Agents[i] = ag
					break
				}
			}
		} else {
			cfg.Agents = append(cfg.Agents, ag)
		}
		if err := diagnosis.ValidateConfig(cfg); err != nil {
			return nil, true, err
		}
		if err := s.store.SaveDiagnosisConfig(cfg); err != nil {
			return nil, true, err
		}
		s.notifyTaskAvailable()
		s.RecordAuditLog(nil, u, "diagnosis", "upsert_agent", ag.ID, ag.Name, "MCP 新增/更新智能体", "success", "", 0)
		return map[string]interface{}{"ok": true, "updated": replaced, "agent": ag}, true, nil

	case "get_ha_status":
		if s.ha == nil {
			return map[string]interface{}{"mode": "standalone", "role": "active"}, true, nil
		}
		return s.ha.GetStatus(), true, nil

	case "query_system_logs":
		if u.Role != model.RoleAdmin && !u.HasPermission(model.PermAuditView) {
			return nil, true, errors.New("缺少查看系统日志权限 (audit:view)")
		}
		limit := mcpArgInt(args, "limit", 30)
		if limit <= 0 {
			limit = 30
		}
		if limit > 200 {
			limit = 200
		}
		entries, stats, err := s.getLogHub().Query(loghub.Filter{
			Level:     mcpArgString(args, "level"),
			Component: mcpArgString(args, "component"),
			Source:    mcpArgString(args, "source"),
			JobID:     mcpArgString(args, "job_id"),
			RuntimeID: mcpArgString(args, "runtime_id"),
			Query:     mcpArgString(args, "q"),
			Limit:     limit,
		})
		if err != nil {
			return nil, true, err
		}
		return map[string]interface{}{
			"count":      len(entries),
			"latest_seq": stats.LatestSeq,
			"stats":      stats,
			"entries":    entries,
		}, true, nil

	case "list_noise_proposals":
		isReviewer := u.Role == model.RoleAdmin || u.HasPermission(model.PermNoiseReview)
		statusFilter := strings.ToLower(mcpArgString(args, "status"))
		limit := mcpArgInt(args, "limit", 30)
		if limit <= 0 {
			limit = 30
		}
		if limit > 100 {
			limit = 100
		}
		proposals, err := s.store.GetAINoiseProposals()
		if err != nil {
			return nil, true, err
		}
		filtered := make([]model.AINoiseProposal, 0, len(proposals))
		for _, p := range proposals {
			if !isReviewer && p.SubmittedBy != u.Username {
				continue
			}
			if statusFilter != "" && !strings.EqualFold(p.Status, statusFilter) {
				continue
			}
			filtered = append(filtered, p)
			if len(filtered) >= limit {
				break
			}
		}
		return map[string]interface{}{"count": len(filtered), "proposals": filtered}, true, nil

	case "review_noise_proposal":
		if u.Role != model.RoleAdmin && !u.HasPermission(model.PermNoiseReview) {
			return nil, true, errors.New("需要管理员或误报审核权限 (noise:review)")
		}
		id := mcpArgString(args, "id")
		action := strings.ToLower(mcpArgString(args, "action"))
		comment := mcpArgString(args, "comment")
		if id == "" || (action != "approve" && action != "reject") {
			return nil, true, errors.New("id is required and action must be approve or reject")
		}
		rule, err := s.store.ReviewAINoiseProposal(id, action == "approve", u.Username, comment)
		if err != nil {
			return nil, true, err
		}
		if action == "approve" && s.aiSvc != nil {
			_ = s.aiSvc.ReloadKnowledge()
		}
		s.RecordAuditLog(nil, u, "noise", "proposal_review", id, action,
			fmt.Sprintf("MCP 审核误报工单: %s, 备注: %s", action, comment), "success", "", 0)
		return map[string]interface{}{"ok": true, "id": id, "action": action, "rule": rule}, true, nil

	default:
		return nil, false, nil
	}
}
