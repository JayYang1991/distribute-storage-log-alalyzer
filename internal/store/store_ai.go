package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"
	bolt "go.etcd.io/bbolt"
)

// ================= AI 大模型分析与知识库存储 =================

var (
	keyAIConfig         = []byte("ai_config")
	keyAIGlossary       = []byte("ai_glossary")
	keyAIWorkflows      = []byte("ai_workflows")
	keyAINoiseRules     = []byte("ai_noise_rules")
	keyAINoiseProposals = []byte("ai_noise_proposals")
)

// SaveAIConfig 保存系统全局 AI 配置
func (s *Store) SaveAIConfig(cfg *model.AIConfig) error {
	data, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSettings)
		return b.Put(keyAIConfig, data)
	})
}

// GetAIConfig 读取系统全局 AI 配置
func (s *Store) GetAIConfig() (*model.AIConfig, error) {
	var cfg *model.AIConfig
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSettings)
		data := b.Get(keyAIConfig)
		if data == nil {
			return errors.New("ai_config not found")
		}
		return json.Unmarshal(data, &cfg)
	})
	return cfg, err
}

const keyUserAIConfigPrefix = "ai_config_user_"

func getUserAIConfigKey(username string) []byte {
	return []byte(keyUserAIConfigPrefix + username)
}

// SaveUserAIConfig 保存指定用户的个性化 AI 配置
func (s *Store) SaveUserAIConfig(username string, cfg *model.AIConfig) error {
	if strings.TrimSpace(username) == "" {
		return errors.New("username cannot be empty")
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSettings)
		return b.Put(getUserAIConfigKey(username), data)
	})
}

// GetUserAIConfig 获取指定用户的个性化 AI 配置
func (s *Store) GetUserAIConfig(username string) (*model.AIConfig, error) {
	if strings.TrimSpace(username) == "" {
		return nil, errors.New("username cannot be empty")
	}
	var cfg *model.AIConfig
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSettings)
		data := b.Get(getUserAIConfigKey(username))
		if data == nil {
			return errors.New("user ai_config not found")
		}
		return json.Unmarshal(data, &cfg)
	})
	return cfg, err
}

// DeleteUserAIConfig 删除指定用户的个性化 AI 配置 (重置为继承系统默认)
func (s *Store) DeleteUserAIConfig(username string) error {
	if strings.TrimSpace(username) == "" {
		return errors.New("username cannot be empty")
	}
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSettings)
		return b.Delete(getUserAIConfigKey(username))
	})
}

// GetEffectiveAIConfig 获取指定用户的有效配置 (优先用户隔离配置，若未设置则自动回退至系统默认配置)
// 返回值: (生效配置, 是否为用户专属配置, 错误)
func (s *Store) GetEffectiveAIConfig(username string) (*model.AIConfig, bool, error) {
	if strings.TrimSpace(username) != "" {
		if userCfg, err := s.GetUserAIConfig(username); err == nil && userCfg != nil {
			if strings.TrimSpace(userCfg.BaseURL) == "" && len(userCfg.Models) > 0 {
				userCfg.SyncActiveFields()
			}
			if strings.TrimSpace(userCfg.BaseURL) != "" {
				return userCfg, true, nil
			}
		}
	}
	sysCfg, err := s.GetAIConfig()
	if sysCfg != nil && strings.TrimSpace(sysCfg.BaseURL) == "" && len(sysCfg.Models) > 0 {
		sysCfg.SyncActiveFields()
	}
	return sysCfg, false, err
}

// SaveAIGlossary 保存企业专有术语表
func (s *Store) SaveAIGlossary(terms []model.AIGlossaryTerm) error {
	data, err := json.Marshal(terms)
	if err != nil {
		return err
	}
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSettings)
		return b.Put(keyAIGlossary, data)
	})
}

// GetAIGlossary 读取企业专有术语表
func (s *Store) GetAIGlossary() ([]model.AIGlossaryTerm, error) {
	var terms []model.AIGlossaryTerm
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSettings)
		data := b.Get(keyAIGlossary)
		if data == nil {
			return nil
		}
		return json.Unmarshal(data, &terms)
	})
	if err == nil {
		for i := range terms {
			if strings.TrimSpace(terms[i].StorageType) == "" {
				terms[i].StorageType = "Generic"
			}
		}
	}
	return terms, err
}

