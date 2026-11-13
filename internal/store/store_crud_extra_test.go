package store

import (
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
)

func TestStore_ArchiveExtrasAndTagConflict(t *testing.T) {
	s, cleanup := setupTestStore(t)
	defer cleanup()

	// 1. CheckArchiveTagConflict with empty tags
	dup, matched, err := s.CheckArchiveTagConflict(nil, "")
	if err != nil || dup != "" || matched != nil {
		t.Errorf("expected no conflict on empty tags, got %v, %v, %v", dup, matched, err)
	}

	// 2. Save an archive with tags
	arc1 := &model.LogArchive{
		ID:       "arc_tag_1",
		Username: "user1",
		Filename: "archive1.tar.gz",
		Tags:     []string{"生产环境", "OSD故障"},
	}
	if err := s.SaveArchive(arc1); err != nil {
		t.Fatalf("failed to save arc1: %v", err)
	}

	// Conflict check on matching tag
	dupTag, matchedArc, err := s.CheckArchiveTagConflict([]string{"生产环境", "新标签"}, "")
	if err != nil || dupTag != "生产环境" || matchedArc == nil || matchedArc.ID != "arc_tag_1" {
		t.Errorf("expected conflict on 生产环境, got dupTag=%s, matched=%v, err=%v", dupTag, matchedArc, err)
	}

	// Conflict check excluding current archive
	dupTagEx, _, err := s.CheckArchiveTagConflict([]string{"生产环境"}, "arc_tag_1")
	if err != nil || dupTagEx != "" {
		t.Errorf("expected no conflict when excluding own archive ID, got %s", dupTagEx)
	}

	// 3. SetArchivePinned
	pinnedArc, err := s.SetArchivePinned("arc_tag_1", true)
	if err != nil || !pinnedArc.Pinned {
		t.Errorf("failed to pin archive: %v", err)
	}

	// SetArchivePinned non-existent
	_, err = s.SetArchivePinned("non_existent_arc", true)
	if err == nil {
		t.Error("expected error pinning non-existent archive")
	}

	// 4. ListArchives
	arc2 := &model.LogArchive{
		ID:       "arc_tag_2",
		Username: "user2",
		Filename: "archive2.tar.gz",
	}
	_ = s.SaveArchive(arc2)

	// Admin list (sees both)
	adminList, err := s.ListArchives("admin", true)
	if err != nil || len(adminList) < 2 {
		t.Errorf("admin should see all archives, got %d", len(adminList))
	}

	// User list (sees only own)
	user1List, err := s.ListArchives("user1", false)
	if err != nil || len(user1List) != 1 || user1List[0].ID != "arc_tag_1" {
		t.Errorf("user1 should only see arc_tag_1, got %d", len(user1List))
	}
}

func TestStore_ListArchivesSortedNewestFirst(t *testing.T) {
	s, cleanup := setupTestStore(t)
	defer cleanup()

	base := time.Date(2026, 11, 14, 1, 0, 0, 0, time.UTC)
	_ = s.SaveArchive(&model.LogArchive{ID: "arc_001_old", Username: "admin", Filename: "old.tar.gz", UploadTime: base})
	_ = s.SaveArchive(&model.LogArchive{ID: "arc_002_mid", Username: "admin", Filename: "mid.tar.gz", UploadTime: base.Add(10 * time.Minute)})
	_ = s.SaveArchive(&model.LogArchive{ID: "arc_003_new", Username: "admin", Filename: "new.tar.gz", UploadTime: base.Add(20 * time.Minute)})

	list, err := s.ListArchives("admin", true)
	if err != nil {
		t.Fatalf("ListArchives failed: %v", err)
	}
	if len(list) != 3 {
		t.Fatalf("expected 3 archives, got %d", len(list))
	}
	if list[0].ID != "arc_003_new" || list[1].ID != "arc_002_mid" || list[2].ID != "arc_001_old" {
		t.Fatalf("expected newest-first order [arc_003_new, arc_002_mid, arc_001_old], got [%s, %s, %s]", list[0].ID, list[1].ID, list[2].ID)
	}
}

