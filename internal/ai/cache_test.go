package ai

import (
	"fmt"
	"os"
	"strings"
	"sync"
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

// TestSingleFileAICache_BoundsOversizeOverwriteExpiryConcurrent 测试超大条目准入拦截、Overwrite 准确扣减、Hydration 过期继承与高并发读写
func TestSingleFileAICache_BoundsOversizeOverwriteExpiryConcurrent(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "ai_bounds_test_*")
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

	// 1. 测试空缓存下超大条目直接拒绝准入 L1
	cm.maxBytes = 300 // 设置很小的 L1 字节上限
	oversizedRec := &model.SingleFileAICachedRecord{
		CacheKey:     "oversized_key",
		Status:       "completed",
		FinalContent: "this is a very long response text that exceeds 300 bytes limit after json marshaling ... " + strings.Repeat("A", 400),
	}
	if err := cm.Put(oversizedRec); err != nil {
		t.Fatalf("Put oversized to L2 should succeed if under 64MB: %v", err)
	}
	cm.mu.RLock()
	if _, inL1 := cm.l1["oversized_key"]; inL1 {
		cm.mu.RUnlock()
		t.Errorf("oversized record must be rejected from L1 even when L1 is empty")
	} else {
		cm.mu.RUnlock()
	}

	// 2. 测试 Overwrite 覆写时的字节容量准确扣减
	cm.maxBytes = 4096
	recA1 := &model.SingleFileAICachedRecord{
		CacheKey:     "key_a",
		Status:       "completed",
		FinalContent: "short content A1",
	}
	_ = cm.Put(recA1)
	cm.mu.RLock()
	bytesA1 := cm.currentBytes
	cm.mu.RUnlock()

	recA2 := &model.SingleFileAICachedRecord{
		CacheKey:     "key_a",
		Status:       "completed",
		FinalContent: "much longer content for A2 that should replace A1 in L1 byte accounting",
	}
	_ = cm.Put(recA2)
	cm.mu.RLock()
	bytesA2 := cm.currentBytes
	var exactSum int64
	for _, v := range cm.l1 {
		exactSum += v.byteSize
	}
	cm.mu.RUnlock()

	if bytesA2 <= bytesA1 {
		t.Errorf("expected currentBytes to increase after overwriting with larger entry: %d vs %d", bytesA2, bytesA1)
	}
	// 验证未发生双重累加，且 currentBytes 严格等于所有驻留条目字节求和
	if bytesA2 != exactSum {
		t.Errorf("currentBytes does not match exact resident sum on overwrite: %d vs %d", bytesA2, exactSum)
	}

	// 3. 测试 Hydration 时继承持久化过期时间 (Hydration Expiry)
	shortExpiry := time.Now().Add(100 * time.Millisecond)
	expiringRec := &model.SingleFileAICachedRecord{
		CacheKey:     "expiring_key",
		Status:       "completed",
		ExpiresAt:    shortExpiry,
		FinalContent: "will expire soon",
	}
	_ = cm.Put(expiringRec)

	// 清空 L1，强制从 L2 回填
	cm.mu.Lock()
	delete(cm.l1, "expiring_key")
	cm.mu.Unlock()

	hitBeforeExp, ok := cm.Get("expiring_key")
	if !ok || hitBeforeExp == nil {
		t.Fatalf("expected hit before expiry")
	}

	// 检查回填到 L1 的条目的 expiresAt 是否继承了 shortExpiry
	cm.mu.RLock()
	entry, inL1 := cm.l1["expiring_key"]
	cm.mu.RUnlock()
	if !inL1 || entry.expiresAt.After(shortExpiry.Add(10*time.Millisecond)) {
		t.Errorf("L1 fill did not enforce original persisted expiry: got %v, expected <= %v", entry.expiresAt, shortExpiry)
	}

	// 等待过期后再次 Get，应当判定过期未命中并清理
	time.Sleep(120 * time.Millisecond)
	_, hitAfterExp := cm.Get("expiring_key")
	if hitAfterExp {
		t.Errorf("expected cache miss after expiry")
	}

	// 4. 测试扫描制品 Scan Artifact 内存容量限制与淘汰
	cm.maxScanBytes = 800
	cm.maxItems = 10
	art1 := &SingleFileScanArtifact{
		ScanKey:  "scan_1",
		Events:   []SingleFileEvent{{LineNumber: 1, Content: "event 1"}},
		FilePath: "file1.log",
	}
	art2 := &SingleFileScanArtifact{
		ScanKey:  "scan_2",
		Events:   []SingleFileEvent{{LineNumber: 2, Content: "event 2"}},
		FilePath: "file2.log",
	}
	cm.PutScanArtifact(art1)
	cm.PutScanArtifact(art2)

	// 写入超大 Scan 制品，验证拒收
	artOversized := &SingleFileScanArtifact{
		ScanKey:  "scan_oversized",
		Events:   make([]SingleFileEvent, 50),
		FilePath: strings.Repeat("oversized_path/", 30),
	}
	cm.PutScanArtifact(artOversized)
	if _, hit := cm.GetScanArtifact("scan_oversized"); hit {
		t.Errorf("oversized scan artifact should be rejected")
	}

	// 5. 高并发并发读写与共享对象防数据竞争 (-race 验证)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			k := fmt.Sprintf("concurrent_key_%d", id%3)
			rec := &model.SingleFileAICachedRecord{
				CacheKey:     k,
				Status:       "completed",
				FinalContent: fmt.Sprintf("concurrent content from worker %d", id),
				Events:       []SingleFileEvent{{LineNumber: int64(id), Content: "err"}},
			}
			_ = cm.Put(rec)
			got, hit := cm.Get(k)
			if hit && got != nil {
				// 修改从缓存读取的对象，验证 clone 防御生效，不引发 data race
				got.FinalContent = "mutated locally"
				if len(got.Events) > 0 {
					got.Events[0].LineNumber = 999
				}
			}

			sKey := fmt.Sprintf("scan_conc_%d", id%2)
			art := &SingleFileScanArtifact{
				ScanKey:  sKey,
				FilePath: "test.log",
				Events:   []SingleFileEvent{{LineNumber: int64(id)}},
			}
			cm.PutScanArtifact(art)
			sGot, sHit := cm.GetScanArtifact(sKey)
			if sHit && sGot != nil {
				sGot.FilePath = "mutated.log"
			}
		}(i)
	}
	wg.Wait()
}

