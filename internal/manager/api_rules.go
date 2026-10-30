package manager

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/rules"

	"golang.org/x/text/encoding/simplifiedchinese"
)

func (s *Server) handleCategories(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	switch r.Method {
	case http.MethodGet:
		cats, err := s.store.ListCategories()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(cats)

	case http.MethodPost:
		if !currentUser.HasPermission(model.PermCategoryManage) {
			http.Error(w, "缺少此模块的配置变更权限", http.StatusForbidden)
			return
		}
		var cat model.ComponentCategory
		if err := json.NewDecoder(r.Body).Decode(&cat); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		cat.Name = strings.TrimSpace(cat.Name)
		cat.Remark = strings.TrimSpace(cat.Remark)
		cat.DetectPattern = strings.TrimSpace(cat.DetectPattern)

		if cat.Name == "" {
			http.Error(w, "分类名称不能为空", http.StatusBadRequest)
			return
		}
		if strings.EqualFold(cat.Name, "ALL") {
			http.Error(w, "不能将分类命名为保留关键字 ALL", http.StatusBadRequest)
			return
		}

		existing, _ := s.store.GetCategoryByName(cat.Name)
		if existing != nil {
			http.Error(w, fmt.Sprintf("已存在相同名称的服务分类: %s", cat.Name), http.StatusBadRequest)
			return
		}

		if cat.ID == "" {
			cat.ID = fmt.Sprintf("cat_%d", time.Now().UnixNano())
		}
		cat.IsBuiltin = false
		cat.CreatedAt = time.Now()
		cat.UpdatedAt = time.Now()

		if err := s.store.SaveCategory(&cat); err != nil {
			http.Error(w, fmt.Sprintf("保存服务分类失败: %v", err), http.StatusInternalServerError)
			return
		}

		s.RecordAuditLog(r, currentUser, "category", "add", cat.ID, cat.Name,
			fmt.Sprintf("探测规则: %s, 备注: %s", cat.DetectPattern, cat.Remark),
			"success", "", 0)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(cat)

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleCategoryItem(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	catID := strings.TrimPrefix(r.URL.Path, "/api/categories/")
	if catID == "" {
		http.Error(w, "缺少分类 ID", http.StatusBadRequest)
		return
	}

	switch r.Method {
	case http.MethodGet:
		cat, err := s.store.GetCategory(catID)
		if err != nil || cat == nil {
			http.Error(w, "服务分类不存在", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(cat)

	case http.MethodPut:
		if !currentUser.HasPermission(model.PermCategoryManage) {
			http.Error(w, "缺少此模块的配置变更权限", http.StatusForbidden)
			return
		}
		var update model.ComponentCategory
		if err := json.NewDecoder(r.Body).Decode(&update); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		existing, err := s.store.GetCategory(catID)
		if err != nil || existing == nil {
			http.Error(w, "服务分类不存在", http.StatusNotFound)
			return
		}

		update.Name = strings.TrimSpace(update.Name)
		if update.Name == "" {
			http.Error(w, "分类名称不能为空", http.StatusBadRequest)
			return
		}

		if existing.IsBuiltin {
			// 内置 Generic 分类不允许更名
			if !strings.EqualFold(update.Name, existing.Name) {
				http.Error(w, "内置 Generic 基础分类不可更改名称", http.StatusBadRequest)
				return
			}
		} else {
			if strings.EqualFold(update.Name, "ALL") || strings.EqualFold(update.Name, "Generic") {
				http.Error(w, "不可更名为保留关键字 ALL 或 Generic", http.StatusBadRequest)
				return
			}
			// 校验更名冲突
			if !strings.EqualFold(update.Name, existing.Name) {
				dup, _ := s.store.GetCategoryByName(update.Name)
				if dup != nil && dup.ID != existing.ID {
					http.Error(w, fmt.Sprintf("已存在相同名称的服务分类: %s", update.Name), http.StatusBadRequest)
					return
				}
			}
			existing.Name = update.Name
		}

		existing.Remark = strings.TrimSpace(update.Remark)
		existing.DetectPattern = strings.TrimSpace(update.DetectPattern)
		existing.UpdatedAt = time.Now()

		if err := s.store.SaveCategory(existing); err != nil {
			http.Error(w, fmt.Sprintf("更新服务分类失败: %v", err), http.StatusInternalServerError)
			return
		}

		s.RecordAuditLog(r, currentUser, "category", "update", existing.ID, existing.Name,
			fmt.Sprintf("探测规则: %s, 备注: %s", existing.DetectPattern, existing.Remark),
			"success", "", 0)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(existing)

	case http.MethodDelete:
		if !currentUser.HasPermission(model.PermCategoryManage) {
			http.Error(w, "缺少此模块的配置变更权限", http.StatusForbidden)
			return
		}
		existing, err := s.store.GetCategory(catID)
		if err != nil || existing == nil {
			http.Error(w, "服务分类不存在", http.StatusNotFound)
			return
		}
		if existing.IsBuiltin || strings.EqualFold(existing.Name, "Generic") || catID == "cat_generic" {
			http.Error(w, "内置通用 Generic 分类受系统保护，不可删除", http.StatusBadRequest)
			return
		}
		if err := s.store.DeleteCategory(catID); err != nil {
			http.Error(w, fmt.Sprintf("删除分类失败: %v", err), http.StatusInternalServerError)
			return
		}

		s.RecordAuditLog(r, currentUser, "category", "delete", catID, existing.Name,
			"删除服务分类", "success", "", 0)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// validateAndNormalizeRuleCategories 验证规则的适用服务类型（支持逗号分隔多选），必须为分类管理中定义的分类或 ALL
func (s *Server) validateAndNormalizeRuleCategories(rawStorage string, isNoise bool) (string, error) {
	validCats, err := s.store.ListCategories()
	if err != nil {
		return "", err
	}
	validCatMap := make(map[string]string)
	for _, c := range validCats {
		validCatMap[strings.ToLower(c.Name)] = c.Name
	}

	parts := strings.FieldsFunc(rawStorage, func(r rune) bool {
		return r == ',' || r == ';' || r == '|' || r == '/'
	})

	var canonicalList []string
	seen := make(map[string]bool)
	hasAll := false

	for _, p := range parts {
		name := strings.TrimSpace(p)
		if name == "" {
			continue
		}
		if strings.EqualFold(name, "ALL") || name == "*" {
			hasAll = true
			continue
		}
		canonical, ok := validCatMap[strings.ToLower(name)]
		if !ok {
			if isNoise {
				return "", fmt.Errorf("服务类型 [%s] 未在服务分类管理中定义，只能选择“服务分类管理”定义的分类或选择 ALL", name)
			}
			return "", fmt.Errorf("服务类型 [%s] 未在服务分类管理中定义，只能选择“服务分类管理”定义的分类", name)
		}
		if !seen[canonical] {
			seen[canonical] = true
			canonicalList = append(canonicalList, canonical)
		}
	}

	if isNoise {
		if hasAll || len(canonicalList) == 0 {
			return "ALL", nil
		}
		return strings.Join(canonicalList, ", "), nil
	}

	// 故障匹配规则
	if hasAll {
		return "ALL", nil
	}
	if len(canonicalList) == 0 {
		return "Generic", nil
	}
	return strings.Join(canonicalList, ", "), nil
}

// sameRuleCategories 检查两个分类字符串是否等价 (忽略顺序和大小写)
func sameRuleCategories(a, b string) bool {
	partsA := splitCategoryParts(a)
	partsB := splitCategoryParts(b)
	if len(partsA) != len(partsB) {
		return false
	}
	setA := make(map[string]bool)
	for _, p := range partsA {
		setA[strings.ToLower(p)] = true
	}
	for _, p := range partsB {
		if !setA[strings.ToLower(p)] {
			return false
		}
	}
	return true
}

// noiseCategoriesOverlap 检查两个误报抑制分类字符串是否重叠 (或任一包含 ALL)
func noiseCategoriesOverlap(a, b string) bool {
	partsA := splitCategoryParts(a)
	partsB := splitCategoryParts(b)
	for _, pa := range partsA {
		if strings.EqualFold(pa, "ALL") || pa == "*" {
			return true
		}
	}
	for _, pb := range partsB {
		if strings.EqualFold(pb, "ALL") || pb == "*" {
			return true
		}
	}
	for _, pa := range partsA {
		for _, pb := range partsB {
			if strings.EqualFold(pa, pb) {
				return true
			}
		}
	}
	return false
}

func splitCategoryParts(s string) []string {
	var res []string
	for _, p := range strings.FieldsFunc(s, func(r rune) bool {
		return r == ',' || r == ';' || r == '|' || r == '/'
	}) {
		p = strings.TrimSpace(p)
		if p != "" {
			res = append(res, p)
		}
	}
	return res
}

// ================= 规则管理与诊断报告 =================

func (s *Server) handleRules(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	switch r.Method {
	case http.MethodGet:
		if !currentUser.HasPermission(model.PermRuleView) {
			http.Error(w, "缺少查询规则权限 (rule:view)", http.StatusForbidden)
			return
		}
		ruleList, err := s.store.ListRules()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(ruleList)

	case http.MethodPost:
		if !currentUser.HasPermission(model.PermRuleAdd) {
			http.Error(w, "缺少增加规则权限 (rule:add)", http.StatusForbidden)
			return
		}
		var rule model.Rule
		if err := json.NewDecoder(r.Body).Decode(&rule); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		rule.Name = strings.TrimSpace(rule.Name)
		rule.Pattern = strings.TrimSpace(rule.Pattern)
		rule.FilePathPattern = strings.TrimSpace(rule.FilePathPattern)
		if rule.Name == "" || rule.Pattern == "" {
			http.Error(w, "规则名称与匹配表达式不能为空", http.StatusBadRequest)
			return
		}

		normStorage, err := s.validateAndNormalizeRuleCategories(rule.StorageType, false)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		rule.StorageType = normStorage

		if rule.Severity == "" {
			rule.Severity = model.SeverityCritical
		}

		// 检查重复规则拦截 (按名称或按特征+组件+文件范围)
		existingRules, err := s.store.ListRules()
		if err == nil {
			for _, er := range existingRules {
				if strings.EqualFold(strings.TrimSpace(er.Name), rule.Name) {
					http.Error(w, fmt.Sprintf("已存在相同名称的规则: %s", er.Name), http.StatusBadRequest)
					return
				}
				if strings.TrimSpace(er.Pattern) == rule.Pattern &&
					sameRuleCategories(er.StorageType, rule.StorageType) &&
					strings.TrimSpace(er.FilePathPattern) == rule.FilePathPattern {
					http.Error(w, fmt.Sprintf("已存在相同匹配特征与作用范围的规则: %s", er.Name), http.StatusBadRequest)
					return
				}
			}
		}

		if rule.Layer <= 0 || rule.Role == "" {
			inferredLayer, inferredRole := model.InferRuleLayerAndRole(rule.Name, rule.Pattern, rule.StorageType, rule.Description)
			if rule.Layer <= 0 {
				rule.Layer = inferredLayer
			}
			if rule.Role == "" {
				rule.Role = inferredRole
			}
		}
		rule.ID = fmt.Sprintf("rule_custom_%d", time.Now().UnixNano())
		rule.CreatedAt = time.Now()
		rule.UpdatedAt = time.Now()
		if err := s.store.SaveRule(&rule); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}

		s.RecordAuditLog(r, currentUser, "故障规则", "新增规则", rule.ID,
			fmt.Sprintf("新增规则 %s (特征: %s)", rule.Name, rule.Pattern),
			fmt.Sprintf("组件: %s, 级别: %s, 分层: L%d", rule.StorageType, rule.Severity, rule.Layer),
			"success", "", 0)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(rule)
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleRuleItem(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	ruleID := strings.TrimPrefix(r.URL.Path, "/api/rules/")

	switch r.Method {
	case http.MethodPut:
		if !currentUser.HasPermission(model.PermRuleEdit) {
			http.Error(w, "缺少修改规则权限 (rule:edit)", http.StatusForbidden)
			return
		}
		var req model.Rule
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		rule, err := s.store.GetRule(ruleID)
		if err != nil {
			http.Error(w, "Rule not found", http.StatusNotFound)
			return
		}
		reqName := strings.TrimSpace(req.Name)
		reqPattern := strings.TrimSpace(req.Pattern)
		reqStorage := strings.TrimSpace(req.StorageType)
		reqFilePath := strings.TrimSpace(req.FilePathPattern)
		if reqName == "" || reqPattern == "" {
			http.Error(w, "规则名称与匹配表达式不能为空", http.StatusBadRequest)
			return
		}
		normStorage, err := s.validateAndNormalizeRuleCategories(req.StorageType, false)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		reqStorage = normStorage

		// 检查修改后的规则是否与其他已有规则冲突拦截
		existingRules, _ := s.store.ListRules()
		for _, er := range existingRules {
			if er.ID == ruleID {
				continue
			}
			if strings.EqualFold(strings.TrimSpace(er.Name), reqName) {
				http.Error(w, fmt.Sprintf("已存在相同名称的规则: %s", er.Name), http.StatusBadRequest)
				return
			}
			if strings.TrimSpace(er.Pattern) == reqPattern &&
				sameRuleCategories(er.StorageType, reqStorage) &&
				strings.TrimSpace(er.FilePathPattern) == reqFilePath {
				http.Error(w, fmt.Sprintf("已存在相同匹配特征与作用范围的规则: %s", er.Name), http.StatusBadRequest)
				return
			}
		}

		rule.Name = reqName
		rule.StorageType = reqStorage
		rule.Severity = req.Severity
		rule.Pattern = reqPattern
		rule.IsRegex = req.IsRegex
		rule.FilePathPattern = reqFilePath
		rule.Description = req.Description
		rule.Suggestion = req.Suggestion
		rule.ValueMapping = req.ValueMapping
		rule.Enabled = req.Enabled
		if req.Layer <= 0 || req.Role == "" {
			inferredLayer, inferredRole := model.InferRuleLayerAndRole(reqName, reqPattern, reqStorage, req.Description)
			if req.Layer <= 0 {
				req.Layer = inferredLayer
			}
			if req.Role == "" {
				req.Role = inferredRole
			}
		}
		rule.Layer = req.Layer
		rule.Role = req.Role
		rule.Suppresses = req.Suppresses
		rule.UpdatedAt = time.Now()
		_ = s.store.SaveRule(rule)

		s.RecordAuditLog(r, currentUser, "故障规则", "修改规则", rule.ID,
			fmt.Sprintf("修改规则 %s (特征: %s)", rule.Name, rule.Pattern),
			fmt.Sprintf("启用: %v, 组件: %s, 级别: %s, 分层: L%d", rule.Enabled, rule.StorageType, rule.Severity, rule.Layer),
			"success", "", 0)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(rule)

	case http.MethodPatch:
		if !currentUser.HasPermission(model.PermRuleEdit) {
			http.Error(w, "缺少修改规则权限 (rule:edit)", http.StatusForbidden)
			return
		}
		var patchReq struct {
			Enabled *bool `json:"enabled"`
		}
		if err := json.NewDecoder(r.Body).Decode(&patchReq); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		rule, err := s.store.GetRule(ruleID)
		if err != nil {
			http.Error(w, "Rule not found", http.StatusNotFound)
			return
		}
		if patchReq.Enabled != nil {
			rule.Enabled = *patchReq.Enabled
		}
		rule.UpdatedAt = time.Now()
		_ = s.store.SaveRule(rule)

		s.RecordAuditLog(r, currentUser, "故障规则", "修改规则", rule.ID,
			fmt.Sprintf("切换规则 %s 启用状态为 %v", rule.Name, rule.Enabled),
			"", "success", "", 0)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(rule)

	case http.MethodDelete:
		if !currentUser.HasPermission(model.PermRuleDelete) {
			http.Error(w, "缺少删除规则权限 (rule:delete)", http.StatusForbidden)
			return
		}
		_ = s.store.DeleteRule(ruleID)

		s.RecordAuditLog(r, currentUser, "故障规则", "删除规则", ruleID,
			fmt.Sprintf("删除规则 %s", ruleID),
			"", "success", "", 0)

		w.WriteHeader(http.StatusOK)
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleExportRules(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	if !currentUser.HasPermission(model.PermRuleExport) && !currentUser.HasPermission(model.PermRuleView) {
		http.Error(w, "缺少导出规则权限 (rule:export)", http.StatusForbidden)
		return
	}

	ruleList, err := s.store.ListRules()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	if r.URL.Query().Get("format") == "json" {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Content-Disposition", "attachment; filename=\"rules.json\"")
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		// 确保导出的每一条规则均规范包含架构分层 (layer) 与因果角色 (role)
		for _, rule := range ruleList {
			if rule != nil {
				if rule.Layer <= 0 || rule.Role == "" {
					il, ir := model.InferRuleLayerAndRole(rule.Name, rule.Pattern, rule.StorageType, rule.Description)
					if rule.Layer <= 0 {
						rule.Layer = il
					}
					if rule.Role == "" {
						rule.Role = ir
					}
				}
				rule.Role = model.NormalizeRole(rule.Role, model.RuleRoleOrigin)
			}
		}
		_ = enc.Encode(ruleList)
		return
	}

	// 默认导出 CSV 格式，带 UTF-8 BOM 以兼容 Excel
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", model.FormatContentDisposition("fault_rules.csv"))
	_, _ = w.Write([]byte{0xEF, 0xBB, 0xBF})

	writer := csv.NewWriter(w)
	defer writer.Flush()

	// 表头
	_ = writer.Write([]string{
		"name",
		"storage_type",
		"severity",
		"pattern",
		"is_regex",
		"file_path_pattern",
		"description",
		"suggestion",
		"enabled",
		"value_mapping",
		"layer",
		"role",
	})

	// 1. 若当前不存在规则，导出示例数据
	if len(ruleList) == 0 {
		examples := [][]string{
			{"分布式服务节点异常下线或退出", "ClusterNode", "CRITICAL", `node\.\d+ down|failed to start service`, "true", "service.*\\.log", "服务守护进程异常下线或崩溃退出", "排查对应节点系统资源负荷与内存 OOM 记录", "true", "", "3", "origin"},
			{"集群服务代理丢失心跳", "ServiceBroker", "FATAL", "Broker: Lost heartbeat from node", "false", "broker.*\\.log", "工作节点失联超过心跳容忍阈值", "检查网络连通性及对应节点宿主机负荷", "true", "", "3", "origin"},
			{"分布式数据库实例 I/O 挂起", "DistributedDB", "CRITICAL", "node timeout|instance not found", "true", "db-instance.*\\.log", "数据实例离线或底层读写挂起", "检查磁盘与存储卷健康状态与读写响应", "true", "", "1", "origin"},
			{"通用系统底层硬件 I/O 错误码", "Generic", "FATAL", `Buffer I/O error on dev (\w+), code (0x\w+)`, "true", "kern.log", "操作系统检测到块设备 $1 硬件错误: $map2 ($2)", "检查节点底层设备状态并排查故障", "true", `{"0x15":"链路超时重置","0x20":"坏道ECC无法恢复"}`, "1", "origin"},
		}
		for _, ex := range examples {
			_ = writer.Write(ex)
		}
		return
	}

	// 2. 存在规则则导出所有规则
	for _, rule := range ruleList {
		if rule == nil {
			continue
		}
		isRegexStr := "false"
		if rule.IsRegex {
			isRegexStr = "true"
		}
		enabledStr := "true"
		if !rule.Enabled {
			enabledStr = "false"
		}
		mappingStr := ""
		if len(rule.ValueMapping) > 0 {
			if b, err := json.Marshal(rule.ValueMapping); err == nil {
				mappingStr = string(b)
			}
		}
		layerVal := rule.Layer
		roleVal := model.NormalizeRole(rule.Role, "")
		if layerVal <= 0 || roleVal == "" {
			il, ir := model.InferRuleLayerAndRole(rule.Name, rule.Pattern, rule.StorageType, rule.Description)
			if layerVal <= 0 {
				layerVal = il
			}
			if roleVal == "" {
				roleVal = ir
			}
		}
		roleVal = model.NormalizeRole(roleVal, model.RuleRoleOrigin)
		_ = writer.Write([]string{
			rule.Name,
			rule.StorageType,
			rule.Severity,
			rule.Pattern,
			isRegexStr,
			rule.FilePathPattern,
			rule.Description,
			rule.Suggestion,
			enabledStr,
			mappingStr,
			strconv.Itoa(layerVal),
			roleVal,
		})
	}
}

// decodeToUTF8 自动检测并转换文件字节流为 UTF-8 编码
// 深度兼容 Windows 环境：自动转换 GBK / GB18030 / CP936（Windows Excel 默认 ANSI 编码），支持 UTF-16 LE/BE（含或不含 BOM）与 UTF-8 BOM
func decodeToUTF8(raw []byte) []byte {
	if len(raw) == 0 {
		return raw
	}

	// 1. 检查 UTF-16 LE BOM (0xFF, 0xFE)
	if bytes.HasPrefix(raw, []byte{0xFF, 0xFE}) {
		b := raw[2:]
		if len(b)%2 != 0 {
			b = b[:len(b)-1]
		}
		u16 := make([]uint16, len(b)/2)
		for i := 0; i < len(u16); i++ {
			u16[i] = uint16(b[2*i]) | (uint16(b[2*i+1]) << 8)
		}
		return []byte(string(utf16.Decode(u16)))
	}

	// 2. 检查 UTF-16 BE BOM (0xFE, 0xFF)
	if bytes.HasPrefix(raw, []byte{0xFE, 0xFF}) {
		b := raw[2:]
		if len(b)%2 != 0 {
			b = b[:len(b)-1]
		}
		u16 := make([]uint16, len(b)/2)
		for i := 0; i < len(u16); i++ {
			u16[i] = (uint16(b[2*i]) << 8) | uint16(b[2*i+1])
		}
		return []byte(string(utf16.Decode(u16)))
	}

	// 3. 检查无 BOM 的 UTF-16 LE (如 ASCII 字符高字节为 0x00)
	if len(raw) >= 4 && raw[1] == 0x00 && raw[3] == 0x00 {
		b := raw
		if len(b)%2 != 0 {
			b = b[:len(b)-1]
		}
		u16 := make([]uint16, len(b)/2)
		for i := 0; i < len(u16); i++ {
			u16[i] = uint16(b[2*i]) | (uint16(b[2*i+1]) << 8)
		}
		decoded := []byte(string(utf16.Decode(u16)))
		if utf8.Valid(decoded) {
			return decoded
		}
	}

	// 4. 去除常见的 UTF-8 BOM
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})

	// 5. 判断是否已经是合法的 UTF-8 编码
	if utf8.Valid(raw) {
		return raw
	}

	// 6. 如果不是合法 UTF-8，针对 Windows 环境默认 ANSI 保存（如 Excel CSV 默认保存为 GBK/GB18030/CP936），自动转码为 UTF-8
	if decoded, err := simplifiedchinese.GB18030.NewDecoder().Bytes(raw); err == nil && utf8.Valid(decoded) {
		return decoded
	}
	if decodedGBK, err := simplifiedchinese.GBK.NewDecoder().Bytes(raw); err == nil && utf8.Valid(decodedGBK) {
		return decodedGBK
	}

	return raw
}

// parseRulesFromBytes 从二进制字节流解析规则（自适应 Windows GBK/GB18030/CP936、UTF-16、UTF-8 BOM、CSV/TSV/JSON 格式、多别名表头及无头表格）
func parseRulesFromBytes(raw []byte, filenameHint string) ([]model.Rule, error) {
	// 自动适配 Windows 编码 (GBK/GB18030/UTF-16/UTF-8 BOM) 转为标准 UTF-8
	raw = decodeToUTF8(raw)

	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("文件内容为空")
	}

	lowerHint := strings.ToLower(filenameHint)
	isExplicitJSON := strings.HasSuffix(lowerHint, ".json")
	isExplicitCSV := strings.HasSuffix(lowerHint, ".csv") || strings.HasSuffix(lowerHint, ".tsv")
	looksLikeJSON := bytes.HasPrefix(trimmed, []byte("[")) || bytes.HasPrefix(trimmed, []byte("{"))

	// 优先根据内容形态或扩展名判定 JSON
	if (looksLikeJSON && !isExplicitCSV) || isExplicitJSON {
		var rules []model.Rule
		if err := json.Unmarshal(trimmed, &rules); err == nil && len(rules) > 0 {
			for i := range rules {
				if rules[i].Layer <= 0 || rules[i].Role == "" {
					il, ir := model.InferRuleLayerAndRole(rules[i].Name, rules[i].Pattern, rules[i].StorageType, rules[i].Description)
					if rules[i].Layer <= 0 {
						rules[i].Layer = il
					}
					if rules[i].Role == "" {
						rules[i].Role = ir
					}
				}
			}
			return rules, nil
		}

		// 尝试各种包装对象格式: {"rules": [...]}, {"data": [...]}, {"items": [...]}, {"list": [...]}, {"rule_list": [...]}, {"ruleList": [...]}
		var objWrapper map[string]json.RawMessage
		if err := json.Unmarshal(trimmed, &objWrapper); err == nil {
			for _, key := range []string{"rules", "data", "items", "list", "rule_list", "ruleList", "Rules", "Data", "Items", "List"} {
				if rawList, exists := objWrapper[key]; exists {
					var subRules []model.Rule
					if err := json.Unmarshal(rawList, &subRules); err == nil && len(subRules) > 0 {
						return subRules, nil
					}
				}
			}
			// 支持嵌套二层: {"code": 200, "data": {"rules": [...]}}
			if dataRaw, ok := objWrapper["data"]; ok {
				var innerWrapper map[string]json.RawMessage
				if err := json.Unmarshal(dataRaw, &innerWrapper); err == nil {
					for _, key := range []string{"rules", "items", "list", "rule_list", "ruleList", "Rules"} {
						if subRaw, exists := innerWrapper[key]; exists {
							var subRules []model.Rule
							if err := json.Unmarshal(subRaw, &subRules); err == nil && len(subRules) > 0 {
								return subRules, nil
							}
						}
					}
				}
			}
		}

		// 如果明确是 JSON 文件，但解析失败则返回具体错误
		if isExplicitJSON {
			return nil, fmt.Errorf("无法解析规则 JSON 数据: 格式不符合规范")
		}
	}

	// 否则作为 CSV / TSV 进行解析
	// 嗅探分隔符
	firstLine := string(trimmed)
	if idx := strings.IndexAny(firstLine, "\r\n"); idx != -1 {
		firstLine = firstLine[:idx]
	}
	var delimiter rune = ','
	if strings.Contains(firstLine, "\t") && !strings.Contains(firstLine, ",") {
		delimiter = '\t'
	} else if strings.Contains(firstLine, ";") && !strings.Contains(firstLine, ",") {
		delimiter = ';'
	}

	reader := csv.NewReader(bytes.NewReader(trimmed))
	reader.Comma = delimiter
	reader.FieldsPerRecord = -1
	reader.LazyQuotes = true

	records, err := reader.ReadAll()
	if err != nil {
		// 若因逗号解析失败且未尝试过分号，则退化尝试分号
		if delimiter == ',' && strings.Contains(string(trimmed), ";") {
			r2 := csv.NewReader(bytes.NewReader(trimmed))
			r2.Comma = ';'
			r2.FieldsPerRecord = -1
			r2.LazyQuotes = true
			if rec2, err2 := r2.ReadAll(); err2 == nil && len(rec2) > 0 {
				records = rec2
				err = nil
			}
		}
		if err != nil {
			return nil, fmt.Errorf("解析规则 CSV 文件失败: %v", err)
		}
	}

	if len(records) == 0 {
		return nil, fmt.Errorf("CSV 内容为空")
	}

	// 清洗表头
	cleanStr := func(s string) string {
		s = strings.TrimPrefix(s, "\ufeff")
		return strings.Trim(strings.ToLower(strings.TrimSpace(s)), "\ufeff \t\r\n\"'")
	}

	headerRow := records[0]
	colMap := make(map[string]int)
	for i, h := range headerRow {
		colMap[cleanStr(h)] = i
	}

	hasHeaderCol := func(names ...string) bool {
		for _, n := range names {
			if _, ok := colMap[cleanStr(n)]; ok {
				return true
			}
		}
		return false
	}

	isHeaderPresent := hasHeaderCol("name", "规则名称", "名称", "pattern", "匹配特征", "特征")

	var dataRows [][]string
	if isHeaderPresent {
		dataRows = records[1:]
	} else {
		// 无表头，按标准列顺序映射
		dataRows = records
		colMap["name"] = 0
		colMap["storage_type"] = 1
		colMap["severity"] = 2
		colMap["pattern"] = 3
		colMap["is_regex"] = 4
		colMap["file_path_pattern"] = 5
		colMap["description"] = 6
		colMap["suggestion"] = 7
		colMap["enabled"] = 8
		colMap["value_mapping"] = 9
		colMap["layer"] = 10
		colMap["role"] = 11
	}

	getCol := func(row []string, names ...string) string {
		for _, name := range names {
			if idx, ok := colMap[cleanStr(name)]; ok && idx < len(row) {
				v := strings.TrimSpace(row[idx])
				if v != "" {
					return v
				}
			}
		}
		return ""
	}

	now := time.Now()
	var importedRules []model.Rule
	for _, row := range dataRows {
		name := getCol(row, "name", "规则名称", "名称", "rulename", "rule_name", "title", "标题", "规则名")
		pattern := getCol(row, "pattern", "匹配特征", "特征", "特征内容", "匹配内容", "正则表达式", "正则", "keyword", "keywords", "match", "expr", "expression")

		// 容错降级：若未按列名匹配到，但列数量充足，尝试位置匹配
		if name == "" && len(row) > 0 {
			name = strings.TrimSpace(row[0])
		}
		if pattern == "" {
			if len(row) > 3 {
				pattern = strings.TrimSpace(row[3])
			} else if len(row) > 1 {
				pattern = strings.TrimSpace(row[1])
			}
		}

		// 检查是否全空行
		allBlank := true
		for _, cell := range row {
			if strings.TrimSpace(cell) != "" {
				allBlank = false
				break
			}
		}
		if allBlank {
			continue
		}

		// 忽略注释行
		if strings.HasPrefix(strings.TrimSpace(name), "#") || strings.HasPrefix(strings.TrimSpace(name), "//") {
			continue
		}

		isRegexStr := strings.ToLower(getCol(row, "is_regex", "是否正则", "类型", "isregex", "regex", "is_re"))
		isRegex := isRegexStr == "true" || strings.Contains(isRegexStr, "正则")
		enabledStr := strings.ToLower(getCol(row, "enabled", "状态", "启用", "enable", "is_enabled", "是否启用"))
		enabled := enabledStr != "false" && !strings.Contains(enabledStr, "禁用")
		storageType := getCol(row, "storage_type", "服务类型", "服务分类", "服务", "组件类型", "组件", "分类", "组件分类", "category", "component", "storagetype", "type")
		if storageType == "" {
			storageType = "Generic"
		}
		severity := strings.ToUpper(getCol(row, "severity", "严重级别", "级别", "level", "severity_level", "等级"))
		if severity == "" {
			severity = model.SeverityCritical
		}
		mappingStr := getCol(row, "value_mapping", "valuemapping", "mapping", "value_map", "捕获映射", "映射字典", "正则表达式捕获映射字典", "捕获映射字典", "valuemappings", "mappings")
		valMapping := model.ParseValueMapping(mappingStr)

		rawLayer := getCol(row, "layer", "架构分层", "分层", "层级", "架构层", "技术分层", "拓扑分层", "架构拓扑分层", "分层/角色", "layer/role", "分层(layer)", "架构分层(layer)", "层")
		rawRole := getCol(row, "role", "规则角色", "角色", "因果角色", "性质", "类型角色", "故障角色", "规则角色(role)", "角色(role)")
		layer := model.NormalizeLayer(rawLayer, 0)
		role := model.NormalizeRole(rawRole, "")
		if layer <= 0 || role == "" {
			inferredLayer, inferredRole := model.InferRuleLayerAndRole(name, pattern, storageType, getCol(row, "description", "故障描述", "描述"))
			if layer <= 0 {
				layer = inferredLayer
			}
			if role == "" {
				role = inferredRole
			}
		}
		role = model.NormalizeRole(role, model.RuleRoleOrigin)

		importedRules = append(importedRules, model.Rule{
			ID:              fmt.Sprintf("rule_%d", time.Now().UnixNano()),
			Name:            name,
			StorageType:     storageType,
			Severity:        severity,
			Pattern:         pattern,
			IsRegex:         isRegex,
			FilePathPattern: getCol(row, "file_path_pattern", "作用文件", "路径", "path", "filepath", "file_pattern", "filepattern", "文件路径", "文件", "target_file", "files"),
			Description:     getCol(row, "description", "故障描述", "描述", "desc", "详情", "说明"),
			Suggestion:      getCol(row, "suggestion", "建议", "处置建议", "排查建议", "解决建议", "solution", "advice", "处置方案"),
			ValueMapping:    valMapping,
			Layer:           layer,
			Role:            role,
			Enabled:         enabled,
			CreatedAt:       now,
			UpdatedAt:       now,
		})
	}

	return importedRules, nil
}

func (s *Server) handleImportRules(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	if !currentUser.HasPermission(model.PermRuleImport) && !currentUser.HasPermission(model.PermRuleAdd) {
		http.Error(w, "缺少导入规则权限 (rule:import)", http.StatusForbidden)
		return
	}

	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var content []byte
	filename := ""

	// 检查是否为 multipart 上传
	if strings.Contains(r.Header.Get("Content-Type"), "multipart/form-data") {
		file, header, err := r.FormFile("file")
		if err != nil {
			http.Error(w, "读取上传文件失败: "+err.Error(), http.StatusBadRequest)
			return
		}
		defer file.Close()
		if header != nil {
			filename = header.Filename
		}
		content, err = io.ReadAll(file)
		if err != nil {
			http.Error(w, "读取上传规则文件内容失败: "+err.Error(), http.StatusBadRequest)
			return
		}
	} else {
		// 普通请求体
		var err error
		content, err = io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "读取规则请求体失败: "+err.Error(), http.StatusBadRequest)
			return
		}
	}

	importedRules, err := parseRulesFromBytes(content, filename)
	if err != nil {
		http.Error(w, "解析规则文件失败: "+err.Error(), http.StatusBadRequest)
		return
	}

	if len(importedRules) == 0 {
		http.Error(w, "导入的规则列表为空，未能识别到有效规则（请检查文件内容或表头是否包含 规则名称/name 与 匹配特征/pattern）", http.StatusBadRequest)
		return
	}

	existingRules, _ := s.store.ListRules()
	nameMap := make(map[string]*model.Rule)
	idMap := make(map[string]*model.Rule)
	sigMap := make(map[string]*model.Rule)
	for _, er := range existingRules {
		if er.ID != "" {
			idMap[er.ID] = er
		}
		nameKey := strings.ToLower(strings.TrimSpace(er.Name))
		if nameKey != "" {
			nameMap[nameKey] = er
		}
		st := strings.ToLower(strings.TrimSpace(er.StorageType))
		if st == "" {
			st = "generic"
		}
		sigKey := strings.TrimSpace(er.Pattern) + "###" + st + "###" + strings.TrimSpace(er.FilePathPattern)
		sigMap[sigKey] = er
	}

	addedCount := 0
	updatedCount := 0
	skippedCount := 0

	// 1. 深度校验导入规则的字段合法性（服务类型、规则名称、匹配特征、正则表达式、严重级别等）
	type validatedRule struct {
		rule        model.Rule
		normStorage string
		normSev     string
	}
	var validatedList []validatedRule

	for idx, ir := range importedRules {
		irName := strings.TrimSpace(ir.Name)
		irPattern := strings.TrimSpace(ir.Pattern)

		if irName == "" {
			http.Error(w, fmt.Sprintf("导入规则校验失败：第 %d 条规则缺少必填字段【规则名称/name】", idx+1), http.StatusBadRequest)
			return
		}
		if len(irName) > 256 {
			http.Error(w, fmt.Sprintf("导入规则校验失败：第 %d 条规则【%s】名称过长（最大 256 字符）", idx+1, irName), http.StatusBadRequest)
			return
		}

		if irPattern == "" {
			http.Error(w, fmt.Sprintf("导入规则校验失败：第 %d 条规则【%s】缺少必填字段【匹配特征/pattern】", idx+1, irName), http.StatusBadRequest)
			return
		}

		// 正则表达式有效性校验
		if ir.IsRegex {
			if _, err := regexp.Compile(irPattern); err != nil {
				http.Error(w, fmt.Sprintf("导入规则校验失败：第 %d 条规则【%s】的正则表达式不合法: %v", idx+1, irName, err), http.StatusBadRequest)
				return
			}
		}

		// 服务类型合法性校验 (必须存在于服务分类管理中，支持 ALL 或逗号分隔多选)
		normStorage, err := s.validateAndNormalizeRuleCategories(ir.StorageType, false)
		if err != nil {
			http.Error(w, fmt.Sprintf("导入规则校验失败：第 %d 条规则【%s】服务类型不合法: %v", idx+1, irName, err), http.StatusBadRequest)
			return
		}

		// 严重级别校验 (FATAL, CRITICAL, WARNING, INFO)
		rawSev := strings.TrimSpace(ir.Severity)
		var severity string
		if rawSev == "" {
			severity = model.SeverityCritical
		} else {
			switch strings.ToUpper(rawSev) {
			case "FATAL", "PANIC", "EMERGENCY":
				severity = model.SeverityFatal
			case "CRITICAL", "ERROR", "ERR", "HIGH":
				severity = model.SeverityCritical
			case "WARNING", "WARN", "MEDIUM", "MED":
				severity = model.SeverityWarning
			case "INFO", "NOTICE", "DEBUG", "LOW":
				severity = model.SeverityInfo
			default:
				http.Error(w, fmt.Sprintf("导入规则校验失败：第 %d 条规则【%s】的严重级别 [%s] 不合法，有效取值为: FATAL, CRITICAL, WARNING, INFO", idx+1, irName, rawSev), http.StatusBadRequest)
				return
			}
		}

		// 作用文件路径通配符语法校验
		fp := strings.TrimSpace(ir.FilePathPattern)
		if fp != "" && fp != "*" {
			for _, part := range strings.Split(fp, ",") {
				p := strings.TrimSpace(part)
				if p != "" {
					if _, err := filepath.Match(p, "test.log"); err != nil {
						http.Error(w, fmt.Sprintf("导入规则校验失败：第 %d 条规则【%s】的作用文件路径通配符 [%s] 语法不合法: %v", idx+1, irName, p, err), http.StatusBadRequest)
						return
					}
				}
			}
		}

		validatedList = append(validatedList, validatedRule{
			rule:        ir,
			normStorage: normStorage,
			normSev:     severity,
		})
	}

	for _, vr := range validatedList {
		ir := vr.rule
		irName := strings.TrimSpace(ir.Name)
		irPattern := strings.TrimSpace(ir.Pattern)
		storageType := vr.normStorage
		severity := vr.normSev
		filePathPattern := strings.TrimSpace(ir.FilePathPattern)

		nameKey := strings.ToLower(irName)
		sigKey := irPattern + "###" + strings.ToLower(storageType) + "###" + filePathPattern

		var targetRule *model.Rule
		if ir.ID != "" && idMap[ir.ID] != nil {
			targetRule = idMap[ir.ID]
		} else if nameMap[nameKey] != nil {
			targetRule = nameMap[nameKey]
		} else if sigMap[sigKey] != nil {
			targetRule = sigMap[sigKey]
		}

		if targetRule != nil {
			// 检查是否与已有规则完全相同（完全相同则去重跳过，不重复新增或冗余更新）
			sameMapping := len(targetRule.ValueMapping) == len(ir.ValueMapping)
			if sameMapping && len(targetRule.ValueMapping) > 0 {
				for k, v := range ir.ValueMapping {
					if targetRule.ValueMapping[k] != v {
						sameMapping = false
						break
					}
				}
			}
			if targetRule.Name == irName &&
				strings.EqualFold(targetRule.StorageType, storageType) &&
				targetRule.Severity == severity &&
				targetRule.Pattern == irPattern &&
				targetRule.IsRegex == ir.IsRegex &&
				targetRule.FilePathPattern == filePathPattern &&
				strings.TrimSpace(targetRule.Description) == strings.TrimSpace(ir.Description) &&
				strings.TrimSpace(targetRule.Suggestion) == strings.TrimSpace(ir.Suggestion) &&
				targetRule.Enabled == ir.Enabled &&
				targetRule.Layer == ir.Layer &&
				targetRule.Role == ir.Role &&
				sameMapping {
				skippedCount++
				continue
			}

			// 存在差异则执行更新合并
			targetRule.Name = irName
			targetRule.StorageType = storageType
			targetRule.Severity = severity
			targetRule.Pattern = irPattern
			targetRule.IsRegex = ir.IsRegex
			targetRule.FilePathPattern = filePathPattern
			targetRule.Description = ir.Description
			targetRule.Suggestion = ir.Suggestion
			targetRule.ValueMapping = ir.ValueMapping
			if ir.Layer > 0 {
				targetRule.Layer = ir.Layer
			}
			if ir.Role != "" {
				targetRule.Role = model.NormalizeRole(ir.Role, targetRule.Role)
			}
			if targetRule.Layer <= 0 || targetRule.Role == "" {
				il, irRole := model.InferRuleLayerAndRole(targetRule.Name, targetRule.Pattern, targetRule.StorageType, targetRule.Description)
				if targetRule.Layer <= 0 {
					targetRule.Layer = il
				}
				if targetRule.Role == "" {
					targetRule.Role = irRole
				}
			}
			targetRule.Role = model.NormalizeRole(targetRule.Role, model.RuleRoleOrigin)
			targetRule.Enabled = ir.Enabled
			targetRule.UpdatedAt = time.Now()

			_ = s.store.SaveRule(targetRule)
			updatedCount++
			nameMap[nameKey] = targetRule
			idMap[targetRule.ID] = targetRule
			sigMap[sigKey] = targetRule
		} else {
			// 新增规则
			newID := fmt.Sprintf("rule_custom_%d_%d", time.Now().UnixNano(), addedCount)
			if ir.ID != "" {
				newID = ir.ID
			}
			now := time.Now()
			ruleLayer := ir.Layer
			ruleRole := model.NormalizeRole(ir.Role, "")
			if ruleLayer <= 0 || ruleRole == "" {
				il, irRole := model.InferRuleLayerAndRole(irName, irPattern, storageType, ir.Description)
				if ruleLayer <= 0 {
					ruleLayer = il
				}
				if ruleRole == "" {
					ruleRole = irRole
				}
			}
			ruleRole = model.NormalizeRole(ruleRole, model.RuleRoleOrigin)
			newRule := &model.Rule{
				ID:              newID,
				Name:            irName,
				StorageType:     storageType,
				Severity:        severity,
				Pattern:         irPattern,
				IsRegex:         ir.IsRegex,
				FilePathPattern: filePathPattern,
				Description:     ir.Description,
				Suggestion:      ir.Suggestion,
				ValueMapping:    ir.ValueMapping,
				Layer:           ruleLayer,
				Role:            ruleRole,
				Enabled:         ir.Enabled,
				CreatedAt:       now,
				UpdatedAt:       now,
			}
			_ = s.store.SaveRule(newRule)
			addedCount++
			nameMap[nameKey] = newRule
			idMap[newRule.ID] = newRule
			sigMap[sigKey] = newRule
		}
	}

	s.RecordAuditLog(r, currentUser, "rule", "import", "batch", filename,
		fmt.Sprintf("导入规则完成: 新增 %d 条, 更新 %d 条, 跳过 %d 条", addedCount, updatedCount, skippedCount),
		"success", "", 0)

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"status":  "ok",
		"message": fmt.Sprintf("规则导入完成：新增 %d 条，更新 %d 条，去重跳过 %d 条规则", addedCount, updatedCount, skippedCount),
		"added":   addedCount,
		"updated": updatedCount,
		"skipped": skippedCount,
	})
}

func (s *Server) handleResetDefaultRules(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	if !currentUser.HasPermission(model.PermRuleEdit) {
		http.Error(w, "缺少恢复预设规则权限 (rule:edit)", http.StatusForbidden)
		return
	}
	// 清理已废弃的旧预置规则 (仅保留 Generic 通用规则)
	if existingRules, err := s.store.ListRules(); err == nil {
		for _, er := range existingRules {
			if strings.EqualFold(er.StorageType, "DistributedSystem") ||
				strings.EqualFold(er.StorageType, "Ceph") ||
				strings.EqualFold(er.StorageType, "HDFS") ||
				strings.EqualFold(er.StorageType, "MinIO") ||
				strings.EqualFold(er.StorageType, "GlusterFS") ||
				strings.HasPrefix(er.ID, "rule_dist_") ||
				strings.HasPrefix(er.ID, "rule_ceph_") ||
				strings.HasPrefix(er.ID, "rule_hdfs_") ||
				strings.HasPrefix(er.ID, "rule_minio_") {
				_ = s.store.DeleteRule(er.ID)
			}
		}
	}
	for _, rule := range rules.DefaultPresets() {
		_ = s.store.SaveRule(rule)
	}

	s.RecordAuditLog(r, currentUser, "rule", "reset_defaults", "all_preset_rules", "恢复预设规则",
		"清理废弃规则并重新加载系统默认预设规则", "success", "", 0)

	w.WriteHeader(http.StatusOK)
}
