package store

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"
	bolt "go.etcd.io/bbolt"
)

// ================= 运维操作审计日志与系统升级日志 =================

// SaveAuditLog 保存用户变更操作审计日志
func (s *Store) SaveAuditLog(log *model.AuditLog) error {
	if log == nil {
		return errors.New("audit log is nil")
	}
	now := time.Now()
	if log.Timestamp.IsZero() {
		log.Timestamp = now
	}
	if log.ID == "" {
		log.ID = fmt.Sprintf("audit_%d_%d", log.Timestamp.UnixNano(), now.Nanosecond()%10000)
	}

	data, err := json.Marshal(log)
	if err != nil {
		return err
	}

	key := []byte(fmt.Sprintf("%019d_%s", log.Timestamp.UnixNano(), log.ID))

	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketAuditLogs)
		if b == nil {
			var err error
			b, err = tx.CreateBucketIfNotExists(bucketAuditLogs)
			if err != nil {
				return err
			}
		}
		return b.Put(key, data)
	})
}

// GetAuditLogs 多维组合过滤与分页检索审计日志 (时间倒序)
func (s *Store) GetAuditLogs(filter model.AuditLogFilter) ([]model.AuditLog, int, error) {
	page := filter.Page
	if page < 1 {
		page = 1
	}
	pageSize := filter.PageSize
	if pageSize < 1 {
		pageSize = 20
	} else if pageSize > 500 {
		pageSize = 500
	}
	offset := (page - 1) * pageSize

	kw := strings.ToLower(strings.TrimSpace(filter.Keyword))
	reqModule := strings.TrimSpace(filter.Module)
	reqAction := strings.TrimSpace(filter.Action)
	reqUsername := strings.TrimSpace(filter.Username)
	reqStatus := strings.ToLower(strings.TrimSpace(filter.Status))

	var list []model.AuditLog
	var total int

	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketAuditLogs)
		if b == nil {
			return nil
		}

		c := b.Cursor()
		for k, v := c.Last(); k != nil; k, v = c.Prev() {
			var item model.AuditLog
			if err := json.Unmarshal(v, &item); err != nil {
				continue
			}

			// 时间过滤
			if filter.EndTime != nil && item.Timestamp.After(*filter.EndTime) {
				continue
			}
			if filter.StartTime != nil && item.Timestamp.Before(*filter.StartTime) {
				// 既然是倒序扫描，如果当前条目早于 StartTime，后续条目一定也更早，可提前终止
				break
			}

			// 字段精确过滤 (支持中英文别名兼容)
			if reqModule != "" && !MatchAuditModule(item.Module, reqModule) {
				continue
			}
			if reqAction != "" && !MatchAuditAction(item.Action, reqAction) {
				continue
			}
			if reqUsername != "" && !strings.EqualFold(item.Username, reqUsername) {
				continue
			}
			if reqStatus != "" && !strings.EqualFold(item.Status, reqStatus) {
				continue
			}

			// 关键字全局模糊匹配
			if kw != "" {
				matched := strings.Contains(strings.ToLower(item.Username), kw) ||
					strings.Contains(strings.ToLower(item.ClientIP), kw) ||
					strings.Contains(strings.ToLower(item.Module), kw) ||
					strings.Contains(strings.ToLower(item.Action), kw) ||
					strings.Contains(strings.ToLower(item.TargetID), kw) ||
					strings.Contains(strings.ToLower(item.TargetDesc), kw) ||
					strings.Contains(strings.ToLower(item.Detail), kw) ||
					strings.Contains(strings.ToLower(item.ErrorMsg), kw)
				if !matched {
					continue
				}
			}

			total++
			if total > offset && len(list) < pageSize {
				list = append(list, item)
			}
		}
		return nil
	})

	if err != nil {
		return nil, 0, err
	}
	return list, total, nil
}

