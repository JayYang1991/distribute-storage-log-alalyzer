package manager

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"regexp"
	"strings"
	"time"

	"dist-log-analyzer/internal/ai"
	"dist-log-analyzer/internal/model"
)

func (s *Server) handleAINoise(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	switch r.Method {
	case http.MethodGet:
		rules, err := s.store.GetAINoiseRules()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if rules == nil {
			rules = []model.AINoiseRule{}
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(rules)

	case http.MethodPost:
		var req struct {
			ID              string `json:"id"`
			Pattern         string `json:"pattern"`
			MatchType       string `json:"match_type"`
			FilePathPattern string `json:"file_path_pattern"`
			Reason          string `json:"reason"`
			StorageType     string `json:"storage_type"`
			Enabled         *bool  `json:"enabled"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Pattern) == "" {
			http.Error(w, "Pattern 不能为空", http.StatusBadRequest)
			return
		}

		matchType := strings.ToLower(strings.TrimSpace(req.MatchType))
		if matchType == "" {
			matchType = "exact"
		}
		// 验证合法 match_type
		switch matchType {
		case "exact", "template", "normalized", "contains", "prefix", "regex":
		default:
			http.Error(w, "不支持的匹配类型: "+matchType+"，可选: exact, template, normalized, contains, prefix, regex", http.StatusBadRequest)
			return
		}

		pattern := strings.TrimSpace(req.Pattern)
		if matchType == "regex" {
			if _, err := regexp.Compile(pattern); err != nil {
				http.Error(w, "无效的正则表达式: "+err.Error(), http.StatusBadRequest)
				return
			}
		} else if matchType == "template" {
			if _, err := ai.CompileDrainTemplateToRegex(pattern); err != nil {
				http.Error(w, "无效的聚类模板: "+err.Error(), http.StatusBadRequest)
				return
			}
		}

		reason := strings.TrimSpace(req.Reason)
		if reason == "" {
			reason = fmt.Sprintf("由工程师 %s 于 %s 手动标记为非致命误报", currentUser.Username, time.Now().Format("2006-01-02 15:04"))
		}
		normStorage, err := s.validateAndNormalizeRuleCategories(req.StorageType, true)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		storageType := normStorage

		enabled := true
		if req.Enabled != nil {
			enabled = *req.Enabled
		}

		id := strings.TrimSpace(req.ID)
		if id == "" {
			id = fmt.Sprintf("NOISE-CUSTOM-%d", time.Now().UnixNano())
		}

		// 检查重复误报抑制规则拦截 (排除自身ID)
		existingNoiseRules, _ := s.store.GetAINoiseRules()
		for _, er := range existingNoiseRules {
			if id != "" && er.ID == id {
				continue
			}
			samePattern := strings.TrimSpace(er.Pattern) == pattern
			sameFile := strings.TrimSpace(er.FilePathPattern) == strings.TrimSpace(req.FilePathPattern)
			sameType := noiseCategoriesOverlap(er.StorageType, storageType)
			if samePattern && sameFile && sameType {
				http.Error(w, fmt.Sprintf("已存在相同匹配特征与作用范围的误报抑制规则 (ID: %s, 组件: %s)", er.ID, er.StorageType), http.StatusBadRequest)
				return
			}
		}

		now := time.Now()
		rule := model.AINoiseRule{
			ID:              id,
			Pattern:         pattern,
			MatchType:       matchType,
			FilePathPattern: strings.TrimSpace(req.FilePathPattern),
			Reason:          reason,
			StorageType:     storageType,
			Enabled:         enabled,
			CreatedAt:       now,
			UpdatedAt:       now,
		}

		canDirectAdd := currentUser.Role == model.RoleAdmin || currentUser.HasPermission(model.PermNoiseAdd)
		if canDirectAdd {
			if err := s.store.SaveSingleAINoiseRule(rule); err != nil {
				http.Error(w, "保存误报规则失败: "+err.Error(), http.StatusInternalServerError)
				return
			}
			if s.aiSvc != nil {
				_ = s.aiSvc.ReloadKnowledge()
			}

			s.RecordAuditLog(r, currentUser, "noise", "add", rule.ID, rule.Pattern,
				fmt.Sprintf("组件: %s, 作用路径: %s, 原因: %s", rule.StorageType, rule.FilePathPattern, rule.Reason),
				"success", "", 0)

			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"status":  "ok",
				"direct":  true,
				"message": "已成功保存误报抑制规则，消噪引擎已实时更新生效！",
				"rule":    rule,
			})
			return
		}

		// 普通用户无免审直接添加权限：自动转入提案审核流
		proposal := model.AINoiseProposal{
			ID:            fmt.Sprintf("prop_%d", time.Now().UnixNano()),
			Rule:          rule,
			SubmittedBy:   currentUser.Username,
			SubmitterRole: currentUser.Role,
			ArchiveID:     strings.TrimSpace(r.URL.Query().Get("archive_id")),
			SourceLogFile: strings.TrimSpace(req.FilePathPattern),
			Status:        "pending",
			CreatedAt:     now,
			UpdatedAt:     now,
		}
		if err := s.store.SaveSingleAINoiseProposal(proposal); err != nil {
			http.Error(w, "提交误报审核工单失败: "+err.Error(), http.StatusInternalServerError)
			return
		}

		s.RecordAuditLog(r, currentUser, "noise", "propose", proposal.ID, proposal.Rule.Pattern,
			fmt.Sprintf("提报误报工单: 组件 %s, 归档包 %s", proposal.Rule.StorageType, proposal.ArchiveID),
			"success", "", 0)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"status":   "pending",
			"direct":   false,
			"pending":  true,
			"message":  "您当前暂无免审直接添加权限，已为您提交误报屏蔽申请，待管理员审核通过后生效！",
			"proposal": proposal,
		})

	case http.MethodDelete:
		if !(currentUser.Role == model.RoleAdmin || currentUser.HasPermission(model.PermNoiseDelete)) {
			http.Error(w, "您没有删除误报规则的权限", http.StatusForbidden)
			return
		}

		id := strings.TrimSpace(r.URL.Query().Get("id"))
		if id == "" {
			var body struct {
				ID string `json:"id"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err == nil {
				id = strings.TrimSpace(body.ID)
			}
		}
		if id == "" {
			http.Error(w, "必须提供规则 ID", http.StatusBadRequest)
			return
		}

		if err := s.store.DeleteAINoiseRule(id); err != nil {
			http.Error(w, "删除误报规则失败: "+err.Error(), http.StatusInternalServerError)
			return
		}
		if s.aiSvc != nil {
			_ = s.aiSvc.ReloadKnowledge()
		}

		s.RecordAuditLog(r, currentUser, "noise", "delete", id, "", "删除误报过滤规则", "success", "", 0)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"status":  "ok",
			"message": "已成功删除该误报抑制规则！",
		})

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleAINoiseToggleAll 一键启用/禁用所有误报过滤规则 (POST)
func (s *Server) handleAINoiseToggleAll(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	canDirectAdd := currentUser.Role == model.RoleAdmin || currentUser.HasPermission(model.PermNoiseAdd)
	if !canDirectAdd {
		http.Error(w, "您没有修改误报规则的权限 (需要 noise:add 或管理员权限)", http.StatusForbidden)
		return
	}

	var req struct {
		Enabled *bool    `json:"enabled"`
		IDs     []string `json:"ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Enabled == nil {
		http.Error(w, "缺少必要参数 enabled 或请求格式错误", http.StatusBadRequest)
		return
	}

	targetEnabled := *req.Enabled
	updatedCount, totalCount, err := s.store.SetAllAINoiseRulesEnabled(targetEnabled, req.IDs...)
	if err != nil {
		http.Error(w, "批量更新误报规则状态失败: "+err.Error(), http.StatusInternalServerError)
		return
	}

	if s.aiSvc != nil {
		_ = s.aiSvc.ReloadKnowledge()
	}

	actionStr := "启用"
	if !targetEnabled {
		actionStr = "禁用"
	}

	msg := fmt.Sprintf("已成功一键%s所有误报消噪白名单规则 (共 %d 条，更新 %d 条)！", actionStr, totalCount, updatedCount)
	if totalCount == 0 {
		msg = "当前知识库暂无可操作的误报消噪规则。"
	}

	s.RecordAuditLog(r, currentUser, "noise", "toggle_all", "", "",
		fmt.Sprintf("一键%s误报消噪规则: 匹配 %d 条, 更新状态 %d 条", actionStr, totalCount, updatedCount),
		"success", "", 0)

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"status":        "ok",
		"enabled":       targetEnabled,
		"updated_count": updatedCount,
		"total_count":   totalCount,
		"message":       msg,
	})
}

// handleAINoiseProposals 误报审核提案管理接口 (GET / POST / DELETE)
func (s *Server) handleAINoiseProposals(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	isReviewer := currentUser.Role == model.RoleAdmin || currentUser.HasPermission(model.PermNoiseReview)

	switch r.Method {
	case http.MethodGet:
		statusFilter := strings.TrimSpace(r.URL.Query().Get("status"))
		proposals, err := s.store.GetAINoiseProposals()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		filtered := make([]model.AINoiseProposal, 0, len(proposals))
		for _, p := range proposals {
			// 普通用户只能查看自己提报的工单
			if !isReviewer && p.SubmittedBy != currentUser.Username {
				continue
			}
			if statusFilter != "" && p.Status != statusFilter {
				continue
			}
			filtered = append(filtered, p)
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(filtered)

	case http.MethodPost:
		var proposal model.AINoiseProposal
		if err := json.NewDecoder(r.Body).Decode(&proposal); err != nil || strings.TrimSpace(proposal.Rule.Pattern) == "" {
			http.Error(w, "无效的工单请求体或 Pattern 为空", http.StatusBadRequest)
			return
		}
		proposal.SubmittedBy = currentUser.Username
		proposal.SubmitterRole = currentUser.Role
		proposal.Status = "pending"
		if proposal.ID == "" {
			proposal.ID = fmt.Sprintf("prop_%d", time.Now().UnixNano())
		}
		now := time.Now()
		proposal.CreatedAt = now
		proposal.UpdatedAt = now

		if err := s.store.SaveSingleAINoiseProposal(proposal); err != nil {
			http.Error(w, "保存工单失败: "+err.Error(), http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"status":   "ok",
			"message":  "误报审核工单已成功提报，等待管理员审批！",
			"proposal": proposal,
		})

	case http.MethodDelete:
		id := strings.TrimSpace(r.URL.Query().Get("id"))
		if id == "" {
			var body struct {
				ID string `json:"id"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err == nil {
				id = strings.TrimSpace(body.ID)
			}
		}
		if id == "" {
			http.Error(w, "必须提供工单 ID", http.StatusBadRequest)
			return
		}

		prop, err := s.store.GetAINoiseProposal(id)
		if err != nil {
			http.Error(w, "工单不存在: "+err.Error(), http.StatusNotFound)
			return
		}
		// 校验删除权限：管理员、审批人，或本人在 pending 状态下撤回
		canDelete := isReviewer || (prop.SubmittedBy == currentUser.Username && prop.Status == "pending")
		if !canDelete {
			http.Error(w, "您无权撤回或删除此工单", http.StatusForbidden)
			return
		}

		if err := s.store.DeleteAINoiseProposal(id); err != nil {
			http.Error(w, "删除工单失败: "+err.Error(), http.StatusInternalServerError)
			return
		}

		s.RecordAuditLog(r, currentUser, "noise", "proposal_delete", id, prop.Rule.Pattern,
			fmt.Sprintf("撤回/删除工单状态: %s", prop.Status), "success", "", 0)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"status":  "ok",
			"message": "已成功删除/撤回该误报工单！",
		})

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleAINoiseProposalReview 管理员审核误报工单 (POST)
func (s *Server) handleAINoiseProposalReview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	isReviewer := currentUser.Role == model.RoleAdmin || currentUser.HasPermission(model.PermNoiseReview)
	if !isReviewer {
		http.Error(w, "您没有审核误报工单的权限，需要管理员或审核员权限", http.StatusForbidden)
		return
	}

	var req struct {
		ID      string `json:"id"`
		Action  string `json:"action"` // approve | reject
		Comment string `json:"comment"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.ID) == "" {
		http.Error(w, "缺少必要参数 id", http.StatusBadRequest)
		return
	}

	action := strings.ToLower(strings.TrimSpace(req.Action))
	if action != "approve" && action != "reject" {
		http.Error(w, "无效的审核动作 action，仅支持 approve 或 reject", http.StatusBadRequest)
		return
	}

	approvedRule, err := s.store.ReviewAINoiseProposal(req.ID, action == "approve", currentUser.Username, strings.TrimSpace(req.Comment))
	if err != nil {
		http.Error(w, "审核处理失败: "+err.Error(), http.StatusInternalServerError)
		return
	}

	if action == "approve" && s.aiSvc != nil {
		_ = s.aiSvc.ReloadKnowledge()
	}

	s.RecordAuditLog(r, currentUser, "noise", "proposal_review", req.ID, action,
		fmt.Sprintf("动作: %s, 审批意见: %s", action, req.Comment), "success", "", 0)

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"status":  "ok",
		"action":  action,
		"message": fmt.Sprintf("工单审核完成: %s", map[bool]string{true: "已批准生效并入库", false: "已驳回"}[action == "approve"]),
		"rule":    approvedRule,
	})
}

// handleAINoiseTemplate 供用户导出误报过滤规则 (CSV 格式，带 UTF-8 BOM 兼容 Excel)
func (s *Server) handleAINoiseTemplate(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", model.FormatContentDisposition("noise_rules.csv"))

	// 写入 UTF-8 BOM 避免 Excel 打开中文乱码
	_, _ = w.Write([]byte{0xEF, 0xBB, 0xBF})

	writer := csv.NewWriter(w)
	defer writer.Flush()

	// 表头
	_ = writer.Write([]string{"pattern", "match_type", "file_path_pattern", "storage_type", "reason", "enabled"})

	var rules []model.AINoiseRule
	if s.store != nil {
		rules, _ = s.store.GetAINoiseRules()
	}

	// 1. 若当前不存在规则，导出示例数据
	if len(rules) == 0 {
		examples := [][]string{
			{"heartbeat ping timeout, retry succeeded", "exact", "osd.0.log", "CEPH", "心跳瞬时抖动良性重试，非故障", "true"},
			{"DataNode: Received block of size * from /10.*.*.*", "normalized", "hadoop-datanode.log", "HDFS", "正常数据分块汇报", "true"},
			{"Connection reset by peer", "contains", "", "ALL", "客户端正常主动断开连接", "true"},
			{"[DEBUG] Cache hit for key", "prefix", "", "ALL", "调试级良性缓存日志", "true"},
			{`task \d+ finished in \d+ms`, "regex", "", "ALL", "任务正常结束耗时统计正则兜底", "true"},
		}

		for _, ex := range examples {
			_ = writer.Write(ex)
		}
		return
	}

	// 2. 存在规则则导出所有规则
	for _, rule := range rules {
		enabledStr := "true"
		if !rule.Enabled {
			enabledStr = "false"
		}
		_ = writer.Write([]string{
			rule.Pattern,
			rule.MatchType,
			rule.FilePathPattern,
			rule.StorageType,
			rule.Reason,
			enabledStr,
		})
	}
}

// handleAINoiseImport 批量导入误报过滤规则 (支持 CSV 文件、JSON 文件上传及 JSON Payload)
func (s *Server) handleAINoiseImport(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	if !currentUser.HasPermission(model.PermNoiseAdd) {
		http.Error(w, "缺少此模块的配置变更权限", http.StatusForbidden)
		return
	}

	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var importedRules []model.AINoiseRule
	contentType := r.Header.Get("Content-Type")

	if strings.HasPrefix(contentType, "multipart/form-data") {
		// 上传文件方式
		err := r.ParseMultipartForm(10 << 20) // 最大 10MB
		if err != nil {
			http.Error(w, "文件解析失败: "+err.Error(), http.StatusBadRequest)
			return
		}
		defer func() {
			if r.MultipartForm != nil {
				_ = r.MultipartForm.RemoveAll()
			}
		}()
		file, header, err := r.FormFile("file")
		if err != nil {
			http.Error(w, "未找到上传的文件(表单字段名需为 file): "+err.Error(), http.StatusBadRequest)
			return
		}
		defer file.Close()

		rawBytes, err := io.ReadAll(file)
		if err != nil {
			http.Error(w, "读取文件失败: "+err.Error(), http.StatusBadRequest)
			return
		}
		rawBytes = decodeToUTF8(rawBytes)

		filename := strings.ToLower(header.Filename)
		if strings.HasSuffix(filename, ".json") || bytes.HasPrefix(bytes.TrimSpace(rawBytes), []byte("[")) || bytes.HasPrefix(bytes.TrimSpace(rawBytes), []byte("{")) {
			// JSON 格式解析 (自适应支持直接数组、包裹对象及包含 settings.unmatched_log_exclude_patterns 的配置)
			var errParse error
			importedRules, errParse = parseAINoiseRulesFromJSON(rawBytes)
			if errParse != nil {
				http.Error(w, "JSON 格式解析失败: "+errParse.Error(), http.StatusBadRequest)
				return
			}
		} else {
			// CSV 格式解析 (默认，自动适配 GBK/UTF-16/BOM)
			rawBytes = model.NormalizeBytesToUTF8(rawBytes)
			reader := csv.NewReader(bytes.NewReader(rawBytes))
			reader.FieldsPerRecord = -1 // 允许灵活列数
			reader.LazyQuotes = true

			records, err := reader.ReadAll()
			if err != nil {
				http.Error(w, "CSV 格式读取失败: "+err.Error(), http.StatusBadRequest)
				return
			}
			if len(records) < 2 {
				http.Error(w, "CSV 文件内容为空或仅包含表头", http.StatusBadRequest)
				return
			}

			// 解析表头映射
			cleanStr := func(s string) string {
				s = strings.TrimPrefix(s, "\ufeff")
				return strings.Trim(strings.ToLower(strings.TrimSpace(s)), "\ufeff \t\r\n\"'")
			}
			headerRow := records[0]
			colMap := make(map[string]int)
			for i, h := range headerRow {
				colMap[cleanStr(h)] = i
			}

			getCol := func(row []string, names ...string) string {
				for _, name := range names {
					if idx, ok := colMap[cleanStr(name)]; ok && idx < len(row) {
						val := strings.TrimSpace(row[idx])
						if val != "" {
							return val
						}
					}
				}
				return ""
			}

			now := time.Now()
			for lineIdx, row := range records[1:] {
				pattern := getCol(row, "pattern", "特征", "匹配特征", "误报特征")
				if pattern == "" {
					continue
				}
				matchType := strings.ToLower(getCol(row, "match_type", "匹配类型", "类型", "模式"))
				if matchType == "" {
					matchType = "exact"
				}
				switch matchType {
				case "exact", "template", "normalized", "contains", "prefix", "regex":
				default:
					matchType = "exact"
				}

				if matchType == "regex" {
					if _, err := regexp.Compile(pattern); err != nil {
						log.Printf("[NoiseImport] 第 %d 行正则无效，已跳过: %s (%v)", lineIdx+2, pattern, err)
						continue
					}
				} else if matchType == "template" {
					if _, err := ai.CompileDrainTemplateToRegex(pattern); err != nil {
						log.Printf("[NoiseImport] 第 %d 行聚类模板无效，已跳过: %s (%v)", lineIdx+2, pattern, err)
						continue
					}
				}

				enabledStr := strings.ToLower(getCol(row, "enabled", "状态", "启用", "是否启用"))
				enabled := enabledStr != "false" && enabledStr != "0"

				storageType := getCol(row, "storage_type", "服务类型", "服务分类", "服务", "组件类型", "组件", "分类", "组件分类", "category", "component")
				if storageType == "" {
					storageType = "ALL"
				}
				reason := getCol(row, "reason", "原因", "误报原因", "免检说明", "说明")
				if reason == "" {
					reason = fmt.Sprintf("由工程师 %s 批量导入", currentUser.Username)
				}

				importedRules = append(importedRules, model.AINoiseRule{
					ID:              getCol(row, "id"),
					Pattern:         pattern,
					MatchType:       matchType,
					FilePathPattern: getCol(row, "file_path_pattern"),
					Reason:          reason,
					StorageType:     storageType,
					Enabled:         enabled,
					CreatedAt:       now,
					UpdatedAt:       now,
				})
			}
		}
	} else {
		// application/json 格式批量导入
		bodyBytes, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "读取请求体失败: "+err.Error(), http.StatusBadRequest)
			return
		}
		var errParse error
		importedRules, errParse = parseAINoiseRulesFromJSON(bodyBytes)
		if errParse != nil {
			http.Error(w, "JSON 请求体解析失败: "+errParse.Error(), http.StatusBadRequest)
			return
		}
	}

	if len(importedRules) == 0 {
		http.Error(w, "未能从文件中解析出有效的规则记录 (请检查 pattern 列是否为空)", http.StatusBadRequest)
		return
	}

	// 调用 store 批量入库 (支持同特征全匹配去重跳过)
	added, updated, skipped, err := s.store.ImportBatchAINoiseRules(importedRules)
	if err != nil {
		http.Error(w, "批量导入入库失败: "+err.Error(), http.StatusInternalServerError)
		return
	}

	// 重新加载 AI 消噪索引引擎
	if s.aiSvc != nil {
		_ = s.aiSvc.ReloadKnowledge()
	}

	s.RecordAuditLog(r, currentUser, "noise", "import", "batch", "",
		fmt.Sprintf("批量导入误报规则完成: 新增 %d 条, 更新 %d 条, 跳过 %d 条", added, updated, skipped),
		"success", "", 0)

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"status":         "ok",
		"added_count":    added,
		"updated_count":  updated,
		"skipped_count":  skipped,
		"total_imported": added + updated,
		"message":        fmt.Sprintf("批量导入完成：新增 %d 条，更新 %d 条，去重跳过 %d 条规则，消噪引擎已实时生效！", added, updated, skipped),
	})
}

var (
	noiseFilterModuleRe = regexp.MustCompile(`\\?\[([A-Za-z0-9_]+)\\?\]`)
	noiseFuncNameRe     = regexp.MustCompile(`^([a-zA-Z0-9_]{3,})`)
)

// inferNoiseStorageTypeFromFilter 从初筛正则中推断所属存储分类
func inferNoiseStorageTypeFromFilter(filterPattern string) string {
	if filterPattern == "" {
		return "ALL"
	}
	matches := noiseFilterModuleRe.FindAllStringSubmatch(filterPattern, -1)
	for _, m := range matches {
		if len(m) > 1 {
			tag := strings.ToUpper(m[1])
			if tag != "WARN" && tag != "WARNING" && tag != "ERR" && tag != "ERROR" && tag != "INFO" && tag != "FATAL" && tag != "DEBUG" {
				return tag
			}
		}
	}
	lower := strings.ToLower(filterPattern)
	switch {
	case strings.Contains(lower, "index"):
		return "INDEX"
	case strings.Contains(lower, "block"):
		return "BLOCK"
	case strings.Contains(lower, "cache"):
		return "CACHE"
	case strings.Contains(lower, "ceph") || strings.Contains(lower, "osd"):
		return "Ceph"
	case strings.Contains(lower, "hdfs"):
		return "HDFS"
	case strings.Contains(lower, "minio"):
		return "MinIO"
	case strings.Contains(lower, "gluster"):
		return "GlusterFS"
	default:
		return "ALL"
	}
}

// parseAINoiseRulesFromJSON 解析 JSON 数据流中的误报规则 (自适应标准列表与 settings 排除模式配置)
func parseAINoiseRulesFromJSON(rawBytes []byte) ([]model.AINoiseRule, error) {
	var rules []model.AINoiseRule
	if err := json.Unmarshal(rawBytes, &rules); err == nil && len(rules) > 0 {
		return rules, nil
	}

	var wrapper struct {
		Settings struct {
			UnmatchedLogFilterPattern   string   `json:"unmatched_log_filter_pattern"`
			UnmatchedLogExcludePatterns []string `json:"unmatched_log_exclude_patterns"`
		} `json:"settings"`
		Config struct {
			UnmatchedLogFilterPattern   string   `json:"unmatched_log_filter_pattern"`
			UnmatchedLogExcludePatterns []string `json:"unmatched_log_exclude_patterns"`
		} `json:"config"`
		UnmatchedLogFilterPattern   string              `json:"unmatched_log_filter_pattern"`
		UnmatchedLogExcludePatterns []string            `json:"unmatched_log_exclude_patterns"`
		Rules                       []model.AINoiseRule `json:"rules"`
		Data                        []model.AINoiseRule `json:"data"`
		Items                       []model.AINoiseRule `json:"items"`
	}

	if err := json.Unmarshal(rawBytes, &wrapper); err != nil {
		return nil, err
	}

	var excludePatterns []string
	filterPat := ""
	if len(wrapper.Settings.UnmatchedLogExcludePatterns) > 0 {
		excludePatterns = wrapper.Settings.UnmatchedLogExcludePatterns
		filterPat = wrapper.Settings.UnmatchedLogFilterPattern
	} else if len(wrapper.Config.UnmatchedLogExcludePatterns) > 0 {
		excludePatterns = wrapper.Config.UnmatchedLogExcludePatterns
		filterPat = wrapper.Config.UnmatchedLogFilterPattern
	} else if len(wrapper.UnmatchedLogExcludePatterns) > 0 {
		excludePatterns = wrapper.UnmatchedLogExcludePatterns
		filterPat = wrapper.UnmatchedLogFilterPattern
	}

	if len(excludePatterns) > 0 {
		storageType := inferNoiseStorageTypeFromFilter(filterPat)
		now := time.Now()
		for _, p := range excludePatterns {
			cleanP := strings.TrimSpace(p)
			if cleanP == "" {
				continue
			}
			reason := fmt.Sprintf("[%s] 未匹配日志排除模式 (假告警/误报过滤)", storageType)
			if m := noiseFuncNameRe.FindStringSubmatch(cleanP); len(m) > 1 {
				reason = fmt.Sprintf("[%s] 过滤已知良性误报与抑制打印日志: %s", storageType, m[1])
			}
			rules = append(rules, model.AINoiseRule{
				Pattern:         cleanP,
				MatchType:       "regex",
				FilePathPattern: "*",
				StorageType:     storageType,
				Reason:          reason,
				Enabled:         true,
				CreatedAt:       now,
				UpdatedAt:       now,
			})
		}
		return rules, nil
	}

	var candidate []model.AINoiseRule
	if len(wrapper.Rules) > 0 {
		candidate = wrapper.Rules
	} else if len(wrapper.Data) > 0 {
		candidate = wrapper.Data
	} else if len(wrapper.Items) > 0 {
		candidate = wrapper.Items
	}

	for _, r := range candidate {
		if strings.TrimSpace(r.Pattern) != "" {
			rules = append(rules, r)
		}
	}

	if len(rules) == 0 {
		return nil, fmt.Errorf("未能从 JSON 中解析出有效的误报过滤规则")
	}
	return rules, nil
}