// GetAIGlossaryByCategory 获取适用于特定组件分类的专有术语
func (s *Store) GetAIGlossaryByCategory(category string) ([]model.AIGlossaryTerm, error) {
	all, err := s.GetAIGlossary()
	if err != nil {
		return nil, err
	}
	var matched []model.AIGlossaryTerm
	for _, term := range all {
		if term.MatchesCategory(category) {
			matched = append(matched, term)
		}
	}
	return matched, nil
}

// ImportBatchAIGlossary 批量导入专有术语词典，支持基于 Term (不区分大小写) 的原子去重与更新
func (s *Store) ImportBatchAIGlossary(newTerms []model.AIGlossaryTerm) (added, updated, skipped int, err error) {
	if len(newTerms) == 0 {
		return 0, 0, 0, nil
	}

	err = s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSettings)
		var existingTerms []model.AIGlossaryTerm
		if data := b.Get(keyAIGlossary); data != nil {
			_ = json.Unmarshal(data, &existingTerms)
		}

		termIndex := make(map[string]int, len(existingTerms))
		for idx, t := range existingTerms {
			key := strings.ToUpper(strings.TrimSpace(t.Term))
			if key != "" {
				termIndex[key] = idx
			}
		}

		for _, nt := range newTerms {
			cleanTerm := strings.TrimSpace(nt.Term)
			if cleanTerm == "" {
				continue
			}
			termKey := strings.ToUpper(cleanTerm)

			cleanFullName := strings.TrimSpace(nt.FullName)
			cleanStorageType := strings.TrimSpace(nt.StorageType)
			if cleanStorageType == "" {
				cleanStorageType = "Generic"
			}
			cleanModule := strings.TrimSpace(nt.Module)
			cleanDef := strings.TrimSpace(nt.Definition)
			cleanImpact := strings.TrimSpace(nt.FailureImpact)

			// 清洗并去重 CommonPatterns
			var cleanPatterns []string
			patSet := make(map[string]bool)
			for _, p := range nt.CommonPatterns {
				cp := strings.TrimSpace(p)
				if cp != "" && !patSet[cp] {
					patSet[cp] = true
					cleanPatterns = append(cleanPatterns, cp)
				}
			}

			normTerm := model.AIGlossaryTerm{
				Term:           cleanTerm,
				FullName:       cleanFullName,
				StorageType:    cleanStorageType,
				Module:         cleanModule,
				Definition:     cleanDef,
				FailureImpact:  cleanImpact,
				CommonPatterns: cleanPatterns,
			}

			if existingIdx, found := termIndex[termKey]; found {
				old := existingTerms[existingIdx]
				oldStorageType := strings.TrimSpace(old.StorageType)
				if oldStorageType == "" {
					oldStorageType = "Generic"
				}

				// 检查所有字段是否完全相同
				patternsEqual := func(a, b []string) bool {
					if len(a) != len(b) {
						return false
					}
					m := make(map[string]bool, len(a))
					for _, v := range a {
						m[v] = true
					}
					for _, v := range b {
						if !m[v] {
							return false
						}
					}
					return true
				}

				if strings.TrimSpace(old.FullName) == cleanFullName &&
					oldStorageType == cleanStorageType &&
					strings.TrimSpace(old.Module) == cleanModule &&
					strings.TrimSpace(old.Definition) == cleanDef &&
					strings.TrimSpace(old.FailureImpact) == cleanImpact &&
					patternsEqual(old.CommonPatterns, cleanPatterns) {
					skipped++
					continue
				}

				// 字段有变更，覆盖更新
				existingTerms[existingIdx] = normTerm
				updated++
			} else {
				// 新术语追加
				existingTerms = append(existingTerms, normTerm)
				termIndex[termKey] = len(existingTerms) - 1
				added++
			}
		}

		data, err := json.Marshal(existingTerms)
		if err != nil {
			return err
		}
		return b.Put(keyAIGlossary, data)
	})

	return added, updated, skipped, err
}

// SaveAIWorkflows 保存业务流程定义
func (s *Store) SaveAIWorkflows(wfs []model.AIWorkflowDefinition) error {
	data, err := json.Marshal(wfs)
	if err != nil {
		return err
	}
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSettings)
		return b.Put(keyAIWorkflows, data)
	})
}

