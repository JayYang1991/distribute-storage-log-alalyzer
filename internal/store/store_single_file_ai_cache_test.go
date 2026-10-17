package store

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	bolt "go.etcd.io/bbolt"
)

func TestStore_SingleFileAICache_LifecycleAndGC(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "store_ai_cache_test_*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	st, err := NewStore(cfg)
	if err != nil {
		t.Fatalf("failed to init store: %v", err)
	}
	defer st.Close()

	// 1. 验证拒绝缓存 non-completed 状态
	partialRec := &model.SingleFileAICachedRecord{
		CacheKey: "key_partial",
		Status:   "partial",
	}
	if err := st.SaveSingleFileAICache(partialRec); err == nil {
		t.Errorf("expected error when saving partial record to L2")
	}

	// 2. 验证 Save 不修改入参对象所有权，且准确估算 ByteSize
	inputRec := &model.SingleFileAICachedRecord{
		CacheKey:     "key_completed_1",
		ArchiveID:    "arc_1",
		FilePath:     "osd.0.log",
		Status:       "completed",
		FinalContent: "RCA analysis completed successfully",
		Stats: model.SingleFileAIScanStats{
			TotalLinesScanned: 100,
			TotalClusters:     2,
		},
		AIAnalysis: &model.AIAnalysisResult{
			RootCause: "disk failure",
		},
	}
	origByteSize := inputRec.ByteSize

	if err := st.SaveSingleFileAICache(inputRec); err != nil {
		t.Fatalf("failed to save completed record: %v", err)
	}

	// 验证入参对象的 ByteSize 未被原地修改 (所有权保持)
	if inputRec.ByteSize != origByteSize {
		t.Errorf("caller's record was mutated: ByteSize changed from %d to %d", origByteSize, inputRec.ByteSize)
	}

	// 3. 验证读取并正确反序列化 AIAnalysis 与元数据
	got, err := st.GetSingleFileAICache("key_completed_1")
	if err != nil || got == nil {
		t.Fatalf("failed to get saved record: %v", err)
	}
	if got.ByteSize <= 0 {
		t.Errorf("expected persisted record to have ByteSize > 0, got %d", got.ByteSize)
	}
	if got.AIAnalysis == nil || got.AIAnalysis.RootCause != "disk failure" {
		t.Errorf("expected AIAnalysis restored with root cause 'disk failure', got: %+v", got.AIAnalysis)
	}

	// 4. 验证 L2 GC 清理已过期且未被读取的行 (PruneExpiredSingleFileAICache)
	expiredRec := &model.SingleFileAICachedRecord{
		CacheKey:     "key_expired_unread",
		ArchiveID:    "arc_1",
		Status:       "completed",
		ExpiresAt:    time.Now().Add(-1 * time.Hour), // 已经超期 1 小时
		FinalContent: "stale data",
	}
	if err := st.SaveSingleFileAICache(expiredRec); err != nil {
		t.Fatalf("failed to save expired record: %v", err)
	}

	pruned, pErr := st.PruneExpiredSingleFileAICache()
	if pErr != nil {
		t.Fatalf("PruneExpiredSingleFileAICache failed: %v", pErr)
	}
	if pruned != 1 {
		t.Errorf("expected 1 record pruned, got %d", pruned)
	}

	// 再次 Get 已被清理的过期记录，应返回 cache not found
	if _, err := st.GetSingleFileAICache("key_expired_unread"); err == nil {
		t.Errorf("expected error for pruned record")
	}

	// 验证未过期的记录依然安全存在
	if _, err := st.GetSingleFileAICache("key_completed_1"); err != nil {
		t.Errorf("valid record should remain intact after pruning: %v", err)
	}

	// 5. 验证按归档清理 ClearSingleFileAICache
	if err := st.ClearSingleFileAICache("arc_1"); err != nil {
		t.Fatalf("failed to clear archive cache: %v", err)
	}
	if _, err := st.GetSingleFileAICache("key_completed_1"); err == nil {
		t.Errorf("expected record cleared after ClearSingleFileAICache")
	}
}

func TestStore_SingleFileAICache_L2CapacityEviction(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "store_ai_cap_test_*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	st, err := NewStore(cfg)
	if err != nil {
		t.Fatalf("failed to init store: %v", err)
	}
	defer st.Close()

	// 连续写入 510 条记录，验证最多保留 500 条且最老的记录被 FIFO 淘汰
	for i := 0; i < 510; i++ {
		rec := &model.SingleFileAICachedRecord{
			CacheKey:     fmt.Sprintf("key_%04d", i),
			ArchiveID:    "arc_cap",
			Status:       "completed",
			FinalContent: fmt.Sprintf("content_%d", i),
		}
		if err := st.SaveSingleFileAICache(rec); err != nil {
			t.Fatalf("save record %d failed: %v", i, err)
		}
	}

	// 早期写入的 key_0000 应该已被淘汰
	if _, err := st.GetSingleFileAICache("key_0000"); err == nil {
		t.Errorf("key_0000 should have been evicted under 500 entries limit")
	}

	// 最近写入的 key_0509 必须健在
	if _, err := st.GetSingleFileAICache("key_0509"); err != nil {
		t.Errorf("key_0509 should exist: %v", err)
	}
}

