package rules

import (
	"bytes"
	"fmt"
	"testing"
)

func BenchmarkACAutomatonDFA(b *testing.B) {
	// 准备 100 条典型分布式系统关键字
	var keywords [][]byte
	var indices []int
	for i := 0; i < 100; i++ {
		kw := fmt.Sprintf("pattern_key_%03d", i)
		keywords = append(keywords, []byte(kw))
		indices = append(indices, i)
	}

	ac := NewACAutomaton(keywords, indices)
	hitGen := make([]uint32, len(keywords))
	matchedIndices := make([]int, 0, 32)

	// 构造一行 256 字节的日志样本，并在中后段包含命中的关键字
	sampleLine := bytes.Repeat([]byte("2026-09-27 10:00:00 [INFO] worker node running smooth operation status ok "), 3)
	sampleLine = append(sampleLine, []byte(" pattern_key_042 critical fault occurred ")...)
	sampleLine = append(sampleLine, bytes.Repeat([]byte(" trailing logs context data "), 2)...)

	b.SetBytes(int64(len(sampleLine)))
	b.ResetTimer()
	b.ReportAllocs()

	var curGen uint32 = 1
	for i := 0; i < b.N; i++ {
		curGen++
		matchedIndices = ac.MatchOneLineWithGen(sampleLine, hitGen, curGen, matchedIndices)
	}
}