func TestStore_ShareLinkCRUD(t *testing.T) {
	s, cleanup := setupTestStore(t)
	defer cleanup()

	share := &model.ShareLink{
		ID:        "sh_test_123",
		ArchiveID: "arc_1",
		CreatedBy: "admin",
		CreatedAt: time.Now(),
		ExpiresAt: time.Now().Add(1 * time.Hour),
	}

	// Save
	if err := s.SaveShareLink(share); err != nil {
		t.Fatalf("failed to save share link: %v", err)
	}

	// Get
	got, err := s.GetShareLink("sh_test_123")
	if err != nil || got.ID != "sh_test_123" {
		t.Fatalf("failed to get share link: %v", err)
	}

	// Expired share link
	expiredShare := &model.ShareLink{
		ID:        "sh_expired",
		ArchiveID: "arc_1",
		ExpiresAt: time.Now().Add(-1 * time.Hour),
	}
	_ = s.SaveShareLink(expiredShare)
	_, err = s.GetShareLink("sh_expired")
	if err == nil {
		t.Error("expected error for expired share link")
	}

	// Delete
	if err := s.DeleteShareLink("sh_test_123"); err != nil {
		t.Fatalf("failed to delete share link: %v", err)
	}
	_, err = s.GetShareLink("sh_test_123")
	if err == nil {
		t.Error("expected error getting deleted share link")
	}
}

func TestStore_RuleCRUD(t *testing.T) {
	s, cleanup := setupTestStore(t)
	defer cleanup()

	rule := &model.Rule{
		ID:          "rule_test_1",
		Name:        "Test Rule",
		Pattern:     "test_pattern",
		StorageType: "Generic",
		Severity:    "CRITICAL",
		Enabled:     true,
	}

	// Save
	if err := s.SaveRule(rule); err != nil {
		t.Fatalf("failed to save rule: %v", err)
	}

	// Get
	got, err := s.GetRule("rule_test_1")
	if err != nil || got.Name != "Test Rule" {
		t.Fatalf("failed to get rule: %v", err)
	}

	// List
	list, err := s.ListRules()
	if err != nil || len(list) == 0 {
		t.Fatalf("failed to list rules: %v", err)
	}

	// Delete
	if err := s.DeleteRule("rule_test_1"); err != nil {
		t.Fatalf("failed to delete rule: %v", err)
	}
	_, err = s.GetRule("rule_test_1")
	if err == nil {
		t.Error("expected error getting deleted rule")
	}
}

func TestStore_PreprocessRuleCRUD(t *testing.T) {
	s, cleanup := setupTestStore(t)
	defer cleanup()

	pRule := &model.PreprocessRule{
		ID:          "prep_test_1",
		Name:        "Mask IP",
		Type:        model.PreprocessTypeMask,
		Pattern:     `\d+\.\d+\.\d+\.\d+`,
		Replacement: "<IP>",
		Enabled:     true,
		Order:       1,
	}

	if err := s.SavePreprocessRule(pRule); err != nil {
		t.Fatalf("failed to save preprocess rule: %v", err)
	}

	got, err := s.GetPreprocessRule("prep_test_1")
	if err != nil || got.Replacement != "<IP>" {
		t.Fatalf("failed to get preprocess rule: %v", err)
	}

	if err := s.DeletePreprocessRule("prep_test_1"); err != nil {
		t.Fatalf("failed to delete preprocess rule: %v", err)
	}
	_, err = s.GetPreprocessRule("prep_test_1")
	if err == nil {
		t.Error("expected error getting deleted preprocess rule")
	}
}

func TestStore_ConfigDiffProfileCRUD(t *testing.T) {
	s, cleanup := setupTestStore(t)
	defer cleanup()

	prof := &model.ConfigDiffProfile{
		ID:          "prof_test_1",
		Name:        "Ceph Config Diff",
		Description: "Ceph config comparator",
		Enabled:     true,
	}

	if err := s.SaveConfigProfile(prof); err != nil {
		t.Fatalf("failed to save config profile: %v", err)
	}

	got, err := s.GetConfigProfile("prof_test_1")
	if err != nil || got.Name != "Ceph Config Diff" {
		t.Fatalf("failed to get config profile: %v", err)
	}

	list, err := s.ListConfigProfiles()
	if err != nil || len(list) == 0 {
		t.Fatalf("failed to list config profiles: %v", err)
	}

	if err := s.DeleteConfigProfile("prof_test_1"); err != nil {
		t.Fatalf("failed to delete config profile: %v", err)
	}
	_, err = s.GetConfigProfile("prof_test_1")
	if err == nil {
		t.Error("expected error getting deleted config profile")
	}
}

