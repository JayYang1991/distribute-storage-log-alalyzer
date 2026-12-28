package loghub

import (
	"strings"
	"testing"
	"time"
)

func TestHubRingBufferFilteringAndRedaction(t *testing.T) {
	h := New(5)
	for i := 1; i <= 7; i++ {
		lvl := "INFO"
		if i%2 == 0 {
			lvl = "ERROR"
		}
		h.Publish(Entry{
			Level:     lvl,
			Component: "executor",
			Source:    "runtime:rt-1",
			RuntimeID: "rt-1",
			JobID:     "job-1",
			RunID:     "run-1",
			Message:   "Authorization: Bearer supersecretvalue12345 sk-abcdefghijklmno1234",
		})
	}

	entries, stats, err := h.Query(Filter{Limit: 10})
	if err != nil {
		t.Fatalf("query failed: %v", err)
	}
	if len(entries) != 5 || stats.Total != 5 || stats.LatestSeq != 7 {
		t.Fatalf("expected 5 retained entries with latest_seq=7, got len=%d stats=%+v", len(entries), stats)
	}
	if entries[0].Seq != 3 || entries[4].Seq != 7 {
		t.Fatalf("expected seq range 3..7, got %d..%d", entries[0].Seq, entries[4].Seq)
	}
	if strings.Contains(entries[0].Message, "supersecretvalue12345") || strings.Contains(entries[0].Message, "sk-abcdefghijklmno1234") {
		t.Fatalf("expected secrets redacted, got %q", entries[0].Message)
	}

	errs, _, err := h.Query(Filter{Level: "ERROR", RuntimeID: "rt-1", Limit: 10})
	if err != nil || len(errs) != 2 {
		t.Fatalf("expected 2 ERROR entries for rt-1, got %d err=%v", len(errs), err)
	}

	since, _, err := h.Query(Filter{AfterSeq: 5, Limit: 10})
	if err != nil || len(since) != 2 || since[0].Seq != 6 || since[1].Seq != 7 {
		t.Fatalf("expected after_seq=5 to return 6,7, got %+v err=%v", since, err)
	}

	if _, _, err := h.Query(Filter{Query: "[invalid", Regex: true}); err == nil {
		t.Fatal("expected invalid regex error")
	}

	h.Clear()
	afterClear, afterStats, _ := h.Query(Filter{Limit: 10})
	if len(afterClear) != 0 || afterStats.Total != 0 || afterStats.LatestSeq != 7 {
		t.Fatalf("expected empty buffer preserving seq=7, got len=%d stats=%+v", len(afterClear), afterStats)
	}
}

func TestHubSubscribeStreamsMatchingEntries(t *testing.T) {
	h := New(20)
	ch, unsub, err := h.Subscribe(Filter{Level: "ERROR", Component: "diagnosis"})
	if err != nil {
		t.Fatalf("subscribe failed: %v", err)
	}
	defer unsub()

	h.Publish(Entry{Level: "INFO", Component: "diagnosis", Message: "ignore me"})
	h.Publish(Entry{Level: "ERROR", Component: "http", Message: "wrong component"})
	h.Publish(Entry{Level: "ERROR", Component: "diagnosis", JobID: "job-x", Message: "boom"})

	select {
	case got := <-ch:
		if got.Message != "boom" || got.JobID != "job-x" {
			t.Fatalf("unexpected streamed entry: %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for streamed log entry")
	}
}

func TestInferLevelAndComponent(t *testing.T) {
	cases := []struct {
		line string
		lvl  string
		comp string
	}{
		{"[Diagnosis Complete Rejection] job=1 failed", "ERROR", "diagnosis"},
		{"[ChatGateway] llm_gateway_mcp failed err=timeout (fallback=true)", "ERROR", "chat"},
		{"[Manager] 管理组件控制台已启动: http://127.0.0.1:8080", "INFO", "manager"},
		{"⚠️ 初始化 AI 智能服务失败: bad key", "WARN", "system"},
		{"[HA] 切换完成", "INFO", "ha"},
	}
	for _, tc := range cases {
		lvl, comp := InferLevelAndComponent(tc.line)
		if lvl != tc.lvl || comp != tc.comp {
			t.Errorf("InferLevelAndComponent(%q) = (%s,%s), want (%s,%s)", tc.line, lvl, comp, tc.lvl, tc.comp)
		}
	}
}
