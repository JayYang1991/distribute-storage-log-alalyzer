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
