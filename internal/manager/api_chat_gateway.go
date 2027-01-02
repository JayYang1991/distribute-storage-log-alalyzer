package manager

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

type chatGatewayConfigMeta struct {
	Config                model.ChatGatewayConfig
	Stored                *model.ChatGatewayConfig
	SecretSource          string
	PublicWebURLSource    string
	EnvSecretOverride     bool
	EnvPublicWebOverride  bool
	EffectivePublicWebURL string
}

const (
	defaultChatGatewayMaxSteps = 8
	minChatGatewayMaxSteps     = 2
	maxChatGatewayMaxSteps     = 16
)

func normalizeChatRoutingMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "executor_mcp":
		return "executor_mcp"
	case "llm_gateway_mcp":
		return "llm_gateway_mcp"
	default:
		return "builtin"
	}
}

func normalizeChatGatewayToolProtocol(proto string) string {
	switch strings.ToLower(strings.TrimSpace(proto)) {
	case "react_json":
		return "react_json"
	case "native_tools":
		return "native_tools"
	default:
		return "auto"
	}
}

func clampChatGatewayMaxSteps(steps int) int {
	if steps <= 0 {
		return defaultChatGatewayMaxSteps
	}
	if steps < minChatGatewayMaxSteps {
		return minChatGatewayMaxSteps
	}
	if steps > maxChatGatewayMaxSteps {
		return maxChatGatewayMaxSteps
	}
	return steps
}

func (s *Server) effectiveChatGatewayConfigMeta() chatGatewayConfigMeta {
	meta := chatGatewayConfigMeta{
		SecretSource:       "none",
		PublicWebURLSource: "none",
	}
	var cfg model.ChatGatewayConfig
	if s.cfg != nil {
		cfg = s.cfg.ChatGateway
		if strings.TrimSpace(cfg.Secret) != "" {
			meta.SecretSource = "config"
		}
		if strings.TrimSpace(cfg.PublicWebURL) != "" {
			meta.PublicWebURLSource = "config"
		}
	}
	if s.store != nil {
		if stored, err := s.store.GetChatGatewayConfig(); err == nil && stored != nil {
			meta.Stored = stored
			cfg = *stored
			if strings.TrimSpace(cfg.Secret) != "" {
				meta.SecretSource = "database"
			} else {
				meta.SecretSource = "none"
			}
			if strings.TrimSpace(cfg.PublicWebURL) != "" {
				meta.PublicWebURLSource = "database"
			} else {
				meta.PublicWebURLSource = "none"
			}
		}
	}
	if envSecret := strings.TrimSpace(os.Getenv("CHAT_GATEWAY_SECRET")); envSecret != "" {
		cfg.Secret = envSecret
		meta.SecretSource = "env"
		meta.EnvSecretOverride = true
	}
	if envWeb := strings.TrimSpace(os.Getenv("CHAT_GATEWAY_PUBLIC_WEB_URL")); envWeb != "" {
		cfg.PublicWebURL = envWeb
		meta.PublicWebURLSource = "env"
		meta.EnvPublicWebOverride = true
	}
	cfg.Secret = strings.TrimSpace(cfg.Secret)
	cfg.PublicWebURL = strings.TrimRight(strings.TrimSpace(cfg.PublicWebURL), "/")
	effectiveWeb := cfg.PublicWebURL
	if effectiveWeb == "" && s.cfg != nil && s.cfg.ManagerURL != "" {
		effectiveWeb = strings.TrimRight(strings.TrimSpace(strings.Split(s.cfg.ManagerURL, ",")[0]), "/")
	}
	cfg.PublicWebURL = effectiveWeb
	meta.EffectivePublicWebURL = effectiveWeb
	if cfg.MaxActiveTasksPerUser <= 0 {
		cfg.MaxActiveTasksPerUser = 2
	}
	if cfg.DraftTTLMinutes <= 0 {
		cfg.DraftTTLMinutes = 15
	}
	if cfg.ContextWindowMinutes <= 0 {
		cfg.ContextWindowMinutes = 120
	}
	if cfg.MaxUploadSizeMB <= 0 {
		cfg.MaxUploadSizeMB = 2048
	}
	cfg.RoutingMode = normalizeChatRoutingMode(cfg.RoutingMode)
	cfg.GatewayModelID = strings.TrimSpace(cfg.GatewayModelID)
	cfg.GatewayModelGroup = strings.TrimSpace(cfg.GatewayModelGroup)
	cfg.GatewayMaxSteps = clampChatGatewayMaxSteps(cfg.GatewayMaxSteps)
	cfg.GatewayToolProtocol = normalizeChatGatewayToolProtocol(cfg.GatewayToolProtocol)
	cfg.ExecutorRuntimeID = strings.TrimSpace(cfg.ExecutorRuntimeID)
	cfg.ExecutorRuntimeGroup = strings.TrimSpace(cfg.ExecutorRuntimeGroup)
	cfg.ExecutorID = strings.TrimSpace(cfg.ExecutorID)
	cfg.CustomSystemPrompt = strings.TrimSpace(cfg.CustomSystemPrompt)
	if cfg.ExecutorTimeoutSec <= 0 {
		cfg.ExecutorTimeoutSec = defaultChatExecutorTimeoutSec
	} else if cfg.ExecutorTimeoutSec < minChatExecutorTimeoutSec {
		cfg.ExecutorTimeoutSec = minChatExecutorTimeoutSec
	} else if cfg.ExecutorTimeoutSec > maxChatExecutorTimeoutSec {
		cfg.ExecutorTimeoutSec = maxChatExecutorTimeoutSec
	}
	// Preserve legacy auto-enable behavior when only config.json/env sets a secret (no explicit DB config).
	if meta.Stored == nil && cfg.Secret != "" {
		cfg.Enabled = true
	}
	meta.Config = cfg
	return meta
}

func (s *Server) effectiveChatGatewayConfig() model.ChatGatewayConfig {
	return s.effectiveChatGatewayConfigMeta().Config
}

func maskChatGatewaySecret(secret string) string {
	s := strings.TrimSpace(secret)
	if s == "" {
		return ""
	}
	if len(s) <= 4 {
		return "••••"
	}
	return "••••••••" + s[len(s)-4:]
}

func buildChatGatewayConfigView(meta chatGatewayConfigMeta) map[string]interface{} {
	cfg := meta.Config
	rawPublicWeb := ""
	if meta.EnvPublicWebOverride {
		rawPublicWeb = strings.TrimRight(strings.TrimSpace(os.Getenv("CHAT_GATEWAY_PUBLIC_WEB_URL")), "/")
	} else if meta.Stored != nil {
		rawPublicWeb = strings.TrimRight(strings.TrimSpace(meta.Stored.PublicWebURL), "/")
	} else if meta.PublicWebURLSource == "config" {
		rawPublicWeb = meta.EffectivePublicWebURL
	}
	allowed := cfg.AllowedGroups
	if allowed == nil {
		allowed = []string{}
	}
	allowedTools := cfg.AllowedMCPTools
	if allowedTools == nil {
		allowedTools = []string{}
	}
	return map[string]interface{}{
		"enabled":                        cfg.Enabled,
		"active":                         cfg.Enabled && cfg.Secret != "",
		"secret_configured":              cfg.Secret != "",
		"secret_masked":                  maskChatGatewaySecret(cfg.Secret),
		"secret_source":                  meta.SecretSource,
		"public_web_url":                 rawPublicWeb,
		"public_web_url_source":          meta.PublicWebURLSource,
		"effective_public_web_url":       meta.EffectivePublicWebURL,
		"max_active_tasks_per_user":      cfg.MaxActiveTasksPerUser,
		"max_active_uploads_per_group":   cfg.EffectiveMaxActiveUploadsPerGroup(),
		"max_active_tasks_per_group":     cfg.EffectiveMaxActiveTasksPerGroup(),
		"require_confirm_for_squad":      cfg.RequireConfirmForSquad,
		"draft_ttl_minutes":              cfg.DraftTTLMinutes,
		"group_context_enabled":          cfg.IsGroupContextEnabled(),
		"context_window_minutes":         cfg.ContextWindowMinutes,
		"max_upload_size_mb":             cfg.MaxUploadSizeMB,
		"auto_push_precheck_alerts":      cfg.IsPrecheckAlertsEnabled(),
		"allowed_groups":                 allowed,
		"routing_mode":                   cfg.RoutingMode,
		"gateway_model_id":               cfg.GatewayModelID,
		"gateway_model_group":            cfg.GatewayModelGroup,
		"gateway_max_steps":              cfg.GatewayMaxSteps,
		"gateway_tool_protocol":          cfg.GatewayToolProtocol,
		"executor_runtime_id":            cfg.ExecutorRuntimeID,
		"executor_runtime_group":         cfg.ExecutorRuntimeGroup,
		"executor_id":                    cfg.ExecutorID,
		"executor_timeout_sec":           cfg.ExecutorTimeoutSec,
		"executor_fallback_to_builtin":   cfg.ShouldFallbackToBuiltin(),
		"custom_system_prompt":           cfg.CustomSystemPrompt,
		"allowed_mcp_tools":              allowedTools,
		"default_upload_pipeline":        cfg.EffectiveDefaultUploadPipeline(),
		"default_pipeline_squad_id":      cfg.DefaultPipelineSquadID,
		"default_pipeline_agent_id":      cfg.DefaultPipelineAgentID,
		"pipeline_upload_timeout_sec":    cfg.PipelineUploadTimeoutSec,
		"pipeline_report_timeout_sec":    cfg.PipelineReportTimeoutSec,
		"pipeline_diagnose_timeout_sec":  cfg.PipelineDiagnoseTimeoutSec,
		"pipeline_webhook_allowed_hosts": cfg.PipelineWebhookAllowedHosts,
		"group_archive_mode":             cfg.EffectiveGroupArchiveMode(),
		"group_append_groups":            appendGroupsSlice(cfg.GroupAppendGroups),
		"direct_require_tag":             cfg.IsDirectRequireTag(),
		"group_archive_max_size_gb":      cfg.GroupArchiveMaxSizeGB,
		"group_archive_max_appends":      cfg.GroupArchiveMaxAppends,
		"immutable_core_prompt_preview":  immutableIMCoreSystemPrompt(),
		"env_secret_override":            meta.EnvSecretOverride,
		"env_public_web_url_override":    meta.EnvPublicWebOverride,
	}
}

func appendGroupsSlice(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	return in
}

func (s *Server) buildChatGatewayConfigResponse(meta chatGatewayConfigMeta) map[string]interface{} {
	view := buildChatGatewayConfigView(meta)
	models := make([]map[string]interface{}, 0)
	groupSet := make(map[string]struct{})
	aiEnabled := false
	if s.aiSvc != nil {
		aiCfg, _ := s.aiSvc.GetEffectiveConfig("")
		aiEnabled = aiCfg.Enabled
		aiCfg.EnsureModelProfiles()
		for _, p := range aiCfg.Models {
			grp := strings.TrimSpace(p.Group)
			if grp != "" && p.IsEnabled() {
				groupSet[grp] = struct{}{}
			}
			caps := p.Capabilities
			if caps == nil {
				caps = []string{}
			}
			models = append(models, map[string]interface{}{
				"id":           p.ID,
				"name":         p.Name,
				"model":        p.Model,
				"group":        grp,
				"provider":     p.Provider,
				"enabled":      p.IsEnabled(),
				"capabilities": caps,
			})
		}
	}
	groups := make([]string, 0, len(groupSet))
	for g := range groupSet {
		groups = append(groups, g)
	}
	sort.Strings(groups)
	view["available_gateway_models"] = models
	view["available_gateway_groups"] = groups
	view["gateway_ai_enabled"] = aiEnabled
	return view
}