// GetAIWorkflows 读取业务流程定义
func (s *Store) GetAIWorkflows() ([]model.AIWorkflowDefinition, error) {
	var wfs []model.AIWorkflowDefinition
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSettings)
		data := b.Get(keyAIWorkflows)
		if data == nil {
			return nil
		}
		return json.Unmarshal(data, &wfs)
	})
	if err == nil {
		for i := range wfs {
			if strings.TrimSpace(wfs[i].StorageType) == "" {
				wfs[i].StorageType = "Generic"
			}
		}
	}
	return wfs, err
}

// GetAIWorkflowsByCategory 获取适用于特定组件分类的业务流程模板 (根据日志自动匹配的组件名称生效)
func (s *Store) GetAIWorkflowsByCategory(category string) ([]model.AIWorkflowDefinition, error) {
	all, err := s.GetAIWorkflows()
	if err != nil {
		return nil, err
	}
	var matched []model.AIWorkflowDefinition
	for _, wf := range all {
		if wf.MatchesCategory(category) {
			matched = append(matched, wf)
		}
	}
	return matched, nil
}

// SaveAINoiseRules 保存误报过滤规则
func (s *Store) SaveAINoiseRules(rules []model.AINoiseRule) error {
	data, err := json.Marshal(rules)
	if err != nil {
		return err
	}
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSettings)
		return b.Put(keyAINoiseRules, data)
	})
}

// GetAINoiseRules 读取误报过滤规则
func (s *Store) GetAINoiseRules() ([]model.AINoiseRule, error) {
	var rules []model.AINoiseRule
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSettings)
		data := b.Get(keyAINoiseRules)
		if data == nil {
			return nil
		}
		return json.Unmarshal(data, &rules)
	})
	return rules, err
}

// AddAINoiseRule 追加单条误报过滤规则
func (s *Store) AddAINoiseRule(rule model.AINoiseRule) error {
	return s.SaveSingleAINoiseRule(rule)
}

// SaveSingleAINoiseRule 保存或更新单条误报过滤规则（全字段支持）
func (s *Store) SaveSingleAINoiseRule(rule model.AINoiseRule) error {
	rules, err := s.GetAINoiseRules()
	if err != nil && !errors.Is(err, bolt.ErrBucketNotFound) {
		return err
	}
	now := time.Now()
	if rule.UpdatedAt.IsZero() {
		rule.UpdatedAt = now
	}
	if rule.CreatedAt.IsZero() {
		rule.CreatedAt = now
	}

	found := false
	for i, r := range rules {
		if (rule.ID != "" && r.ID == rule.ID) || (rule.ID == "" && r.Pattern == rule.Pattern && r.FilePathPattern == rule.FilePathPattern) {
			if rule.ID == "" {
				rule.ID = r.ID
			}
			rule.CreatedAt = r.CreatedAt
			rules[i] = rule
			found = true
			break
		}
	}
	if !found {
		if rule.ID == "" {
			rule.ID = fmt.Sprintf("noise_%d", time.Now().UnixNano())
		}
		rules = append(rules, rule)
	}
	return s.SaveAINoiseRules(rules)
}

// DeleteAINoiseRule 删除指定ID的误报过滤规则
func (s *Store) DeleteAINoiseRule(id string) error {
	rules, err := s.GetAINoiseRules()
	if err != nil && !errors.Is(err, bolt.ErrBucketNotFound) {
		return err
	}
	filtered := make([]model.AINoiseRule, 0, len(rules))
	for _, r := range rules {
		if r.ID != id {
			filtered = append(filtered, r)
		}
	}
	return s.SaveAINoiseRules(filtered)
}

