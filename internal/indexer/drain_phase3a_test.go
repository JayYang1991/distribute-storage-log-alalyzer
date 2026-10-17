package indexer

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestDrainMiner_LateFatalRetentionUnderMaxClusters(t *testing.T) {
	miner := NewDrainMiner(0.5, 4)
	miner.maxClusters = 5 // 设置极小容量方便测试

	miner.AddLogWithLineSpan("2026-09-28 10:00:01 [INFO] Alpha service initializing subsystem", "test.log", 1, 1)
	miner.AddLogWithLineSpan("2026-09-28 10:00:02 [INFO] Beta network interface bind port listen socket", "test.log", 2, 2)
	miner.AddLogWithLineSpan("2026-09-28 10:00:03 [INFO] Gamma storage pool created volume mounted readwrite filesystem", "test.log", 3, 3)
	miner.AddLogWithLineSpan("2026-09-28 10:00:04 [INFO] Delta security credential handshake succeeded authenticated session established", "test.log", 4, 4)
	miner.AddLogWithLineSpan("2026-09-28 10:00:05 [INFO] Epsilon worker metrics flush prometheus collector exporter running", "test.log", 5, 5)

	if len(miner.GetClusters()) != 5 {
		t.Fatalf("预期 5 个聚类，实际: %d", len(miner.GetClusters()))
	}

	// 再次注入普通 INFO 日志，应被截断丢弃
	miner.AddLogWithLine("2026-09-28 10:00:06 [INFO] Another benign message", "test.log", 6)
	if miner.GetTruncatedClusters() < 1 {
		t.Errorf("预期 truncatedClusters >= 1，实际: %d", miner.GetTruncatedClusters())
	}

	// 注入关键晚到的 FATAL 致命日志，聚类池满时应淘汰低危低频簇并成功收录该 FATAL
	fatalCluster := miner.AddLogWithLineSpan("2026-09-28 10:00:07 [FATAL] OSD daemon crashed with SIGSEGV in pg_map", "test.log", 7, 7)
	if fatalCluster == nil {
		t.Fatalf("预期 FATAL 关键日志被优先收录，但返回了 nil")
	}

	if fatalCluster.Level != "FATAL" {
		t.Errorf("预期收录簇级别为 FATAL，实际: %s", fatalCluster.Level)
	}

	clusters := miner.GetClusters()
	hasFatal := false
	for _, c := range clusters {
		if c.Level == "FATAL" {
			hasFatal = true
			break
		}
	}
	if !hasFatal {
		t.Errorf("聚类簇列表中未找到保留的 FATAL 模式")
	}
}

func TestDrainMiner_SampleBytesTruncation(t *testing.T) {
	miner := NewDrainMiner(0.5, 4)

	// 构造超长单行日志 (8KB)
	superLongMsg := "2026-09-28 10:00:00 [ERROR] " + strings.Repeat("A", 8192)
	cluster := miner.AddLogWithLineSpan(superLongMsg, "test.log", 1, 1)
	if cluster == nil {
		t.Fatalf("聚类失败，返回 nil")
	}

	if len(cluster.Sample) > 4200 {
		t.Errorf("样本未执行硬截断保护，样本长度: %d 字节", len(cluster.Sample))
	}
	if !cluster.IsSampleTruncated {
		t.Errorf("预期 IsSampleTruncated 标记为 true")
	}
}

func TestDrainMiner_MergeWithMapping(t *testing.T) {
	minerA := NewDrainMiner(0.5, 4)
	minerB := NewDrainMiner(0.5, 4)

	cA := minerA.AddLogWithLineSpan("2026-09-28 10:00:01 [ERROR] Connection timeout to peer 10.0.1.5", "test.log", 1, 1)
	cB := minerB.AddLogWithLineSpan("2026-09-28 10:00:02 [ERROR] Connection timeout to peer 10.0.1.6", "test.log", 2, 2)

	if cA == nil || cB == nil {
		t.Fatalf("前置聚类生成失败")
	}

	mapping := minerA.MergeWithMapping(minerB)
	finalID, ok := mapping[cB.ID]
	if !ok {
		t.Fatalf("mapping 中缺少 B 簇映射: %s", cB.ID)
	}

	// 两条日志模式相同，合并后应映射到相同的全局簇 ID (即 cA.ID)
	if finalID != cA.ID {
		t.Errorf("相同模式的合并映射预期目标为 %s，实际: %s", cA.ID, finalID)
	}
}

