package worker

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

// TestClearMemoryChartCacheOnly_ParallelRangeDelete 验证 ClearMemoryChartCacheOnly
// 在高并发并发读写、删除场景下的原子性与 RangeDelete 行为，确保无数据竞争和锁死
func TestClearMemoryChartCacheOnly_ParallelRangeDelete(t *testing.T) {
	// 1. 并发写入初始缓存条目
	const numWriters = 10
	const itemsPerWriter = 200

	var wg sync.WaitGroup
	for w := 0; w < numWriters; w++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			for i := 0; i < itemsPerWriter; i++ {
				key := fmt.Sprintf("test_cache_key_%d_%d", workerID, i)
				memoryChartCache.Store(key, &memoryChartCacheItem{
					data:      &model.ChartDataResponse{Title: "perf_test"},
					fileMod:   100,
					fileSize:  1024,
					ruleMod:   200,
					createdAt: time.Now(),
				})
			}
		}(w)
	}
	wg.Wait()

	// 验证条目已成功写入
	countBefore := 0
	memoryChartCache.Range(func(key, value any) bool {
		countBefore++
		return true
	})
	if countBefore < numWriters*itemsPerWriter {
		t.Fatalf("expected at least %d items before clear, got %d", numWriters*itemsPerWriter, countBefore)
	}

	// 2. 并发读取、写入与并发清空压力测试
	stopCh := make(chan struct{})
	var concurrentWg sync.WaitGroup

	// 并发 Readers
	for r := 0; r < 5; r++ {
		concurrentWg.Add(1)
		go func(readerID int) {
			defer concurrentWg.Done()
			for {
				select {
				case <-stopCh:
					return
				default:
					key := fmt.Sprintf("test_cache_key_%d_%d", readerID, readerID*10)
					_, _ = memoryChartCache.Load(key)
				}
			}
		}(r)
	}

	// 并发 Writers
	for w := 0; w < 5; w++ {
		concurrentWg.Add(1)
		go func(writerID int) {
			defer concurrentWg.Done()
			for {
				select {
				case <-stopCh:
					return
				default:
					key := fmt.Sprintf("dynamic_key_%d_%d", writerID, time.Now().UnixNano())
					memoryChartCache.Store(key, &memoryChartCacheItem{
						data:      &model.ChartDataResponse{Title: "dynamic"},
						fileMod:   1,
						fileSize:  1,
						ruleMod:   1,
						createdAt: time.Now(),
					})
				}
			}
		}(w)
	}

	// 并发 Clearers
	for c := 0; c < 3; c++ {
		concurrentWg.Add(1)
		go func() {
			defer concurrentWg.Done()
			for i := 0; i < 5; i++ {
				ClearMemoryChartCacheOnly()
				time.Sleep(2 * time.Millisecond)
			}
		}()
	}

	time.Sleep(30 * time.Millisecond)
	close(stopCh)
	concurrentWg.Wait()

	// 最终执行一次完全清空并断言
	ClearMemoryChartCacheOnly()

	countAfter := 0
	memoryChartCache.Range(func(key, value any) bool {
		countAfter++
		return true
	})
	if countAfter != 0 {
		t.Fatalf("expected memoryChartCache to be completely empty after ClearMemoryChartCacheOnly, got %d items", countAfter)
	}
}