// SetAllAINoiseRulesEnabled 批量设置全部（或指定ID）误报规则的启用/禁用状态
// 返回：(实际发生状态变更的规则数, 匹配规则总数, 错误)
func (s *Store) SetAllAINoiseRulesEnabled(enabled bool, ids ...string) (int, int, error) {
	rules, err := s.GetAINoiseRules()
	if err != nil && !errors.Is(err, bolt.ErrBucketNotFound) {
		return 0, 0, err
	}
	if len(rules) == 0 {
		return 0, 0, nil
	}

	idMap := make(map[string]bool, len(ids))
	for _, id := range ids {
		if trimmed := strings.TrimSpace(id); trimmed != "" {
			idMap[trimmed] = true
		}
	}
	filterByID := len(idMap) > 0

	now := time.Now()
	updatedCount := 0
	totalCount := 0

	for i := range rules {
		if filterByID && !idMap[rules[i].ID] {
			continue
		}
		totalCount++
		if rules[i].Enabled != enabled {
			rules[i].Enabled = enabled
			rules[i].UpdatedAt = now
			updatedCount++
		}
	}

	if updatedCount > 0 {
		if err := s.SaveAINoiseRules(rules); err != nil {
			return 0, totalCount, err
		}
	}

	return updatedCount, totalCount, nil
}

// ImportBatchAINoiseRules 批量导入误报过滤规则（返回：新增数, 更新数, 去重跳过数, 错误）
func (s *Store) ImportBatchAINoiseRules(newRules []model.AINoiseRule) (int, int, int, error) {
	rules, err := s.GetAINoiseRules()
	if err != nil && !errors.Is(err, bolt.ErrBucketNotFound) {
		return 0, 0, 0, err
	}

	// 建立 ID 索引与 (Pattern + "###" + FilePathPattern + "###" + StorageType) 索引
	idIndex := make(map[string]int)
	pfIndex := make(map[string]int)
	for i, r := range rules {
		if r.ID != "" {
			idIndex[r.ID] = i
		}
		pfKey := strings.TrimSpace(r.Pattern) + "###" + strings.TrimSpace(r.FilePathPattern) + "###" + strings.ToUpper(strings.TrimSpace(r.StorageType))
		pfIndex[pfKey] = i
	}

	now := time.Now()
	added := 0
	updated := 0
	skipped := 0

	for _, nr := range newRules {
		nr.Pattern = strings.TrimSpace(nr.Pattern)
		if nr.Pattern == "" {
			continue
		}
		if nr.MatchType == "" {
			nr.MatchType = "exact"
		}
		nr.StorageType = strings.ToUpper(strings.TrimSpace(nr.StorageType))
		if nr.StorageType == "" {
			nr.StorageType = "ALL"
		}
		nr.FilePathPattern = strings.TrimSpace(nr.FilePathPattern)
		nr.Reason = strings.TrimSpace(nr.Reason)
		nr.UpdatedAt = now

		// 判断是更新、新增还是完全相同去重跳过
		existingIdx := -1
		if nr.ID != "" {
			if idx, ok := idIndex[nr.ID]; ok {
				existingIdx = idx
			}
		}
		if existingIdx == -1 {
			pfKey := nr.Pattern + "###" + nr.FilePathPattern + "###" + nr.StorageType
			if idx, ok := pfIndex[pfKey]; ok {
				existingIdx = idx
			}
		}

		if existingIdx >= 0 {
			old := rules[existingIdx]
			// 检查是否完全一致 (去重跳过)
			if old.Pattern == nr.Pattern &&
				old.MatchType == nr.MatchType &&
				strings.TrimSpace(old.FilePathPattern) == nr.FilePathPattern &&
				strings.ToUpper(strings.TrimSpace(old.StorageType)) == nr.StorageType &&
				strings.TrimSpace(old.Reason) == nr.Reason &&
				old.Enabled == nr.Enabled {
				skipped++
				continue
			}

			// 存在差异则更新已有规则
			if nr.ID == "" {
				nr.ID = old.ID
			}
			nr.CreatedAt = old.CreatedAt
			rules[existingIdx] = nr
			updated++
		} else {
			// 新增规则
			if nr.ID == "" {
				nr.ID = fmt.Sprintf("noise_%d_%d", now.UnixNano(), added)
			}
			nr.CreatedAt = now
			rules = append(rules, nr)
			// 更新当前批次内的索引防止同批次内重复
			newIdx := len(rules) - 1
			idIndex[nr.ID] = newIdx
			pfKey := nr.Pattern + "###" + nr.FilePathPattern + "###" + nr.StorageType
			pfIndex[pfKey] = newIdx
			added++
		}
	}

	if err := s.SaveAINoiseRules(rules); err != nil {
		return 0, 0, 0, err
	}
	return added, updated, skipped, nil
}

