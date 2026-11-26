package model

import (
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestSearchQuery_NormalizedTerms(t *testing.T) {
	cases := []struct {
		name string
		q    SearchQuery
		want []string
	}{
		{"分词优先", SearchQuery{Keyword: "全部忽略", Terms: []string{"", " disk ", "", "error"}}, []string{"disk", "error"}},
		{"分词全空回退 Keyword", SearchQuery{Keyword: "fallback", Terms: []string{"", " "}}, []string{"fallback"}},
		{"OR 分隔符拆分", SearchQuery{Keyword: "io | latency | stall"}, []string{"io", "latency", "stall"}},
		{"级联 AND 分隔符拆分", SearchQuery{Keyword: "osd.12 && timeout && error"}, []string{"osd.12", "timeout", "error"}},
		{"正则模式不拆分", SearchQuery{Keyword: "osd | disk", IsRegex: true}, []string{"osd | disk"}},
		{"正则模式不拆分级联符号", SearchQuery{Keyword: "osd && disk", IsRegex: true}, []string{"osd && disk"}},
		{"普通关键词", SearchQuery{Keyword: "single_word"}, []string{"single_word"}},
		{"空白关键词", SearchQuery{Keyword: "   ", Terms: nil}, nil},
	}
	for _, c := range cases {
		got := c.q.NormalizedTerms()
		if len(got) != len(c.want) {
			t.Errorf("[%s] NormalizedTerms = %v, 预期 %v", c.name, got, c.want)
			continue
		}
		for i := range got {
			if strings.TrimSpace(got[i]) != c.want[i] {
				t.Errorf("[%s] NormalizedTerms[%d] = %q, 预期 %q", c.name, i, got[i], c.want[i])
			}
		}
	}
}

func TestSearchQuery_NormalizedOperator(t *testing.T) {
	cases := []struct {
		name string
		q    SearchQuery
		want string
	}{
		{"小写 or 转大写", SearchQuery{Operator: "or"}, "OR"},
		{"ANY 视作 OR", SearchQuery{Operator: "any"}, "OR"},
		{"ALL 显式", SearchQuery{Operator: "ALL", Keyword: "a | b"}, "OR"},
		{"Keyword 含分隔符隐式 OR", SearchQuery{Keyword: "x | y"}, "OR"},
		{"默认 AND", SearchQuery{Operator: "and", Keyword: "plain"}, "AND"},
		{"分隔符但显式 AND", SearchQuery{Operator: "and", Keyword: "x | y"}, "AND"},
		{"级联 AND 分隔符默认 AND", SearchQuery{Keyword: "a && b"}, "AND"},
		{"级联 AND 分隔符显式 ALL", SearchQuery{Operator: "ALL", Keyword: "a && b"}, "AND"},
	}
	for _, c := range cases {
		if got := c.q.NormalizedOperator(); got != c.want {
			t.Errorf("[%s] NormalizedOperator = %s, 预期 %s", c.name, got, c.want)
		}
	}
}

func TestValidateContextWindows(t *testing.T) {
	// 合法: 0 表示自动
	if err := (&AIConfig{ContextWindow: 0, MaxTokens: 0}).ValidateContextWindows(); err != nil {
		t.Errorf("0 应视为合法: %v", err)
	}
	// 合法区间边界 1024 与 1048576 (1M)
	if err := (&AIConfig{ContextWindow: 1024, MaxTokens: 1024}).ValidateContextWindows(); err != nil {
		t.Errorf("1024 应合法: %v", err)
	}
	if err := (&AIConfig{ContextWindow: 1048576, MaxTokens: 1048576}).ValidateContextWindows(); err != nil {
		t.Errorf("1048576 (1M) 应合法: %v", err)
	}
	// 非法: 正值下限 / 上限
	if err := (&AIConfig{ContextWindow: 512}).ValidateContextWindows(); err == nil {
		t.Error("ContextWindow 512 应被拒绝")
	}
	if err := (&AIConfig{MaxTokens: 512}).ValidateContextWindows(); err == nil {
		t.Error("MaxTokens 512 应被拒绝")
	}
	if err := (&AIConfig{ContextWindow: 1048577}).ValidateContextWindows(); err == nil {
		t.Error("ContextWindow 超过 1048576 (1M) 应被拒绝")
	}
	if err := (&AIConfig{MaxTokens: 1048577}).ValidateContextWindows(); err == nil {
		t.Error("MaxTokens 超过 1048576 (1M) 应被拒绝")
	}
	if err := (&AIConfig{ContextWindow: 2048, MaxTokens: 4096}).ValidateContextWindows(); err == nil {
		t.Error("MaxTokens 大于 ContextWindow 应被拒绝")
	}
	// 档案列表中的非法上下文与最大输出
	invalidProfiles := &AIConfig{Models: []AIModelProfile{{ContextWindow: 123}}}
	if err := invalidProfiles.ValidateContextWindows(); err == nil {
		t.Error("档案里非法上下文应被拒绝")
	}
	invalidProfileMaxTokens := &AIConfig{Models: []AIModelProfile{{MaxTokens: 2000000}}}
	if err := invalidProfileMaxTokens.ValidateContextWindows(); err == nil {
		t.Error("档案里非法 MaxTokens 应被拒绝")
	}
}

func TestGetToolsBinDir(t *testing.T) {
	if got := GetToolsBinDir("/data/node"); got != "/data/node/tools/bin" {
		t.Errorf("GetToolsBinDir = %q, 预期 /data/node/tools/bin", got)
	}
}

func TestIsValidToolFileName(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want bool
	}{
		{"常规工具名", "ceph_perf_top", true},
		{"带点与横线", "my-tool.v2", true},
		{"空名", "", false},
		{"路径穿越", "..\\evil", false},
		{"含斜杠", "sub/tool", false},
		{"父目录片段", "..tool", false},
		{"保留命令", "sudo", false},
		{"保留命令大写", "RM", false},
		{"特殊字符", "tool$X", false},
		{"超长名称", strings.Repeat("a", 101), false},
	}
	for _, c := range cases {
		if got := IsValidToolFileName(c.in); got != c.want {
			t.Errorf("[%s] IsValidToolFileName(%q) = %v, 预期 %v", c.name, c.in, got, c.want)
		}
	}
}