// ExportAuditLogsCSV 导出审计日志为标准带 UTF-8 BOM 的 CSV 格式
func (s *Store) ExportAuditLogsCSV(filter model.AuditLogFilter) ([]byte, error) {
	kw := strings.ToLower(strings.TrimSpace(filter.Keyword))
	reqModule := strings.TrimSpace(filter.Module)
	reqAction := strings.TrimSpace(filter.Action)
	reqUsername := strings.TrimSpace(filter.Username)
	reqStatus := strings.ToLower(strings.TrimSpace(filter.Status))

	var buf bytes.Buffer
	// 写入 UTF-8 BOM 防止 Excel 打开乱码
	buf.WriteString("\xef\xbb\xbf")
	w := csv.NewWriter(&buf)

	// CSV 头部
	header := []string{
		"操作流水号", "记录时间", "操作用户", "用户角色", "客户端IP",
		"功能模块", "操作动作", "目标资源ID", "变更说明摘要", "详细参数/报文",
		"执行状态", "错误信息", "耗时(ms)",
	}
	if err := w.Write(header); err != nil {
		return nil, err
	}

	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketAuditLogs)
		if b == nil {
			return nil
		}

		c := b.Cursor()
		count := 0
		maxExport := 10000 // 最大导出 10,000 条，保护内存

		for k, v := c.Last(); k != nil; k, v = c.Prev() {
			if count >= maxExport {
				break
			}
			var item model.AuditLog
			if err := json.Unmarshal(v, &item); err != nil {
				continue
			}

			if filter.EndTime != nil && item.Timestamp.After(*filter.EndTime) {
				continue
			}
			if filter.StartTime != nil && item.Timestamp.Before(*filter.StartTime) {
				break
			}
			if reqModule != "" && !MatchAuditModule(item.Module, reqModule) {
				continue
			}
			if reqAction != "" && !MatchAuditAction(item.Action, reqAction) {
				continue
			}
			if reqUsername != "" && !strings.EqualFold(item.Username, reqUsername) {
				continue
			}
			if reqStatus != "" && !strings.EqualFold(item.Status, reqStatus) {
				continue
			}
			if kw != "" {
				matched := strings.Contains(strings.ToLower(item.Username), kw) ||
					strings.Contains(strings.ToLower(item.ClientIP), kw) ||
					strings.Contains(strings.ToLower(item.Module), kw) ||
					strings.Contains(strings.ToLower(item.Action), kw) ||
					strings.Contains(strings.ToLower(item.TargetID), kw) ||
					strings.Contains(strings.ToLower(item.TargetDesc), kw) ||
					strings.Contains(strings.ToLower(item.Detail), kw) ||
					strings.Contains(strings.ToLower(item.ErrorMsg), kw)
				if !matched {
					continue
				}
			}

			statusText := "成功"
			if strings.EqualFold(item.Status, "failed") {
				statusText = "失败"
			}

			row := []string{
				item.ID,
				item.Timestamp.Format("2006-01-02 15:04:05"),
				item.Username,
				item.UserRole,
				item.ClientIP,
				item.Module,
				item.Action,
				item.TargetID,
				item.TargetDesc,
				item.Detail,
				statusText,
				item.ErrorMsg,
				fmt.Sprintf("%d", item.DurationMs),
			}
			_ = w.Write(row)
			count++
		}
		return nil
	})

	if err != nil {
		return nil, err
	}
	w.Flush()
	return buf.Bytes(), w.Error()
}

// ClearAuditLogs 清理指定截止时间之前的旧审计日志
func (s *Store) ClearAuditLogs(before time.Time) (int, error) {
	deleted := 0
	err := s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketAuditLogs)
		if b == nil {
			return nil
		}

		c := b.Cursor()
		var keysToDelete [][]byte
		for k, v := c.First(); k != nil; k, v = c.Next() {
			if before.IsZero() {
				keysToDelete = append(keysToDelete, append([]byte(nil), k...))
				continue
			}
			var item model.AuditLog
			if err := json.Unmarshal(v, &item); err == nil {
				if item.Timestamp.Before(before) {
					keysToDelete = append(keysToDelete, append([]byte(nil), k...))
				} else {
					// 顺序遍历，一旦到达 >= before，后续无需继续扫描
					break
				}
			}
		}

		for _, k := range keysToDelete {
			if err := b.Delete(k); err == nil {
				deleted++
			}
		}
		return nil
	})
	return deleted, err
}

// MatchAuditModule 校验日志模块字段与检索条件是否匹配 (支持中英文双向别名自适应映射)
func MatchAuditModule(itemModule, filterModule string) bool {
	if filterModule == "" {
		return true
	}
	if strings.EqualFold(itemModule, filterModule) {
		return true
	}
	moduleAliases := map[string][]string{
		"ai":            {"ai", "ai知识库"},
		"ai知识库":         {"ai", "ai知识库"},
		"noise":         {"noise", "误报治理"},
		"误报治理":          {"noise", "误报治理"},
		"rule":          {"rule", "故障规则"},
		"故障规则":          {"rule", "故障规则"},
		"node":          {"node", "集群节点"},
		"集群节点":          {"node", "集群节点"},
		"archive":       {"archive", "日志归档"},
		"日志归档":          {"archive", "日志归档"},
		"category":      {"category", "服务分类"},
		"服务分类":          {"category", "服务分类"},
		"alarm":         {"alarm", "告警运维"},
		"告警运维":          {"alarm", "告警运维"},
		"preprocess":     {"preprocess", "预处理清洗"},
		"预处理清洗":        {"preprocess", "预处理清洗"},
		"user":          {"user", "用户管理"},
		"用户管理":          {"user", "用户管理"},
		"auth":          {"auth", "认证授权"},
		"认证授权":          {"auth", "认证授权"},
		"system":        {"system", "系统升级", "系统运维", "系统与安全审计"},
		"系统升级":          {"system", "系统升级"},
		"系统运维":          {"system", "系统运维"},
		"系统与安全审计":      {"system", "系统与安全审计"},
	}
	lowerFilter := strings.ToLower(strings.TrimSpace(filterModule))
	if aliases, ok := moduleAliases[lowerFilter]; ok {
		lowerItem := strings.ToLower(strings.TrimSpace(itemModule))
		for _, a := range aliases {
			if lowerItem == a {
				return true
			}
		}
	}
	return false
}

