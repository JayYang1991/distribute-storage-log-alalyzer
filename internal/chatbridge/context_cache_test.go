package chatbridge

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestGroupContextCacheTTLAndEviction(t *testing.T) {
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	cache := NewGroupContextCache()
	cache.maxMessages = 3
	cache.maxFiles = 2
	cache.ttl = 30 * time.Minute
	cache.nowFn = func() time.Time { return now }

	// Old expired message.
	cache.Record(InboundMessage{
		Channel: "im", GroupID: "g1", MessageID: "m-old", SenderID: "u1",
		Text: "old expired", Timestamp: now.Add(-45 * time.Minute),
		FileRefs: []FileRef{{RefID: "f-old", IMFileKey: "k-old", Name: "old.tar.gz", LocalPath: "/secret/old.tar.gz"}},
	})
	// 4 fresh messages -> evict oldest down to maxMessages=3.
	for i := 1; i <= 4; i++ {
		cache.Record(InboundMessage{
			Channel: "im", GroupID: "g1", MessageID: "m-" + string(rune('0'+i)), SenderID: "u1",
			Text: "msg", Timestamp: now.Add(time.Duration(-10+i) * time.Minute),
			FileRefs: []FileRef{{RefID: "f-" + string(rune('0'+i)), IMFileKey: "k-" + string(rune('0'+i)), Name: "log.tar.gz", LocalPath: "/host/secret.tar.gz"}},
		})
	}

	msgs, files := cache.Snapshot("im", "g1", "", "m-4", 60, 10, 10)
	if len(msgs) != 2 || msgs[0].MessageID != "m-2" || msgs[1].MessageID != "m-3" {
		t.Fatalf("expected [m-2, m-3] after eviction & excluding m-4, got %+v", msgs)
	}
	if len(files) != 2 {
		t.Fatalf("expected 2 recent files, got %+v", files)
	}
	for _, f := range files {
		if f.LocalPath != "" {
			t.Fatalf("snapshot must strip LocalPath, got %q", f.LocalPath)
		}
	}
}

func TestGroupContextCacheTwoHopQuoteResolution(t *testing.T) {
	cache := NewGroupContextCache()
	now := time.Now().UTC()

	cache.Record(InboundMessage{
		Channel: "im", GroupID: "g1", MessageID: "m1", SenderID: "alice",
		Text: "node3 log attached", Timestamp: now.Add(-2 * time.Minute),
		FileRefs: []FileRef{{RefID: "f1", IMFileKey: "k1", Name: "node3.tar.gz", LocalPath: "/tmp/node3.tar.gz"}},
	})
	cache.Record(InboundMessage{
		Channel: "im", GroupID: "g1", MessageID: "m2", ReplyToMessageID: "m1", SenderID: "bob",
		Text: "this is the hanging OSD node", Timestamp: now.Add(-1 * time.Minute),
	})

	q := cache.ResolveQuote("im", "g1", "m2", 2)
	if q == nil || q.MessageID != "m2" {
		t.Fatalf("expected m2 quote, got %+v", q)
	}
	if q.ParentQuote == nil || q.ParentQuote.MessageID != "m1" || len(q.ParentQuote.FileRefs) != 1 {
		t.Fatalf("expected parent quote m1 with file_ref, got %+v", q.ParentQuote)
	}
	if q.ParentQuote.FileRefs[0].LocalPath != "" {
		t.Fatalf("quote resolution must strip LocalPath, got %q", q.ParentQuote.FileRefs[0].LocalPath)
	}
}

type mockFetchAdapter struct {
	fetched atomic.Int32
}

func (m *mockFetchAdapter) Start(_ context.Context, _ func(InboundMessage)) error { return nil }
func (m *mockFetchAdapter) Send(_ context.Context, _ OutboundMessage) (string, error) {
	return "bot-1", nil
}
func (m *mockFetchAdapter) Close() error { return nil }
func (m *mockFetchAdapter) FetchMessage(_ context.Context, groupID, messageID string) (*QuotedMessage, error) {
	m.fetched.Add(1)
	return &QuotedMessage{
		MessageID: messageID,
		SenderID:  "bob",
		Text:      "remote message from " + groupID,
		FileRefs:  []FileRef{{RefID: "f-remote", IMFileKey: "imk-remote", Name: "remote.tar.gz"}},
	}, nil
}