func TestChunkedPipeline_MultiChunkParamConsistency(t *testing.T) {
	// 构造临时测试日志文件
	tmpFile, err := os.CreateTemp("", "pipeline_chunk_test_*.log")
	if err != nil {
		t.Fatalf("创建临时文件失败: %v", err)
	}
	defer os.Remove(tmpFile.Name())

	var lines []string
	for i := 1; i <= 200; i++ {
		lines = append(lines, fmt.Sprintf("2026-09-28 10:00:%02d [ERROR] Disk latency is %d ms on /dev/sda", i%60, i*10))
	}
	_, _ = tmpFile.WriteString(strings.Join(lines, "\n") + "\n")
	_ = tmpFile.Close()

	ctx := context.Background()

	// 1. 单 Worker (单 Chunk) 执行
	optsSingle := ChunkedPipelineOptions{
		MinChunkSize: 10 * 1024 * 1024,
		MaxWorkers:   1,
		TargetLevels: map[string]bool{"ERROR": true},
	}
	resSingle, errSingle := ExecuteChunkedPipeline(ctx, tmpFile.Name(), "test.log", optsSingle, nil)
	if errSingle != nil {
		t.Fatalf("单分块执行失败: %v", errSingle)
	}

	// 2. 多 Worker (强行多分块) 执行
	optsMulti := ChunkedPipelineOptions{
		MinChunkSize: 512, // 极小分块强制多 Chunk 并发
		MaxWorkers:   4,
		TargetLevels: map[string]bool{"ERROR": true},
	}
	resMulti, errMulti := ExecuteChunkedPipeline(ctx, tmpFile.Name(), "test.log", optsMulti, nil)
	if errMulti != nil {
		t.Fatalf("多分块执行失败: %v", errMulti)
	}

	if resSingle.Stats.TotalLinesScanned != resMulti.Stats.TotalLinesScanned {
		t.Errorf("总行数统计不一致: single=%d, multi=%d", resSingle.Stats.TotalLinesScanned, resMulti.Stats.TotalLinesScanned)
	}

	if resSingle.Stats.MatchedLevelLines != resMulti.Stats.MatchedLevelLines {
		t.Errorf("匹配级别行数不一致: single=%d, multi=%d", resSingle.Stats.MatchedLevelLines, resMulti.Stats.MatchedLevelLines)
	}

	if len(resMulti.ClusterMap) == 0 && len(resMulti.Clusters) > 0 {
		t.Errorf("多分块执行未生成 ClusterMap 映射")
	}
}