// SaveAINoiseProposals 全量保存误报工单列表
func (s *Store) SaveAINoiseProposals(proposals []model.AINoiseProposal) error {
	data, err := json.Marshal(proposals)
	if err != nil {
		return err
	}
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSettings)
		return b.Put(keyAINoiseProposals, data)
	})
}

// GetAINoiseProposals 读取误报审核工单列表
func (s *Store) GetAINoiseProposals() ([]model.AINoiseProposal, error) {
	var proposals []model.AINoiseProposal
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSettings)
		data := b.Get(keyAINoiseProposals)
		if data == nil {
			return nil
		}
		return json.Unmarshal(data, &proposals)
	})
	return proposals, err
}

// SaveSingleAINoiseProposal 保存或更新单条误报工单
func (s *Store) SaveSingleAINoiseProposal(proposal model.AINoiseProposal) error {
	proposals, err := s.GetAINoiseProposals()
	if err != nil && !errors.Is(err, bolt.ErrBucketNotFound) {
		return err
	}
	now := time.Now()
	if proposal.CreatedAt.IsZero() {
		proposal.CreatedAt = now
	}
	proposal.UpdatedAt = now
	if proposal.Status == "" {
		proposal.Status = "pending"
	}

	found := false
	for i, p := range proposals {
		if proposal.ID != "" && p.ID == proposal.ID {
			proposal.CreatedAt = p.CreatedAt
			proposals[i] = proposal
			found = true
			break
		}
	}
	if !found {
		if proposal.ID == "" {
			proposal.ID = fmt.Sprintf("prop_%d", time.Now().UnixNano())
		}
		proposals = append([]model.AINoiseProposal{proposal}, proposals...)
	}
	return s.SaveAINoiseProposals(proposals)
}

// GetAINoiseProposal 获取指定 ID 的误报工单
func (s *Store) GetAINoiseProposal(id string) (*model.AINoiseProposal, error) {
	proposals, err := s.GetAINoiseProposals()
	if err != nil {
		return nil, err
	}
	for _, p := range proposals {
		if p.ID == id {
			return &p, nil
		}
	}
	return nil, fmt.Errorf("未找到 ID 为 %s 的误报工单", id)
}

// ReviewAINoiseProposal 审核误报提案并决定是否合流生效
func (s *Store) ReviewAINoiseProposal(id string, approve bool, reviewer string, comment string) (*model.AINoiseRule, error) {
	proposals, err := s.GetAINoiseProposals()
	if err != nil && !errors.Is(err, bolt.ErrBucketNotFound) {
		return nil, err
	}
	var targetProp *model.AINoiseProposal
	targetIdx := -1
	for i, p := range proposals {
		if p.ID == id {
			targetProp = &proposals[i]
			targetIdx = i
			break
		}
	}
	if targetProp == nil {
		return nil, fmt.Errorf("未找到 ID 为 %s 的审核工单", id)
	}

	now := time.Now()
	targetProp.ReviewedBy = reviewer
	targetProp.ReviewedAt = now
	targetProp.ReviewComment = comment
	targetProp.UpdatedAt = now

	var approvedRule *model.AINoiseRule
	if approve {
		targetProp.Status = "approved"
		rule := targetProp.Rule
		if rule.ID == "" {
			rule.ID = fmt.Sprintf("NOISE-CUSTOM-%d", now.UnixNano())
		}
		rule.Enabled = true
		rule.UpdatedAt = now
		if rule.CreatedAt.IsZero() {
			rule.CreatedAt = now
		}
		if rule.Reason == "" {
			rule.Reason = fmt.Sprintf("由工程师 %s 提交，经管理员 %s 审核通过生效", targetProp.SubmittedBy, reviewer)
		}
		if err := s.SaveSingleAINoiseRule(rule); err != nil {
			return nil, fmt.Errorf("规则合流入库失败: %w", err)
		}
		approvedRule = &rule
	} else {
		targetProp.Status = "rejected"
	}

	proposals[targetIdx] = *targetProp
	if err := s.SaveAINoiseProposals(proposals); err != nil {
		return nil, err
	}
	return approvedRule, nil
}