func TestPreprocessRuleNormalize(t *testing.T) {
	// 1. 双向补齐 Replacement/TargetValue
	a := &PreprocessRule{TargetValue: "masked"}
	a.Normalize()
	if a.Replacement != "masked" || a.TargetValue != "masked" {
		t.Errorf("Slash->Replacement 同步不符: %+v", a)
	}
	b := &PreprocessRule{Replacement: "cleaned"}
	b.Normalize()
	if b.TargetValue != "cleaned" {
		t.Errorf("Replacement->Slash 同步不符: %+v", b)
	}
	// 2. 双向补齐 Order/Priority
	c := &PreprocessRule{Priority: 20}
	c.Normalize()
	if c.Order != 20 {
		t.Errorf("Priority->Order 同步不符: %+v", c)
	}
	d := &PreprocessRule{Order: 5}
	d.Normalize()
	if d.Priority != 5 {
		t.Errorf("Order->Priority 同步不符: %+v", d)
	}
	// 3. nil 安全
	var nilRule *PreprocessRule
	nilRule.Normalize()
}

func TestSingleFileAILimitsNormalize(t *testing.T) {
	norm := SingleFileAILimits{}.Normalize()
	if norm.MaxActiveGlobal != 3 || norm.MaxActivePerUser != 1 || norm.MaxPendingQueue != 16 {
		t.Errorf("并发与队列保底值不符: %+v", norm)
	}
	if norm.QueueWaitTimeoutSec != 15 || norm.TotalAnalysisTimeoutSec != 600 {
		t.Errorf("超时保底值不符: %+v", norm)
	}
	if norm.MaxInputBytes != 1<<30 || norm.MaxTempBytes != 2<<30 || norm.MaxResultSizeBytes != 10<<20 {
		t.Errorf("容量保底值不符: %+v", norm)
	}
	if norm.CompletedJobTTLSec != 86400 || norm.MaxCompletedJobs != 1000 {
		t.Errorf("保留策略保底值不符: %+v", norm)
	}
	if norm.MaxScanCPU < 1 || norm.MaxScanCPU > 4 {
		t.Errorf("MaxScanCPU 应被钳制到 1~4: %+v", norm)
	}
	// CPU limits must honor the runtime budget on both single- and multi-core hosts.
	previous := runtime.GOMAXPROCS(0)
	defer runtime.GOMAXPROCS(previous)
	for _, budget := range []int{1, 2} {
		runtime.GOMAXPROCS(budget)
		norm2 := SingleFileAILimits{MaxActiveGlobal: 8, MaxScanCPU: 2, MaxInputBytes: 100}.Normalize()
		if norm2.MaxActiveGlobal != 8 || norm2.MaxScanCPU != budget || norm2.MaxInputBytes != 100 {
			t.Errorf("自定义值应保留且 CPU 不超过运行预算 %d: %+v", budget, norm2)
		}
	}
}

func TestSafeGo_RecoversPanic(t *testing.T) {
	// panic 应被 SafeGo 内部 recover，协程正常走完且进程不崩溃
	done := make(chan struct{})
	SafeGo("test_panic_worker", func() {
		defer close(done)
		panic("boom")
	})
	select {
	case <-done:
		// 协程虽然 panic 但被恢复后正常结束
	case <-time.After(2 * time.Second):
		t.Fatal("SafeGo 协程未在 panic 恢复后正常结束")
	}
}