func TestDrainMiner_TreeEvictionBoundedAndRevisit(t *testing.T) {
	miner := NewDrainMiner(0.5, 4)
	miner.SetMaxClusters(1000)

	// 1. 注入 1200 个具有唯一前缀与多样 Token 结构的日志行
	for i := 1; i <= 1200; i++ {
		line := fmt.Sprintf("2026-09-28 10:00:%02d [WARN] Service_%04d component_%d subsystem_%d failed to allocate buffer memory block",
			i%60, i, i%10, i%5)
		miner.AddLogWithLineSpan(line, "service.log", int64(i), int64(i))
	}

	// 验证聚类切片与前缀树内存索引容量上限均为 1000
	clusters := miner.GetClusters()
	if len(clusters) > 1000 {
		t.Errorf("聚类切片数量超过上限 1000: %d", len(clusters))
	}
	treeCount := miner.TreeClusterCount()
	if treeCount > 1000 {
		t.Errorf("前缀树驻留聚类指针数量超过上限 1000: %d", treeCount)
	}
	if treeCount != len(clusters) {
		t.Errorf("前缀树驻留指针数 (%d) 与活动聚类切片数 (%d) 不一致，存在淘汰悬挂残留", treeCount, len(clusters))
	}

	// 2. 重新访问已存在的聚类模式 (Revisit)，应正常命中并不增加树节点与聚类数
	initialLen := len(miner.GetClusters())
	initialTreeCount := miner.TreeClusterCount()
	cFirst := miner.GetClusters()[0]
	revisitLine := cFirst.Sample
	hitCluster := miner.AddLogWithLineSpan(revisitLine, "service.log", 2000, 2000)
	if hitCluster == nil || hitCluster.ID != cFirst.ID {
		t.Errorf("Revisit 既有聚类模式未正确命中已有簇")
	}
	if len(miner.GetClusters()) != initialLen || miner.TreeClusterCount() != initialTreeCount {
		t.Errorf("Revisit 不应增加聚类数或前缀树节点")
	}

	// 3. 注入晚到的致命 FATAL 日志，在 1000 上限时应淘汰低危低频簇并成功收录
	fatalLine := "2026-09-28 10:05:00 [FATAL] Kernel panicking OSD crashed with SIGSEGV dump stack core"
	fatalCluster := miner.AddLogWithLineSpan(fatalLine, "service.log", 2001, 2001)
	if fatalCluster == nil {
		t.Fatalf("晚到致命日志 FATAL 未能成功收录")
	}
	if fatalCluster.Level != "FATAL" {
		t.Errorf("预期 FATAL 级别，实际: %s", fatalCluster.Level)
	}

	// 验证淘汰重建后的前缀树指针数仍然 <= 1000 且与切片严格对齐
	if miner.TreeClusterCount() > 1000 {
		t.Errorf("收录 FATAL 并淘汰低危簇后前缀树驻留数超限: %d", miner.TreeClusterCount())
	}
	if miner.TreeClusterCount() != len(miner.GetClusters()) {
		t.Errorf("淘汰重建后树指针数 (%d) 与切片数 (%d) 不一致", miner.TreeClusterCount(), len(miner.GetClusters()))
	}
}

func TestDrainMiner_SampleTruncationCitationBoundaries(t *testing.T) {
	miner := NewDrainMiner(0.5, 4)

	// 构造多行且超过 4096 字节的超长日志
	prefix := "2026-09-28 10:00:00 [ERROR] Massive crash dump:\n"
	body := strings.Repeat("   at com.ceph.osd.StorageEngine.processIO(StorageEngine.java:42)\n", 100)
	rawMsg := prefix + body // ~6.6KB

	startLine := int64(100)
	endLine := int64(201)
	startByte := int64(5000)
	endByte := int64(5000 + len(rawMsg))

	cluster := miner.AddLogWithLineSpanOffsetsAndTruncation(
		rawMsg,
		"osd.log",
		startLine,
		endLine,
		startByte,
		endByte,
		endLine,
		endByte,
		false,
		102,
	)

	if cluster == nil {
		t.Fatalf("聚类失败返回 nil")
	}

	// 验证截断标志被置为 true
	if !cluster.IsSampleTruncated {
		t.Errorf("预期 IsSampleTruncated 为 true")
	}

	// 验证样本被截断且附加了超长提示
	if len(cluster.Sample) > 4200 {
		t.Errorf("样本长度未被截断至有界范围: %d", len(cluster.Sample))
	}
	if !strings.Contains(cluster.Sample, "[样本超长截断]") {
		t.Errorf("样本未包含截断标识文字")
	}

	// 验证 SampleEndByte 正确调整为截断后的偏移 (startByte + 4096)，防止多截断后缀被误作有效证明
	expectedSampleEndByte := startByte + 4096
	if cluster.SampleEndByte != expectedSampleEndByte {
		t.Errorf("SampleEndByte 预期修正为 %d，实际: %d", expectedSampleEndByte, cluster.SampleEndByte)
	}
}