func TestStore_ChartScriptCRUD(t *testing.T) {
	s, cleanup := setupTestStore(t)
	defer cleanup()

	script := &model.ChartScriptRule{
		ID:          "chart_test_1",
		Name:        "iostat chart",
		FilePattern: "*iostat*.log",
		Interpreter: "/usr/bin/python3",
		Enabled:     true,
	}

	if err := s.SaveChartScript(script); err != nil {
		t.Fatalf("failed to save chart script: %v", err)
	}

	got, err := s.GetChartScript("chart_test_1")
	if err != nil || got.Name != "iostat chart" {
		t.Fatalf("failed to get chart script: %v", err)
	}

	if err := s.DeleteChartScript("chart_test_1"); err != nil {
		t.Fatalf("failed to delete chart script: %v", err)
	}
	_, err = s.GetChartScript("chart_test_1")
	if err == nil {
		t.Error("expected error getting deleted chart script")
	}
}

func TestStore_ChartScript_UpgradeProtectionAndUserLock(t *testing.T) {
	s, cleanup := setupTestStore(t)
	defer cleanup()

	// 1. 验证出厂默认规则已正确就绪
	pump, err := s.GetChartScript("chart_script_pump_default")
	if err != nil {
		t.Fatalf("出厂 PUMP 规则初始化失败: %v", err)
	}
	if !pump.IsBuiltin || pump.DefaultVersion != 2 {
		t.Fatalf("出厂 PUMP 规则元数据错误: IsBuiltin=%v, DefaultVersion=%d", pump.IsBuiltin, pump.DefaultVersion)
	}

	// 2. 模拟用户深度定制该规则 (调整正则、脚本内容、名称并添加 ClusterMappings 聚类分组)
	pump.Name = "定制版 PUMP 专用分析引擎"
	pump.FilePattern = `(?i).*custom_pump.*\.log.*$`
	pump.ScriptContent = `# 自定义用户提取逻辑`
	pump.ClusterMappings = []model.FileClusterMapping{
		{
			FilePattern: `(?i).*osd.*`,
			ServiceName: "Ceph OSD 守护进程",
			Clusters: []model.PointClusterGroup{
				{Name: "核心时延", Pattern: "^LAT_.*"},
			},
		},
	}
	pump.IsUserCustomized = true
	if err := s.SaveChartScript(pump); err != nil {
		t.Fatalf("保存用户定制规则失败: %v", err)
	}

	// 3. 模拟多次版本升级与重启 (反复调用 initDefaultChartScripts)
	for i := 0; i < 3; i++ {
		if err := s.initDefaultChartScripts(); err != nil {
			t.Fatalf("第 %d 次模拟系统升级启动失败: %v", i+1, err)
		}

		// 验证用户配置绝对未被覆盖 (防覆盖安全锁生效)
		current, err := s.GetChartScript("chart_script_pump_default")
		if err != nil {
			t.Fatalf("获取 PUMP 规则失败: %v", err)
		}
		if current.Name != "定制版 PUMP 专用分析引擎" {
			t.Fatalf("❌ 用户自定义规则名称被意外覆盖! 得到: %s", current.Name)
		}
		if current.FilePattern != `(?i).*custom_pump.*\.log.*$` {
			t.Fatalf("❌ 用户自定义文件匹配正则被意外覆盖! 得到: %s", current.FilePattern)
		}
		if current.ScriptContent != `# 自定义用户提取逻辑` {
			t.Fatalf("❌ 用户自定义脚本源码被意外覆盖! 得到: %s", current.ScriptContent)
		}
		if len(current.ClusterMappings) != 1 || current.ClusterMappings[0].ServiceName != "Ceph OSD 守护进程" {
			t.Fatalf("❌ 用户配置的 ClusterMappings 被意外重置/清空! 得到: %+v", current.ClusterMappings)
		}
		if !current.IsUserCustomized {
			t.Fatalf("❌ 用户定制标记 IsUserCustomized 异常丢失!")
		}
	}

	// 4. 验证纯净未修改规则在 DefaultVersion 递增时能够正常平滑升级
	iostat, err := s.GetChartScript("chart_script_iostat_default")
	if err != nil {
		t.Fatalf("获取 iostat 规则失败: %v", err)
	}
	// 人工模拟老版本 (DefaultVersion: 0)
	iostat.DefaultVersion = 0
	iostat.Name = "旧版 iostat 规则名"
	iostat.IsUserCustomized = false
	if err := s.SaveChartScript(iostat); err != nil {
		t.Fatalf("模拟保存老版本 iostat 失败: %v", err)
	}
	// 执行升级
	if err := s.initDefaultChartScripts(); err != nil {
		t.Fatalf("执行升级初始化失败: %v", err)
	}
	upgradedIostat, err := s.GetChartScript("chart_script_iostat_default")
	if err != nil {
		t.Fatalf("获取升级后 iostat 规则失败: %v", err)
	}
	if upgradedIostat.DefaultVersion != 1 || upgradedIostat.Name != "Linux iostat 全盘多维度性能时序分析 (Go 原生)" {
		t.Fatalf("纯净出厂规则平滑升级失败: version=%d, name=%s", upgradedIostat.DefaultVersion, upgradedIostat.Name)
	}

	// 5. 验证用户主动重置为官方出厂默认 (保留 ClusterMappings)
	restored, err := s.ResetChartScriptToDefault("chart_script_pump_default")
	if err != nil {
		t.Fatalf("重置为官方默认失败: %v", err)
	}
	if restored.Name != "PUMP 通用性能打点多维时序分析 (Go 原生)" {
		t.Fatalf("重置后名称未恢复官方默认: %s", restored.Name)
	}
	if restored.FilePattern != `(?i).*pump.*\.log.*$` {
		t.Fatalf("重置后正则未恢复官方默认: %s", restored.FilePattern)
	}
	if restored.IsUserCustomized {
		t.Fatalf("重置后 IsUserCustomized 应为 false!")
	}
	if len(restored.ClusterMappings) != 1 {
		t.Fatalf("重置后 ClusterMappings 应当保留，但被意外清空!")
	}
}