func TestBridgeContextSuppressionAndQuoteBackfill(t *testing.T) {
	var inboundCalls atomic.Int32
	var gotPayload map[string]interface{}
	mgr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/chat/v1/inbound":
			inboundCalls.Add(1)
			_ = json.NewDecoder(r.Body).Decode(&gotPayload)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "reply_text": "ack"})
		default:
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true})
		}
	}))
	defer mgr.Close()

	adapter := &mockFetchAdapter{}
	br, err := NewBridge(mgr.URL, "gw-sec", "im", "", adapter)
	if err != nil {
		t.Fatal(err)
	}

	// Context-only and unmentioned chatter must produce ZERO upstream requests.
	br.handleInbound(context.Background(), InboundMessage{
		Channel: "im", GroupID: "g1", MessageID: "c1", SenderID: "alice", Text: "osd.12 slow ops", IsContextOnly: true,
		FileRefs: []FileRef{{RefID: "f-c1", IMFileKey: "k-c1", Name: "osd12.tar.gz", LocalPath: "/local/osd12.tar.gz"}},
	})
	br.handleInbound(context.Background(), InboundMessage{
		Channel: "im", GroupID: "g1", MessageID: "c2", SenderID: "bob", Text: "latency jumped to 900ms", Mentioned: false,
	})
	if inboundCalls.Load() != 0 {
		t.Fatalf("expected 0 upstream calls for context/noise messages, got %d", inboundCalls.Load())
	}

	// Triggered message replying to uncached message invokes FetchMessage backfill and attaches recent_messages & candidate_files.
	br.handleInbound(context.Background(), InboundMessage{
		Channel: "im", GroupID: "g1", MessageID: "t1", ReplyToMessageID: "missing-msg-9",
		SenderID: "alice", Text: "@bot 上传并总结", Mentioned: true,
	})
	if inboundCalls.Load() != 1 {
		t.Fatalf("expected 1 upstream call, got %d", inboundCalls.Load())
	}
	if adapter.fetched.Load() != 1 {
		t.Fatalf("expected 1 FetchMessage backfill call, got %d", adapter.fetched.Load())
	}
	if gotPayload["quoted_message"] == nil || gotPayload["recent_messages"] == nil || gotPayload["candidate_files"] == nil {
		t.Fatalf("expected quoted_message, recent_messages, candidate_files in inbound payload, got %+v", gotPayload)
	}
	candRaw, _ := json.Marshal(gotPayload["candidate_files"])
	if string(candRaw) == "" || (len(candRaw) > 0 && containsSubstr(string(candRaw), "/local/osd12.tar.gz")) {
		t.Fatalf("candidate_files leaked local_path: %s", string(candRaw))
	}
}

func containsSubstr(s, sub string) bool {
	return len(s) >= len(sub) && (s == sub || (len(sub) > 0 && indexStr(s, sub) >= 0))
}

func indexStr(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

func TestGroupContextCacheRecordBotReplyAndDedup(t *testing.T) {
	now := time.Date(2026, 12, 26, 11, 0, 0, 0, time.UTC)
	cache := NewGroupContextCache()
	cache.nowFn = func() time.Time { return now }

	cache.Record(InboundMessage{
		Channel: "im", GroupID: "g-bot", MessageID: "u1", SenderID: "alice",
		Text: "帮我查 osd.5 超时原因", Timestamp: now.Add(-2 * time.Minute),
	})
	cache.RecordBotReply("im", "g-bot", "", "bot-msg-1", "u1", "第 1 个根因是网络抖动，第 2 个根因是磁盘队列打满。")
	// Echo of the same bot message ID must deduplicate instead of duplicating turns.
	cache.Record(InboundMessage{
		Channel: "im", GroupID: "g-bot", MessageID: "bot-msg-1", SenderID: "bot", Role: "assistant",
		Text: "第 1 个根因是网络抖动，第 2 个根因是磁盘队列打满。", Timestamp: now.Add(-1 * time.Minute),
	})
	// Different group must stay strictly isolated.
	cache.Record(InboundMessage{
		Channel: "im", GroupID: "g-other", MessageID: "u-other", SenderID: "alice",
		Text: "other group msg", Timestamp: now,
	})

	msgs, _ := cache.Snapshot("im", "g-bot", "", "", 60, 20, 10)
	if len(msgs) != 2 {
		t.Fatalf("expected 2 deduplicated messages in g-bot, got %d: %+v", len(msgs), msgs)
	}
	if msgs[0].Role != "user" || msgs[1].Role != "assistant" {
		t.Fatalf("expected roles [user, assistant], got [%q, %q]", msgs[0].Role, msgs[1].Role)
	}
	if msgs[1].MessageID != "bot-msg-1" {
		t.Fatalf("expected bot-msg-1 preserved, got %+v", msgs[1])
	}
}