// DeleteAINoiseProposal 删除误报审核工单
func (s *Store) DeleteAINoiseProposal(id string) error {
	proposals, err := s.GetAINoiseProposals()
	if err != nil && !errors.Is(err, bolt.ErrBucketNotFound) {
		return err
	}
	filtered := make([]model.AINoiseProposal, 0, len(proposals))
	for _, p := range proposals {
		if p.ID != id {
			filtered = append(filtered, p)
		}
	}
	return s.SaveAINoiseProposals(filtered)
}

// ================= 单文件 AI 推演二级持久化缓存 =================

var (
	maxSingleFileAICacheRecordLimitBytes int64 = 64 * 1024 * 1024
	maxSingleFileAICacheTotalBytes       int64 = 64 * 1024 * 1024
)

// SetSingleFileAICacheLimitsForTest 供单元测试有界配置 L2 单条与总量字节上限，避免内存分配过大
func SetSingleFileAICacheLimitsForTest(singleLimit, totalLimit int64) func() {
	origSingle := maxSingleFileAICacheRecordLimitBytes
	origTotal := maxSingleFileAICacheTotalBytes
	maxSingleFileAICacheRecordLimitBytes = singleLimit
	maxSingleFileAICacheTotalBytes = totalLimit
	return func() {
		maxSingleFileAICacheRecordLimitBytes = origSingle
		maxSingleFileAICacheTotalBytes = origTotal
	}
}

// SaveSingleFileAICache 保存单文件 AI 推演结果至持久化缓存 (仅允许保存 completed 状态，且设置 TTL，不修改入参对象所有权)
func (s *Store) SaveSingleFileAICache(record *model.SingleFileAICachedRecord) error {
	if record == nil || strings.TrimSpace(record.CacheKey) == "" {
		return errors.New("cache record or cache key cannot be empty")
	}
	if record.Status != "" && record.Status != "completed" {
		return fmt.Errorf("cannot cache non-completed ai analysis result (status: %s)", record.Status)
	}

	// 浅拷贝避免对入参所有权产生副作用
	recCopy := *record
	recCopy.Status = "completed"
	if recCopy.ExpiresAt.IsZero() {
		recCopy.ExpiresAt = time.Now().Add(7 * 24 * time.Hour)
	}
	if recCopy.AnalyzedAt.IsZero() {
		recCopy.AnalyzedAt = time.Now()
	}

	// 先行序列化并在 1 步内稳定 ByteSize，确保持久化内容包含与底层存储字节严格一致的 ByteSize
	recCopy.ByteSize = 0
	preData, err := json.Marshal(&recCopy)
	if err != nil {
		return fmt.Errorf("marshal single file ai cache failed: %w", err)
	}
	recCopy.ByteSize = int64(len(preData))
	data, err := json.Marshal(&recCopy)
	if err != nil {
		return fmt.Errorf("marshal single file ai cache with size failed: %w", err)
	}
	if recCopy.ByteSize != int64(len(data)) {
		recCopy.ByteSize = int64(len(data))
		data, err = json.Marshal(&recCopy)
		if err != nil {
			return fmt.Errorf("marshal single file ai cache with stabilized size failed: %w", err)
		}
	}

	incomingSize := int64(len(data))
	// 关键防护: 单条记录超过持久化限额时直接报错拒绝，杜绝进入事务清空已有数据库
	if incomingSize > maxSingleFileAICacheRecordLimitBytes {
		return fmt.Errorf("single cache record size %d exceeds L2 limit %d", incomingSize, maxSingleFileAICacheRecordLimitBytes)
	}

	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSingleAICache)
		if b == nil {
			var bErr error
			b, bErr = tx.CreateBucketIfNotExists(bucketSingleAICache)
			if bErr != nil {
				return bErr
			}
		}

		// 检查总量与字节硬上限 (最多保留 500 个推理结果或 64MB)
		const maxL2Entries = 500

		type l2EntryInfo struct {
			key        []byte
			size       int64
			analyzedAt time.Time
		}

		var entries []l2EntryInfo
		var expiredKeys [][]byte
		now := time.Now()

		c := b.Cursor()
		for k, v := c.First(); k != nil; k, v = c.Next() {
			vSize := int64(len(v))
			var item model.SingleFileAICachedRecord
			t := time.Time{}
			if jErr := json.Unmarshal(v, &item); jErr == nil {
				if !item.ExpiresAt.IsZero() && now.After(item.ExpiresAt) {
					expiredKeys = append(expiredKeys, append([]byte(nil), k...))
				}
				if item.Status != "" && item.Status != "completed" {
					// 严禁 legacy 非 completed 记录留存
					expiredKeys = append(expiredKeys, append([]byte(nil), k...))
				}
				t = item.AnalyzedAt
			}
			entries = append(entries, l2EntryInfo{
				key:        append([]byte(nil), k...),
				size:       vSize,
				analyzedAt: t,
			})
		}

		// 1. 优先清理已过期与非法状态条目
		for _, k := range expiredKeys {
			_ = b.Delete(k)
		}

		// 2. 统计当前有效常驻条目 (排除已删除项以及当前即将被覆写的同 key 条目，防止覆写时误淘汰无关条目)
		var activeEntries []l2EntryInfo
		var totalBytes int64 = 0
		for _, e := range entries {
			if bytes.Equal(e.key, []byte(recCopy.CacheKey)) {
				continue
			}
			if b.Get(e.key) != nil {
				activeEntries = append(activeEntries, e)
				totalBytes += e.size
			}
		}
		count := len(activeEntries)

		// 按真实推演时间 AnalyzedAt 从最老到最新排序 (LRU/FIFO 真实时间戳淘汰)
		sort.Slice(activeEntries, func(i, j int) bool {
			return activeEntries[i].analyzedAt.Before(activeEntries[j].analyzedAt)
		})

		// 淘汰直到总条数与总字节满足上限容纳新条目
		for i := 0; i < len(activeEntries) && (count >= maxL2Entries || totalBytes+incomingSize > maxSingleFileAICacheTotalBytes); i++ {
			_ = b.Delete(activeEntries[i].key)
			count--
			totalBytes -= activeEntries[i].size
		}

		return b.Put([]byte(recCopy.CacheKey), data)
	})
}

