package store

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func TestStore_SingleFileAIRun_BasicCRUD(t *testing.T) {
	s, cleanup := setupTestStore(t)
	defer cleanup()

	now := time.Now()
	run := &model.SingleFileAIRun{
		RunID:            "sfr_test_123",
		Username:         "alice",
		ArchiveID:        "arc_001",
		FilePath:         "osd/osd.0.log",
		NormalizedLevels: []string{"ERROR", "WARN"},
		Status:           model.SingleFileRunStatusRunning,
		Stage:            model.SingleFileStageScan,
		CreatedAt:        now,
		UpdatedAt:        now,
		Stats: &model.SingleFileAIScanStats{
			TotalLines:       1000,
			MatchedWarnError: 50,
		},
		CoverageWarnings: []string{"warning 1"},
	}

	// 1. 保存
	if err := s.SaveSingleFileRun(run); err != nil {
		t.Fatalf("SaveSingleFileRun failed: %v", err)
	}

	// 2. 读取
	got, err := s.GetSingleFileRun("sfr_test_123")
	if err != nil {
		t.Fatalf("GetSingleFileRun failed: %v", err)
	}
	if got.RunID != run.RunID || got.Username != "alice" || got.Status != model.SingleFileRunStatusRunning {
		t.Fatalf("unexpected run retrieved: %+v", got)
	}
	if got.Stats == nil || got.Stats.TotalLines != 1000 {
		t.Fatalf("stats corrupted: %+v", got.Stats)
	}
	if len(got.CoverageWarnings) != 1 || got.CoverageWarnings[0] != "warning 1" {
		t.Fatalf("coverage warnings mismatch: %+v", got.CoverageWarnings)
	}

	// 3. 不存在的记录
	_, err = s.GetSingleFileRun("non_existent")
	if err == nil {
		t.Fatalf("expected error for non_existent run, got nil")
	}

	// 4. 更新为完成
	got.Status = model.SingleFileRunStatusCompleted
	got.Stage = model.SingleFileStageDone
	got.CompletedAt = time.Now()
	if err := s.SaveSingleFileRun(got); err != nil {
		t.Fatalf("update run failed: %v", err)
	}
	updated, err := s.GetSingleFileRun("sfr_test_123")
	if err != nil || updated.Status != model.SingleFileRunStatusCompleted {
		t.Fatalf("failed to read updated run: %v, %+v", err, updated)
	}

	// 5. 删除
	if err := s.DeleteSingleFileRun("sfr_test_123"); err != nil {
		t.Fatalf("DeleteSingleFileRun failed: %v", err)
	}
	_, err = s.GetSingleFileRun("sfr_test_123")
	if err == nil {
		t.Fatalf("expected deleted run to not be found")
	}
}

func TestStore_SingleFileAIRun_ListAndUserFilter(t *testing.T) {
	s, cleanup := setupTestStore(t)
	defer cleanup()

	baseTime := time.Now().Add(-1 * time.Hour)
	for i := 0; i < 5; i++ {
		uname := "alice"
		if i >= 3 {
			uname = "bob"
		}
		r := &model.SingleFileAIRun{
			RunID:     filepath.Join("sfr", string(rune('a'+i))),
			Username:  uname,
			ArchiveID: "arc_001",
			FilePath:  "test.log",
			Status:    model.SingleFileRunStatusCompleted,
			Stage:     model.SingleFileStageDone,
			CreatedAt: baseTime.Add(time.Duration(i) * time.Minute),
		}
		if err := s.SaveSingleFileRun(r); err != nil {
			t.Fatalf("SaveSingleFileRun(%d) failed: %v", i, err)
		}
	}

	// alice 应该有 3 条
	aliceRuns, err := s.ListSingleFileRuns("alice", 10)
	if err != nil {
		t.Fatalf("ListSingleFileRuns(alice) failed: %v", err)
	}
	if len(aliceRuns) != 3 {
		t.Fatalf("expected 3 runs for alice, got %d", len(aliceRuns))
	}
	// 验证时间倒序 (最新在前)
	if aliceRuns[0].CreatedAt.Before(aliceRuns[1].CreatedAt) {
		t.Fatalf("expected descending order by CreatedAt")
	}

	// 全量查询 (username = "")
	allRuns, err := s.ListSingleFileRuns("", 10)
	if err != nil {
		t.Fatalf("ListSingleFileRuns(all) failed: %v", err)
	}
	if len(allRuns) != 5 {
		t.Fatalf("expected 5 total runs, got %d", len(allRuns))
	}

	// Limit 截断验证
	limitedRuns, err := s.ListSingleFileRuns("", 2)
	if err != nil {
		t.Fatalf("ListSingleFileRuns(limit=2) failed: %v", err)
	}
	if len(limitedRuns) != 2 {
		t.Fatalf("expected 2 runs with limit 2, got %d", len(limitedRuns))
	}
}