func (s *Server) handleChatGatewayConfig(w http.ResponseWriter, r *http.Request) {
	u, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	if u.Role != "admin" {
		http.Error(w, "仅管理员可管理 IM 聊天网关配置", http.StatusForbidden)
		return
	}

	switch r.Method {
	case http.MethodGet:
		meta := s.effectiveChatGatewayConfigMeta()
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(s.buildChatGatewayConfigResponse(meta))
		return

	case http.MethodPut, http.MethodPost:
		start := time.Now()
		var req struct {
			Enabled                     bool     `json:"enabled"`
			Secret                      string   `json:"secret"`
			ClearSecret                 bool     `json:"clear_secret"`
			PublicWebURL                string   `json:"public_web_url"`
			MaxActiveTasksPerUser       int      `json:"max_active_tasks_per_user"`
			MaxActiveUploadsPerGroup    *int     `json:"max_active_uploads_per_group"`
			MaxActiveTasksPerGroup      *int     `json:"max_active_tasks_per_group"`
			RequireConfirmForSquad      bool     `json:"require_confirm_for_squad"`
			DraftTTLMinutes             int      `json:"draft_ttl_minutes"`
			GroupContextEnabled         *bool    `json:"group_context_enabled"`
			ContextWindowMinutes        int      `json:"context_window_minutes"`
			MaxUploadSizeMB             int      `json:"max_upload_size_mb"`
			AutoPushPrecheckAlerts      *bool    `json:"auto_push_precheck_alerts"`
			AllowedGroups               []string `json:"allowed_groups"`
			RoutingMode                 string   `json:"routing_mode"`
			GatewayModelID              string   `json:"gateway_model_id"`
			GatewayModelGroup           string   `json:"gateway_model_group"`
			GatewayMaxSteps             int      `json:"gateway_max_steps"`
			GatewayToolProtocol         string   `json:"gateway_tool_protocol"`
			ExecutorRuntimeID           string   `json:"executor_runtime_id"`
			ExecutorRuntimeGroup        string   `json:"executor_runtime_group"`
			ExecutorID                  string   `json:"executor_id"`
			ExecutorTimeoutSec          int      `json:"executor_timeout_sec"`
			ExecutorFallbackToBuiltin   *bool    `json:"executor_fallback_to_builtin"`
			CustomSystemPrompt          string   `json:"custom_system_prompt"`
			AllowedMCPTools             []string `json:"allowed_mcp_tools"`
			DefaultUploadPipeline       string   `json:"default_upload_pipeline"`
			DefaultPipelineSquadID      string   `json:"default_pipeline_squad_id"`
			DefaultPipelineAgentID      string   `json:"default_pipeline_agent_id"`
			PipelineUploadTimeoutSec    int      `json:"pipeline_upload_timeout_sec"`
			PipelineReportTimeoutSec    int      `json:"pipeline_report_timeout_sec"`
			PipelineDiagnoseTimeoutSec  int      `json:"pipeline_diagnose_timeout_sec"`
			PipelineWebhookAllowedHosts []string `json:"pipeline_webhook_allowed_hosts"`
			GroupArchiveMode            string   `json:"group_archive_mode"`
			GroupAppendGroups           []string `json:"group_append_groups"`
			DirectRequireTag            *bool    `json:"direct_require_tag"`
			GroupArchiveMaxSizeGB       int      `json:"group_archive_max_size_gb"`
			GroupArchiveMaxAppends      int      `json:"group_archive_max_appends"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "请求参数解析失败: "+err.Error(), http.StatusBadRequest)
			return
		}

		pubURL := strings.TrimRight(strings.TrimSpace(req.PublicWebURL), "/")
		if pubURL != "" && !strings.HasPrefix(pubURL, "http://") && !strings.HasPrefix(pubURL, "https://") {
			http.Error(w, "public_web_url 必须以 http:// 或 https:// 开头", http.StatusBadRequest)
			return
		}

		routingMode := strings.ToLower(strings.TrimSpace(req.RoutingMode))
		if routingMode == "" {
			routingMode = "builtin"
		}
		if routingMode != "builtin" && routingMode != "llm_gateway_mcp" && routingMode != "executor_mcp" {
			http.Error(w, "routing_mode 仅支持 builtin、llm_gateway_mcp 或 executor_mcp", http.StatusBadRequest)
			return
		}
		rawProto := strings.ToLower(strings.TrimSpace(req.GatewayToolProtocol))
		if rawProto != "" && rawProto != "auto" && rawProto != "react_json" && rawProto != "native_tools" {
			http.Error(w, "gateway_tool_protocol 仅支持 auto、react_json 或 native_tools", http.StatusBadRequest)
			return
		}
		gwModelID := strings.TrimSpace(req.GatewayModelID)
		gwModelGroup := strings.TrimSpace(req.GatewayModelGroup)
		gwMaxSteps := clampChatGatewayMaxSteps(req.GatewayMaxSteps)
		gwToolProto := normalizeChatGatewayToolProtocol(rawProto)
		execRTID := strings.TrimSpace(req.ExecutorRuntimeID)
		execRTGroup := strings.TrimSpace(req.ExecutorRuntimeGroup)
		execID := strings.TrimSpace(req.ExecutorID)
		if routingMode == "executor_mcp" && execRTID == "" && execRTGroup == "" {
			http.Error(w, "启用 executor_mcp 路由模式时必须指定 executor_runtime_id 或 executor_runtime_group", http.StatusBadRequest)
			return
		}

		prevMeta := s.effectiveChatGatewayConfigMeta()
		nextSecret := strings.TrimSpace(req.Secret)
		if req.ClearSecret {
			nextSecret = ""
		} else if nextSecret == "" {
			// Preserve previously persisted secret when UI leaves input blank.
			if prevMeta.Stored != nil {
				nextSecret = strings.TrimSpace(prevMeta.Stored.Secret)
			} else if s.cfg != nil {
				nextSecret = strings.TrimSpace(s.cfg.ChatGateway.Secret)
			}
		}

		envSecret := strings.TrimSpace(os.Getenv("CHAT_GATEWAY_SECRET"))
		if req.Enabled && nextSecret == "" && envSecret == "" {
			http.Error(w, "启用 IM 聊天网关前必须配置共享密钥 (secret)", http.StatusBadRequest)
			return
		}

		maxActive := req.MaxActiveTasksPerUser
		if maxActive <= 0 {
			maxActive = 2
		} else if maxActive > 50 {
			maxActive = 50
		}
		draftTTL := req.DraftTTLMinutes
		if draftTTL <= 0 {
			draftTTL = 15
		} else if draftTTL > 1440 {
			draftTTL = 1440
		}
		ctxWindow := req.ContextWindowMinutes
		if ctxWindow <= 0 {
			ctxWindow = 120
		} else if ctxWindow < 10 {
			ctxWindow = 10
		} else if ctxWindow > 1440 {
			ctxWindow = 1440
		}
		maxUploadMB := req.MaxUploadSizeMB
		if maxUploadMB <= 0 {
			maxUploadMB = 2048
		} else if maxUploadMB < 10 {
			maxUploadMB = 10
		} else if maxUploadMB > 20480 {
			maxUploadMB = 20480
		}
		execTimeout := req.ExecutorTimeoutSec
		if execTimeout <= 0 {
			execTimeout = defaultChatExecutorTimeoutSec
		} else if execTimeout < minChatExecutorTimeoutSec {
			execTimeout = minChatExecutorTimeoutSec
		} else if execTimeout > maxChatExecutorTimeoutSec {
			execTimeout = maxChatExecutorTimeoutSec
		}
		execFallback := req.ExecutorFallbackToBuiltin
		if execFallback == nil {
			v := prevMeta.Config.ShouldFallbackToBuiltin()
			execFallback = &v
		}
		customPrompt := strings.TrimSpace(req.CustomSystemPrompt)
		if runes := []rune(customPrompt); len(runes) > maxCustomSystemPrompt {
			customPrompt = string(runes[:maxCustomSystemPrompt])
		}
		var cleanTools []string
		seenTool := make(map[string]struct{})
		for _, t := range req.AllowedMCPTools {
			tt := strings.TrimSpace(t)
			if tt == "" {
				continue
			}
			lowTool := strings.ToLower(tt)
			if _, ok := seenTool[lowTool]; !ok {
				seenTool[lowTool] = struct{}{}
				cleanTools = append(cleanTools, tt)
			}
		}
		grpCtxEnabled := req.GroupContextEnabled
		if grpCtxEnabled == nil {
			v := prevMeta.Config.IsGroupContextEnabled()
			grpCtxEnabled = &v
		}
		precheckEnabled := req.AutoPushPrecheckAlerts
		if precheckEnabled == nil {
			v := prevMeta.Config.IsPrecheckAlertsEnabled()
			precheckEnabled = &v
		}
		var cleanGroups []string
		seenGrp := make(map[string]struct{})
		for _, g := range req.AllowedGroups {
			gt := strings.TrimSpace(g)
			if gt == "" {
				continue
			}
			if _, ok := seenGrp[gt]; !ok {
				seenGrp[gt] = struct{}{}
				cleanGroups = append(cleanGroups, gt)
			}
		}

		defaultUploadPipe := strings.ToLower(strings.TrimSpace(req.DefaultUploadPipeline))
		if defaultUploadPipe == "" {
			defaultUploadPipe = "none"
		}
		if defaultUploadPipe != "none" && defaultUploadPipe != "auto_report" && defaultUploadPipe != "auto_solo" && defaultUploadPipe != "auto_squad" {
			http.Error(w, "default_upload_pipeline 仅支持 none、auto_report、auto_solo 或 auto_squad", http.StatusBadRequest)
			return
		}
		clampInt := func(v, def, minV, maxV int) int {
			if v <= 0 {
				return def
			}
			if v < minV {
				return minV
			}
			if v > maxV {
				return maxV
			}
			return v
		}
		var cleanWebhookHosts []string
		seenHost := make(map[string]struct{})
		for _, h := range req.PipelineWebhookAllowedHosts {
			hh := strings.ToLower(strings.TrimSpace(h))
			if hh == "" {
				continue
			}
			if _, ok := seenHost[hh]; !ok {
				seenHost[hh] = struct{}{}
				cleanWebhookHosts = append(cleanWebhookHosts, hh)
			}
		}

		groupArchiveMode := strings.ToLower(strings.TrimSpace(req.GroupArchiveMode))
		if groupArchiveMode == "" {
			if prevMeta.Stored != nil {
				groupArchiveMode = prevMeta.Config.EffectiveGroupArchiveMode()
			} else {
				groupArchiveMode = "single_append"
			}
		}
		if groupArchiveMode != "single_append" && groupArchiveMode != "allowlist_append" && groupArchiveMode != "legacy_per_message" {
			http.Error(w, "group_archive_mode 仅支持 single_append、allowlist_append 或 legacy_per_message", http.StatusBadRequest)
			return
		}
		var cleanAppendGroups []string
		seenAppendGrp := make(map[string]struct{})
		for _, g := range req.GroupAppendGroups {
			gt := strings.TrimSpace(g)
			if gt == "" {
				continue
			}
			if _, ok := seenAppendGrp[gt]; !ok {
				seenAppendGrp[gt] = struct{}{}
				cleanAppendGroups = append(cleanAppendGroups, gt)
			}
		}
		directRequireTag := req.DirectRequireTag
		if directRequireTag == nil {
			v := prevMeta.Config.IsDirectRequireTag()
			directRequireTag = &v
		}
		maxGroupSizeGB := req.GroupArchiveMaxSizeGB
		if maxGroupSizeGB < 0 {
			maxGroupSizeGB = 0
		} else if maxGroupSizeGB > 1024 {
			maxGroupSizeGB = 1024
		}
		maxGroupAppends := req.GroupArchiveMaxAppends
		if maxGroupAppends < 0 {
			maxGroupAppends = 0
		} else if maxGroupAppends > 1000 {
			maxGroupAppends = 1000
		}

		var maxGroupUploads *int
		if req.MaxActiveUploadsPerGroup != nil {
			v := *req.MaxActiveUploadsPerGroup
			if v < 0 {
				v = 0
			} else if v > 50 {
				v = 50
			}
			maxGroupUploads = &v
		} else if prevMeta.Stored != nil && prevMeta.Stored.MaxActiveUploadsPerGroup != nil {
			v := *prevMeta.Stored.MaxActiveUploadsPerGroup
			maxGroupUploads = &v
		}
		var maxGroupTasks *int
		if req.MaxActiveTasksPerGroup != nil {
			v := *req.MaxActiveTasksPerGroup
			if v < 0 {
				v = 0
			} else if v > 50 {
				v = 50
			}
			maxGroupTasks = &v
		} else if prevMeta.Stored != nil && prevMeta.Stored.MaxActiveTasksPerGroup != nil {
			v := *prevMeta.Stored.MaxActiveTasksPerGroup
			maxGroupTasks = &v
		}

		toSave := &model.ChatGatewayConfig{
			Enabled:                     req.Enabled,
			Secret:                      nextSecret,
			PublicWebURL:                pubURL,
			MaxActiveTasksPerUser:       maxActive,
			MaxActiveUploadsPerGroup:    maxGroupUploads,
			MaxActiveTasksPerGroup:      maxGroupTasks,
			RequireConfirmForSquad:      req.RequireConfirmForSquad,
			DraftTTLMinutes:             draftTTL,
			GroupContextEnabled:         grpCtxEnabled,
			ContextWindowMinutes:        ctxWindow,
			MaxUploadSizeMB:             maxUploadMB,
			AutoPushPrecheckAlerts:      precheckEnabled,
			AllowedGroups:               cleanGroups,
			RoutingMode:                 routingMode,
			GatewayModelID:              gwModelID,
			GatewayModelGroup:           gwModelGroup,
			GatewayMaxSteps:             gwMaxSteps,
			GatewayToolProtocol:         gwToolProto,
			ExecutorRuntimeID:           execRTID,
			ExecutorRuntimeGroup:        execRTGroup,
			ExecutorID:                  execID,
			ExecutorTimeoutSec:          execTimeout,
			ExecutorFallbackToBuiltin:   execFallback,
			CustomSystemPrompt:          customPrompt,
			AllowedMCPTools:             cleanTools,
			DefaultUploadPipeline:       defaultUploadPipe,
			DefaultPipelineSquadID:      strings.TrimSpace(req.DefaultPipelineSquadID),
			DefaultPipelineAgentID:      strings.TrimSpace(req.DefaultPipelineAgentID),
			PipelineUploadTimeoutSec:    clampInt(req.PipelineUploadTimeoutSec, defaultPipelineUploadTimeoutSec, 60, 7200),
			PipelineReportTimeoutSec:    clampInt(req.PipelineReportTimeoutSec, defaultPipelineReportTimeoutSec, 60, 7200),
			PipelineDiagnoseTimeoutSec:  clampInt(req.PipelineDiagnoseTimeoutSec, defaultPipelineDiagnoseTimeoutSec, 60, 86400),
			PipelineWebhookAllowedHosts: cleanWebhookHosts,
			GroupArchiveMode:            groupArchiveMode,
			GroupAppendGroups:           cleanAppendGroups,
			DirectRequireTag:            directRequireTag,
			GroupArchiveMaxSizeGB:       maxGroupSizeGB,
			GroupArchiveMaxAppends:      maxGroupAppends,
		}
		if err := s.store.SaveChatGatewayConfig(toSave); err != nil {
			http.Error(w, "保存配置失败: "+err.Error(), http.StatusInternalServerError)
			return
		}

		meta := s.effectiveChatGatewayConfigMeta()
		s.RecordAuditLog(r, u, "系统配置", "更新 IM 聊天网关", "chat_gateway",
			fmt.Sprintf("更新 IM 聊天网关配置 (enabled=%v, mode=%s, gw_model=%s, gw_group=%s, max_active=%d, confirm_squad=%v, ttl=%dm, ctx=%v/%dm, max_upload=%dMB, precheck=%v)",
				toSave.Enabled, toSave.RoutingMode, toSave.GatewayModelID, toSave.GatewayModelGroup, toSave.MaxActiveTasksPerUser, toSave.RequireConfirmForSquad, toSave.DraftTTLMinutes,
				toSave.IsGroupContextEnabled(), toSave.ContextWindowMinutes, toSave.MaxUploadSizeMB, toSave.IsPrecheckAlertsEnabled()),
			"密钥变更已脱敏记录", "success", "", time.Since(start).Milliseconds())

		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(s.buildChatGatewayConfigResponse(meta))
		return

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
}

func (s *Server) authenticateChatGateway(r *http.Request) error {
	cfg := s.effectiveChatGatewayConfig()
	if !cfg.Enabled || cfg.Secret == "" {
		return newAgentError(http.StatusServiceUnavailable, "chat_gateway_disabled", "Chat gateway is not configured (set chat_gateway.secret or CHAT_GATEWAY_SECRET)")
	}
	provided := strings.TrimSpace(r.Header.Get("X-Chat-Gateway-Secret"))
	if provided == "" {
		auth := strings.TrimSpace(r.Header.Get("Authorization"))
		if strings.HasPrefix(strings.ToLower(auth), "bearer ") {
			provided = strings.TrimSpace(auth[7:])
		}
	}
	if provided == "" || subtle.ConstantTimeCompare([]byte(provided), []byte(cfg.Secret)) != 1 {
		return newAgentError(http.StatusUnauthorized, "unauthorized", "无效的 Chat Gateway 凭证")
	}
	return nil
}

func (s *Server) resolveChatUser(senderID string) (*model.User, error) {
	senderID = strings.TrimSpace(senderID)
	if senderID == "" {
		return nil, newAgentError(http.StatusBadRequest, "missing_sender", "sender_id is required")
	}
	var found *model.User
	if u, err := s.store.GetUserByUsername(senderID); err == nil && u != nil {
		found = u
	} else if users, err := s.store.ListUsers(); err == nil {
		needle := strings.ToLower(senderID)
		for _, u := range users {
			if strings.ToLower(strings.TrimSpace(u.Username)) == needle || (u.Email != "" && strings.ToLower(strings.TrimSpace(u.Email)) == needle) {
				found = u
				break
			}
		}
	}
	if found == nil {
		return nil, newAgentError(http.StatusForbidden, "user_not_found", fmt.Sprintf("未在本系统中找到用户 %q，请确认内部聊天软件账号与平台用户名一致", senderID))
	}
	if found.Status != "active" || found.Role == "guest" {
		return nil, newAgentError(http.StatusForbidden, "user_forbidden", fmt.Sprintf("用户 %q 当前状态不可通过群聊调用分析能力", found.Username))
	}
	return found, nil
}

func (s *Server) notifyChatOutbound() {
	s.chatOutboundMu.Lock()
	if s.chatOutboundCh != nil {
		close(s.chatOutboundCh)
		s.chatOutboundCh = nil
	}
	s.chatOutboundMu.Unlock()
}

func (s *Server) waitChatOutboundNotify() <-chan struct{} {
	s.chatOutboundMu.Lock()
	defer s.chatOutboundMu.Unlock()
	if s.chatOutboundCh == nil {
		s.chatOutboundCh = make(chan struct{})
	}
	return s.chatOutboundCh
}

func (s *Server) ensureArchiveShareURL(archiveID, createdBy string) string {
	base := s.effectiveChatGatewayConfig().PublicWebURL
	archiveID = strings.TrimSpace(archiveID)
	if base == "" || archiveID == "" {
		return ""
	}
	if s.store != nil {
		if existing := s.store.FindArchiveShareLink(archiveID); existing != nil && existing.ID != "" {
			return fmt.Sprintf("%s/?archive_id=%s&share=%s", base, url.QueryEscape(archiveID), url.QueryEscape(existing.ID))
		}
		tokenBytes := make([]byte, 16)
		if _, err := rand.Read(tokenBytes); err == nil {
			shareID := "sh_" + hex.EncodeToString(tokenBytes)
			if createdBy == "" {
				createdBy = "im-bot"
			}
			share := &model.ShareLink{
				ID:        shareID,
				ArchiveID: archiveID,
				CreatedBy: createdBy,
				CreatedAt: time.Now(),
			}
			if err := s.store.SaveShareLink(share); err == nil {
				return fmt.Sprintf("%s/?archive_id=%s&share=%s", base, url.QueryEscape(archiveID), url.QueryEscape(shareID))
			}
		}
	}
	return fmt.Sprintf("%s/?archive_id=%s", base, url.QueryEscape(archiveID))
}

func (s *Server) ensureJobShareURL(jobID, archiveID, createdBy string) string {
	base := s.effectiveChatGatewayConfig().PublicWebURL
	jobID = strings.TrimSpace(jobID)
	archiveID = strings.TrimSpace(archiveID)
	if base == "" || jobID == "" {
		return ""
	}
	shareID, resolvedArchiveID := s.ensureJobShareToken(jobID, archiveID, createdBy)
	if shareID != "" {
		if resolvedArchiveID != "" {
			return fmt.Sprintf("%s/?archive_id=%s&job_id=%s&share=%s", base, url.QueryEscape(resolvedArchiveID), url.QueryEscape(jobID), url.QueryEscape(shareID))
		}
		return fmt.Sprintf("%s/?job_id=%s&share=%s", base, url.QueryEscape(jobID), url.QueryEscape(shareID))
	}
	if archiveID != "" {
		return fmt.Sprintf("%s/?archive_id=%s&job_id=%s", base, url.QueryEscape(archiveID), url.QueryEscape(jobID))
	}
	return fmt.Sprintf("%s/?job_id=%s", base, url.QueryEscape(jobID))
}

func (s *Server) chatWebURL(kind, id string) string {
	base := s.effectiveChatGatewayConfig().PublicWebURL
	if base == "" || id == "" {
		return ""
	}
	switch kind {
	case "job":
		return s.ensureJobShareURL(id, "", "im-bot")
	case "archive":
		return s.ensureArchiveShareURL(id, "im-bot")
	default:
		return base
	}
}

func (s *Server) handleChatArchiveUpload(w http.ResponseWriter, r *http.Request) {
	if err := s.authenticateChatGateway(r); err != nil {
		writeAgentError(w, err)
		return
	}
	if r.Method != http.MethodPost {
		writeAgentJSON(w, http.StatusMethodNotAllowed, map[string]string{"code": "method_not_allowed", "error": "Method not allowed"})
		return
	}
	senderID := strings.TrimSpace(r.Header.Get("X-Chat-Sender-ID"))
	if senderID == "" {
		senderID = strings.TrimSpace(r.FormValue("sender_id"))
	}
	u, err := s.resolveChatUser(senderID)
	if err != nil {
		writeAgentError(w, err)
		return
	}
	ch := firstNonEmpty(strings.TrimSpace(r.Header.Get("X-Chat-Channel")), "internal")
	groupID := strings.TrimSpace(r.Header.Get("X-Chat-Group-ID"))
	groupName := decodeChatGroupName(r)
	chatType := decodeChatType(r)
	isDirect := model.IsDirectChatTarget(chatType, groupID)
	cfg := s.effectiveChatGatewayConfig()
	autoGenerateTag := !(isDirect && cfg.IsDirectRequireTag())

	if !isDirect && groupID != "" {
		actionID := strings.TrimSpace(r.Header.Get("X-Chat-Action-ID"))
		slotTok, conflictMsg, _ := s.reserveGroupUploadSlot(ch, groupID, u.Username, "http_upload", actionID, cfg, true)
		if conflictMsg != "" {
			writeAgentJSON(w, http.StatusTooManyRequests, map[string]string{
				"code":  "rate_limited",
				"error": conflictMsg,
			})
			return
		}
		if slotTok != "" {
			defer s.releaseGroupUploadSlot(ch, groupID, slotTok)
		}
	}

	capW := newChatUploadResponseCapture()
	s.handleUploadArchiveForUser(capW, r, u, autoGenerateTag, true)
	for k, vals := range capW.header {
		for _, v := range vals {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(capW.status)
	_, _ = w.Write(capW.buf.Bytes())

	if capW.status >= 200 && capW.status < 300 && s.store != nil {
		var arc model.LogArchive
		if json.Unmarshal(capW.buf.Bytes(), &arc) == nil && arc.ID != "" {
			if groupName == "" {
				groupName = decodeChatGroupName(r)
			}
			threadID := strings.TrimSpace(r.Header.Get("X-Chat-Thread-ID"))
			replyTo := strings.TrimSpace(r.Header.Get("X-Chat-Reply-To"))
			fileKey := strings.TrimSpace(r.Header.Get("X-Chat-File-Key"))
			fileSHA := strings.TrimSpace(r.Header.Get("X-Chat-File-SHA256"))
			_ = s.store.SaveChatFileUpload(&model.ChatFileUploadRecord{
				Channel:          ch,
				GroupID:          groupID,
				ThreadID:         threadID,
				ReplyToMessageID: replyTo,
				Owner:            u.Username,
				IMFileKey:        fileKey,
				SHA256:           fileSHA,
				Filename:         arc.Filename,
				ArchiveID:        arc.ID,
				CreatedAt:        time.Now().UTC(),
			})
			if !isDirect && groupID != "" && cfg.ShouldAppendGroupArchive(groupID) {
				s.recordGroupArchiveBinding(ch, groupID, groupName, &arc, false)
			}
			if arc.HasReport {
				if rep, rErr := s.store.GetReport(arc.ID); rErr == nil && rep != nil {
					s.maybePublishChatArchivePrecheckAlert(&arc, rep)
				}
			}
		}
	}
}

func (s *Server) handleChatAck(w http.ResponseWriter, r *http.Request) {
	if err := s.authenticateChatGateway(r); err != nil {
		writeAgentError(w, err)
		return
	}
	if r.Method != http.MethodPost {
		writeAgentJSON(w, http.StatusMethodNotAllowed, map[string]string{"code": "method_not_allowed", "error": "Method not allowed"})
		return
	}
	var req model.ChatAckRequest
	if err := decodeAgentJSON(w, r, &req); err != nil {
		writeAgentError(w, err)
		return
	}
	req.Channel = strings.TrimSpace(req.Channel)
	if req.Channel == "" {
		req.Channel = "internal"
	}
	req.GroupID = strings.TrimSpace(req.GroupID)
	req.BotMessageID = strings.TrimSpace(req.BotMessageID)
	if req.GroupID == "" || req.BotMessageID == "" {
		writeAgentJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_request", "error": "group_id and bot_message_id are required"})
		return
	}
	if strings.TrimSpace(req.BindingID) != "" {
		rec, err := s.store.BindChatBotMessage(req.BindingID, req.Channel, req.GroupID, req.BotMessageID)
		if err != nil {
			writeAgentError(w, newAgentError(http.StatusNotFound, "binding_not_found", err.Error()))
			return
		}
		writeAgentJSON(w, http.StatusOK, map[string]interface{}{"ok": true, "binding": rec})
		return
	}
	if strings.TrimSpace(req.JobID) == "" && strings.TrimSpace(req.DraftID) == "" {
		writeAgentJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_request", "error": "binding_id, job_id, or draft_id is required"})
		return
	}
	rec := &model.ChatBindingRecord{
		ID:           diagnosis.ID("cbind-"),
		Channel:      req.Channel,
		GroupID:      req.GroupID,
		ThreadID:     strings.TrimSpace(req.ThreadID),
		BotMessageID: req.BotMessageID,
		JobID:        strings.TrimSpace(req.JobID),
		DraftID:      strings.TrimSpace(req.DraftID),
		Owner:        strings.TrimSpace(req.Owner),
		CreatedAt:    time.Now().UTC(),
	}
	if err := s.store.SaveChatBinding(rec); err != nil {
		writeAgentError(w, err)
		return
	}
	writeAgentJSON(w, http.StatusOK, map[string]interface{}{"ok": true, "binding": rec})
}

func (s *Server) handleChatOutboundStream(w http.ResponseWriter, r *http.Request) {
	if err := s.authenticateChatGateway(r); err != nil {
		writeAgentError(w, err)
		return
	}
	if r.Method != http.MethodGet {
		writeAgentJSON(w, http.StatusMethodNotAllowed, map[string]string{"code": "method_not_allowed", "error": "Method not allowed"})
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeAgentJSON(w, http.StatusInternalServerError, map[string]string{"code": "streaming_unsupported", "error": "Streaming unsupported"})
		return
	}

	var afterSeq uint64
	rawCursor := strings.TrimSpace(r.URL.Query().Get("after_seq"))
	if rawCursor == "" {
		rawCursor = strings.TrimSpace(r.Header.Get("Last-Event-ID"))
	}
	if rawCursor != "" {
		if v, err := strconv.ParseUint(rawCursor, 10, 64); err == nil {
			afterSeq = v
		}
	}
	channel := strings.TrimSpace(r.URL.Query().Get("channel"))

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	_, _ = fmt.Fprintf(w, ": connected\n\n")
	flusher.Flush()

	sendPending := func() {
		events, err := s.store.ListChatOutboundEventsAfter(afterSeq, channel, 200)
		if err != nil {
			return
		}
		for _, ev := range events {
			raw, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			_, _ = fmt.Fprintf(w, "id: %d\nevent: outbound\ndata: %s\n\n", ev.Seq, string(raw))
			afterSeq = ev.Seq
		}
		if len(events) > 0 {
			flusher.Flush()
		}
	}

	rpcCh, unsubRPC := s.registerChatRPCSubscriber(channel)
	defer unsubRPC()

	sendPending()
	ticker := time.NewTicker(25 * time.Second)
	defer ticker.Stop()

	for {
		notifyCh := s.waitChatOutboundNotify()
		sendPending()
		select {
		case <-r.Context().Done():
			return
		case <-s.ServerContext().Done():
			return
		case <-notifyCh:
			sendPending()
		case rpcReq := <-rpcCh:
			if raw, err := json.Marshal(rpcReq); err == nil {
				_, _ = fmt.Fprintf(w, "event: bridge_rpc\ndata: %s\n\n", string(raw))
				flusher.Flush()
			}
		case <-ticker.C:
			_, _ = fmt.Fprintf(w, ": keepalive\n\n")
			flusher.Flush()
		}
	}
}

func (s *Server) handleChatInbound(w http.ResponseWriter, r *http.Request) {
	if err := s.authenticateChatGateway(r); err != nil {
		writeAgentError(w, err)
		return
	}
	if r.Method != http.MethodPost {
		writeAgentJSON(w, http.StatusMethodNotAllowed, map[string]string{"code": "method_not_allowed", "error": "Method not allowed"})
		return
	}
	var req model.ChatInboundRequest
	if err := decodeAgentJSON(w, r, &req); err != nil {
		writeAgentError(w, err)
		return
	}
	req.Channel = strings.TrimSpace(req.Channel)
	if req.Channel == "" {
		req.Channel = "internal"
	}
	req.GroupID = strings.TrimSpace(req.GroupID)
	req.ThreadID = strings.TrimSpace(req.ThreadID)
	req.MessageID = strings.TrimSpace(req.MessageID)
	req.ReplyToMessageID = strings.TrimSpace(req.ReplyToMessageID)
	req.SenderID = strings.TrimSpace(req.SenderID)
	if req.GroupID == "" || req.MessageID == "" || req.SenderID == "" {
		writeAgentJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_request", "error": "group_id, message_id, and sender_id are required"})
		return
	}

	// Noise gate: group chats require explicit @mention or reply to bot; direct (1:1) chats always pass through.
	if !req.IsDirectChat() && !req.Mentioned && req.ReplyToMessageID == "" {
		writeAgentJSON(w, http.StatusOK, model.ChatInboundResponse{OK: true, Ignored: true, Action: "ignored"})
		return
	}

	if !req.IsDirectChat() && !s.effectiveChatGatewayConfig().IsGroupAllowed(req.GroupID) {
		writeAgentJSON(w, http.StatusOK, model.ChatInboundResponse{OK: true, Ignored: true, Action: "ignored"})
		return
	}

	if cached, err := s.store.GetChatInboundDedup(req.Channel, req.MessageID); err == nil && cached != nil {
		dup := *cached
		dup.Deduplicated = true
		writeAgentJSON(w, http.StatusOK, dup)
		return
	}

	u, err := s.resolveChatUser(req.SenderID)
	if err != nil {
		resp := model.ChatInboundResponse{
			OK:             true,
			Action:         "denied",
			ReplyText:      err.Error(),
			MentionUserIDs: []string{req.SenderID},
		}
		s.recordIMActionAudit(model.IMActionAuditLog{
			Channel:     firstNonEmpty(req.Channel, "im"),
			GroupID:     req.GroupID,
			ThreadID:    req.ThreadID,
			MessageID:   req.MessageID,
			SenderID:    req.SenderID,
			Username:    req.SenderID,
			RoutingMode: "auth",
			Category:    "control",
			Action:      "user_denied",
			Summary:     err.Error(),
			Status:      "denied",
			ErrorMsg:    err.Error(),
		})
		_ = s.store.SaveChatInboundDedup(req.Channel, req.MessageID, &resp)
		writeAgentJSON(w, http.StatusOK, resp)
		return
	}

	var resp model.ChatInboundResponse
	text := stripLeadingMentions(req.Text)
	startTime := time.Now()

	// Path A: resolve bound draft or job reply (exact quote -> quoted task ID -> thread -> single blocked auto-match).
	if binding, autoMatched, disambiguate := s.resolveChatJobBinding(u, req, text); disambiguate != nil {
		s.auditIMInboundResponse(req, u, "task_disambiguate", *disambiguate, time.Since(startTime).Milliseconds())
		if r.Context().Err() == nil {
			_ = s.store.SaveChatInboundDedup(req.Channel, req.MessageID, disambiguate)
		}
		writeAgentJSON(w, http.StatusOK, *disambiguate)
		return
	} else if binding != nil {
		resp = s.handleBoundChatReplyWithMatch(r.Context(), u, req, binding, text, autoMatched)
		routeTag := "draft_reply"
		if autoMatched {
			routeTag = "auto_bound_reply"
		}
		s.auditIMInboundResponse(req, u, routeTag, resp, time.Since(startTime).Milliseconds())
		s.recordChatSessionTurn(req, text, resp, nil)
		if r.Context().Err() == nil {
			_ = s.store.SaveChatInboundDedup(req.Channel, req.MessageID, &resp)
		}
		writeAgentJSON(w, http.StatusOK, resp)
		return
	}

	// Path B: new group command or natural-language prompt.
	routingMode := s.effectiveChatGatewayConfig().RoutingMode
	if strings.HasPrefix(strings.TrimSpace(text), "/") {
		routingMode = "l0_command"
	}
	resp = s.handleNewChatRequest(r.Context(), u, req, text)
	s.auditIMInboundResponse(req, u, routingMode, resp, time.Since(startTime).Milliseconds())
	s.recordChatSessionTurn(req, text, resp, nil)
	if r.Context().Err() == nil {
		_ = s.store.SaveChatInboundDedup(req.Channel, req.MessageID, &resp)
	}
	writeAgentJSON(w, http.StatusOK, resp)
}

func isChatMentionSpace(r rune) bool {
	return unicode.IsSpace(r) || r == '\u2005' || r == '\u00a0' || r == '\u3000' || r == '\u200b' || r == '\ufeff'
}

func stripLeadingMentions(text string) string {
	t := strings.TrimFunc(text, isChatMentionSpace)
	for strings.HasPrefix(t, "@") {
		rest := t[1:]
		idx := strings.IndexFunc(rest, isChatMentionSpace)
		if idx < 0 {
			if rest != "" && !strings.ContainsRune(rest, '@') {
				return ""
			}
			break
		}
		if idx == 0 {
			break
		}
		if strings.ContainsRune(rest[:idx], '@') {
			break
		}
		t = strings.TrimLeftFunc(rest[idx:], isChatMentionSpace)
	}
	return strings.TrimFunc(t, isChatMentionSpace)
}

func trimChatConfirmPunctuation(t string) string {
	return strings.TrimFunc(t, func(r rune) bool {
		if isChatMentionSpace(r) {
			return true
		}
		switch r {
		case '。', '.', '！', '!', '，', ',', '？', '?', '；', ';', '“', '”', '"', '\'', '「', '」':
			return true
		}
		return false
	})
}

func isConfirmText(t string) bool {
	norm := strings.ToLower(trimChatConfirmPunctuation(t))
	if norm == "" {
		return false
	}
	switch norm {
	case "确认", "确定", "好", "好的", "是", "是的", "同意", "批准", "允许", "开始", "执行", "跑吧", "继续",
		"ok", "okay", "yes", "y", "confirm", "confirmed", "approve", "run", "go",
		"确认执行", "确认删除", "确定删除", "确认操作", "确认清理", "确认继续", "确认开始", "好的确认", "是的确认":
		return true
	}
	if len([]rune(norm)) <= 12 && (strings.HasPrefix(norm, "确认") || strings.HasPrefix(norm, "确定")) {
		for _, neg := range []string{"不", "别", "取消", "暂", "等", "否", "算了", "no", "not", "cancel"} {
			if strings.Contains(norm, neg) {
				return false
			}
		}
		return true
	}
	return false
}

func isCancelWord(t string) bool {
	switch strings.ToLower(trimChatConfirmPunctuation(t)) {
	case "取消", "算了", "停止", "终止", "放弃", "不跑了", "cancel", "stop", "abort", "no", "n":
		return true
	}
	return false
}

var optionIndexRe = regexp.MustCompile(`^(?:选|选择|第)?\s*(\d+)\s*(?:个|项|号)?$`)

func parseOptionIndex(t string) int {
	m := optionIndexRe.FindStringSubmatch(strings.TrimSpace(t))
	if len(m) != 2 {
		return 0
	}
	n, err := strconv.Atoi(m[1])
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

func (s *Server) countActiveTasksForUser(username string) int {
	jobs, err := s.store.ListDiagnoses()
	if err != nil {
		return 0
	}
	count := 0
	for _, j := range jobs {
		if j.Owner != username || len(j.Issues) == 0 {
			continue
		}
		switch j.Issues[0].Status {
		case "todo", "in_progress":
			count++
		}
	}
	return count
}

func (s *Server) createAndBindChatTask(u *model.User, req model.ChatInboundRequest, kind, squadID, agentID, archiveID, title, description, workflowType string) model.ChatInboundResponse {
	cfg := s.effectiveChatGatewayConfig()
	if active := s.countActiveTasksForUser(u.Username); active >= cfg.MaxActiveTasksPerUser {
		return model.ChatInboundResponse{
			OK:             true,
			Action:         "rate_limited",
			ReplyText:      fmt.Sprintf("你当前已有 %d 个进行中的诊断任务（上限 %d），请等待完成后再发起或先取消旧任务。", active, cfg.MaxActiveTasksPerUser),
			MentionUserIDs: []string{req.SenderID},
		}
	}
	title = strings.TrimSpace(title)
	if title == "" {
		title = truncateChatText(description, 80)
	}
	if title == "" {
		title = "群聊日志诊断任务"
	}
	idemKey := fmt.Sprintf("chat:%s:%s", req.Channel, req.MessageID)
	if len(idemKey) > 128 {
		idemKey = idemKey[:128]
	}
	isGroup := !req.IsDirectChat() && strings.TrimSpace(req.GroupID) != ""
	if isGroup {
		s.chatGroupSlotMu.Lock()
		if conflictMsg, ok := s.checkGroupDiagnosisSlot(req.Channel, req.GroupID, cfg); !ok {
			s.chatGroupSlotMu.Unlock()
			return model.ChatInboundResponse{
				OK:             true,
				Action:         "rate_limited",
				ReplyText:      conflictMsg,
				MentionUserIDs: []string{req.SenderID},
			}
		}
	}
	job, reused, err := s.agentCreateTask(u, agentCreateTaskRequest{
		Kind:              kind,
		SquadID:           squadID,
		AgentID:           agentID,
		ArchiveID:         archiveID,
		Title:             title,
		Description:       description,
		WorkflowType:      workflowType,
		IdempotencyKey:    idemKey,
		TriggerSource:     "chat_gateway",
		ExternalChannel:   req.Channel,
		ExternalGroupID:   req.GroupID,
		ExternalThreadID:  req.ThreadID,
		ExternalMessageID: req.MessageID,
	})
	if isGroup {
		s.chatGroupSlotMu.Unlock()
	}
	if err != nil {
		return model.ChatInboundResponse{
			OK:             true,
			Action:         "error",
			ReplyText:      "创建任务失败：" + err.Error(),
			MentionUserIDs: []string{req.SenderID},
		}
	}
	bindingID := diagnosis.ID("cbind-")
	_ = s.store.SaveChatBinding(&model.ChatBindingRecord{
		ID:        bindingID,
		Channel:   req.Channel,
		GroupID:   req.GroupID,
		ThreadID:  req.ThreadID,
		JobID:     job.ID,
		Owner:     u.Username,
		CreatedAt: time.Now().UTC(),
	})
	webURL := s.chatWebURL("job", job.ID)
	label := "小队诊断任务"
	if job.IsSolo() {
		label = "Solo 专家任务"
	}
	note := "已受理并入队"
	if reused {
		note = "命中幂等去重，返回已有任务"
	}
	reply := fmt.Sprintf("[%s] %s（发起人：@%s）\n标题：%s\n状态：排队中，完成后我会在此回传摘要。\n可直接引用本消息发送补充说明或“取消”。", job.ID, label+" · "+note, u.Username, title)
	if webURL != "" {
		reply += "\n详情：" + webURL
	}
	return model.ChatInboundResponse{
		OK:             true,
		Action:         "task_created",
		ReplyText:      reply,
		JobID:          job.ID,
		BindingID:      bindingID,
		WebURL:         webURL,
		MentionUserIDs: []string{req.SenderID},
	}
}

// createAndBindChatTaskOrDefer creates a diagnosis job immediately when the archive is ready,
// or defers execution into a persistent chat pipeline if the archive is still extracting.
func (s *Server) createAndBindChatTaskOrDefer(u *model.User, req model.ChatInboundRequest, kind, squadID, agentID, archiveID, title, description, workflowType string) model.ChatInboundResponse {
	if archiveID != "" {
		preset := "upload_and_solo"
		if strings.EqualFold(kind, "squad") || (squadID != "" && agentID == "") {
			preset = "upload_and_squad"
		}
		if resp, handled := s.deferFollowUpIfArchiveNotReady(u, req, archiveID, preset, squadID, agentID, workflowType, title, description, "", ""); handled {
			return resp
		}
	}
	return s.createAndBindChatTask(u, req, kind, squadID, agentID, archiveID, title, description, workflowType)
}

func (s *Server) createDraftWithBinding(u *model.User, req model.ChatInboundRequest, draft *model.ChatPendingDraft, replyText string) model.ChatInboundResponse {
	cfg := s.effectiveChatGatewayConfig()
	if draft.ID == "" {
		draft.ID = diagnosis.ID("cdraft-")
	}
	now := time.Now().UTC()
	draft.Channel = req.Channel
	draft.GroupID = req.GroupID
	draft.ThreadID = req.ThreadID
	draft.Owner = u.Username
	draft.MessageID = req.MessageID
	draft.CreatedAt = now
	draft.ExpiresAt = now.Add(time.Duration(cfg.DraftTTLMinutes) * time.Minute)
	_ = s.store.SaveChatDraft(draft)

	bindingID := diagnosis.ID("cbind-")
	_ = s.store.SaveChatBinding(&model.ChatBindingRecord{
		ID:        bindingID,
		Channel:   req.Channel,
		GroupID:   req.GroupID,
		ThreadID:  req.ThreadID,
		DraftID:   draft.ID,
		Owner:     u.Username,
		CreatedAt: now,
	})
	return model.ChatInboundResponse{
		OK:             true,
		Action:         draft.Kind,
		ReplyText:      replyText,
		DraftID:        draft.ID,
		BindingID:      bindingID,
		MentionUserIDs: []string{req.SenderID},
	}
}

func (s *Server) handleBoundChatReply(ctx context.Context, u *model.User, req model.ChatInboundRequest, binding *model.ChatBindingRecord, text string) model.ChatInboundResponse {
	return s.handleBoundChatReplyWithMatch(ctx, u, req, binding, text, false)
}

func (s *Server) handleBoundChatReplyWithMatch(ctx context.Context, u *model.User, req model.ChatInboundRequest, binding *model.ChatBindingRecord, text string, autoMatched bool) model.ChatInboundResponse {
	// 1. Reply to a pending draft (confirmation or clarification).
	if binding.DraftID != "" {
		draft, err := s.store.GetChatDraft(binding.DraftID)
		if err != nil || draft == nil {
			return model.ChatInboundResponse{OK: true, Action: "draft_expired", ReplyText: "该待确认请求已处理或已过期，请重新 @我 发起。", MentionUserIDs: []string{req.SenderID}}
		}
		if !draft.ExpiresAt.IsZero() && time.Now().UTC().After(draft.ExpiresAt) {
			_ = s.store.DeleteChatDraft(draft.ID)
			return model.ChatInboundResponse{OK: true, Action: "draft_expired", ReplyText: "该待确认请求已超时失效，请重新 @我 发起。", MentionUserIDs: []string{req.SenderID}}
		}
		if u.Role != model.RoleAdmin && u.Username != draft.Owner {
			return model.ChatInboundResponse{
				OK:             true,
				Action:         "forbidden",
				ReplyText:      fmt.Sprintf("该请求由 @%s 发起，请由 @%s 或管理员回复确认。", draft.Owner, draft.Owner),
				MentionUserIDs: []string{req.SenderID},
			}
		}
		if isCancelWord(text) {
			_ = s.store.DeleteChatDraft(draft.ID)
			s.deleteDuplicatePendingDrafts(draft)
			return model.ChatInboundResponse{OK: true, Action: "draft_cancelled", ReplyText: "已取消本次待发起的任务。", MentionUserIDs: []string{req.SenderID}}
		}
		if draft.Kind == "collect_symptom" {
			pipeID := ""
			if draft.ToolArgs != nil {
				if v, ok := draft.ToolArgs["pipeline_id"].(string); ok {
					pipeID = strings.TrimSpace(v)
				}
			}
			if isCancelWord(text) {
				_ = s.store.DeleteChatDraft(draft.ID)
				if pipeID != "" {
					_, _ = s.cancelChatPipeline(u, pipeID)
					return model.ChatInboundResponse{OK: true, Action: "pipeline_cancelled", PipelineID: pipeID, ReplyText: fmt.Sprintf("🚫 流水线 [%s] 已取消。", pipeID), MentionUserIDs: []string{req.SenderID}}
				}
				return model.ChatInboundResponse{OK: true, Action: "draft_cancelled", DraftID: draft.ID, ReplyText: "已取消本次分析请求。", MentionUserIDs: []string{req.SenderID}}
			}
			symptom := resolveSymptomDraftChoice(draft, text)
			if strings.TrimSpace(symptom) == "" {
				return model.ChatInboundResponse{OK: true, Action: "symptom_required", DraftID: draft.ID, PipelineID: pipeID, ReplyText: "请补充 1 句话故障现象/时间窗/节点，或回复「全局体检」/「跳过」。", MentionUserIDs: []string{req.SenderID}}
			}
			_ = s.store.DeleteChatDraft(draft.ID)
			if pipeID != "" {
				p, pErr := s.store.GetChatPipeline(pipeID)
				if pErr != nil || p == nil {
					return model.ChatInboundResponse{OK: true, Action: "not_found", ReplyText: fmt.Sprintf("关联流水线 %s 不存在。", pipeID), MentionUserIDs: []string{req.SenderID}}
				}
				p.Description = symptom
				p.Title = firstNonEmpty(p.Title, truncateChatText(symptom, 60))
				p.DraftID = ""
				p.Status = "running"
				if p.CurrentStepIndex < len(p.Steps) {
					p.Steps[p.CurrentStepIndex].Status = "pending"
				}
				_ = s.store.SaveChatPipeline(p)
				s.advanceChatPipeline(p, nil)
				p, _ = s.store.GetChatPipeline(pipeID)
				return model.ChatInboundResponse{
					OK:             true,
					Action:         "pipeline_started",
					PipelineID:     pipeID,
					JobID:          p.JobID,
					ReplyText:      fmt.Sprintf("✅ 已收到排查目标，流水线 [%s] 继续执行。\n%s", pipeID, formatChatPipelineStatus(p)),
					MentionUserIDs: []string{req.SenderID},
				}
			}
			kind := firstNonEmpty(draft.Action, "squad")
			title := firstNonEmpty(draft.Title, truncateChatText(symptom, 60))
			return s.createAndBindChatTaskOrDefer(u, req, kind, draft.SquadID, draft.AgentID, draft.ArchiveID, title, symptom, draft.WorkflowType)
		}
		if draft.Kind == "confirm_squad" {
			if isConfirmText(text) {
				_ = s.store.DeleteChatDraft(draft.ID)
				s.deleteDuplicatePendingDrafts(draft)
				reqCopy := req
				reqCopy.MessageID = draft.MessageID + ":confirm"
				return s.createAndBindChatTaskOrDefer(u, reqCopy, "squad", draft.SquadID, "", draft.ArchiveID, draft.Title, draft.Description, draft.WorkflowType)
			}
			return model.ChatInboundResponse{
				OK:             true,
				Action:         "confirm_prompt",
				ReplyText:      "请直接引用该消息回复“确认”启动任务，或回复“取消”放弃。",
				DraftID:        draft.ID,
				BindingID:      binding.ID,
				MentionUserIDs: []string{req.SenderID},
			}
		}
		if draft.Kind == "clarify" {
			var chosen *model.ChatClarifyOption
			replyRest := ""
			if idx := parseOptionIndex(text); idx > 0 {
				for i := range draft.Options {
					if draft.Options[i].Index == idx {
						chosen = &draft.Options[i]
						break
					}
				}
			}
			if chosen == nil {
				if idx, cleaned, ok := extractTaskIndexFromReply(text); ok {
					for i := range draft.Options {
						if draft.Options[i].Index == idx {
							chosen = &draft.Options[i]
							replyRest = cleaned
							break
						}
					}
				}
			}
			if chosen == nil {
				low := strings.ToLower(text)
				for i := range draft.Options {
					if strings.ToLower(draft.Options[i].Value) == low || strings.Contains(strings.ToLower(draft.Options[i].Label), low) {
						chosen = &draft.Options[i]
						break
					}
				}
			}
			if chosen == nil {
				return model.ChatInboundResponse{
					OK:             true,
					Action:         "clarify_retry",
					ReplyText:      "未匹配到对应选项，请回复编号（如 1）或回复“取消”。",
					DraftID:        draft.ID,
					BindingID:      binding.ID,
					MentionUserIDs: []string{req.SenderID},
				}
			}
			if !(chosen.Kind == "task_result" && draft.Title == "切换查看分析报告") {
				_ = s.store.DeleteChatDraft(draft.ID)
			}
			reqCopy := req
			reqCopy.MessageID = draft.MessageID + ":opt:" + strconv.Itoa(chosen.Index)
			switch chosen.Kind {
			case "squad":
				return s.createAndBindChatTaskOrDefer(u, reqCopy, "squad", chosen.Value, "", firstNonEmpty(chosen.ArchiveID, draft.ArchiveID), draft.Title, draft.Description, draft.WorkflowType)
			case "solo":
				return s.createAndBindChatTaskOrDefer(u, reqCopy, "solo", "", chosen.Value, firstNonEmpty(chosen.ArchiveID, draft.ArchiveID), draft.Title, draft.Description, draft.WorkflowType)
			case "archive":
				if draft.SquadID != "" {
					return s.createAndBindChatTaskOrDefer(u, reqCopy, "squad", draft.SquadID, "", chosen.Value, draft.Title, draft.Description, draft.WorkflowType)
				}
				if draft.AgentID != "" {
					return s.createAndBindChatTaskOrDefer(u, reqCopy, "solo", "", draft.AgentID, chosen.Value, draft.Title, draft.Description, draft.WorkflowType)
				}
				return s.executeChatQuickQuery(ctx, u, req, "report", chosen.Value, "")
			case "task_result":
				if strings.TrimSpace(replyRest) != "" {
					return s.handleBoundJobReply(ctx, u, req, &model.ChatBindingRecord{
						ID:       binding.ID,
						Channel:  req.Channel,
						GroupID:  req.GroupID,
						ThreadID: req.ThreadID,
						JobID:    chosen.Value,
						Owner:    u.Username,
					}, replyRest, true)
				}
				return s.executeChatQuickQuery(ctx, u, req, "task_result", "", chosen.Value)
			}
		}
		if draft.Kind == "confirm_upload" {
			indices, mergeHint, ok := parseUploadSelection(text, len(draft.FileRefs))
			if !ok {
				return model.ChatInboundResponse{
					OK:             true,
					Action:         "clarify_retry",
					ReplyText:      "未识别到有效的文件编号，请回复如 `1`、`1,2`、`全部`（可附带“合并”），或回复“取消”。",
					DraftID:        draft.ID,
					BindingID:      binding.ID,
					MentionUserIDs: []string{req.SenderID},
				}
			}
			chosen := make([]model.ChatFileRef, 0, len(indices))
			for _, idx := range indices {
				chosen = append(chosen, draft.FileRefs[idx-1])
			}
			_ = s.store.DeleteChatDraft(draft.ID)
			reqCopy := req
			reqCopy.MessageID = draft.MessageID + ":upload"
			merge := draft.MergeArchives || mergeHint
			return s.planChatFileUpload(u, reqCopy, chosen, merge, "", draft.IncidentSummary, draft.SoftwareVersion, draft.IncidentSummary, draft.FollowUp, "")
		}
		if draft.Kind == "require_upload_tag" {
			trimmed := strings.TrimSpace(text)
			lowChoice := strings.ToLower(trimmed)
			if draft.ArchiveID != "" && (trimmed == "追加" || lowChoice == "append" || trimmed == "追加合并") {
				_ = s.store.DeleteChatDraft(draft.ID)
				arc, _ := s.store.GetArchive(draft.ArchiveID)
				arcName := draft.ArchiveID
				if arc != nil {
					arcName = firstNonEmpty(arc.Filename, arc.ID)
				}
				actionID := diagnosis.ID("cact-")
				act := model.ChatBridgeAction{
					Type:            "upload_files",
					ActionID:        actionID,
					SenderID:        u.Username,
					Mode:            "append",
					TargetArchiveID: draft.ArchiveID,
					ArchiveName:     arcName,
					FileRefs:        draft.FileRefs,
					ImageRefs:       selectChatImageRefs(req, time.Now().UTC()),
					Remark:          draft.Remark,
					SoftwareVersion: draft.SoftwareVersion,
					IncidentSummary: draft.IncidentSummary,
					FollowUp:        draft.FollowUp,
				}
				return model.ChatInboundResponse{
					OK:             true,
					Action:         "upload_pending",
					ReplyText:      fmt.Sprintf("📥 正在将 %d 个文件追加合并到现有归档 `%s`（ID: %s），完成后我会在此回传最新链接。", len(draft.FileRefs), arcName, draft.ArchiveID),
					BridgeActions:  []model.ChatBridgeAction{act},
					ArchiveIDs:     []string{draft.ArchiveID},
					MentionUserIDs: []string{req.SenderID},
				}
			}
			rawTag := extractExplicitUploadTag(trimmed)
			if rawTag == "" {
				rawTag = trimmed
			}
			cleanTag, invalidMsg := validateUserUploadTag(rawTag)
			if invalidMsg != "" {
				return model.ChatInboundResponse{
					OK:             true,
					Action:         "require_upload_tag",
					ReplyText:      "⚠️ " + invalidMsg,
					DraftID:        draft.ID,
					BindingID:      binding.ID,
					MentionUserIDs: []string{req.SenderID},
				}
			}
			if dupTag, matchedArc := s.findDuplicateTag([]string{cleanTag}, ""); dupTag != "" && matchedArc != nil {
				draft.ArchiveID = matchedArc.ID
				_ = s.store.SaveChatDraft(draft)
				return model.ChatInboundResponse{
					OK:             true,
					Action:         "require_upload_tag",
					ReplyText:      fmt.Sprintf("⚠️ 标签 `%s` 已存在于归档 `%s`（%s）。\n请回复一个新的标签名以创建独立归档，或直接回复 **追加** 将本次文件追加合并到该归档中（也可回复“取消”）。", dupTag, matchedArc.ID, firstNonEmpty(matchedArc.Filename, matchedArc.ID)),
					DraftID:        draft.ID,
					BindingID:      binding.ID,
					MentionUserIDs: []string{req.SenderID},
				}
			}
			_ = s.store.DeleteChatDraft(draft.ID)
			reqCopy := req
			reqCopy.MessageID = draft.MessageID + ":tagged_upload"
			if reqCopy.ChatType == "" {
				reqCopy.ChatType = firstNonEmpty(draft.ChatType, "direct")
			}
			if reqCopy.GroupName == "" {
				reqCopy.GroupName = draft.GroupName
			}
			return s.planChatFileUpload(u, reqCopy, draft.FileRefs, draft.MergeArchives, cleanTag, draft.Remark, draft.SoftwareVersion, draft.IncidentSummary, draft.FollowUp, "")
		}
		if draft.Kind == "confirm_action" {
			if isConfirmText(text) {
				_ = s.store.DeleteChatDraft(draft.ID)
				s.deleteDuplicatePendingDrafts(draft)
				reqCopy := req
				reqCopy.MessageID = draft.MessageID + ":confirm_action"
				return s.executeChatMCPToolAction(ctx, u, reqCopy, draft.ToolName, draft.ToolArgs, true)
			}
			return model.ChatInboundResponse{
				OK:             true,
				Action:         "confirm_prompt",
				ReplyText:      "请直接引用该消息回复“确认”执行该高危操作，或回复“取消”放弃。",
				DraftID:        draft.ID,
				BindingID:      binding.ID,
				MentionUserIDs: []string{req.SenderID},
			}
		}
	}

	// 1.5 Reply to an in-flight async bound-executor request.
	if binding.AsyncExecID != "" {
		if isCancelWord(text) {
			if u.Role != model.RoleAdmin && u.Username != binding.Owner {
				return model.ChatInboundResponse{
					OK:             true,
					Action:         "forbidden",
					ReplyText:      fmt.Sprintf("该请求由 @%s 发起，请由 @%s 或管理员操作取消。", binding.Owner, binding.Owner),
					MentionUserIDs: []string{req.SenderID},
				}
			}
			if s.cancelChatAsyncExec(binding.AsyncExecID) {
				return model.ChatInboundResponse{
					OK:             true,
					Action:         "executor_cancelled",
					BindingID:      binding.ID,
					ReplyText:      "已取消该绑定执行器请求。",
					MentionUserIDs: []string{req.SenderID},
				}
			}
			return model.ChatInboundResponse{
				OK:             true,
				Action:         "executor_done",
				BindingID:      binding.ID,
				ReplyText:      "该执行器请求已完成或已取消。",
				MentionUserIDs: []string{req.SenderID},
			}
		}
		if s.isChatAsyncExecActive(binding.AsyncExecID) {
			return model.ChatInboundResponse{
				OK:             true,
				Action:         "executor_pending",
				BindingID:      binding.ID,
				ReplyText:      "⏳ 绑定执行器仍在处理中，完成后会自动在此回复；如需中止请引用进度消息回复“取消”。",
				MentionUserIDs: []string{req.SenderID},
			}
		}
		return model.ChatInboundResponse{
			OK:             true,
			Action:         "executor_done",
			BindingID:      binding.ID,
			ReplyText:      "该执行器请求已处理结束，请直接 @我 发起新问题。",
			MentionUserIDs: []string{req.SenderID},
		}
	}

	// 1.6 Reply to a chat pipeline message (cancel / status).
	if binding.PipelineID != "" && (isCancelWord(text) || strings.Contains(strings.ToLower(text), "状态") || strings.EqualFold(strings.TrimSpace(text), "status")) {
		if isCancelWord(text) {
			p, err := s.cancelChatPipeline(u, binding.PipelineID)
			if err != nil {
				return model.ChatInboundResponse{OK: true, Action: "error", PipelineID: binding.PipelineID, ReplyText: "取消流水线失败：" + err.Error(), MentionUserIDs: []string{req.SenderID}}
			}
			return model.ChatInboundResponse{OK: true, Action: "pipeline_cancelled", PipelineID: p.ID, ReplyText: fmt.Sprintf("🚫 流水线 [%s] 已取消。", p.ID), MentionUserIDs: []string{req.SenderID}}
		}
		p, err := s.store.GetChatPipeline(binding.PipelineID)
		if err != nil || p == nil {
			return model.ChatInboundResponse{OK: true, Action: "not_found", ReplyText: fmt.Sprintf("关联流水线 %s 不存在。", binding.PipelineID), MentionUserIDs: []string{req.SenderID}}
		}
		if u.Role != "admin" && p.Owner != u.Username {
			return model.ChatInboundResponse{OK: true, Action: "forbidden", ReplyText: fmt.Sprintf("你没有流水线 %s 的访问权限。", p.ID), MentionUserIDs: []string{req.SenderID}}
		}
		return model.ChatInboundResponse{OK: true, Action: "pipeline_status", PipelineID: p.ID, ReplyText: formatChatPipelineStatus(p), MentionUserIDs: []string{req.SenderID}}
	}

	// 2. Reply to a diagnosis job message.
	if binding.JobID != "" {
		return s.handleBoundJobReply(ctx, u, req, binding, text, autoMatched)
	}

	// 3. Reply to an uploaded archive or precheck alert message.
	if binding.ArchiveID != "" {
		prompt := strings.TrimSpace(text)
		if prompt == "" {
			prompt = "请分析归档 " + binding.ArchiveID
		}
		if binding.IncidentSummary != "" && (prompt == "分析" || prompt == "排查" || prompt == "开始分析" || prompt == "开始排查") {
			prompt = fmt.Sprintf("请分析归档 %s。\n【群聊故障背景】\n%s", binding.ArchiveID, binding.IncidentSummary)
		}
		return s.routeChatIntent(ctx, u, req, prompt, binding.ArchiveID)
	}

	return model.ChatInboundResponse{OK: true, Action: "help", ReplyText: chatHelpText(), MentionUserIDs: []string{req.SenderID}}
}

func (s *Server) handleNewChatRequest(ctx context.Context, u *model.User, req model.ChatInboundRequest, text string) model.ChatInboundResponse {
	attachedArchiveID := ""
	for _, att := range req.Attachments {
		if strings.TrimSpace(att.ArchiveID) != "" {
			attachedArchiveID = strings.TrimSpace(att.ArchiveID)
			break
		}
	}
	if text == "" {
		if attachedArchiveID != "" {
			text = "请分析刚刚上传的日志归档"
		} else if len(req.FileRefs) > 0 {
			text = "上传"
		} else {
			return model.ChatInboundResponse{OK: true, Action: "help", ReplyText: chatHelpText(), MentionUserIDs: []string{req.SenderID}}
		}
	}

	qRefs := quotedFileRefs(req)
	qUploadable := filterUploadableRefs(qRefs)
	currRefs := make([]model.ChatFileRef, 0, len(req.FileRefs))
	for i, r := range req.FileRefs {
		currRefs = append(currRefs, normalizeChatFileRef(r, "current", req.MessageID, req.SenderID, i+1))
	}
	currUploadable := filterUploadableRefs(currRefs)
	directRefs := append(append([]model.ChatFileRef(nil), currRefs...), qRefs...)
	directUploadable := append(append([]model.ChatFileRef(nil), currUploadable...), qUploadable...)

	low := strings.ToLower(text)
	llmDriven := s.isChatGatewayLLMDrivenMode()
	// Fast deterministic shortcuts (zero LLM cost).
	// In LLM-driven modes (llm_gateway_mcp / configured executor_mcp), only explicit "/" slash
	// commands and pure direct-attachment uploads bypass the LLM.
	switch {
	case low == "/new" || low == "/reset" || text == "/新话题" || text == "/清空记忆" || (!llmDriven && (text == "开启新话题" || text == "重置上下文" || text == "清空记忆")):
		return s.handleChatSessionReset(u, req)
	case low == "/archive rotate" || low == "/archive new" || low == "/archive reset" || text == "/新归档" || text == "/重置归档" || (!llmDriven && text == "开启新归档"):
		return s.handleChatArchiveRotate(u, req)
	case low == "/help" || (!llmDriven && (low == "help" || text == "帮助")):
		return model.ChatInboundResponse{OK: true, Action: "help", ReplyText: chatHelpText(), MentionUserIDs: []string{req.SenderID}}
	case low == "/health" || (!llmDriven && (text == "系统状态" || text == "健康检查")):
		return s.executeChatQuickQuery(ctx, u, req, "health", "", "")
	case low == "/tasks" || text == "/任务列表" || (!llmDriven && text == "任务列表"):
		return s.executeChatListTasks(u, req)
	case strings.HasPrefix(low, "/status"):
		return s.executeChatTaskControl(u, req, "status", strings.TrimSpace(text[len("/status"):]))
	case strings.HasPrefix(low, "/cancel "):
		return s.executeChatTaskControl(u, req, "cancel", strings.TrimSpace(text[len("/cancel "):]))
	case strings.HasPrefix(low, "/squad "):
		return s.handleExplicitCommandTask(u, req, "squad", strings.TrimSpace(text[len("/squad "):]), attachedArchiveID)
	case strings.HasPrefix(low, "/solo "):
		return s.handleExplicitCommandTask(u, req, "solo", strings.TrimSpace(text[len("/solo "):]), attachedArchiveID)
	case low == "/reply" || strings.HasPrefix(low, "/reply "):
		return s.handleChatJobSlashCommand(ctx, u, req, "reply", strings.TrimSpace(text[len("/reply"):]))
	case low == "/answer" || strings.HasPrefix(low, "/answer "):
		return s.handleChatJobSlashCommand(ctx, u, req, "reply", strings.TrimSpace(text[len("/answer"):]))
	case low == "/followup" || strings.HasPrefix(low, "/followup "):
		return s.handleChatJobSlashCommand(ctx, u, req, "reply", strings.TrimSpace(text[len("/followup"):]))
	case text == "/回复" || strings.HasPrefix(text, "/回复 "):
		return s.handleChatJobSlashCommand(ctx, u, req, "reply", strings.TrimSpace(strings.TrimPrefix(text, "/回复")))
	case text == "/追问" || strings.HasPrefix(text, "/追问 "):
		return s.handleChatJobSlashCommand(ctx, u, req, "reply", strings.TrimSpace(strings.TrimPrefix(text, "/追问")))
	case low == "/steer" || strings.HasPrefix(low, "/steer "):
		return s.handleChatJobSlashCommand(ctx, u, req, "steer", strings.TrimSpace(text[len("/steer"):]))
	case low == "/clue" || strings.HasPrefix(low, "/clue "):
		return s.handleChatJobSlashCommand(ctx, u, req, "steer", strings.TrimSpace(text[len("/clue"):]))
	case text == "/纠偏" || strings.HasPrefix(text, "/纠偏 "):
		return s.handleChatJobSlashCommand(ctx, u, req, "steer", strings.TrimSpace(strings.TrimPrefix(text, "/纠偏")))
	case text == "/补充" || strings.HasPrefix(text, "/补充 "):
		return s.handleChatJobSlashCommand(ctx, u, req, "steer", strings.TrimSpace(strings.TrimPrefix(text, "/补充")))
	case low == "/retry" || strings.HasPrefix(low, "/retry "):
		return s.handleChatJobSlashCommand(ctx, u, req, "retry", strings.TrimSpace(text[len("/retry"):]))
	case text == "/重试" || strings.HasPrefix(text, "/重试 "):
		return s.handleChatJobSlashCommand(ctx, u, req, "retry", strings.TrimSpace(strings.TrimPrefix(text, "/重试")))
	case low == "/report" || strings.HasPrefix(low, "/report "):
		return s.handleChatJobSlashCommand(ctx, u, req, "report", strings.TrimSpace(text[len("/report"):]))
	case low == "/regen-report" || strings.HasPrefix(low, "/regen-report "):
		return s.handleChatJobSlashCommand(ctx, u, req, "report", strings.TrimSpace(text[len("/regen-report"):]))
	case text == "/生成报告" || strings.HasPrefix(text, "/生成报告 "):
		return s.handleChatJobSlashCommand(ctx, u, req, "report", strings.TrimSpace(strings.TrimPrefix(text, "/生成报告")))
	case text == "/重写报告" || strings.HasPrefix(text, "/重写报告 "):
		return s.handleChatJobSlashCommand(ctx, u, req, "report", strings.TrimSpace(strings.TrimPrefix(text, "/重写报告")))
	case low == "/summary" || strings.HasPrefix(low, "/summary "):
		return s.executeChatIncidentSummary(ctx, u, req, false, false, nil, nil)
	case low == "/runtimes" || (!llmDriven && (text == "运行端列表" || text == "执行器列表")):
		return s.executeChatMCPToolAction(ctx, u, req, "list_runtimes", nil, true)
	case low == "/alarms" || (!llmDriven && (text == "告警列表" || text == "系统告警")):
		return s.executeChatMCPToolAction(ctx, u, req, "list_alarms", map[string]interface{}{"status": "active"}, true)
	case low == "/nodes" || (!llmDriven && text == "集群节点"):
		return s.executeChatMCPToolAction(ctx, u, req, "list_nodes", nil, true)
	case low == "/ha" || (!llmDriven && (text == "主备状态" || strings.EqualFold(text, "ha状态"))):
		return s.executeChatMCPToolAction(ctx, u, req, "get_ha_status", nil, true)
	case low == "/logs" || strings.HasPrefix(low, "/logs ") || (!llmDriven && text == "系统日志"):
		q := ""
		if strings.HasPrefix(low, "/logs ") {
			q = strings.TrimSpace(text[len("/logs "):])
		}
		return s.executeChatMCPToolAction(ctx, u, req, "query_system_logs", map[string]interface{}{"q": q, "limit": 20}, true)
	case low == "/autopilots" || (!llmDriven && text == "巡检列表"):
		return s.executeChatMCPToolAction(ctx, u, req, "list_autopilots", nil, true)
	case low == "/inbox" || (!llmDriven && text == "站内信"):
		return s.executeChatMCPToolAction(ctx, u, req, "list_inbox", map[string]interface{}{"limit": 15}, true)
	case low == "/noise" || (!llmDriven && text == "消噪提案"):
		return s.executeChatMCPToolAction(ctx, u, req, "list_noise_proposals", map[string]interface{}{"status": "pending", "limit": 15}, true)
	case strings.HasPrefix(low, "/delete "):
		archiveID := strings.TrimSpace(text[len("/delete "):])
		if archiveID == "" {
			return model.ChatInboundResponse{OK: true, Action: "help", ReplyText: "用法：/delete <archive_id>", MentionUserIDs: []string{req.SenderID}}
		}
		return s.executeChatMCPToolAction(ctx, u, req, "delete_archive", map[string]interface{}{"archive_id": archiveID}, false)
	case llmDriven && len(currUploadable) > 0 && isExactUploadCommand(text):
		mergeHint := strings.Contains(low, "合并") || strings.Contains(low, "merge")
		return s.planChatFileUpload(u, req, currUploadable, mergeHint, "", "", "", "", nil, "")
	case !llmDriven && (isUploadOnlyIntent(text) || (len(qUploadable) > 0 && isShortQuotedUploadIntent(text)) || (len(currUploadable) > 0 && isShortQuotedUploadIntent(text))):
		if attachedArchiveID != "" {
			webURL := s.chatWebURL("archive", attachedArchiveID)
			reply := fmt.Sprintf("✅ 日志包已上传成功（归档 ID：%s）。\n你可以直接发送“查看报告 %s”，或使用 /squad <小队ID> <问题描述> 开始分析。", attachedArchiveID, attachedArchiveID)
			if webURL != "" {
				reply += "\n详情：" + webURL
			}
			return model.ChatInboundResponse{OK: true, Action: "upload_ack", ReplyText: reply, WebURL: webURL, ArchiveIDs: []string{attachedArchiveID}, MentionUserIDs: []string{req.SenderID}}
		}
		if len(directUploadable) > 0 {
			mergeHint := strings.Contains(low, "合并") || strings.Contains(low, "merge")
			return s.planChatFileUpload(u, req, directUploadable, mergeHint, "", "", "", "", nil, "")
		}
		if len(directRefs) > 0 {
			return s.planChatFileUpload(u, req, directRefs, false, "", "", "", "", nil, "")
		}
		if candUploadable := filterUploadableRefs(req.CandidateFiles); len(candUploadable) > 0 {
			// Let LLM pick if available and user hinted a file; otherwise ask user to clarify.
			if s.chatIntentCompleter == nil && s.aiSvc == nil {
				return s.promptConfirmUpload(u, req, candUploadable, false, "", "", nil, "")
			}
			return s.routeChatIntent(ctx, u, req, text, attachedArchiveID)
		}
		return model.ChatInboundResponse{
			OK:             true,
			Action:         "missing_attachment",
			ReplyText:      "未检测到可上传的日志包附件。请确认桥接端 Adapter 已将附件（或引用消息中的文件）上报，或引用包含日志包的消息后再试。",
			MentionUserIDs: []string{req.SenderID},
		}
	}

	// Deterministic unbound shortcuts for generating/sending a historical task's formal report.
	// Active only in builtin mode; in LLM-driven modes, let the LLM map task numbers and call
	// regenerate_task_report / send_task_report directly.
	if !llmDriven && attachedArchiveID == "" && len(directUploadable) == 0 && len(directRefs) == 0 {
		if reqFmt, ok := parseRegenerateReportCommand(text); ok {
			if m := regexp.MustCompile(`task-[a-zA-Z0-9_-]+`).FindString(text); m != "" {
				binding := &model.ChatBindingRecord{
					Channel:  req.Channel,
					GroupID:  req.GroupID,
					ThreadID: req.ThreadID,
					JobID:    m,
					Owner:    u.Username,
				}
				return s.handleBoundJobReply(ctx, u, req, binding, text, false)
			}
			if isUnboundHistoricalTaskReportRequest(text) {
				if idx, _, hasIdx := extractTaskIndexFromReply(text); hasIdx {
					arg := strconv.Itoa(idx)
					if reqFmt != "" {
						arg += " " + reqFmt
					}
					return s.handleChatJobSlashCommand(ctx, u, req, "report", arg)
				}
				return s.handleChatJobSlashCommand(ctx, u, req, "report", reqFmt)
			}
		}
		if reqFmt, ok := parseSendReportCommand(text); ok {
			if m := regexp.MustCompile(`task-[a-zA-Z0-9_-]+`).FindString(text); m != "" {
				binding := &model.ChatBindingRecord{
					Channel:  req.Channel,
					GroupID:  req.GroupID,
					ThreadID: req.ThreadID,
					JobID:    m,
					Owner:    u.Username,
				}
				return s.handleBoundJobReply(ctx, u, req, binding, text, false)
			}
			lowText := strings.ToLower(text)
			if isUnboundHistoricalTaskReportRequest(text) &&
				(strings.Contains(lowText, "任务") || strings.Contains(lowText, "历史") || strings.Contains(lowText, "最近") || strings.Contains(lowText, "最新") || strings.Contains(lowText, "上次")) {
				if idx, _, hasIdx := extractTaskIndexFromReply(text); hasIdx {
					arg := strconv.Itoa(idx)
					if reqFmt != "" {
						arg += " " + reqFmt
					}
					return s.handleChatJobSlashCommand(ctx, u, req, "send_report", arg)
				}
				return s.handleChatJobSlashCommand(ctx, u, req, "send_report", reqFmt)
			}
		}
	}

	// Natural-language LLM intent routing.
	return s.routeChatIntent(ctx, u, req, text, attachedArchiveID)
}

func isChatGatewayLLMDrivenConfig(cfg model.ChatGatewayConfig) bool {
	mode := strings.ToLower(strings.TrimSpace(cfg.RoutingMode))
	if mode == "llm_gateway_mcp" {
		return true
	}
	if mode == "executor_mcp" && (strings.TrimSpace(cfg.ExecutorRuntimeID) != "" || strings.TrimSpace(cfg.ExecutorRuntimeGroup) != "") {
		return true
	}
	return false
}

func (s *Server) isChatGatewayLLMDrivenMode() bool {
	return isChatGatewayLLMDrivenConfig(s.effectiveChatGatewayConfig())
}

func isExactUploadCommand(text string) bool {
	switch strings.ToLower(strings.TrimSpace(text)) {
	case "上传", "upload", "合并上传", "上传合并", "上传文件", "上传日志", "上传日志包":
		return true
	default:
		return false
	}
}

func hasQuestionOrNegationCue(text string) bool {
	low := strings.ToLower(strings.TrimSpace(text))
	for _, cue := range []string{"?", "？", "吗", "为什么", "为何", "怎么", "如何", "哪些", "能否", "可以吗", "能不能", "别上传", "不要上传", "不用上传", "取消上传"} {
		if strings.Contains(low, cue) {
			return true
		}
	}
	return false
}

func isUploadOnlyIntent(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" || hasQuestionOrNegationCue(trimmed) || len([]rune(trimmed)) > 40 {
		return false
	}
	low := strings.ToLower(trimmed)
	hasUpload := strings.Contains(low, "上传") || strings.Contains(low, "upload")
	if !hasUpload {
		return false
	}
	for _, kw := range []string{"分析", "排查", "诊断", "报错", "错误", "异常", "原因", "报告", "检索", "搜索", "analyze", "diagnose", "report", "search", "error", "triage"} {
		if strings.Contains(low, kw) {
			return false
		}
	}
	return true
}

func (s *Server) handleExplicitCommandTask(u *model.User, req model.ChatInboundRequest, kind, body, attachedArchiveID string) model.ChatInboundResponse {
	parts := strings.Fields(body)
	if len(parts) < 2 {
		return model.ChatInboundResponse{OK: true, Action: "help", ReplyText: fmt.Sprintf("用法：/%s <ID> <问题描述>", kind), MentionUserIDs: []string{req.SenderID}}
	}
	targetID := parts[0]
	desc := strings.Join(parts[1:], " ")
	if kind == "squad" {
		return s.createAndBindChatTaskOrDefer(u, req, "squad", targetID, "", attachedArchiveID, truncateChatText(desc, 60), desc, "")
	}
	return s.createAndBindChatTaskOrDefer(u, req, "solo", "", targetID, attachedArchiveID, truncateChatText(desc, 60), desc, "")
}

type chatIntentDecision struct {
	Action        string                 `json:"action"` // quick_query | create_squad_task | create_solo_task | task_control | upload_archive | upload_and_diagnose | summarize_incident | summarize_and_upload | mcp_tool | clarify | help
	Intents       []string               `json:"intents,omitempty"`
	ToolName      string                 `json:"tool_name,omitempty"`
	ToolArgs      map[string]interface{} `json:"tool_args,omitempty"`
	QueryKind     string                 `json:"query_kind,omitempty"`
	Query         string                 `json:"query,omitempty"`
	ArchiveID     string                 `json:"archive_id,omitempty"`
	TargetRefIDs  []string               `json:"target_ref_ids,omitempty"`
	MergeArchives bool                   `json:"merge_archives,omitempty"`
	NeedSummary   bool                   `json:"need_summary,omitempty"`
	NeedUpload    bool                   `json:"need_upload,omitempty"`
	NeedDiagnose  bool                   `json:"need_diagnose,omitempty"`
	SummaryScope  string                 `json:"summary_scope,omitempty"`
	TimeHint      string                 `json:"time_hint,omitempty"`
	Confidence    float64                `json:"confidence,omitempty"`
	SquadID       string                 `json:"squad_id,omitempty"`
	AgentID       string                 `json:"agent_id,omitempty"`
	WorkflowType  string                 `json:"workflow_type,omitempty"`
	Title         string                 `json:"title,omitempty"`
	Description   string                 `json:"description,omitempty"`
	JobID         string                 `json:"job_id,omitempty"`
	ControlOp     string                 `json:"control_op,omitempty"` // status | cancel
	Question      string                 `json:"question,omitempty"`
	Options       []struct {
		Label     string `json:"label"`
		Kind      string `json:"kind"`
		Value     string `json:"value"`
		ArchiveID string `json:"archive_id,omitempty"`
		FileRefID string `json:"file_ref_id,omitempty"`
	} `json:"options,omitempty"`
}

func resolveDecisionTargetRefs(targetRefIDs []string, pool []model.ChatFileRef, req model.ChatInboundRequest) []model.ChatFileRef {
	byID := make(map[string]model.ChatFileRef, len(pool))
	for _, r := range pool {
		if r.RefID != "" {
			byID[r.RefID] = r
		}
	}
	var chosen []model.ChatFileRef
	seen := make(map[string]struct{})
	for _, id := range targetRefIDs {
		id = strings.TrimSpace(id)
		if r, ok := byID[id]; ok {
			if _, dup := seen[r.RefID]; !dup {
				seen[r.RefID] = struct{}{}
				chosen = append(chosen, r)
			}
		}
	}
	if len(chosen) > 0 {
		return chosen
	}
	// Fallback to files directly attached to current or quoted message.
	var direct []model.ChatFileRef
	for _, r := range pool {
		if r.Source == "current" || r.Source == "quoted" {
			if isUploadableChatFile(r) {
				direct = append(direct, r)
			}
		}
	}
	if len(direct) > 0 {
		return direct
	}
	// If only a single uploadable candidate exists in recent context, allow it only if no ref_id hallucinated.
	if len(targetRefIDs) == 0 {
		uploadable := filterUploadableRefs(pool)
		if len(uploadable) == 1 {
			return uploadable
		}
	}
	_ = req
	return nil
}

func compactFilesForRouter(pool []model.ChatFileRef) []map[string]interface{} {
	if len(pool) == 0 {
		return nil
	}
	out := make([]map[string]interface{}, 0, len(pool))
	for _, r := range pool {
		item := map[string]interface{}{
			"ref_id": r.RefID,
			"name":   r.Name,
			"kind":   r.Kind,
			"source": r.Source,
		}
		if r.Size > 0 {
			item["size_bytes"] = r.Size
		}
		if r.SenderID != "" {
			item["sender"] = r.SenderID
		}
		if r.Snippet != "" {
			item["snippet"] = truncateChatText(r.Snippet, 80)
		}
		out = append(out, item)
	}
	return out
}

func (s *Server) routeChatIntent(ctx context.Context, u *model.User, req model.ChatInboundRequest, text, attachedArchiveID string) model.ChatInboundResponse {
	cfg, _ := s.store.GetDiagnosisConfig()
	filtered := diagnosis.FilterDiagnosisConfigForUser(cfg, u)

	gwCfg := s.effectiveChatGatewayConfig()
	fallbackReason := ""
	if gwCfg.RoutingMode == "llm_gateway_mcp" {
		resp, handled, fbReason := s.routeViaLLMGateway(ctx, u, gwCfg, req, text, attachedArchiveID, &filtered)
		if handled {
			return resp
		}
		fallbackReason = fbReason
	} else if strings.EqualFold(strings.TrimSpace(gwCfg.RoutingMode), "executor_mcp") &&
		(strings.TrimSpace(gwCfg.ExecutorRuntimeID) != "" || strings.TrimSpace(gwCfg.ExecutorRuntimeGroup) != "") {
		resp, handled, fbReason := s.routeViaBoundExecutor(ctx, u, gwCfg, req, text, attachedArchiveID, &filtered)
		if handled {
			return resp
		}
		fallbackReason = fbReason
	}

	resp := s.routeChatIntentBuiltin(ctx, u, req, text, attachedArchiveID, &filtered)
	appendExecutorFallbackNotice(&resp, fallbackReason)
	return resp
}

func (s *Server) routeChatIntentBuiltin(ctx context.Context, u *model.User, req model.ChatInboundRequest, text, attachedArchiveID string, filtered *model.DiagnosisConfig) model.ChatInboundResponse {
	if filtered == nil {
		filtered = &model.DiagnosisConfig{}
	}
	archives := s.listCompactArchivesForRouter(u, 15)
	recentJobs := s.listCompactJobsForRouter(u, 5)
	var runtimes []model.DiagnosisRuntime
	if s.store != nil {
		runtimes, _ = s.store.ListDiagnosisRuntimes()
	}
	filePool := collectChatFilePool(req)

	ctxPayload := map[string]interface{}{
		"user":                u.Username,
		"message":             text,
		"attached_archive_id": attachedArchiveID,
		"squads":              compactSquadsForRouter(filtered.Squads),
		"agents":              compactAgentsForRouter(filtered.Agents),
		"recent_archives":     archives,
		"recent_jobs":         recentJobs,
	}
	if rtCompact := compactRuntimesForRouter(runtimes); len(rtCompact) > 0 {
		ctxPayload["runtimes"] = rtCompact
	}
	if req.QuotedMessage != nil {
		ctxPayload["quoted_message"] = map[string]interface{}{
			"message_id": req.QuotedMessage.MessageID,
			"sender":     firstNonEmpty(req.QuotedMessage.SenderName, req.QuotedMessage.SenderID),
			"text":       truncateChatText(req.QuotedMessage.Text, 240),
			"file_count": len(req.QuotedMessage.FileRefs),
		}
	}
	if len(filePool) > 0 {
		ctxPayload["available_files"] = compactFilesForRouter(filePool)
	}
	if len(req.RecentMessages) > 0 {
		ctxPayload["has_group_context"] = true
		ctxPayload["group_context_count"] = len(req.RecentMessages)
	}
	ctxJSON, _ := json.Marshal(ctxPayload)

	systemPrompt := `你是分布式存储日志分析平台的群聊意图路由器。请严格只输出一个 JSON 对象，不要包含 markdown 代码块或多余文字。
可选 action：
1. "quick_query": 轻量只读直查（query_kind: "health" | "list_archives" | "report" | "task_result" | "search_logs" | "logkb"），填 archive_id / query。查询“最近 AI 分析报告/诊断报告/小队报告”的**现有结论摘要**请用 "task_result"（query 或 job_id 留空可自动取最新）；查询归档规则预检报告请用 "report"（archive_id 留空会自动返回最新报告并给出编号选项）。注意：若用户要求**生成/重写正式报告**或**发送报告文件（docx/html/md）**，严禁用 quick_query 代替，必须用下方 mcp_tool（regenerate_task_report / send_task_report）。
2. "upload_archive": 仅上传日志包（不分析/不诊断），填 target_ref_ids(来自 available_files[].ref_id), merge_archives(bool)。
3. "upload_and_diagnose": 先上传日志包再发起小队或专家诊断，填 target_ref_ids, merge_archives, squad_id 或 agent_id, title, description。
4. "create_squad_task": 创建多 Agent 专家小队排查任务，填 squad_id, archive_id(可空), title, description, workflow_type(可选 generic|diagnostic)。
5. "create_solo_task": 创建单专家 Solo 任务，填 agent_id, archive_id(可空), title, description。
6. "task_control": 查询状态或取消任务，填 control_op ("status"|"cancel"), job_id(可空表示最近任务)。
7. "summarize_incident": 总结群聊故障消息（不上传）。
8. "summarize_and_upload": 总结群聊故障消息并提取关联日志包上传，填 target_ref_ids, merge_archives。
9. "clarify": 关键参数缺失或有歧义（如找不到归档/有多个可选小队或文件），填 question 和最多 5 个 options[{label,kind(squad|solo|archive|file),value,archive_id,file_ref_id}]。
10. "help": 闲聊或无法识别。
11. "mcp_tool": 调用平台全量运维/管理能力，填 tool_name 和 tool_args 对象。可用 tool_name 包括：
- 归档/日志/对比/媒体：list_archive_files(archive_id, pattern?, limit?)、read_log_lines(archive_id, path, start_line?, limit?)、read_log_by_time(archive_id, path, timestamp, window_sec?, query?)、compare_archives(archive_id_a, archive_id_b, sub_path_a?, sub_path_b?)、list_archive_chat_media(archive_id, limit?)、delete_archive(archive_id, force_unpin?)、update_archive_meta(archive_id, tags?, remark?, software_version?)、pin_archive(archive_id, pinned)、rediagnose_archive(archive_id)、reextract_archive(archive_id, ...)、create_share_link(archive_id, expires_hours?)
- 正式报告生成与投递：regenerate_task_report(job_id, format?, reporter_agent_id?, mode?)（调用绑定报告专家重新生成正式报告并回传文件，不触发重诊断）、send_task_report(job_id, format?)（发送已有正式报告文件到当前会话）、get_report_policy()、update_report_policy(...)
- 执行器与绑定：list_runtimes()、update_runtime(runtime_id, approved?, groups?, name?)、delete_runtime(runtime_id)、bind_agent_executor(agent_id, executor, executor_id?, runtime_group?)、clean_runtime_storage(runtime_id)、get_chat_gateway_config()、bind_chat_gateway_executor(routing_mode?, gateway_model_id?, gateway_model_group?, gateway_max_steps?, executor_runtime_id?, executor_runtime_group?, executor_id?, executor_fallback_to_builtin?, custom_system_prompt?)
- 任务/智能体/小队/技能/分析/流水线：search_tasks(q?, status?, kind?, limit?)、list_task_runs(job_id)、get_run_messages(job_id, issue_id?, run_id?, limit?)、list_agents_and_squads()、escalate_solo_task(job_id, squad_id?, guidance?)、steer_task(job_id, guidance, stage_id?, preempt?, target_agent_id?)、upsert_agent(id, name, ...) 、upsert_squad(...)、delete_task(job_id)、list_skills()、get_analytics(range?, scope?)、list_chat_pipelines(status?, limit?)、cancel_chat_pipeline(pipeline_id)
- 告警/节点/HA/日志/审计：list_alarms(status?)、manage_alarm(action, alarm_id?)、list_nodes()、set_node_maintenance(node_id, maintenance)、get_ha_status()、query_system_logs(level?, component?, q?, limit?)、list_audit_logs(limit?, action?, username?)
- AI/规则/消噪/LogKB/巡检/收件箱/配置/用户：get_ai_config()、switch_ai_config(model_id, scope?)、list_rules()、toggle_rule(rule_id, enabled)、list_noise_proposals(status?, limit?)、review_noise_proposal(id, action, comment?)、list_logkb_bundles()、list_autopilots()、trigger_autopilot(id, payload?)、manage_autopilot(action, id?)、list_inbox(status?, limit?)、mark_inbox_read(id, read?)、export_system_config(mode?)、list_users()、reset_chat_session(channel?, group_id?, thread_id?)（清空当前会话记忆/开启新话题，不删归档和任务）
约束：squad_id / agent_id / archive_id / runtime_id / target_ref_ids 只能从输入上下文中选择，禁止编造 ID。若用户刚上传了附件 attached_archive_id，优先使用它。涉及高危操作（如 delete_archive、delete_task、delete_runtime、set_node_maintenance(true)、manage_autopilot(delete)、manage_alarm(delete/clear_resolved)）且目标明确时直接返回 mcp_tool（系统会自动弹出二次确认草稿）；若目标不明确则选 clarify。注意识别否定语气（如“不用分析，只上传”必须选 upload_archive）。也可额外输出 intents[], need_summary, need_upload, need_diagnose, confidence(0~1)。`

	var raw string
	var llmErr error
	fallbackReason := ""
	callCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	if s.chatIntentCompleter != nil {
		raw, llmErr = s.chatIntentCompleter(callCtx, u.Username, systemPrompt, string(ctxJSON))
		if llmErr != nil {
			fallbackReason = "ai_call_failed"
		}
	} else if s.aiSvc != nil {
		raw, _, llmErr = s.aiSvc.CompleteDiagnosis(callCtx, u.Username, systemPrompt, string(ctxJSON))
		if llmErr != nil {
			fallbackReason = "ai_call_failed"
		}
	} else {
		llmErr = fmt.Errorf("AI service unavailable")
		fallbackReason = "ai_unavailable"
	}

	if llmErr != nil && errors.Is(llmErr, context.DeadlineExceeded) {
		fallbackReason = "ai_timeout"
	}

	var decision chatIntentDecision
	if llmErr == nil {
		cleaned := extractFirstJSONObject(raw)
		if err := json.Unmarshal([]byte(cleaned), &decision); err != nil {
			llmErr = err
			fallbackReason = "ai_invalid_json"
		}
	}

	if llmErr != nil {
		log.Printf("[ChatGateway] intent route fallback user=%s msg=%s reason=%s err=%v", u.Username, req.MessageID, fallbackReason, llmErr)
		// Graceful fallback when LLM is unavailable or returns unparseable output.
		return s.fallbackChatRoute(ctx, u, req, text, attachedArchiveID, filtered.Squads, filtered.Agents, fallbackReason, llmErr)
	}

	if decision.ArchiveID == "" && attachedArchiveID != "" {
		decision.ArchiveID = attachedArchiveID
	}

	action := strings.ToLower(strings.TrimSpace(decision.Action))
	if decision.NeedSummary && decision.NeedUpload && action != "summarize_and_upload" {
		action = "summarize_and_upload"
	} else if decision.NeedSummary && action == "" {
		action = "summarize_incident"
	}
	switch action {
	case "quick_query":
		return s.executeChatQuickQuery(ctx, u, req, decision.QueryKind, decision.ArchiveID, decision.Query)
	case "summarize_incident":
		return s.executeChatIncidentSummary(ctx, u, req, false, false, nil, nil)
	case "summarize_and_upload":
		var fu *model.ChatBridgeUploadFollowUp
		if decision.NeedDiagnose {
			if decision.SquadID != "" {
				fu = &model.ChatBridgeUploadFollowUp{
					Kind:         "squad",
					SquadID:      decision.SquadID,
					Title:        firstNonEmpty(decision.Title, truncateChatText(text, 60)),
					Description:  firstNonEmpty(decision.Description, text),
					WorkflowType: decision.WorkflowType,
				}
			} else if decision.AgentID != "" {
				fu = &model.ChatBridgeUploadFollowUp{
					Kind:        "solo",
					AgentID:     decision.AgentID,
					Title:       firstNonEmpty(decision.Title, truncateChatText(text, 60)),
					Description: firstNonEmpty(decision.Description, text),
				}
			}
		}
		return s.executeChatIncidentSummary(ctx, u, req, true, decision.MergeArchives, decision.TargetRefIDs, fu)
	case "upload_archive":
		chosen := resolveDecisionTargetRefs(decision.TargetRefIDs, filePool, req)
		if len(chosen) > 0 {
			return s.planChatFileUpload(u, req, chosen, decision.MergeArchives, "", "", "", "", nil, "")
		}
		if uploadable := filterUploadableRefs(filePool); len(uploadable) > 0 {
			return s.promptConfirmUpload(u, req, uploadable, decision.MergeArchives, "", "", nil, "")
		}
		return model.ChatInboundResponse{
			OK:             true,
			Action:         "missing_attachment",
			ReplyText:      "未检测到可上传的日志包附件。请引用包含日志压缩包/日志文件的消息，或随消息发送附件。",
			MentionUserIDs: []string{req.SenderID},
		}
	case "upload_and_diagnose":
		chosen := resolveDecisionTargetRefs(decision.TargetRefIDs, filePool, req)
		var fu *model.ChatBridgeUploadFollowUp
		if decision.SquadID != "" {
			fu = &model.ChatBridgeUploadFollowUp{
				Kind:         "squad",
				SquadID:      decision.SquadID,
				Title:        firstNonEmpty(decision.Title, truncateChatText(text, 60)),
				Description:  firstNonEmpty(decision.Description, text),
				WorkflowType: decision.WorkflowType,
			}
		} else if decision.AgentID != "" {
			fu = &model.ChatBridgeUploadFollowUp{
				Kind:        "solo",
				AgentID:     decision.AgentID,
				Title:       firstNonEmpty(decision.Title, truncateChatText(text, 60)),
				Description: firstNonEmpty(decision.Description, text),
			}
		}
		if len(chosen) > 0 {
			return s.planChatFileUpload(u, req, chosen, decision.MergeArchives, "", "", "", "", fu, "")
		}
		if uploadable := filterUploadableRefs(filePool); len(uploadable) > 0 {
			return s.promptConfirmUpload(u, req, uploadable, decision.MergeArchives, "", "", fu, "")
		}
		return model.ChatInboundResponse{
			OK:             true,
			Action:         "missing_attachment",
			ReplyText:      "未检测到待上传的日志包附件，请引用包含日志包的消息后再试。",
			MentionUserIDs: []string{req.SenderID},
		}
	case "create_squad_task":
		if decision.SquadID == "" {
			log.Printf("[ChatGateway] intent route fallback user=%s msg=%s reason=missing_target action=create_squad_task", u.Username, req.MessageID)
			return s.fallbackChatRoute(ctx, u, req, text, attachedArchiveID, filtered.Squads, filtered.Agents, "missing_target", nil)
		}
		title := firstNonEmpty(decision.Title, truncateChatText(text, 60))
		desc := firstNonEmpty(decision.Description, text)
		if s.effectiveChatGatewayConfig().RequireConfirmForSquad {
			summary := fmt.Sprintf("准备发起小队诊断任务（需你确认后执行）：\n- 小队：%s\n- 归档：%s\n- 问题：%s\n请引用本消息回复“确认”开始，或回复“取消”。", decision.SquadID, firstNonEmpty(decision.ArchiveID, "无"), title)
			return s.createDraftWithBinding(u, req, &model.ChatPendingDraft{
				Kind:         "confirm_squad",
				Action:       "create_squad_task",
				Title:        title,
				Description:  desc,
				SquadID:      decision.SquadID,
				ArchiveID:    decision.ArchiveID,
				WorkflowType: decision.WorkflowType,
			}, summary)
		}
		return s.createAndBindChatTaskOrDefer(u, req, "squad", decision.SquadID, "", decision.ArchiveID, title, desc, decision.WorkflowType)
	case "create_solo_task":
		if decision.AgentID == "" {
			log.Printf("[ChatGateway] intent route fallback user=%s msg=%s reason=missing_target action=create_solo_task", u.Username, req.MessageID)
			return s.fallbackChatRoute(ctx, u, req, text, attachedArchiveID, filtered.Squads, filtered.Agents, "missing_target", nil)
		}
		title := firstNonEmpty(decision.Title, truncateChatText(text, 60))
		desc := firstNonEmpty(decision.Description, text)
		return s.createAndBindChatTaskOrDefer(u, req, "solo", "", decision.AgentID, decision.ArchiveID, title, desc, "")
	case "task_control":
		op := firstNonEmpty(decision.ControlOp, "status")
		return s.executeChatTaskControl(u, req, op, decision.JobID)
	case "mcp_tool":
		return s.executeChatMCPToolAction(ctx, u, req, decision.ToolName, decision.ToolArgs, false)
	case "clarify":
		opts := make([]model.ChatClarifyOption, 0, len(decision.Options))
		lines := []string{firstNonEmpty(decision.Question, "请确认你要执行的操作：")}
		for i, o := range decision.Options {
			if i >= 5 {
				break
			}
			idx := i + 1
			opts = append(opts, model.ChatClarifyOption{
				Index:     idx,
				Label:     o.Label,
				Kind:      o.Kind,
				Value:     o.Value,
				ArchiveID: o.ArchiveID,
				FileRefID: o.FileRefID,
			})
			lines = append(lines, fmt.Sprintf("%d. %s", idx, o.Label))
		}
		lines = append(lines, "请引用本消息回复编号（如 1），或回复“取消”。")
		return s.createDraftWithBinding(u, req, &model.ChatPendingDraft{
			Kind:        "clarify",
			Title:       truncateChatText(text, 60),
			Description: text,
			ArchiveID:   decision.ArchiveID,
			Options:     opts,
		}, strings.Join(lines, "\n"))
	default:
		return model.ChatInboundResponse{OK: true, Action: "help", ReplyText: chatHelpText(), MentionUserIDs: []string{req.SenderID}}
	}
}

func formatChatFallbackHeader(reason string, cause error) string {
	switch reason {
	case "ai_unavailable":
		return "当前未配置可用的 AI 推理模型，未能自动识别意图。请选择要执行的入口："
	case "ai_timeout":
		return "AI 意图识别超时（>25s），未能自动确定执行方式。请选择要执行的入口："
	case "ai_call_failed":
		if cause != nil {
			detail := truncateChatText(strings.TrimSpace(cause.Error()), 120)
			if detail != "" {
				return fmt.Sprintf("AI 推理模型调用失败（%s），未能自动确定执行方式。请选择要执行的入口：", detail)
			}
		}
		return "AI 推理模型调用失败，未能自动确定执行方式。请选择要执行的入口："
	case "ai_invalid_json":
		return "AI 模型返回格式异常，未能解析执行意图。请选择要执行的入口："
	case "missing_target":
		return "AI 模型未能确定具体要执行的小队或专家。请选择要执行的入口："
	default:
		return "当前未能自动确定执行方式（AI 路由不可用或需你确认），请选择要执行的入口："
	}
}

func (s *Server) fallbackChatRoute(ctx context.Context, u *model.User, req model.ChatInboundRequest, text, attachedArchiveID string, squads []model.AgentSquad, agents []model.DiagnosisAgent, reason string, cause error) model.ChatInboundResponse {
	if isChatSessionResetIntent(text) {
		return s.handleChatSessionReset(u, req)
	}
	low := strings.ToLower(text)
	if attachedArchiveID == "" {
		if reqFmt, ok := parseRegenerateReportCommand(text); ok && isUnboundHistoricalTaskReportRequest(text) {
			return s.handleChatJobSlashCommand(ctx, u, req, "report", reqFmt)
		}
		if reqFmt, ok := parseSendReportCommand(text); ok && isUnboundHistoricalTaskReportRequest(text) {
			return s.handleChatJobSlashCommand(ctx, u, req, "send_report", reqFmt)
		}
	}
	if strings.Contains(low, "报告") {
		if strings.Contains(low, "ai") || strings.Contains(low, "诊断") || strings.Contains(low, "分析") || strings.Contains(low, "任务") || strings.Contains(low, "小队") || strings.Contains(low, "专家") {
			return s.executeChatQuickQuery(ctx, u, req, "task_result", attachedArchiveID, "")
		}
		return s.executeChatQuickQuery(ctx, u, req, "report", attachedArchiveID, "")
	}
	if strings.Contains(low, "归档") && (strings.Contains(low, "列表") || strings.Contains(low, "有哪些") || strings.Contains(low, "最近")) {
		return s.executeChatQuickQuery(ctx, u, req, "list_archives", "", "")
	}
	if strings.Contains(low, "状态") || strings.Contains(low, "进度") {
		return s.executeChatTaskControl(u, req, "status", "")
	}
	if len(squads) > 0 || len(agents) > 0 {
		opts := make([]model.ChatClarifyOption, 0, 5)
		lines := []string{formatChatFallbackHeader(reason, cause)}
		idx := 1
		for _, sq := range squads {
			if idx > 3 {
				break
			}
			opts = append(opts, model.ChatClarifyOption{Index: idx, Label: fmt.Sprintf("小队：%s (%s)", sq.Name, sq.ID), Kind: "squad", Value: sq.ID, ArchiveID: attachedArchiveID})
			lines = append(lines, fmt.Sprintf("%d. 小队：%s (%s)", idx, sq.Name, sq.ID))
			idx++
		}
		for _, ag := range agents {
			if idx > 5 {
				break
			}
			opts = append(opts, model.ChatClarifyOption{Index: idx, Label: fmt.Sprintf("专家：%s (%s)", ag.Name, ag.ID), Kind: "solo", Value: ag.ID, ArchiveID: attachedArchiveID})
			lines = append(lines, fmt.Sprintf("%d. 专家：%s (%s)", idx, ag.Name, ag.ID))
			idx++
		}
		lines = append(lines, "请引用本消息回复编号（如 1），或直接用 /squad <ID> <描述> 下发。")
		return s.createDraftWithBinding(u, req, &model.ChatPendingDraft{
			Kind:        "clarify",
			Title:       truncateChatText(text, 60),
			Description: text,
			ArchiveID:   attachedArchiveID,
			Options:     opts,
		}, strings.Join(lines, "\n"))
	}
	return model.ChatInboundResponse{OK: true, Action: "help", ReplyText: chatHelpText(), MentionUserIDs: []string{req.SenderID}}
}

func formatChatTaskResultSummary(jobID string, res map[string]interface{}) string {
	title := firstNonEmpty(chatString(res, "title"), jobID)
	status := firstNonEmpty(chatString(res, "status"), "unknown")
	lines := []string{fmt.Sprintf("🧠 AI 诊断报告：%s（%s，状态：%s）", truncateChatText(title, 60), jobID, status)}
	if verdict := chatString(res, "verdict"); verdict != "" {
		lines = append(lines, "结论："+verdict)
	}
	if rc := chatString(res, "root_cause_component"); rc != "" {
		lines = append(lines, "根因组件："+rc)
	}
	if summary := chatString(res, "summary"); summary != "" {
		lines = append(lines, "摘要："+truncateChatText(summary, 400))
	}
	if evCnt := chatInt(res, "evidence_count"); evCnt > 0 {
		lines = append(lines, fmt.Sprintf("关联证据：%d 条", evCnt))
	}
	if report := chatString(res, "final_report"); report != "" {
		lines = append(lines, "报告节选：\n"+truncateChatText(report, 700))
	}
	return strings.Join(lines, "\n")
}

func (s *Server) executeChatLatestReportQuery(ctx context.Context, u *model.User, req model.ChatInboundRequest, preferAI bool) model.ChatInboundResponse {
	_ = ctx
	var doneJobs []model.DiagnosisJob
	if jobs, err := s.store.ListDiagnoses(); err == nil {
		for _, j := range jobs {
			if !s.canViewDiagnosis(u, &j) || len(j.Issues) == 0 || j.Issues[0].Status != "done" {
				continue
			}
			doneJobs = append(doneJobs, j)
		}
		sort.Slice(doneJobs, func(i, j int) bool { return doneJobs[i].UpdatedAt.After(doneJobs[j].UpdatedAt) })
		if len(doneJobs) > 5 {
			doneJobs = doneJobs[:5]
		}
	}

	var repArchives []*model.LogArchive
	if archives, err := s.store.ListArchives("", true); err == nil {
		for _, a := range archives {
			if a.Status != "ready" || !a.HasReport || !s.canUserAccessArchive(u, a.ID) {
				continue
			}
			repArchives = append(repArchives, a)
		}
		sort.Slice(repArchives, func(i, j int) bool { return repArchives[i].UploadTime.After(repArchives[j].UploadTime) })
		if len(repArchives) > 5 {
			repArchives = repArchives[:5]
		}
	}

	if len(doneJobs) == 0 && len(repArchives) == 0 {
		return model.ChatInboundResponse{
			OK:             true,
			Action:         "quick_query",
			ReplyText:      "当前还没有可查看的 AI 分析报告或归档诊断报告。你可以先上传日志包或使用 /squad 发起一次诊断。",
			MentionUserIDs: []string{req.SenderID},
		}
	}

	var primaryText, webURL string
	showAIPrimary := preferAI && len(doneJobs) > 0 || (!preferAI && len(repArchives) == 0)
	if showAIPrimary {
		j := doneJobs[0]
		if res, err := s.agentGetTaskResult(u, j.ID, 1500); err == nil {
			primaryText = formatChatTaskResultSummary(j.ID, res)
			webURL = s.chatWebURL("job", j.ID)
		}
	} else {
		a := repArchives[0]
		if res, err := s.agentGetArchiveReport(u, a.ID, "", 10); err == nil {
			primaryText = formatChatReportSummary(a.ID, res)
			webURL = s.chatWebURL("archive", a.ID)
		}
	}
	if primaryText == "" {
		return model.ChatInboundResponse{
			OK:             true,
			Action:         "error",
			ReplyText:      "读取最新报告失败，请稍后重试或指定具体归档/任务 ID。",
			MentionUserIDs: []string{req.SenderID},
		}
	}
	if webURL != "" {
		primaryText += "\n详情：" + webURL
	}

	opts := make([]model.ChatClarifyOption, 0, 5)
	taskEntries := make([]model.ChatTaskListEntry, 0, 5)
	appendJobOpts := func() {
		for _, j := range doneJobs {
			if len(opts) >= 5 {
				break
			}
			label := fmt.Sprintf("[AI诊断] %s (%s)", truncateChatText(firstNonEmpty(j.Symptom, j.ID), 28), j.ID)
			idx := len(opts) + 1
			opts = append(opts, model.ChatClarifyOption{
				Index: idx,
				Label: label,
				Kind:  "task_result",
				Value: j.ID,
			})
			st := ""
			if len(j.Issues) > 0 {
				st = j.Issues[0].Status
			}
			taskEntries = append(taskEntries, model.ChatTaskListEntry{
				Index:  idx,
				JobID:  j.ID,
				Title:  j.Symptom,
				Kind:   j.Kind,
				Status: st,
			})
		}
	}
	appendArcOpts := func() {
		for _, a := range repArchives {
			if len(opts) >= 5 {
				break
			}
			label := fmt.Sprintf("[归档报告] %s (%s)", truncateChatText(firstNonEmpty(a.Filename, a.ID), 28), a.ID)
			opts = append(opts, model.ChatClarifyOption{
				Index:     len(opts) + 1,
				Label:     label,
				Kind:      "archive",
				Value:     a.ID,
				ArchiveID: a.ID,
			})
		}
	}
	if preferAI {
		appendJobOpts()
		appendArcOpts()
	} else {
		appendArcOpts()
		appendJobOpts()
	}
	if len(taskEntries) > 0 {
		s.recordChatSessionTaskList(req.Channel, req.GroupID, req.ThreadID, taskEntries)
	}

	if len(opts) > 1 {
		lines := []string{primaryText, "", "📋 最近可用报告（引用本消息回复编号即可切换查看，如 2）："}
		for _, o := range opts {
			lines = append(lines, fmt.Sprintf("%d. %s", o.Index, o.Label))
		}
		resp := s.createDraftWithBinding(u, req, &model.ChatPendingDraft{
			Kind:    "clarify",
			Title:   "切换查看分析报告",
			Options: opts,
		}, strings.Join(lines, "\n"))
		resp.WebURL = webURL
		return resp
	}

	return model.ChatInboundResponse{
		OK:             true,
		Action:         "quick_query",
		ReplyText:      primaryText,
		WebURL:         webURL,
		MentionUserIDs: []string{req.SenderID},
	}
}

func (s *Server) executeChatQuickQuery(ctx context.Context, u *model.User, req model.ChatInboundRequest, queryKind, archiveID, query string) model.ChatInboundResponse {
	switch strings.ToLower(strings.TrimSpace(queryKind)) {
	case "health":
		res, err := s.agentGetSystemHealth(u)
		if err != nil {
			return model.ChatInboundResponse{OK: true, Action: "error", ReplyText: "查询系统状态失败：" + err.Error(), MentionUserIDs: []string{req.SenderID}}
		}
		return model.ChatInboundResponse{OK: true, Action: "quick_query", ReplyText: formatChatHealthSummary(res), MentionUserIDs: []string{req.SenderID}}
	case "list_archives":
		res, err := s.agentListArchives(u, "", query, "ready", 5, 0)
		if err != nil {
			return model.ChatInboundResponse{OK: true, Action: "error", ReplyText: "查询归档列表失败：" + err.Error(), MentionUserIDs: []string{req.SenderID}}
		}
		return model.ChatInboundResponse{OK: true, Action: "quick_query", ReplyText: formatChatArchivesSummary(res), MentionUserIDs: []string{req.SenderID}}
	case "task_result":
		targetJobID := firstNonEmpty(query, archiveID)
		if targetJobID == "" {
			return s.executeChatLatestReportQuery(ctx, u, req, true)
		}
		res, err := s.agentGetTaskResult(u, targetJobID, 2500)
		if err != nil {
			return model.ChatInboundResponse{OK: true, Action: "error", ReplyText: "读取 AI 诊断报告失败：" + err.Error(), MentionUserIDs: []string{req.SenderID}}
		}
		webURL := s.chatWebURL("job", targetJobID)
		reply := formatChatTaskResultSummary(targetJobID, res)
		if webURL != "" {
			reply += "\n详情：" + webURL
		}
		return model.ChatInboundResponse{OK: true, Action: "quick_query", ReplyText: reply, WebURL: webURL, MentionUserIDs: []string{req.SenderID}}
	case "report":
		if archiveID == "" {
			lowText := strings.ToLower(req.Text)
			preferAI := strings.Contains(lowText, "ai") || strings.Contains(req.Text, "诊断") || strings.Contains(req.Text, "分析")
			return s.executeChatLatestReportQuery(ctx, u, req, preferAI)
		}
		res, err := s.agentGetArchiveReport(u, archiveID, "", 10)
		if err != nil {
			return model.ChatInboundResponse{OK: true, Action: "error", ReplyText: "读取归档报告失败：" + err.Error(), MentionUserIDs: []string{req.SenderID}}
		}
		webURL := s.chatWebURL("archive", archiveID)
		reply := formatChatReportSummary(archiveID, res)
		if webURL != "" {
			reply += "\n详情：" + webURL
		}
		return model.ChatInboundResponse{OK: true, Action: "quick_query", ReplyText: reply, WebURL: webURL, MentionUserIDs: []string{req.SenderID}}
	case "search_logs":
		if archiveID == "" {
			return model.ChatInboundResponse{OK: true, Action: "error", ReplyText: "请提供要检索的归档 ID。", MentionUserIDs: []string{req.SenderID}}
		}
		res, err := s.agentSearchLogs(ctx, u, agentSearchLogsRequest{ArchiveID: archiveID, Keyword: query, Limit: 10})
		if err != nil {
			return model.ChatInboundResponse{OK: true, Action: "error", ReplyText: "检索日志失败：" + err.Error(), MentionUserIDs: []string{req.SenderID}}
		}
		webURL := s.chatWebURL("archive", archiveID)
		reply := formatChatSearchSummary(archiveID, query, res)
		if webURL != "" {
			reply += "\n详情：" + webURL
		}
		return model.ChatInboundResponse{OK: true, Action: "quick_query", ReplyText: reply, WebURL: webURL, MentionUserIDs: []string{req.SenderID}}
	case "logkb":
		res, err := s.agentSearchLogKB(ctx, u, query, "", 5)
		if err != nil {
			return model.ChatInboundResponse{OK: true, Action: "error", ReplyText: "检索 LogKB 失败：" + err.Error(), MentionUserIDs: []string{req.SenderID}}
		}
		return model.ChatInboundResponse{OK: true, Action: "quick_query", ReplyText: formatChatLogKBSummary(query, res), MentionUserIDs: []string{req.SenderID}}
	default:
		return model.ChatInboundResponse{OK: true, Action: "help", ReplyText: chatHelpText(), MentionUserIDs: []string{req.SenderID}}
	}
}

func chatMap(v interface{}) map[string]interface{} {
	if m, ok := v.(map[string]interface{}); ok {
		return m
	}
	return nil
}

func chatInt(m map[string]interface{}, key string) int {
	if m == nil {
		return 0
	}
	switch v := m[key].(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	}
	return 0
}

func chatString(m map[string]interface{}, key string) string {
	if m == nil {
		return ""
	}
	if s, ok := m[key].(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}

func formatChatBytes(b int64) string {
	const (
		kb = 1024
		mb = 1024 * kb
		gb = 1024 * mb
	)
	switch {
	case b >= gb:
		return fmt.Sprintf("%.2f GB", float64(b)/float64(gb))
	case b >= mb:
		return fmt.Sprintf("%.1f MB", float64(b)/float64(mb))
	case b >= kb:
		return fmt.Sprintf("%.1f KB", float64(b)/float64(kb))
	default:
		return fmt.Sprintf("%d B", b)
	}
}

func formatChatHealthSummary(res map[string]interface{}) string {
	statusLabel := "正常"
	if st := strings.ToLower(chatString(res, "status")); st != "" && st != "ok" {
		statusLabel = st
	}
	version := firstNonEmpty(chatString(res, "version"), "未知")

	ha := chatMap(res["ha"])
	haMode := chatString(ha, "mode")
	haRole := chatString(ha, "role")
	modeLabel := "单机模式"
	if haMode != "" && haMode != "standalone" {
		modeLabel = fmt.Sprintf("高可用 (%s)", haMode)
	}
	roleLabel := "主节点 (Active)"
	if strings.EqualFold(haRole, "standby") {
		roleLabel = "备节点 (Standby)"
	}

	nodes := chatMap(res["nodes"])
	nodeOnline := chatInt(nodes, "online")
	nodeTotal := chatInt(nodes, "total")
	nodeOffline := chatInt(nodes, "offline")
	nodeLine := fmt.Sprintf("- 存储节点：%d / %d 在线", nodeOnline, nodeTotal)
	if nodeOffline > 0 {
		nodeLine += fmt.Sprintf("（%d 离线）", nodeOffline)
	}

	rts := chatMap(res["runtimes"])
	rtOnline := chatInt(rts, "online")
	rtTotal := chatInt(rts, "total")
	rtApproved := chatInt(rts, "approved")
	rtLine := fmt.Sprintf("- 诊断运行时：%d / %d 在线（已批准 %d）", rtOnline, rtTotal, rtApproved)
	if execs, ok := rts["executors"].([]string); ok && len(execs) > 0 {
		rtLine += "，可用执行器：" + strings.Join(execs, "、")
	}

	jobs := chatMap(res["jobs"])
	jobsActive := chatInt(jobs, "active")
	jobsBlocked := chatInt(jobs, "blocked")
	jobsTotal := chatInt(jobs, "total")
	jobsLine := fmt.Sprintf("- 诊断任务：活跃 %d 个，阻塞 %d 个，累计 %d 个", jobsActive, jobsBlocked, jobsTotal)

	return strings.Join([]string{
		fmt.Sprintf("系统健康状态：%s", statusLabel),
		fmt.Sprintf("- 版本：%s", version),
		fmt.Sprintf("- 运行模式：%s · %s", modeLabel, roleLabel),
		nodeLine,
		rtLine,
		jobsLine,
	}, "\n")
}

func formatChatArchivesSummary(res map[string]interface{}) string {
	total := chatInt(res, "total")
	items, _ := res["items"].([]map[string]interface{})
	if len(items) == 0 {
		return "最近没有就绪的日志归档。"
	}
	lines := []string{fmt.Sprintf("最近就绪归档（共 %d 个，展示前 %d 个）：", total, len(items))}
	for i, it := range items {
		id := chatString(it, "id")
		name := firstNonEmpty(chatString(it, "remark"), chatString(it, "filename"), id)
		var sizeBytes int64
		if v, ok := it["size"].(int64); ok {
			sizeBytes = v
		} else if v, ok := it["size"].(int); ok {
			sizeBytes = int64(v)
		} else if v, ok := it["size"].(float64); ok {
			sizeBytes = int64(v)
		}
		meta := make([]string, 0, 4)
		if cat := chatString(it, "category"); cat != "" {
			meta = append(meta, cat)
		}
		if sizeBytes > 0 {
			meta = append(meta, formatChatBytes(sizeBytes))
		}
		if fc := chatInt(it, "file_count"); fc > 0 {
			meta = append(meta, fmt.Sprintf("%d 文件", fc))
		}
		if tags, ok := it["tags"].([]string); ok && len(tags) > 0 {
			meta = append(meta, "标签:"+strings.Join(tags, ","))
		}
		line := fmt.Sprintf("%d. %s (%s)", i+1, name, id)
		if len(meta) > 0 {
			line += " — " + strings.Join(meta, " · ")
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

func formatChatReportSummary(archiveID string, res map[string]interface{}) string {
	name := firstNonEmpty(chatString(res, "archive_name"), archiveID)
	score := chatInt(res, "health_score")
	totalEvents := chatInt(res, "total_events")
	lines := []string{
		fmt.Sprintf("归档 %s 诊断报告摘要：", name),
		fmt.Sprintf("- 健康分：%d", score),
		fmt.Sprintf("- 检出事件：%d 条", totalEvents),
	}
	if sev, ok := res["severity_summary"].(map[string]int); ok && len(sev) > 0 {
		parts := make([]string, 0, 4)
		for _, k := range []string{"FATAL", "CRITICAL", "WARNING", "INFO"} {
			if c := sev[k]; c > 0 {
				parts = append(parts, fmt.Sprintf("%s %d", k, c))
			}
		}
		if len(parts) > 0 {
			lines = append(lines, "- 级别分布："+strings.Join(parts, " / "))
		}
	}
	if summary := chatString(res, "summary_text"); summary != "" {
		lines = append(lines, "- 摘要："+truncateChatText(summary, 280))
	}
	if roots, ok := res["root_causes"].([]model.DiagnosisEvent); ok && len(roots) > 0 {
		parts := make([]string, 0, len(roots))
		for _, rc := range roots {
			label := firstNonEmpty(rc.RuleName, rc.Description, rc.RuleID)
			if label != "" {
				parts = append(parts, label)
			}
		}
		if len(parts) > 0 {
			lines = append(lines, "- 疑似根因："+truncateChatText(strings.Join(parts, "；"), 240))
		}
	}
	return strings.Join(lines, "\n")
}

func formatChatSearchSummary(archiveID, query string, res *model.SearchResponse) string {
	if res == nil || len(res.Hits) == 0 {
		return fmt.Sprintf("归档 %s 中未检索到关键词「%s」的匹配日志。", archiveID, query)
	}
	lines := []string{fmt.Sprintf("归档 %s 检索结果（关键词：%s，共命中 %d 条，展示前 %d 条）：", archiveID, query, res.TotalHits, len(res.Hits))}
	limit := len(res.Hits)
	if limit > 5 {
		limit = 5
	}
	for i := 0; i < limit; i++ {
		h := res.Hits[i]
		lines = append(lines, fmt.Sprintf("%d. %s:%d %s", i+1, h.FilePath, h.LineNumber, truncateChatText(strings.TrimSpace(h.Content), 140)))
	}
	return strings.Join(lines, "\n")
}

func formatChatLogKBSummary(query string, res map[string]interface{}) string {
	hits, _ := res["hits"].([]model.LogKBSearchHit)
	if len(hits) == 0 {
		return fmt.Sprintf("LogKB 未检索到与「%s」相关的知识条目。", query)
	}
	lines := []string{fmt.Sprintf("LogKB 检索结果（关键词：%s，命中 %d 条）：", query, len(hits))}
	for i, h := range hits {
		comp := h.Module
		if len(h.Components) > 0 {
			comp = strings.Join(h.Components, ",")
		}
		label := firstNonEmpty(h.DirectTrigger, h.RawFormat, h.CardID)
		line := fmt.Sprintf("%d. [%s] %s", i+1, firstNonEmpty(comp, "通用"), truncateChatText(label, 140))
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

func (s *Server) executeChatListTasks(u *model.User, req model.ChatInboundRequest) model.ChatInboundResponse {
	if s.store == nil {
		return model.ChatInboundResponse{OK: true, Action: "error", ReplyText: "存储不可用，无法查询任务列表。", MentionUserIDs: []string{req.SenderID}}
	}
	jobs, err := s.store.ListDiagnoses()
	if err != nil {
		return model.ChatInboundResponse{OK: true, Action: "error", ReplyText: "查询任务列表失败：" + err.Error(), MentionUserIDs: []string{req.SenderID}}
	}
	sort.Slice(jobs, func(i, j int) bool { return jobs[i].UpdatedAt.After(jobs[j].UpdatedAt) })
	var entries []model.ChatTaskListEntry
	lines := []string{"📋 最近可访问的诊断任务："}
	for i := range jobs {
		j := &jobs[i]
		if !s.canViewDiagnosis(u, j) {
			continue
		}
		st := ""
		if len(j.Issues) > 0 {
			st = j.Issues[0].Status
		}
		idx := len(entries) + 1
		entries = append(entries, model.ChatTaskListEntry{
			Index:  idx,
			JobID:  j.ID,
			Title:  j.Symptom,
			Kind:   j.Kind,
			Status: st,
		})
		lines = append(lines, fmt.Sprintf("%d. `%s` [%s] %s", idx, j.ID, firstNonEmpty(st, "unknown"), truncateChatText(firstNonEmpty(j.Symptom, j.ID), 40)))
		if len(entries) >= 10 {
			break
		}
	}
	if len(entries) == 0 {
		return model.ChatInboundResponse{OK: true, Action: "not_found", ReplyText: "当前没有可查看的诊断任务。", MentionUserIDs: []string{req.SenderID}}
	}
	s.recordChatSessionTaskList(req.Channel, req.GroupID, req.ThreadID, entries)
	lines = append(lines, "", "可直接使用编号操作：`/status 2`、`/cancel 2`、`/retry 2`、`/report 2`，或引用本消息回复如 `取消 2`。")
	return model.ChatInboundResponse{
		OK:             true,
		Action:         "list_tasks",
		ReplyText:      strings.Join(lines, "\n"),
		MentionUserIDs: []string{req.SenderID},
	}
}

func (s *Server) executeChatTaskControl(u *model.User, req model.ChatInboundRequest, op, jobID string) model.ChatInboundResponse {
	jobID = strings.TrimSpace(jobID)
	if jobID != "" && !strings.HasPrefix(jobID, "task-") {
		resolvedID, isRef, errMsg := s.resolveChatTaskRef(u, req, jobID)
		if isRef {
			if errMsg != "" {
				return model.ChatInboundResponse{OK: true, Action: "not_found", ReplyText: errMsg, MentionUserIDs: []string{req.SenderID}}
			}
			jobID = resolvedID
		}
	}
	if jobID == "" {
		jobs, _ := s.store.ListDiagnoses()
		sort.Slice(jobs, func(i, j int) bool { return jobs[i].UpdatedAt.After(jobs[j].UpdatedAt) })
		for _, j := range jobs {
			if j.Owner == u.Username {
				jobID = j.ID
				break
			}
		}
	}
	if jobID == "" {
		return model.ChatInboundResponse{OK: true, Action: "not_found", ReplyText: "没有找到你最近发起的诊断任务。", MentionUserIDs: []string{req.SenderID}}
	}
	job, err := s.store.GetDiagnosis(jobID)
	if err != nil || job == nil {
		return model.ChatInboundResponse{OK: true, Action: "not_found", ReplyText: fmt.Sprintf("任务 %s 不存在。", jobID), MentionUserIDs: []string{req.SenderID}}
	}
	if !s.canViewDiagnosis(u, job) {
		return model.ChatInboundResponse{OK: true, Action: "forbidden", ReplyText: fmt.Sprintf("你无权访问任务 %s。", jobID), MentionUserIDs: []string{req.SenderID}}
	}
	if strings.EqualFold(op, "cancel") {
		if !canManageSquadTask(u, job) {
			return model.ChatInboundResponse{OK: true, Action: "forbidden", ReplyText: fmt.Sprintf("该任务由 @%s 发起，请由 @%s 或管理员操作取消。", job.Owner, job.Owner), JobID: jobID, MentionUserIDs: []string{req.SenderID}}
		}
		if err := s.store.UpdateDiagnosis(jobID, diagnosis.Cancel); err != nil {
			return model.ChatInboundResponse{OK: true, Action: "error", ReplyText: "取消任务失败：" + err.Error(), JobID: jobID, MentionUserIDs: []string{req.SenderID}}
		}
		if updated, e := s.store.GetDiagnosis(jobID); e == nil {
			s.syncAutopilotRunForJob(updated)
			s.dispatchJobCallbackAsync(updated, "cancelled")
			s.publishChatJobEvent(updated, "cancelled", nil)
		}
		return model.ChatInboundResponse{OK: true, Action: "task_cancelled", ReplyText: fmt.Sprintf("[%s] 任务已取消。", jobID), JobID: jobID, MentionUserIDs: []string{req.SenderID}}
	}

	status := ""
	summary := ""
	if len(job.Issues) > 0 {
		status = job.Issues[0].Status
		if job.Issues[0].Result != nil {
			summary = job.Issues[0].Result.Summary
		}
	}
	webURL := s.chatWebURL("job", job.ID)
	reply := fmt.Sprintf("[%s] 状态：%s\n标题：%s", job.ID, status, firstNonEmpty(job.Symptom, job.ID))
	if summary != "" {
		reply += "\n摘要：" + truncateChatText(summary, 500)
	}
	if webURL != "" {
		reply += "\n详情：" + webURL
	}
	return model.ChatInboundResponse{OK: true, Action: "task_status", ReplyText: reply, JobID: job.ID, WebURL: webURL, MentionUserIDs: []string{req.SenderID}}
}

func normalizeSummaryCompareText(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range s {
		switch r {
		case ' ', '\t', '\r', '\n', '(', ')', '（', '）', '：', ':', '，', ',', '。', '.', '、', '-', '_', '#', '*', '`', '"', '\'':
			continue
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func isTitleLikeSummary(summary, title string) bool {
	s := strings.TrimSpace(summary)
	if s == "" {
		return true
	}
	ns := normalizeSummaryCompareText(s)
	nt := normalizeSummaryCompareText(title)
	if ns == "" {
		return true
	}
	if nt != "" {
		if ns == nt || strings.HasPrefix(nt, ns) || (strings.HasPrefix(ns, nt) && len([]rune(ns))-len([]rune(nt)) <= 12) {
			return true
		}
		// Handle cases like title="抓包.7z 丢包原因分析（操作系统专家）" vs summary="抓包.7z 丢包原因分析（操作系统视角）".
		baseTitle := nt
		for _, suffix := range []string{"操作系统专家", "网络专家", "存储专家", "专家", "诊断", "排查", "分析报告", "报告"} {
			baseTitle = strings.TrimSuffix(baseTitle, suffix)
		}
		baseSum := ns
		for _, suffix := range []string{"操作系统视角", "网络视角", "存储视角", "视角", "分析报告", "报告"} {
			baseSum = strings.TrimSuffix(baseSum, suffix)
		}
		if len([]rune(baseTitle)) >= 6 && baseSum == baseTitle {
			return true
		}
	}
	return len([]rune(s)) <= 20
}

func effectiveChatResultSummary(title string, res *model.DiagnosisFinding) string {
	if res == nil {
		return ""
	}
	summary := strings.TrimSpace(res.Summary)
	report := strings.TrimSpace(res.Report)
	if report != "" && isTitleLikeSummary(summary, title) {
		if extracted := strings.TrimSpace(diagnosis.ExtractReportSummary(report)); extracted != "" && !isTitleLikeSummary(extracted, title) {
			return extracted
		}
	}
	return summary
}

func (s *Server) buildChatJobDoneLines(job *model.DiagnosisJob, title string, artLinks []model.ChatArtifactLink) []string {
	if strings.TrimSpace(title) == "" {
		title = job.ID
	}
	lines := []string{fmt.Sprintf("[%s] 诊断完成：%s", job.ID, title)}
	if len(job.Issues) > 0 && job.Issues[0].Result != nil {
		if sum := effectiveChatResultSummary(title, job.Issues[0].Result); sum != "" {
			sumLimit := 700
			if len(artLinks) > 0 {
				sumLimit = 500
			}
			if job.Config.ReportPolicy != nil && job.Config.ReportPolicy.SummaryMaxChars > 0 {
				sumLimit = job.Config.ReportPolicy.EffectiveSummaryMaxChars()
			}
			lines = append(lines, "结论摘要："+truncateChatText(sum, sumLimit))
		}
		if rc := strings.TrimSpace(job.Issues[0].Result.RootCauseComponent); rc != "" {
			lines = append(lines, "根因组件："+truncateChatText(rc, 300))
		}
	}
	if job.IsSolo() {
		lines = append(lines, "直接引用本消息可继续追问，或回复“重置会话：<新问题>”。")
	} else {
		lines = append(lines, "直接引用本消息可继续追问、补充新线索，或 @成员ID 定向排查。")
	}
	return lines
}

func (s *Server) publishChatJobEvent(job *model.DiagnosisJob, status string, completedIssue *model.DiagnosisIssue) {
	if job != nil && s.store != nil {
		if s.onChatPipelineJobEvent(job, status, completedIssue) {
			return
		}
	}
	if job == nil || strings.TrimSpace(job.ExternalChannel) == "" || strings.TrimSpace(job.ExternalGroupID) == "" {
		return
	}
	if s.store == nil {
		return
	}
	title := strings.TrimSpace(job.Symptom)
	if title == "" {
		title = job.ID
	}
	webURL := s.chatWebURL("job", job.ID)
	artLinks := s.buildChatArtifactLinks(job)
	var lines []string
	switch status {
	case "done":
		lines = s.buildChatJobDoneLines(job, title, artLinks)
	case "blocked":
		lines = append(lines, fmt.Sprintf("[%s] 需要 @%s 确认：%s", job.ID, job.Owner, title))
		var root *model.DiagnosisIssue
		if len(job.Issues) > 0 {
			root = &job.Issues[0]
		}
		var reasonResult *model.DiagnosisFinding
		if root != nil && root.Result != nil && (strings.TrimSpace(root.Result.BlockingReason) != "" || strings.TrimSpace(root.Result.BlockingResource) != "") {
			reasonResult = root.Result
		} else if completedIssue != nil && completedIssue.Result != nil && (strings.TrimSpace(completedIssue.Result.BlockingReason) != "" || strings.TrimSpace(completedIssue.Result.BlockingResource) != "") {
			reasonResult = completedIssue.Result
		}
		if reasonResult != nil {
			if br := strings.TrimSpace(reasonResult.BlockingReason); br != "" {
				lines = append(lines, "阻塞原因："+truncateChatText(br, 300))
			}
			if bres := strings.TrimSpace(reasonResult.BlockingResource); bres != "" {
				lines = append(lines, "阻塞资源："+truncateChatText(bres, 200))
			}
		}
		qs := collectJobBlockingQuestions(job)
		if len(qs) == 0 && completedIssue != nil && completedIssue.Result != nil {
			qs = completedIssue.Result.BlockingQuestions
		}
		if len(qs) == 0 {
			if root != nil && root.Result != nil && strings.TrimSpace(root.Result.Summary) != "" {
				lines = append(lines, truncateChatText(root.Result.Summary, 400))
			} else if root != nil && strings.TrimSpace(root.Error) != "" {
				lines = append(lines, "阻塞详情："+truncateChatText(root.Error, 400))
			}
		} else {
			lines = append(lines, formatBlockingQuestionsLines(qs)...)
		}
		lines = append(lines, "直接引用本消息回复选项编号（如 1、1,2）或具体线索即可恢复；也支持回复“重试”或“取消”。")
	case "failed":
		lines = append(lines, fmt.Sprintf("[%s] 诊断失败：%s", job.ID, title))
		if len(job.Issues) > 0 && strings.TrimSpace(job.Issues[0].Error) != "" {
			lines = append(lines, "原因："+truncateChatText(job.Issues[0].Error, 400))
		}
		lines = append(lines, "直接引用本消息回复“重试”或补充新线索即可重新执行。")
	case "cancelled":
		lines = append(lines, fmt.Sprintf("[%s] 任务已取消：%s", job.ID, title))
	default:
		return
	}
	if artSection := formatChatArtifactSection(artLinks); artSection != "" {
		lines = append(lines, artSection)
	}
	if webURL != "" {
		lines = append(lines, "详情："+webURL)
	}

	bindingID := diagnosis.ID("cbind-")
	_ = s.store.SaveChatBinding(&model.ChatBindingRecord{
		ID:        bindingID,
		Channel:   job.ExternalChannel,
		GroupID:   job.ExternalGroupID,
		ThreadID:  job.ExternalThreadID,
		JobID:     job.ID,
		Owner:     job.Owner,
		CreatedAt: time.Now().UTC(),
	})

	ev := &model.ChatOutboundEvent{
		EventID:          diagnosis.ID("cev-"),
		Channel:          job.ExternalChannel,
		GroupID:          job.ExternalGroupID,
		ThreadID:         job.ExternalThreadID,
		ReplyToMessageID: job.ExternalMessageID,
		MentionUserIDs:   []string{job.Owner},
		JobID:            job.ID,
		BindingID:        bindingID,
		Status:           status,
		Title:            title,
		Text:             truncateChatText(strings.Join(lines, "\n"), 3200),
		WebURL:           webURL,
		Artifacts:        artLinks,
		CreatedAt:        time.Now().UTC(),
	}
	if _, err := s.store.AppendChatOutboundEvent(ev); err == nil {
		s.notifyChatOutbound()
	} else {
		log.Printf("[ChatGateway] append outbound event failed job=%s status=%s channel=%s group=%s: %v", job.ID, status, job.ExternalChannel, job.ExternalGroupID, err)
	}
	if status == "done" || status == "failed" {
		s.recordChatSessionOutbound(job.ExternalChannel, job.ExternalGroupID, job.ExternalThreadID, title, ev.Text, job.ID, "", "")
	}
}

func (s *Server) listCompactArchivesForRouter(u *model.User, limit int) []map[string]interface{} {
	archives, err := s.store.ListArchives("", true)
	if err != nil {
		return nil
	}
	sort.Slice(archives, func(i, j int) bool { return archives[i].UploadTime.After(archives[j].UploadTime) })
	out := make([]map[string]interface{}, 0, limit)
	for _, a := range archives {
		if a.Status != "ready" || !s.canUserAccessArchive(u, a.ID) {
			continue
		}
		out = append(out, map[string]interface{}{
			"id":          a.ID,
			"filename":    a.Filename,
			"tags":        a.Tags,
			"has_report":  a.HasReport,
			"upload_time": a.UploadTime.Format("2006-01-02 15:04"),
		})
		if len(out) >= limit {
			break
		}
	}
	return out
}

func (s *Server) listCompactJobsForRouter(u *model.User, limit int) []map[string]interface{} {
	jobs, err := s.store.ListDiagnoses()
	if err != nil {
		return nil
	}
	sort.Slice(jobs, func(i, j int) bool { return jobs[i].UpdatedAt.After(jobs[j].UpdatedAt) })
	out := make([]map[string]interface{}, 0, limit)
	for _, j := range jobs {
		if !s.canViewDiagnosis(u, &j) {
			continue
		}
		st := ""
		if len(j.Issues) > 0 {
			st = j.Issues[0].Status
		}
		out = append(out, map[string]interface{}{
			"id":     j.ID,
			"title":  truncateChatText(j.Symptom, 60),
			"kind":   j.Kind,
			"status": st,
			"owner":  j.Owner,
		})
		if len(out) >= limit {
			break
		}
	}
	return out
}

func normalizeChatChannel(ch string) string {
	ch = strings.TrimSpace(ch)
	if ch == "" {
		return "internal"
	}
	return ch
}

// listCompactGroupArchivesForRouter returns only archives associated with (channel, groupID)
// that the initiating user can access. Falls back to user-global listing when groupID is empty.
func (s *Server) listCompactGroupArchivesForRouter(u *model.User, channel, groupID string, limit int) []map[string]interface{} {
	if s.store == nil {
		return nil
	}
	gid := strings.TrimSpace(groupID)
	if gid == "" {
		return s.listCompactArchivesForRouter(u, limit)
	}
	if limit <= 0 {
		limit = 10
	}
	ch := normalizeChatChannel(channel)
	seen := make(map[string]struct{})
	addID := func(id string) {
		id = strings.TrimSpace(id)
		if id != "" {
			seen[id] = struct{}{}
		}
	}
	if grpArc, err := s.store.GetChatGroupArchive(ch, gid); err == nil && grpArc != nil {
		addID(grpArc.ArchiveID)
	}
	if bindings, err := s.store.ListChatBindingsByGroup(ch, gid, 50); err == nil {
		for _, b := range bindings {
			addID(b.ArchiveID)
		}
	}
	if uploads, err := s.store.ListChatFileUploadsByGroup(ch, gid, 50); err == nil {
		for _, up := range uploads {
			addID(up.ArchiveID)
		}
	}
	if pipes, err := s.store.ListChatPipelines("", "", 50); err == nil {
		for _, p := range pipes {
			if normalizeChatChannel(p.Channel) == ch && strings.TrimSpace(p.GroupID) == gid {
				for _, aid := range p.ArchiveIDs {
					addID(aid)
				}
			}
		}
	}
	if len(seen) == 0 {
		return nil
	}
	var archives []model.LogArchive
	for id := range seen {
		arc, err := s.store.GetArchive(id)
		if err != nil || arc == nil || arc.Status != "ready" || !s.canUserAccessArchive(u, arc.ID) {
			continue
		}
		archives = append(archives, *arc)
	}
	sort.Slice(archives, func(i, j int) bool { return archives[i].UploadTime.After(archives[j].UploadTime) })
	out := make([]map[string]interface{}, 0, limit)
	for _, a := range archives {
		out = append(out, map[string]interface{}{
			"id":          a.ID,
			"filename":    a.Filename,
			"tags":        a.Tags,
			"has_report":  a.HasReport,
			"upload_time": a.UploadTime.Format("2006-01-02 15:04"),
		})
		if len(out) >= limit {
			break
		}
	}
	return out
}

// listCompactGroupJobsForRouter returns only diagnosis jobs associated with (channel, groupID)
// that the initiating user can view. Falls back to user-global listing when groupID is empty.
func (s *Server) listCompactGroupJobsForRouter(u *model.User, channel, groupID string, limit int) []map[string]interface{} {
	if s.store == nil {
		return nil
	}
	gid := strings.TrimSpace(groupID)
	if gid == "" {
		return s.listCompactJobsForRouter(u, limit)
	}
	if limit <= 0 {
		limit = 5
	}
	ch := normalizeChatChannel(channel)
	seen := make(map[string]struct{})
	addID := func(id string) {
		id = strings.TrimSpace(id)
		if id != "" {
			seen[id] = struct{}{}
		}
	}
	if bindings, err := s.store.ListChatBindingsByGroup(ch, gid, 50); err == nil {
		for _, b := range bindings {
			addID(b.JobID)
		}
	}
	if pipes, err := s.store.ListChatPipelines("", "", 50); err == nil {
		for _, p := range pipes {
			if normalizeChatChannel(p.Channel) == ch && strings.TrimSpace(p.GroupID) == gid {
				addID(p.JobID)
			}
		}
	}
	if len(seen) == 0 {
		return nil
	}
	var jobs []model.DiagnosisJob
	for id := range seen {
		j, err := s.store.GetDiagnosis(id)
		if err != nil || j == nil || !s.canViewDiagnosis(u, j) {
			continue
		}
		jobs = append(jobs, *j)
	}
	sort.Slice(jobs, func(i, j int) bool { return jobs[i].UpdatedAt.After(jobs[j].UpdatedAt) })
	out := make([]map[string]interface{}, 0, limit)
	for _, j := range jobs {
		st := ""
		if len(j.Issues) > 0 {
			st = j.Issues[0].Status
		}
		out = append(out, map[string]interface{}{
			"id":     j.ID,
			"title":  truncateChatText(j.Symptom, 60),
			"kind":   j.Kind,
			"status": st,
			"owner":  j.Owner,
		})
		if len(out) >= limit {
			break
		}
	}
	return out
}

func compactSquadsForRouter(squads []model.AgentSquad) []map[string]string {
	out := make([]map[string]string, 0, len(squads))
	for _, sq := range squads {
		out = append(out, map[string]string{
			"id":            sq.ID,
			"name":          sq.Name,
			"workflow_type": sq.WorkflowType,
			"description":   truncateChatText(sq.Description, 80),
		})
	}
	return out
}

func compactAgentsForRouter(agents []model.DiagnosisAgent) []map[string]string {
	out := make([]map[string]string, 0, len(agents))
	for _, ag := range agents {
		out = append(out, map[string]string{
			"id":          ag.ID,
			"name":        ag.Name,
			"description": truncateChatText(ag.Instructions, 80),
		})
	}
	return out
}

func extractFirstJSONObject(raw string) string {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "```") {
		s = strings.TrimPrefix(s, "```json")
		s = strings.TrimPrefix(s, "```")
		s = strings.TrimSuffix(s, "```")
		s = strings.TrimSpace(s)
	}
	if obj, ok := diagnosis.ExtractFirstJSONObject(s); ok {
		return obj
	}
	return s
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if tv := strings.TrimSpace(v); tv != "" {
			return tv
		}
	}
	return ""
}

func chatHelpText() string {
	return "你可以直接 @我 用自然语言下发日志查询、诊断任务或全平台运维操作，例如：\n" +
		"- “帮我看下最近有哪些日志归档”\n" +
		"- “查一下 arc_xxx 里 timeout 相关报错”\n" +
		"- “用存储专家小队排查刚上传的日志”\n" +
		"- “删除归档包 arc_xxx”（高危操作会先弹出二次确认）\n" +
		"- “把 lead 专家绑定到 opencode 执行器”\n" +
		"也支持快捷指令：/new（开启新话题并清空当前会话记忆）、/tasks（列出最近任务并支持按编号操作，如 /status 2、/cancel 2、/retry 2、/report 2）、/health、/ha、/logs [关键词]、/status [job_id|编号]、/cancel <job_id|编号>、/squad <ID> <描述>、/solo <ID> <描述>、/reply [job_id|编号] <答复或追问>、/steer [job_id|编号] [--preempt] <新线索>、/retry [job_id|编号] [线索]、/report [job_id|编号] [docx|html|md]（重新生成正式报告，不触发重诊断）、/archive rotate（开启本群新归档包）、/runtimes、/alarms、/nodes、/autopilots、/inbox、/noise、/delete <archive_id>。\n" +
		"群聊附件默认持续追加到同一归档包（以 群名_群ID 命名）；私聊无需 @我 且不会自动生成标签（可随消息附带 `标签:xxx`、`tag:xxx` 或 `#xxx`）。\n" +
		"引用我的回复消息（或在同一话题内回复）即可直接确认、回复阻塞选项编号（如 1、1,2）、追问、补充新线索、抢占纠偏或 @成员ID 定向排查。"
}

func truncateChatText(s string, max int) string {
	out, _ := truncateRunes(s, max)
	return out
}