// PruneExpiredSingleFileAICache 清理所有已超期且未被读取的持久化缓存行 (L2 GC)
func (s *Store) PruneExpiredSingleFileAICache() (int, error) {
	pruned := 0
	err := s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSingleAICache)
		if b == nil {
			return nil
		}
		now := time.Now()
		var expiredKeys [][]byte
		c := b.Cursor()
		for k, v := c.First(); k != nil; k, v = c.Next() {
			var item model.SingleFileAICachedRecord
			if err := json.Unmarshal(v, &item); err == nil {
				if !item.ExpiresAt.IsZero() && now.After(item.ExpiresAt) {
					expiredKeys = append(expiredKeys, append([]byte(nil), k...))
				}
			}
		}
		for _, k := range expiredKeys {
			if err := b.Delete(k); err == nil {
				pruned++
			}
		}
		return nil
	})
	return pruned, err
}

// GetSingleFileAICache 读取单文件 AI 推演的持久化缓存 (自动校验 TTL 过期并清理)
func (s *Store) GetSingleFileAICache(cacheKey string) (*model.SingleFileAICachedRecord, error) {
	if strings.TrimSpace(cacheKey) == "" {
		return nil, errors.New("cache key cannot be empty")
	}
	var record *model.SingleFileAICachedRecord
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSingleAICache)
		if b == nil {
			return errors.New("single_file_ai_cache bucket not found")
		}
		data := b.Get([]byte(cacheKey))
		if data == nil {
			return errors.New("cache not found")
		}
		return json.Unmarshal(data, &record)
	})
	if err != nil {
		return nil, err
	}
	if record != nil {
		if record.Status != "" && record.Status != "completed" {
			_ = s.DeleteSingleFileAICache(cacheKey)
			return nil, errors.New("cache status not completed")
		}
		if !record.ExpiresAt.IsZero() && time.Now().After(record.ExpiresAt) {
			_ = s.DeleteSingleFileAICache(cacheKey)
			return nil, errors.New("cache expired")
		}
	}
	return record, nil
}