// MatchAuditAction 校验日志动作字段与检索条件是否匹配 (支持中英文双向别名与模糊匹配兼容)
func MatchAuditAction(itemAction, filterAction string) bool {
	if filterAction == "" {
		return true
	}
	lowerItem := strings.ToLower(strings.TrimSpace(itemAction))
	lowerFilter := strings.ToLower(strings.TrimSpace(filterAction))
	if lowerItem == "" {
		return false
	}
	if lowerItem == lowerFilter {
		return true
	}
	// 支持双向包含模糊匹配 (例如过滤 "新增" 或 "术语" 能自动匹配 "新增术语")
	if strings.Contains(lowerItem, lowerFilter) || strings.Contains(lowerFilter, lowerItem) {
		return true
	}

	actionAliases := map[string][]string{
		"更新ai知识库": {"更新ai知识库", "knowledge_update", "update_knowledge"},
		"更新模型配置":   {"更新模型配置", "config_update", "config_reset"},
		"批量导入术语":   {"批量导入术语", "glossary_import", "import_terms", "batch_import"},
		"新增术语":     {"新增术语", "add_term", "create_term", "term_add", "add", "create"},
		"修改术语":     {"修改术语", "update_term", "edit_term", "modify_term", "update", "edit", "modify"},
		"删除术语":     {"删除术语", "delete_term", "remove_term", "delete", "remove"},
		"新增业务流程":   {"新增业务流程", "add_workflow", "create_workflow", "workflow_add"},
		"修改业务流程":   {"修改业务流程", "update_workflow", "edit_workflow"},
		"删除业务流程":   {"删除业务流程", "delete_workflow", "remove_workflow"},
		"add":        {"新增术语", "新增规则", "创建用户", "新增业务流程", "新增误报规则", "新增分类", "新增预处理规则", "add"},
		"create":     {"新增术语", "新增规则", "创建用户", "新增业务流程", "新增误报规则", "新增分类", "新增预处理规则", "create"},
		"update":     {"修改术语", "修改规则", "修改用户", "修改业务流程", "修改分类", "修改预处理规则", "update"},
		"delete":     {"删除术语", "删除规则", "删除用户", "删除业务流程", "删除误报规则", "删除分类", "删除预处理规则", "delete"},
	}
	if aliases, ok := actionAliases[lowerFilter]; ok {
		for _, a := range aliases {
			if lowerItem == a || strings.Contains(lowerItem, a) || strings.Contains(a, lowerItem) {
				return true
			}
		}
	}
	if aliases, ok := actionAliases[lowerItem]; ok {
		for _, a := range aliases {
			if lowerFilter == a || strings.Contains(lowerFilter, a) || strings.Contains(a, lowerFilter) {
				return true
			}
		}
	}
	return false
}

// SaveUpgradeLog 保存系统平滑升级全链路审计日志
func (s *Store) SaveUpgradeLog(log *model.UpgradeLog) error {
	if log == nil {
		return errors.New("upgrade log is nil")
	}
	now := time.Now()
	if log.UpgradeTime.IsZero() {
		log.UpgradeTime = now
	}
	if log.CreatedAt.IsZero() {
		log.CreatedAt = now
	}
	if log.ID == "" {
		log.ID = fmt.Sprintf("upg_%d", log.UpgradeTime.UnixNano())
	}

	data, err := json.Marshal(log)
	if err != nil {
		return err
	}

	key := []byte(fmt.Sprintf("%019d_%s", log.UpgradeTime.UnixNano(), log.ID))

	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketUpgradeLogs)
		if b == nil {
			var err error
			b, err = tx.CreateBucketIfNotExists(bucketUpgradeLogs)
			if err != nil {
				return err
			}
		}
		return b.Put(key, data)
	})
}

// GetUpgradeLogs 查询系统历次平滑升级日志 (时间倒序)
func (s *Store) GetUpgradeLogs() ([]model.UpgradeLog, error) {
	var list []model.UpgradeLog
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketUpgradeLogs)
		if b == nil {
			return nil
		}

		c := b.Cursor()
		for k, v := c.Last(); k != nil; k, v = c.Prev() {
			var item model.UpgradeLog
			if err := json.Unmarshal(v, &item); err == nil {
				list = append(list, item)
			}
		}
		return nil
	})
	return list, err
}

// GetUpgradeLog 根据 ID 获取单次平滑升级详情
func (s *Store) GetUpgradeLog(id string) (*model.UpgradeLog, error) {
	var found *model.UpgradeLog
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketUpgradeLogs)
		if b == nil {
			return errors.New("upgrade logs bucket not found")
		}

		c := b.Cursor()
		for k, v := c.Last(); k != nil; k, v = c.Prev() {
			var item model.UpgradeLog
			if err := json.Unmarshal(v, &item); err == nil {
				if item.ID == id {
					found = &item
					return nil
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if found == nil {
		return nil, errors.New("upgrade log not found")
	}
	return found, nil
}