// TestSingleFileAICache_ExactByteAccountingAndEviction 验证 maxItems=1、过期同 key 覆写、字节压力淘汰时的精确求和与深拷贝完整性
func TestSingleFileAICache_ExactByteAccountingAndEviction(t *testing.T) {
	cm := NewSingleFileAICacheManager(nil)

	// 1. 验证 maxItems = 1 场景下覆写同 key
	cm.maxItems = 1
	cm.maxBytes = 100000

	rec1 := &model.SingleFileAICachedRecord{
		CacheKey:     "item_key_1",
		Status:       "completed",
		FinalContent: "first version content",
	}
	if err := cm.Put(rec1); err != nil {
		t.Fatalf("Put rec1 failed: %v", err)
	}

	cm.mu.RLock()
	if len(cm.l1) != 1 {
		t.Errorf("expected 1 item in l1, got %d", len(cm.l1))
	}
	expectedSum1 := cm.l1["item_key_1"].byteSize
	if cm.currentBytes != expectedSum1 {
		t.Errorf("expected currentBytes == %d, got %d", expectedSum1, cm.currentBytes)
	}
	cm.mu.RUnlock()

	// 覆写相同 key，验证 len(l1) 依然为 1，且 currentBytes 严格等于新条目的大小
	rec2 := &model.SingleFileAICachedRecord{
		CacheKey:     "item_key_1",
		Status:       "completed",
		FinalContent: "second version with much longer text to change size",
	}
	if err := cm.Put(rec2); err != nil {
		t.Fatalf("Put rec2 failed: %v", err)
	}

	cm.mu.RLock()
	if len(cm.l1) != 1 {
		t.Errorf("expected 1 item after same-key overwrite, got %d", len(cm.l1))
	}
	expectedSum2 := cm.l1["item_key_1"].byteSize
	if cm.currentBytes != expectedSum2 {
		t.Errorf("expected currentBytes == %d, got %d", expectedSum2, cm.currentBytes)
	}
	cm.mu.RUnlock()

	// 写入不同 key，原 key 应被淘汰，新 key 驻留
	rec3 := &model.SingleFileAICachedRecord{
		CacheKey:     "item_key_2",
		Status:       "completed",
		FinalContent: "third item with distinct key",
	}
	if err := cm.Put(rec3); err != nil {
		t.Fatalf("Put rec3 failed: %v", err)
	}
	cm.mu.RLock()
	if len(cm.l1) != 1 {
		t.Errorf("expected 1 item after new key, got %d", len(cm.l1))
	}
	if _, ok := cm.l1["item_key_1"]; ok {
		t.Errorf("old key item_key_1 should be evicted when maxItems=1")
	}
	expectedSum3 := cm.l1["item_key_2"].byteSize
	if cm.currentBytes != expectedSum3 {
		t.Errorf("expected currentBytes == %d, got %d", expectedSum3, cm.currentBytes)
	}
	cm.mu.RUnlock()

	// 2. 验证过期相同 key 覆写
	cm.maxItems = 10
	expiredRec := &model.SingleFileAICachedRecord{
		CacheKey:     "expire_key",
		Status:       "completed",
		ExpiresAt:    time.Now().Add(-10 * time.Minute), // 已过期
		FinalContent: "expired content",
	}
	if err := cm.Put(expiredRec); err != nil {
		t.Fatalf("Put expiredRec failed: %v", err)
	}
	freshRec := &model.SingleFileAICachedRecord{
		CacheKey:     "expire_key",
		Status:       "completed",
		ExpiresAt:    time.Now().Add(10 * time.Minute),
		FinalContent: "fresh content replacing expired",
	}
	if err := cm.Put(freshRec); err != nil {
		t.Fatalf("Put freshRec failed: %v", err)
	}
	cm.mu.RLock()
	var residentSum int64
	for _, v := range cm.l1 {
		residentSum += v.byteSize
	}
	if cm.currentBytes != residentSum {
		t.Errorf("currentBytes (%d) does not match sum of resident entries (%d)", cm.currentBytes, residentSum)
	}
	cm.mu.RUnlock()

	// 3. 验证内存字节压力淘汰下的准确求和与容量上限保护
	cm.maxBytes = 800
	for i := 0; i < 10; i++ {
		r := &model.SingleFileAICachedRecord{
			CacheKey:     fmt.Sprintf("pressure_key_%d", i),
			Status:       "completed",
			FinalContent: fmt.Sprintf("content for pressure item %d with padding text", i),
		}
		_ = cm.Put(r)
		cm.mu.RLock()
		var sum int64
		for _, v := range cm.l1 {
			sum += v.byteSize
		}
		if cm.currentBytes != sum {
			t.Errorf("step %d: currentBytes (%d) != sum (%d)", i, cm.currentBytes, sum)
		}
		if cm.currentBytes > cm.maxBytes && len(cm.l1) > 1 {
			t.Errorf("step %d: currentBytes (%d) exceeded maxBytes (%d)", i, cm.currentBytes, cm.maxBytes)
		}
		cm.mu.RUnlock()
	}

	// 4. 验证 PutScanArtifact 绝不修改 caller's artifact.ByteSize 原值
	callerArt := &SingleFileScanArtifact{
		ScanKey:  "caller_scan_key",
		FilePath: "test.log",
		ByteSize: 0, // 原值必须保留为 0
		Stats: model.SingleFileAIScanStats{
			CoverageWarnings: []string{"warn1"},
			SaliencyInfoEvents: []model.PreIncidentSaliencyEvent{
				{EvidenceID: "ev1", Content: "info 1"},
			},
		},
		Events: []SingleFileEvent{
			{EvidenceID: "ev_main", Content: "main err"},
		},
	}
	cm.maxScanBytes = 50000
	cm.PutScanArtifact(callerArt)
	if callerArt.ByteSize != 0 {
		t.Errorf("caller's artifact.ByteSize was mutated from 0 to %d", callerArt.ByteSize)
	}

	// 验证深拷贝完整性：修改调用端切片，不影响已缓存制品
	callerArt.Stats.CoverageWarnings[0] = "mutated_warning"
	callerArt.Stats.SaliencyInfoEvents[0].Content = "mutated_content"
	callerArt.Events[0].Content = "mutated_main"

	gotArt, ok := cm.GetScanArtifact("caller_scan_key")
	if !ok || gotArt == nil {
		t.Fatalf("expected to get cached scan artifact")
	}
	if gotArt.Stats.CoverageWarnings[0] != "warn1" {
		t.Errorf("Stats.CoverageWarnings was mutated through shallow copy")
	}
	if gotArt.Stats.SaliencyInfoEvents[0].Content != "info 1" {
		t.Errorf("Stats.SaliencyInfoEvents was mutated through shallow copy")
	}
	if gotArt.Events[0].Content != "main err" {
		t.Errorf("Events was mutated through shallow copy")
	}

	// 5. 验证 SingleFileAICachedRecord 深拷贝完整性
	cm.maxBytes = 50000
	callerRec := &model.SingleFileAICachedRecord{
		CacheKey:         "deep_rec_key",
		Status:           "completed",
		CoverageWarnings: []string{"top_warn"},
		Stats: model.SingleFileAIScanStats{
			CoverageWarnings: []string{"stats_warn"},
			SaliencyInfoEvents: []model.PreIncidentSaliencyEvent{
				{EvidenceID: "ev_saliency"},
			},
		},
		AIAnalysis: &model.AIAnalysisResult{
			PropagationChain: []string{"step1", "step2"},
			SuggestedActions: []model.SuggestedAction{
				{Title: "action1"},
			},
		},
	}
	if err := cm.Put(callerRec); err != nil {
		t.Fatalf("Put callerRec failed: %v", err)
	}
	callerRec.CoverageWarnings[0] = "mutated_top_warn"
	callerRec.Stats.CoverageWarnings[0] = "mutated_stats_warn"
	callerRec.AIAnalysis.PropagationChain[0] = "mutated_step"
	callerRec.AIAnalysis.SuggestedActions[0].Title = "mutated_title"

	gotRec, ok := cm.Get("deep_rec_key")
	if !ok || gotRec == nil {
		t.Fatalf("expected to get deep_rec_key")
	}
	if gotRec.CoverageWarnings[0] != "top_warn" {
		t.Errorf("CoverageWarnings was mutated through shallow copy")
	}
	if gotRec.Stats.CoverageWarnings[0] != "stats_warn" {
		t.Errorf("Stats.CoverageWarnings was mutated through shallow copy")
	}
	if gotRec.AIAnalysis.PropagationChain[0] != "step1" {
		t.Errorf("AIAnalysis.PropagationChain was mutated through shallow copy")
	}
	if gotRec.AIAnalysis.SuggestedActions[0].Title != "action1" {
		t.Errorf("AIAnalysis.SuggestedActions was mutated through shallow copy")
	}
}
