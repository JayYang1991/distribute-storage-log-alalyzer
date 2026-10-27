// Package console timestamps human-readable output without changing data protocols.
package console

import (
	"bytes"
	"io"
	"log"
	"os"
	"sync"
	"time"
)

const TimeLayout = "2006-01-02T15:04:05.000Z07:00"

// Writer prefixes every line, including lines split over several streaming
// writes. It does not buffer partial lines, so interactive output stays live.
type Writer struct {
	mu      sync.Mutex
	out     io.Writer
	started bool
	now     func() time.Time
}

func NewWriter(out io.Writer) *Writer {
	if w, ok := out.(*Writer); ok {
		return w
	}
	return &Writer{out: out, now: time.Now}
}

func (w *Writer) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	written := 0
	for len(p) > 0 {
		if !w.started {
			prefix := "[" + w.now().Format(TimeLayout) + "] "
			n, err := io.WriteString(w.out, prefix)
			if err != nil {
				return written, err
			}
			if n != len(prefix) {
				return written, io.ErrShortWrite
			}
			w.started = true
		}
		end := bytes.IndexByte(p, '\n')
		if end < 0 {
			end = len(p)
		} else {
			end++
		}
		n, err := w.out.Write(p[:end])
		written += n
		if n > 0 && p[n-1] == '\n' {
			w.started = false
		}
		if err != nil {
			return written, err
		}
		if n != end {
			return written, io.ErrShortWrite
		}
		p = p[end:]
	}
	return written, nil
}

// ConfigureLog timestamps multiline standard-library log records as well.
// Call once at executable startup, before any background work begins.
func ConfigureLog() {
	log.SetFlags(0)
	log.SetOutput(NewWriter(os.Stderr))
}

// TimestampText decorates captured console chunks using their receipt time.
// Callers retain whether the preceding chunk ended at a line boundary.
func TimestampText(text string, at time.Time, lineStart bool) string {
	var out bytes.Buffer
	w := NewWriter(&out)
	w.started = !lineStart
	w.now = func() time.Time { return at }
	_, _ = w.Write([]byte(text))
	return out.String()
}