func TestStore_SingleFileAIRun_RecoverInterrupted(t *testing.T) {
	s, cleanup := setupTestStore(t)
	defer cleanup()

	// 存入 1 个 queued, 1 个 running, 1 个 completed
	rQueued := &model.SingleFileAIRun{
		RunID:     "sfr_q",
		Username:  "alice",
		ArchiveID: "arc_001",
		FilePath:  "q.log",
		Status:    model.SingleFileRunStatusQueued,
		Stage:     model.SingleFileStageQueue,
		CreatedAt: time.Now(),
	}
	rRunning := &model.SingleFileAIRun{
		RunID:     "sfr_r",
		Username:  "bob",
		ArchiveID: "arc_002",
		FilePath:  "r.log",
		Status:    model.SingleFileRunStatusRunning,
		Stage:     model.SingleFileStageModel,
		CreatedAt: time.Now(),
	}
	rCompleted := &model.SingleFileAIRun{
		RunID:       "sfr_c",
		Username:    "charlie",
		ArchiveID:   "arc_003",
		FilePath:    "c.log",
		Status:      model.SingleFileRunStatusCompleted,
		Stage:       model.SingleFileStageDone,
		CreatedAt:   time.Now().Add(-10 * time.Minute),
		CompletedAt: time.Now().Add(-5 * time.Minute),
	}

	_ = s.SaveSingleFileRun(rQueued)
	_ = s.SaveSingleFileRun(rRunning)
	_ = s.SaveSingleFileRun(rCompleted)

	recovered, err := s.RecoverInterruptedSingleFileRuns()
	if err != nil {
		t.Fatalf("RecoverInterruptedSingleFileRuns failed: %v", err)
	}
	if recovered != 2 {
		t.Fatalf("expected 2 runs recovered, got %d", recovered)
	}

	// 检查 rQueued 恢复后状态
	gotQ, err := s.GetSingleFileRun("sfr_q")
	if err != nil || gotQ.Status != model.SingleFileRunStatusInterrupted || gotQ.Stage != model.SingleFileStageDone {
		t.Fatalf("gotQ not recovered properly: %+v", gotQ)
	}
	if !strings.Contains(gotQ.Error, "中断") {
		t.Fatalf("gotQ error text missing interruption mention: %s", gotQ.Error)
	}

	// 检查 rCompleted 保持 completed
	gotC, err := s.GetSingleFileRun("sfr_c")
	if err != nil || gotC.Status != model.SingleFileRunStatusCompleted {
		t.Fatalf("gotC should remain completed, got: %+v", gotC)
	}
}

func TestStore_SingleFileAIRun_PruningAndTTL(t *testing.T) {
	s, cleanup := setupTestStore(t)
	defer cleanup()

	now := time.Now()
	// 存入超期完成记录 (48 小时前)
	rExpired := &model.SingleFileAIRun{
		RunID:       "sfr_expired",
		Username:    "alice",
		ArchiveID:   "arc_001",
		FilePath:    "exp.log",
		Status:      model.SingleFileRunStatusCompleted,
		Stage:       model.SingleFileStageDone,
		CreatedAt:   now.Add(-50 * time.Hour),
		CompletedAt: now.Add(-49 * time.Hour),
	}
	_ = s.SaveSingleFileRun(rExpired)

	// 存入一条新记录，触发自动清理
	rFresh := &model.SingleFileAIRun{
		RunID:     "sfr_fresh",
		Username:  "alice",
		ArchiveID: "arc_001",
		FilePath:  "fresh.log",
		Status:    model.SingleFileRunStatusRunning,
		CreatedAt: now,
	}
	_ = s.SaveSingleFileRun(rFresh)

	// sfr_expired 应当已被自动清理
	_, err := s.GetSingleFileRun("sfr_expired")
	if err == nil {
		t.Fatalf("expected sfr_expired to be pruned automatically, but it was found")
	}

	// 手动触发 PruneExpiredSingleFileRuns
	pruned, err := s.PruneExpiredSingleFileRuns(1*time.Hour, 100)
	if err != nil {
		t.Fatalf("PruneExpiredSingleFileRuns failed: %v", err)
	}
	if pruned < 0 {
		t.Fatalf("invalid pruned count: %d", pruned)
	}
}

func TestStore_SingleFileAIRun_RecordTooLargeAndDBClosed(t *testing.T) {
	s, cleanup := setupTestStore(t)
	defer cleanup()

	// 构造超限的巨大结果记录 (超 10MB)
	hugeChunk := strings.Repeat("A", 11*1024*1024)
	rHuge := &model.SingleFileAIRun{
		RunID:     "sfr_huge",
		Username:  "alice",
		ArchiveID: "arc_001",
		FilePath:  "huge.log",
		Status:    model.SingleFileRunStatusCompleted,
		Result: &model.SingleFileAIAnalysisResult{
			FinalContent: hugeChunk,
		},
	}
	err := s.SaveSingleFileRun(rHuge)
	if err != ErrRunRecordTooLarge {
		t.Fatalf("expected ErrRunRecordTooLarge, got %v", err)
	}

	// 验证空 RunID 拦截
	err = s.SaveSingleFileRun(&model.SingleFileAIRun{RunID: ""})
	if err == nil {
		t.Fatalf("expected error for empty RunID, got nil")
	}

	// 验证数据库关闭后的错误注入
	s.Close()
	err = s.SaveSingleFileRun(&model.SingleFileAIRun{RunID: "sfr_db_closed"})
	if err == nil {
		t.Fatalf("expected error when saving to closed DB, got nil")
	}
}