// TestPUMP_UpgradeCompatibilityAndZeroDataLoss 深度验证新增物理量纲配置在存量升级与重置过程中 100% 零数据丢失
func TestPUMP_UpgradeCompatibilityAndZeroDataLoss(t *testing.T) {
	s, cleanup := setupTestStore(t)
	defer cleanup()

	// 1. 模拟老版本环境：构造纯存量 JSON 数据（无任何新增物理正则字段）直接写入 BoltDB 底层
	legacyRuleJSON := []byte(`{
		"id": "chart_script_pump_default",
		"name": "老版本 PUMP 规则",
		"file_pattern": "(?i).*pump.*\\.log.*$",
		"interpreter": "native:pump",
		"is_builtin": true,
		"is_user_customized": true,
		"default_version": 2,
		"cluster_mappings": [
			{
				"file_pattern": "(?i).*osd.*",
				"service_name": "老版本已定义 OSD 服务",
				"exclude_point_pattern": "^(debug|tick).*",
				"clusters": [
					{"name": "存量核心时延", "pattern": "^LAT_.*", "description": "重要用户资产时延"}
				]
			}
		]
	}`)

	err := s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketChartScripts)
		return b.Put([]byte("chart_script_pump_default"), legacyRuleJSON)
	})
	if err != nil {
		t.Fatalf("写入模拟老版本数据失败: %v", err)
	}

	// 2. 模拟系统升级启动：调用 initDefaultChartScripts 执行平滑加载
	if err := s.initDefaultChartScripts(); err != nil {
		t.Fatalf("系统升级启动执行失败: %v", err)
	}

	// 3. 读取并严格断言存量数据完整性：
	loaded, err := s.GetChartScript("chart_script_pump_default")
	if err != nil {
		t.Fatalf("读取升级后的规则失败: %v", err)
	}
	if len(loaded.ClusterMappings) != 1 {
		t.Fatalf("❌ 存量服务映射丢失! 预期 1，实际: %d", len(loaded.ClusterMappings))
	}
	m := loaded.ClusterMappings[0]
	if m.ServiceName != "老版本已定义 OSD 服务" {
		t.Fatalf("❌ 存量服务名称被覆盖! 得到: %s", m.ServiceName)
	}
	if m.ExcludePointPattern != "^(debug|tick).*" {
		t.Fatalf("❌ 存量排除点位正则丢失! 得到: %s", m.ExcludePointPattern)
	}
	if len(m.Clusters) != 1 || m.Clusters[0].Name != "存量核心时延" || m.Clusters[0].Pattern != "^LAT_.*" {
		t.Fatalf("❌ 存量自定义分组丢失或损坏! 得到: %+v", m.Clusters)
	}
	// 验证新增字段安全平滑缺省为 "" (零预置、未配置原始模式)
	if m.LatencyPointPattern != "" || m.BandwidthPointPattern != "" || m.QPSPointPattern != "" {
		t.Fatalf("❌ 新字段未配置时应当缺省为空，但出现非空值: lat=%s, bw=%s, qps=%s",
			m.LatencyPointPattern, m.BandwidthPointPattern, m.QPSPointPattern)
	}

	// 4. 模拟用户为该存量服务配置新的物理量纲正则并保存
	m.LatencyPointPattern = "^.*lat$"
	m.BandwidthPointPattern = "^.*bytes$"
	m.QPSPointPattern = "^.*(req|msg)$"
	m.LatencyUnit = "ms"
	loaded.ClusterMappings[0] = m

	if err := s.SaveChartScript(loaded); err != nil {
		t.Fatalf("保存配置了物理正则的规则失败: %v", err)
	}

	// 再次重启升级多次，验证持久化稳固性
	for i := 0; i < 2; i++ {
		_ = s.initDefaultChartScripts()
		reloaded, err := s.GetChartScript("chart_script_pump_default")
		if err != nil {
			t.Fatalf("重启后获取失败: %v", err)
		}
		curM := reloaded.ClusterMappings[0]
		if curM.LatencyPointPattern != "^.*lat$" || curM.BandwidthPointPattern != "^.*bytes$" || curM.QPSPointPattern != "^.*(req|msg)$" {
			t.Fatalf("❌ 重启升级后用户配置的物理量纲正则异常丢失!")
		}
		if len(curM.Clusters) != 1 || curM.Clusters[0].Name != "存量核心时延" {
			t.Fatalf("❌ 重启升级后存量核心分组被损坏!")
		}
	}

	// 5. 模拟用户执行 ResetChartScriptToDefault 重置操作，验证所有用户配置（包括新量纲正则与旧分组）100% 保留
	restored, err := s.ResetChartScriptToDefault("chart_script_pump_default")
	if err != nil {
		t.Fatalf("重置失败: %v", err)
	}
	if len(restored.ClusterMappings) != 1 {
		t.Fatalf("❌ 重置后 ClusterMappings 被清空!")
	}
	restoredM := restored.ClusterMappings[0]
	if restoredM.ServiceName != "老版本已定义 OSD 服务" || len(restoredM.Clusters) != 1 {
		t.Fatalf("❌ 重置后存量分组信息丢失!")
	}
	if restoredM.LatencyPointPattern != "^.*lat$" || restoredM.BandwidthPointPattern != "^.*bytes$" {
		t.Fatalf("❌ 重置后新增的物理量纲正则丢失! 得到: lat=%s, bw=%s", restoredM.LatencyPointPattern, restoredM.BandwidthPointPattern)
	}
}