// DeleteSingleFileAICache 删除指定的单文件 AI 推演持久化缓存
func (s *Store) DeleteSingleFileAICache(cacheKey string) error {
	if strings.TrimSpace(cacheKey) == "" {
		return errors.New("cache key cannot be empty")
	}
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSingleAICache)
		if b == nil {
			return nil
		}
		return b.Delete([]byte(cacheKey))
	})
}

// ClearSingleFileAICache 清理指定归档包下的所有单文件推演缓存 (若 archiveID 为空则清理全量)
func (s *Store) ClearSingleFileAICache(archiveID string) error {
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSingleAICache)
		if b == nil {
			return nil
		}
		c := b.Cursor()
		var keysToDelete [][]byte
		for k, v := c.First(); k != nil; k, v = c.Next() {
			var rec model.SingleFileAICachedRecord
			if err := json.Unmarshal(v, &rec); err == nil {
				if archiveID == "" || rec.ArchiveID == archiveID {
					keysToDelete = append(keysToDelete, append([]byte(nil), k...))
				}
			}
		}
		for _, k := range keysToDelete {
			if err := b.Delete(k); err != nil {
				return err
			}
		}
		return nil
	})
}

// ================= Copilot 排障会话持久化 (支持乐观锁与归档级/单文件级检索) =================

// SaveCopilotSession 持久化保存或更新 Copilot 会话 (支持乐观锁版本校验)
func (s *Store) SaveCopilotSession(sess *model.AICopilotSessionData) error {
	if sess == nil || strings.TrimSpace(sess.Key) == "" {
		return errors.New("copilot session key cannot be empty")
	}

	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketCopilotSessions)
		if b == nil {
			return errors.New("copilot_sessions bucket not found")
		}

		keyBytes := []byte(sess.Key)
		existingBytes := b.Get(keyBytes)
		if existingBytes != nil {
			var oldSess model.AICopilotSessionData
			if err := json.Unmarshal(existingBytes, &oldSess); err == nil {
				// 乐观锁检查：若传入版本非零且低于库中版本，则冲突保护
				if sess.Version > 0 && sess.Version < oldSess.Version {
					return fmt.Errorf("copilot session version conflict (current: %d, incoming: %d)", oldSess.Version, sess.Version)
				}
				if sess.CreatedAt.IsZero() {
					sess.CreatedAt = oldSess.CreatedAt
				}
			}
		}

		sess.Version++
		sess.UpdatedAt = time.Now()
		if sess.CreatedAt.IsZero() {
			sess.CreatedAt = sess.UpdatedAt
		}

		data, err := json.Marshal(sess)
		if err != nil {
			return err
		}

		return b.Put(keyBytes, data)
	})
}

// GetCopilotSession 读取指定 Key 的 Copilot 会话实体
func (s *Store) GetCopilotSession(key string) (*model.AICopilotSessionData, error) {
	if strings.TrimSpace(key) == "" {
		return nil, errors.New("copilot session key cannot be empty")
	}

	var sess *model.AICopilotSessionData
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketCopilotSessions)
		if b == nil {
			return errors.New("copilot_sessions bucket not found")
		}
		data := b.Get([]byte(key))
		if data == nil {
			return errors.New("copilot session not found")
		}
		return json.Unmarshal(data, &sess)
	})
	return sess, err
}

// DeleteCopilotSession 删除指定 Key 的 Copilot 会话实体
func (s *Store) DeleteCopilotSession(key string) error {
	if strings.TrimSpace(key) == "" {
		return errors.New("copilot session key cannot be empty")
	}

	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketCopilotSessions)
		if b == nil {
			return nil
		}
		return b.Delete([]byte(key))
	})
}

// ListCopilotSessionsByArchive 按归档包 ID 检索其名下的所有 Copilot 会话 (包括全量与单文件)
func (s *Store) ListCopilotSessionsByArchive(archiveID string) ([]*model.AICopilotSessionData, error) {
	var list []*model.AICopilotSessionData
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketCopilotSessions)
		if b == nil {
			return nil
		}
		c := b.Cursor()
		for k, v := c.First(); k != nil; k, v = c.Next() {
			var sess model.AICopilotSessionData
			if err := json.Unmarshal(v, &sess); err == nil {
				if archiveID == "" || sess.ArchiveID == archiveID {
					list = append(list, &sess)
				}
			}
		}
		return nil
	})
	return list, err
}
