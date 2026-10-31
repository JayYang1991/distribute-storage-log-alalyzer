package console

import (
	"bytes"
	"fmt"
	"io"
	"log"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestTimestampWriterStreamsLines(t *testing.T) {
	var b bytes.Buffer
	w := NewWriter(&b)
	w.now = func() time.Time { return time.Date(2026, 10, 27, 12, 34, 56, 123000000, time.FixedZone("CST", 8*3600)) }
	for _, s := range []string{"first", " continued\nsecond\n\n", "尾行"} {
		n, err := io.WriteString(w, s)
		if err != nil || n != len(s) {
			t.Fatalf("write %d %v", n, err)
		}
	}
	prefix := "[2026-10-27T12:34:56.123+08:00] "
	want := prefix + "first continued\n" + prefix + "second\n" + prefix + "\n" + prefix + "尾行"
	if b.String() != want {
		t.Fatalf("got %q want %q", b.String(), want)
	}
	if NewWriter(w) != w {
		t.Fatal("writer wrapped twice")
	}
}

func TestTimestampWriterConcurrentLines(t *testing.T) {
	var b bytes.Buffer
	w := NewWriter(&b)
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(n int) { defer wg.Done(); fmt.Fprintf(w, "message-%d\n", n) }(i)
	}
	wg.Wait()
	lines := strings.Split(strings.TrimSuffix(b.String(), "\n"), "\n")
	if len(lines) != 32 {
		t.Fatal("lost lines")
	}
	for _, line := range lines {
		end := strings.Index(line, "] ")
		if end < 0 {
			t.Fatalf("missing timestamp %q", line)
		}
		if _, e := time.Parse(TimeLayout, line[1:end]); e != nil {
			t.Fatal(e)
		}
		if !strings.HasPrefix(line[end+2:], "message-") {
			t.Fatalf("interleaved line %q", line)
		}
	}
}

type shortWriter struct{}

func (shortWriter) Write(p []byte) (int, error) { return 0, nil }
func TestTimestampWriterPropagatesShortWrite(t *testing.T) {
	if _, err := NewWriter(shortWriter{}).Write([]byte("test")); err != io.ErrShortWrite {
		t.Fatalf("short write: %v", err)
	}
}

func TestConfigureLogTimestampsMultilineRecords(t *testing.T) {
	oldOut, oldFlags, oldPrefix := log.Writer(), log.Flags(), log.Prefix()
	oldStderr := os.Stderr
	f, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	defer func() { os.Stderr = oldStderr; log.SetOutput(oldOut); log.SetFlags(oldFlags); log.SetPrefix(oldPrefix) }()
	os.Stderr = f
	log.SetPrefix("")
	ConfigureLog()
	log.Print("first\nsecond")
	data, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(data), "] ") != 2 {
		t.Fatalf("multiline log lost timestamp: %q", data)
	}
}

func TestTimestampWriterPreservesPromptBlockWithoutPerLineTimestamps(t *testing.T) {
	var b bytes.Buffer
	w := NewWriter(&b)
	fixedTime := time.Date(2026, 10, 31, 8, 0, 0, 0, time.UTC)
	w.now = func() time.Time { return fixedTime }

	input := strings.Join([]string{
		"[DISPATCHED PROMPT / 下发提示词与完整上下文] (生成时间: 2026-10-31 08:00:00 UTC)",
		"--- [SYSTEM PROMPT / 角色设定] ---",
		"你是负责分布式存储集群的专家。",
		"请遵守排查铁律。",
		"",
		"--- [TASK PROMPT / 任务提示词] ---",
		"## [任务上下文与历史记忆]",
		"{\"task\": {\"id\": \"squad-1\", \"status\": \"in_progress\"}}",
		"--------------------------------------------------------------------------------",
		"[MODEL OUTPUT START]",
		"开始分析故障...",
		"根因推导完成。",
	}, "\n") + "\n"

	n, err := io.WriteString(w, input)
	if err != nil || n != len(input) {
		t.Fatalf("write failed: n=%d, err=%v", n, err)
	}

	out := b.String()
	prefix := "[2026-10-31T08:00:00.000Z] "

	// 1. 验证首行包含时间戳前缀
	if !strings.HasPrefix(out, prefix+"[DISPATCHED PROMPT / 下发提示词与完整上下文] (生成时间: 2026-10-31 08:00:00 UTC)\n") {
		t.Fatalf("expected prompt header line with timestamp prefix, got:\n%s", out)
	}

	// 2. 验证提示词内部各行不含时间戳前缀，保持纯净排版
	for _, forbidden := range []string{
		prefix + "--- [SYSTEM PROMPT",
		prefix + "你是负责分布式存储集群的专家。",
		prefix + "请遵守排查铁律。",
		prefix + "--- [TASK PROMPT",
		prefix + "## [任务上下文与历史记忆]",
		prefix + "{\"task\":",
	} {
		if strings.Contains(out, forbidden) {
			t.Errorf("prompt line unexpectedly contains per-line timestamp: %s", forbidden)
		}
	}

	// 3. 验证提示词内容行本身完整存在
	if !strings.Contains(out, "\n你是负责分布式存储集群的专家。\n") {
		t.Errorf("prompt body content was corrupted or lost:\n%s", out)
	}
	if !strings.Contains(out, "\n{\"task\": {\"id\": \"squad-1\", \"status\": \"in_progress\"}}\n") {
		t.Errorf("prompt JSON content was corrupted or lost:\n%s", out)
	}

	// 4. 验证模型输出起始标记及后续日志恢复逐行时间戳
	if !strings.Contains(out, prefix+"[MODEL OUTPUT START]\n") {
		t.Errorf("missing timestamp on [MODEL OUTPUT START]:\n%s", out)
	}
	if !strings.Contains(out, prefix+"开始分析故障...\n") {
		t.Errorf("missing timestamp on output line 1:\n%s", out)
	}
	if !strings.Contains(out, prefix+"根因推导完成。\n") {
		t.Errorf("missing timestamp on output line 2:\n%s", out)
	}
}