func TestStore_HAAndRetentionConfig(t *testing.T) {
	s, cleanup := setupTestStore(t)
	defer cleanup()

	// 1. HA Config
	haCfg := &config.HAConfig{
		HAMode:  "primary",
		PeerURL: "http://192.168.1.12:8080",
		VIP:     "192.168.1.200/24",
	}
	if err := s.SaveHAConfig(haCfg); err != nil {
		t.Fatalf("failed to save HA config: %v", err)
	}
	gotHA, err := s.GetHAConfig()
	if err != nil || gotHA.HAMode != "primary" || gotHA.VIP != "192.168.1.200/24" {
		t.Fatalf("failed to get HA config: %v, got: %+v", err, gotHA)
	}

	// 2. Retention Config
	retCfg := &model.RetentionConfig{
		RetentionDays:        90,
		HighWatermarkPercent: 80,
		AutoCleanEnabled:     true,
	}
	if err := s.SaveRetentionConfig(retCfg); err != nil {
		t.Fatalf("failed to save retention config: %v", err)
	}
	gotRet, err := s.GetRetentionConfig()
	if err != nil || gotRet.RetentionDays != 90 {
		t.Fatalf("failed to get retention config: %v, got: %+v", err, gotRet)
	}
}

func TestStore_AIGlossaryCRUD(t *testing.T) {
	s, cleanup := setupTestStore(t)
	defer cleanup()

	terms := []model.AIGlossaryTerm{
		{
			Term:        "OSD_DOWN",
			FullName:    "Ceph OSD 下线",
			StorageType: "Ceph",
			Definition:  "OSD 守护进程停止响应",
		},
		{
			Term:        "POD_EVICT",
			FullName:    "Kubernetes Pod 驱逐",
			StorageType: "Kubernetes",
			Definition:  "资源不足驱逐",
		},
	}

	if err := s.SaveAIGlossary(terms); err != nil {
		t.Fatalf("failed to save AI glossary: %v", err)
	}

	gotTerms, err := s.GetAIGlossary()
	if err != nil || len(gotTerms) != 2 {
		t.Fatalf("failed to get AI glossary: %v, got: %d", err, len(gotTerms))
	}

	// Filter by category
	cephTerms, err := s.GetAIGlossaryByCategory("Ceph")
	if err != nil || len(cephTerms) != 1 || cephTerms[0].Term != "OSD_DOWN" {
		t.Fatalf("failed to filter AI glossary by category: %v, got: %+v", err, cephTerms)
	}

	// Batch Import
	importTerms := []model.AIGlossaryTerm{
		{Term: "osd_down", FullName: "更新名称", StorageType: "Ceph"},           // should update
		{Term: "NN_FAILOVER", FullName: "NameNode 切换", StorageType: "HDFS"}, // should add
	}
	added, updated, _, err := s.ImportBatchAIGlossary(importTerms)
	if err != nil {
		t.Fatalf("failed to import glossary: %v", err)
	}
	if added != 1 || updated != 1 {
		t.Errorf("expected added=1, updated=1, got added=%d, updated=%d", added, updated)
	}
}

