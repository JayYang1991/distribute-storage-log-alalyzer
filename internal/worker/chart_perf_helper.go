package worker

// ClearMemoryChartCacheOnly 仅重置进程内内存时序图表缓存，保留磁盘持久化 gob 缓存。
// 用于精确隔离与测量磁盘持久化缓存读取/反序列化耗时 (Warm Disk Cache)。
// 使用 Range 与 Delete 安全清空，避免直接赋值覆盖并发读写中的 sync.Map。
func ClearMemoryChartCacheOnly() {
	memoryChartCache.Range(func(key, value any) bool {
		memoryChartCache.Delete(key)
		return true
	})
}
