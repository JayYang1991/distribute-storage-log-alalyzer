package indexer

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestSearchLineMatcher_MatchLineTextAndRegex(t *testing.T) {
	// AND 语义: 所有词条都需命中
	lm := &SearchLineMatcher{Terms: [][]byte{[]byte("disk"), []byte("error")}}
	if !lm.MatchLineText("disk error occurred") {
		t.Error("AND 全词命中应返回 true")
	}
	if lm.MatchLineText("disk only line") {
		t.Error("AND 缺词应返回 false")
	}

	// 忽略大小写 (默认)
	lmFold := &SearchLineMatcher{Terms: [][]byte{[]byte("DiSk")}}
	if !lmFold.MatchLineText("DISK failure") {
		t.Error("默认应忽略大小写命中")
	}

	// 大小写敏感
	lmCase := &SearchLineMatcher{Terms: [][]byte{[]byte("DiSk")}, CaseSensitive: true}
	if lmCase.MatchLineText("disk failure") {
		t.Error("大小写敏感模式不应误命中")
	}
	if !lmCase.MatchLineText("DiSk failure") {
		t.Error("大小写敏感模式对相同字符应命中")
	}

	// 整词: '.' 属于非单词字符，是合法词边界
	lmWord := &SearchLineMatcher{Terms: [][]byte{[]byte("osd")}, WholeWord: true}
	if !lmWord.MatchLineText("osd.0 down") {
		t.Error("整词模式对 'osd.' (点号边界) 应命中")
	}
	if lmWord.MatchLineText("osdx down") {
		t.Error("整词模式不应命中带字母后缀的 osd")
	}

	// 正则 (OR 语义)
	lmRe := &SearchLineMatcher{
		IsRegex:  true,
		Regs:     []*regexp.Regexp{regexp.MustCompile(`osd\.\d+ down`), regexp.MustCompile(`marker failure`)},
		Operator: "OR",
	}
	if !lmRe.MatchLineText("osd.5 down now") {
		t.Error("正则 OR 应命中第一条")
	}
	if !lmRe.MatchLineText("got marker failure") {
		t.Error("正则 OR 应命中第二条")
	}
	if lmRe.MatchLineText("nothing relevant here") {
		t.Error("正则 OR 均未命中应返回 false")
	}

	// 空关键词恒匹配
	if !(&SearchLineMatcher{}).MatchLineText("any line") {
		t.Error("无条件匹配器应恒真")
	}
}

func TestNewSearchLineMatcher_FromQuery(t *testing.T) {
	// 正则查询: 编译进 Regs
	q := &model.SearchQuery{Keyword: "osd\\.[0-9]+", IsRegex: true, CaseSensitive: false}
	lm, err := NewSearchLineMatcher(q)
	if err != nil {
		t.Fatalf("构建失败: %v", err)
	}
	if len(lm.Regs) != 1 || lm.IsRegex != true {
		t.Fatalf("正则查询应编译进 Regs: %+v", lm)
	}
	if !lm.MatchLineText("osd.3 marked down") {
		t.Error("编译后的正则应命中")
	}

	// 整词 + OR 拆分
	q2 := &model.SearchQuery{Keyword: "io | latency", WholeWord: false}
	lm2, err := NewSearchLineMatcher(q2)
	if err != nil {
		t.Fatalf("构建失败: %v", err)
	}
	if lm2.Operator != "OR" || len(lm2.Terms) != 2 {
		t.Fatalf("OR 分词与操作符不符: %+v", lm2)
	}

	// 多关键词级联过滤 (&&): 先匹配 a 再在结果中匹配 b
	qCascade := &model.SearchQuery{Keyword: "osd.12 && timeout", WholeWord: false}
	lmCascade, err := NewSearchLineMatcher(qCascade)
	if err != nil {
		t.Fatalf("构建级联匹配器失败: %v", err)
	}
	if lmCascade.Operator != "AND" || len(lmCascade.Terms) != 2 {
		t.Fatalf("级联分词与操作符不符: %+v", lmCascade)
	}
	if !lmCascade.MatchLineText("2026-11-26 ERROR osd.12 heartbeat timeout") {
		t.Error("同时包含 osd.12 和 timeout 的日志应命中")
	}
	if lmCascade.MatchLineText("2026-11-26 ERROR osd.12 heartbeat ok") {
		t.Error("仅包含 osd.12 不包含 timeout 的日志不应命中")
	}
	if lmCascade.MatchLineText("2026-11-26 ERROR osd.99 heartbeat timeout") {
		t.Error("仅包含 timeout 不包含 osd.12 的日志不应命中")
	}

	// 非法正则报错
	q3 := &model.SearchQuery{Keyword: "bad[regex", IsRegex: true}
	if _, err := NewSearchLineMatcher(q3); err == nil {
		t.Fatal("非法正则预期报错")
	}
}

func TestDrainMiner_MineFileChunkRange(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "mined.log")
	content := "" +
		"2026-09-15 08:00:00 [INFO] line alpha one\n" +
		"2026-09-15 08:01:00 [INFO] line alpha two\n" +
		"2026-09-15 08:02:00 [ERROR] disk fault detail x\n" +
		"2026-09-15 08:03:00 [ERROR] disk fault detail y\n" +
		"2026-09-15 08:04:00 [INFO] tail info line\n"
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}

	// 1. 全文件范围挖掘
	minerFull := NewDrainMiner(0.55, 4)
	if err := minerFull.MineFileChunkRange(path, 0, int64(len(content)), 1, 100); err != nil {
		t.Fatalf("MineFileChunkRange 失败: %v", err)
	}
	if minerFull.TreeClusterCount() == 0 {
		t.Fatal("全文件挖掘预期产出聚类")
	}
	if len(minerFull.GetTemplates()) == 0 {
		t.Fatal("全文件挖掘预期产出模板")
	}

	// 2. 区间挖掘: 覆盖携带起始行号的子区间
	miner := NewDrainMiner(0.55, 4)
	// 找到 08:03 那一行的偏移作为子区间起点
	errorLineOffset := int64(0)
	{
		haystack := []byte("2026-09-15 08:03:00 [ERROR] disk fault detail y\n")
		idx := len(content) - len("2026-09-15 08:03:00 [ERROR] disk fault detail y\n") - len("2026-09-15 08:04:00 [INFO] tail info line\n")
		_ = haystack
		if idx >= 0 {
			errorLineOffset = int64(idx)
		}
	}
	if err := miner.MineFileChunkRange(path, errorLineOffset, int64(len(content)), 4, 10); err != nil {
		t.Fatalf("区间挖掘失败: %v", err)
	}
	if miner.TreeClusterCount() == 0 {
		t.Fatal("区间挖掘预期产出聚类")
	}

	// 3. 包级函数包装: 带上下文的区间挖掘不 panic 且产出聚类
	miner2 := NewDrainMiner(0.55, 4)
	if err := miner2.MineFileChunkRangeContext(context.Background(), path, errorLineOffset, int64(len(content)), 4, 10); err != nil {
		t.Fatalf("MineFileChunkRangeContext 失败: %v", err)
	}
}
