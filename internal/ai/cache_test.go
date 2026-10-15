package ai

import (
	"os"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

func TestSingleFileAICache(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "ai_cache_test_*")
	if err != nil {
		t.Fatalf("创建临时目录失败: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("初始化 store 失败: %v", err)
	}
	defer st.Close()

	cm := NewSingleFileAICacheManager(st)

	archiveID := "arc-123"
	relPath := "ceph-osd.0.log"
	fileSize := int64(102400)
	modTimeNano := int64(1600000000)
	levels := []string{"WARN", "ERROR"}
	opts := model.SingleFileAIScanOptions{
		StartTime: "2026-09-28 10:00:00",
		EndTime:   "2026-09-28 10:30:00",
		TailLines: 50,
	}
	modelName := "deepseek-r1"

	key1 := GenerateCacheKey(archiveID, relPath, fileSize, modTimeNano, levels, opts, modelName)
	key2 := GenerateCacheKey(archiveID, relPath, fileSize, modTimeNano, levels, opts, modelName)
	if key1 != key2 {
		t.Fatalf("确定性缓存 Key 不一致: %s vs %s", key1, key2)
	}

	// 验证参数变动时 Key 改变
	opts2 := opts
	opts2.TailLines = 100
	key3 := GenerateCacheKey(archiveID, relPath, fileSize, modTimeNano, levels, opts2, modelName)
	if key1 == key3 {
		t.Fatalf("不同参数产生了相同的 CacheKey")
	}

	// 验证未命中
	_, ok := cm.Get(key1)
	if ok {
		t.Fatalf("空缓存应该未命中")
	}

	// 写入记录
	testRecord := &model.SingleFileAICachedRecord{
		CacheKey:     key1,
		ArchiveID:    archiveID,
		FilePath:     relPath,
		ModelName:    modelName,
		RuleVersion:  "v1-hash",
		AnalyzedAt:   time.Now(),
		FinalContent: "推演结论：磁盘 IO 错误",
		Stats: model.SingleFileAIScanStats{
			TotalLinesScanned: 500,
		},
	}
	if err := cm.Put(testRecord); err != nil {
		t.Fatalf("写入缓存失败: %v", err)
	}

	// 验证命中
	hitRecord, hit := cm.Get(key1)
	if !hit || hitRecord == nil {
		t.Fatalf("应该命中缓存")
	}
	if hitRecord.FinalContent != testRecord.FinalContent {
		t.Errorf("缓存内容不一致: %s", hitRecord.FinalContent)
	}

	// 测试清空内存 L1，由 L2 BoltDB 恢复
	cm.mu.Lock()
	cm.l1 = make(map[string]*l1CacheEntry)
	cm.mu.Unlock()

	hitRecord2, hit2 := cm.Get(key1)
	if !hit2 || hitRecord2 == nil {
		t.Fatalf("L1 清空后应由 L2 BoltDB 恢复并回填 L1")
	}

	// 验证按归档清理
	cm.ClearArchive(archiveID)
	_, hitAfterClear := cm.Get(key1)
	if hitAfterClear {
		t.Fatalf("归档清理后仍命中缓存")
	}
}

func TestCalculateRuleVersion(t *testing.T) {
	noise1 := []model.AINoiseRule{
		{ID: "n1", Pattern: "ping timeout", MatchType: "contains", Enabled: true},
	}
	fault1 := []*model.Rule{
		{ID: "r1", Pattern: "peer wal commit", Name: "WAL故障", Enabled: true},
	}

	v1 := CalculateRuleVersion(noise1, fault1)
	v2 := CalculateRuleVersion(noise1, fault1)
	if v1 != v2 {
		t.Fatalf("RuleVersion 计算不一致: %s vs %s", v1, v2)
	}

	// 改变规则后版本应不同
	noise2 := append(noise1, model.AINoiseRule{ID: "n2", Pattern: "benign log", Enabled: true})
	v3 := CalculateRuleVersion(noise2, fault1)
	if v1 == v3 {
		t.Fatalf("规则变更后 RuleVersion 未改变: %s", v1)
	}
}