func TestStore_AINoiseRuleCRUD(t *testing.T) {
	s, cleanup := setupTestStore(t)
	defer cleanup()

	rule := model.AINoiseRule{
		ID:          "noise_test_1",
		Pattern:     "benign error ignored",
		MatchType:   "exact",
		StorageType: "Generic",
		Reason:      "已知良性告警",
		Enabled:     true,
	}

	if err := s.AddAINoiseRule(rule); err != nil {
		t.Fatalf("failed to add noise rule: %v", err)
	}

	// Batch import
	newRules := []model.AINoiseRule{
		{Pattern: "new pattern", MatchType: "exact", StorageType: "Ceph", Reason: "测试"},
	}
	added, _, _, err := s.ImportBatchAINoiseRules(newRules)
	if err != nil || added != 1 {
		t.Fatalf("failed to batch import noise rules: %v, added: %d", err, added)
	}

	// Delete
	if err := s.DeleteAINoiseRule("noise_test_1"); err != nil {
		t.Fatalf("failed to delete noise rule: %v", err)
	}
}

func TestStore_SetAllAINoiseRulesEnabled(t *testing.T) {
	s, cleanup := setupTestStore(t)
	defer cleanup()

	// 1. 测试空规则列表
	updated, total, err := s.SetAllAINoiseRulesEnabled(true)
	if err != nil || updated != 0 || total != 0 {
		t.Fatalf("空规则库调用 SetAllAINoiseRulesEnabled 失败: updated=%d, total=%d, err=%v", updated, total, err)
	}

	// 2. 初始化 3 条规则 (2 条启用，1 条禁用)
	rules := []model.AINoiseRule{
		{ID: "nr_1", Pattern: "pat 1", MatchType: "exact", StorageType: "Ceph", Reason: "r1", Enabled: true},
		{ID: "nr_2", Pattern: "pat 2", MatchType: "exact", StorageType: "Ceph", Reason: "r2", Enabled: false},
		{ID: "nr_3", Pattern: "pat 3", MatchType: "exact", StorageType: "HDFS", Reason: "r3", Enabled: true},
	}
	if err := s.SaveAINoiseRules(rules); err != nil {
		t.Fatalf("保存初始规则失败: %v", err)
	}

	// 3. 一键禁用所有规则
	updated, total, err = s.SetAllAINoiseRulesEnabled(false)
	if err != nil {
		t.Fatalf("一键禁用失败: %v", err)
	}
	if total != 3 || updated != 2 {
		t.Errorf("期望 total=3, updated=2 (仅 2 条需要从 true 改为 false)，实际: total=%d, updated=%d", total, updated)
	}
	currentRules, _ := s.GetAINoiseRules()
	for _, r := range currentRules {
		if r.Enabled {
			t.Errorf("规则 %s 应当为禁用状态", r.ID)
		}
	}

	// 4. 幂等性测试：再次禁用，更新数应为 0
	updated, total, err = s.SetAllAINoiseRulesEnabled(false)
	if err != nil {
		t.Fatalf("幂等禁用失败: %v", err)
	}
	if total != 3 || updated != 0 {
		t.Errorf("再次禁用期望 updated=0，实际: %d", updated)
	}

	// 5. 指定单个 ID 启用
	updated, total, err = s.SetAllAINoiseRulesEnabled(true, "nr_2")
	if err != nil {
		t.Fatalf("指定ID启用失败: %v", err)
	}
	if total != 1 || updated != 1 {
		t.Errorf("局部启用期望 total=1, updated=1, 实际: total=%d, updated=%d", total, updated)
	}
	currentRules, _ = s.GetAINoiseRules()
	for _, r := range currentRules {
		if r.ID == "nr_2" && !r.Enabled {
			t.Errorf("nr_2 应当已被启用")
		}
		if r.ID != "nr_2" && r.Enabled {
			t.Errorf("%s 应当仍然处于禁用状态", r.ID)
		}
	}

	// 6. 一键启用所有规则
	updated, total, err = s.SetAllAINoiseRulesEnabled(true)
	if err != nil {
		t.Fatalf("一键启用失败: %v", err)
	}
	if total != 3 || updated != 2 { // nr_1, nr_3 需要更新
		t.Errorf("一键启用期望 total=3, updated=2, 实际: total=%d, updated=%d", total, updated)
	}
	currentRules, _ = s.GetAINoiseRules()
	for _, r := range currentRules {
		if !r.Enabled {
			t.Errorf("规则 %s 应当为启用状态", r.ID)
		}
	}
}