func TestStore_SingleFileAICache_OversizedRejectionAndNoEvictionOnOverwrite(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "store_ai_oversize_test_*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	st, err := NewStore(cfg)
	if err != nil {
		t.Fatalf("failed to init store: %v", err)
	}
	defer st.Close()

	// 1. 设置有界的单条上限 (800 字节) 与总容量上限 (2500 字节)
	restore := SetSingleFileAICacheLimitsForTest(800, 2500)
	defer restore()

	// 写入合法的条目 1 (~507 字节)
	rec1 := &model.SingleFileAICachedRecord{
		CacheKey:     "valid_key_1",
		ArchiveID:    "arc_test",
		Status:       "completed",
		FinalContent: "short valid content",
		AnalyzedAt:   time.Now().Add(-5 * time.Minute),
	}
	if err := st.SaveSingleFileAICache(rec1); err != nil {
		t.Fatalf("save rec1 failed: %v", err)
	}

	// 写入合法的条目 2 (~507 字节)
	rec2 := &model.SingleFileAICachedRecord{
		CacheKey:     "valid_key_2",
		ArchiveID:    "arc_test",
		Status:       "completed",
		FinalContent: "short valid content 2",
		AnalyzedAt:   time.Now().Add(-4 * time.Minute),
	}
	if err := st.SaveSingleFileAICache(rec2); err != nil {
		t.Fatalf("save rec2 failed: %v", err)
	}

	// 2. 尝试写入超过单条上限 (800 字节) 的超大条目：必须直接返回错误拒绝，且不得清空已有合法数据
	oversizedRec := &model.SingleFileAICachedRecord{
		CacheKey:     "oversized_key",
		ArchiveID:    "arc_test",
		Status:       "completed",
		FinalContent: strings.Repeat("long_text_that_exceeds_800_bytes_", 20),
	}
	errOversize := st.SaveSingleFileAICache(oversizedRec)
	if errOversize == nil {
		t.Fatalf("expected error when saving oversized record to L2, got nil")
	}
	if !strings.Contains(errOversize.Error(), "exceeds L2 limit") {
		t.Errorf("expected 'exceeds L2 limit' error message, got: %v", errOversize)
	}

	// 验证已有记录依然安好，未因超限保存而被清空
	if _, err := st.GetSingleFileAICache("valid_key_1"); err != nil {
		t.Errorf("valid_key_1 should remain intact: %v", err)
	}
	if _, err := st.GetSingleFileAICache("valid_key_2"); err != nil {
		t.Errorf("valid_key_2 should remain intact: %v", err)
	}

	// 3. 验证覆写相同 key 时不会误淘汰其他无关记录
	overwriteRec1 := &model.SingleFileAICachedRecord{
		CacheKey:     "valid_key_1",
		ArchiveID:    "arc_test",
		Status:       "completed",
		FinalContent: "updated short content for key 1",
		AnalyzedAt:   time.Now(),
	}
	if err := st.SaveSingleFileAICache(overwriteRec1); err != nil {
		t.Fatalf("overwrite rec1 failed: %v", err)
	}
	// 验证 valid_key_2 依然健在 (未被当做空间腾挪误删)
	if _, err := st.GetSingleFileAICache("valid_key_2"); err != nil {
		t.Errorf("valid_key_2 should not be evicted on same-key overwrite: %v", err)
	}
	got1, err := st.GetSingleFileAICache("valid_key_1")
	if err != nil || got1.FinalContent != "updated short content for key 1" {
		t.Errorf("valid_key_1 content not updated properly: %+v, err: %v", got1, err)
	}

	// 4. 验证直接读取非 completed (如 legacy 残留) 记录时主动拒绝并从 L2 剔除
	_ = st.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSingleAICache)
		legacyRec := &model.SingleFileAICachedRecord{
			CacheKey: "legacy_partial_key",
			Status:   "partial",
		}
		data, _ := json.Marshal(legacyRec)
		return b.Put([]byte("legacy_partial_key"), data)
	})

	if _, err := st.GetSingleFileAICache("legacy_partial_key"); err == nil {
		t.Errorf("expected error when reading legacy non-completed record")
	}
}