func TestStore_CategoryCRUD(t *testing.T) {
	s, cleanup := setupTestStore(t)
	defer cleanup()

	// 1. List initial categories (Generic must exist)
	cats, err := s.ListCategories()
	if err != nil || len(cats) == 0 {
		t.Fatalf("failed to list categories: %v", err)
	}

	// 2. GetCategoryByName for Generic
	genericCat, err := s.GetCategoryByName("Generic")
	if err != nil || genericCat == nil {
		t.Fatalf("failed to get Generic category: %v", err)
	}

	// Generic cannot be deleted
	if err := s.DeleteCategory(genericCat.ID); err == nil {
		t.Error("deleting Generic category should fail")
	}

	// 3. Add custom category
	customCat := &model.ComponentCategory{
		ID:            "cat_custom_app",
		Name:          "CustomApp",
		DetectPattern: "*custom*",
		IsBuiltin:     false,
	}
	if err := s.SaveCategory(customCat); err != nil {
		t.Fatalf("failed to save category: %v", err)
	}

	foundCustom, err := s.GetCategoryByName("customapp")
	if err != nil || foundCustom.ID != "cat_custom_app" {
		t.Fatalf("failed to get custom category by name: %v", err)
	}

	// Delete custom category
	if err := s.DeleteCategory("cat_custom_app"); err != nil {
		t.Fatalf("failed to delete custom category: %v", err)
	}
}
