// Package console timestamps human-readable output without changing data protocols.
package console

import (
	"bytes"
	"io"
	"log"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

const TimeLayout = "2006-01-02T15:04:05.000Z07:00"

type logSinkHolder struct {
	fn func(line string)
}

var globalLogSink atomic.Pointer[logSinkHolder]

// SetLogSink registers an optional callback invoked with each complete line emitted
// through ConfigureLog / standard log output. Pass nil to detach.
func SetLogSink(fn func(line string)) {
	if fn == nil {
		globalLogSink.Store(nil)
		return
	}
	globalLogSink.Store(&logSinkHolder{fn: fn})
}

// Writer prefixes every line, including lines split over several streaming
// writes. It does not buffer partial lines, so interactive output stays live.
type Writer struct {
	mu            sync.Mutex
	out           io.Writer
	started       bool
	inPromptBlock bool
	mirrorSink    bool
	sinkBuf       bytes.Buffer
	now           func() time.Time
}

func NewWriter(out io.Writer) *Writer {
	if w, ok := out.(*Writer); ok {
		return w
	}
	return &Writer{out: out, now: time.Now}
}

func (w *Writer) Write(p []byte) (int, error) {
	var completed []string
	w.mu.Lock()
	written := 0
	for len(p) > 0 {
		end := bytes.IndexByte(p, '\n')
		if end < 0 {
			end = len(p)
		} else {
			end++
		}
		line := p[:end]

		if !w.started {
			if bytes.Contains(line, []byte("[DISPATCHED PROMPT")) {
				// 提示词块起始行：首行打印时间戳，并开启 prompt 原始排版状态
				prefix := "[" + w.now().Format(TimeLayout) + "] "
				n, err := io.WriteString(w.out, prefix)
				if err != nil {
					w.mu.Unlock()
					return written, err
				}
				if n != len(prefix) {
					w.mu.Unlock()
					return written, io.ErrShortWrite
				}
				if w.mirrorSink {
					w.sinkBuf.WriteString(prefix)
				}
				w.inPromptBlock = true
			} else if w.inPromptBlock {
				// 检查是否遇到模型推理/执行器输出起始或结束边界
				if bytes.Contains(line, []byte("[MODEL OUTPUT START]")) ||
					bytes.Contains(line, []byte("[EXECUTOR OUTPUT START]")) ||
					bytes.Contains(line, []byte("[MODEL OUTPUT END]")) ||
					bytes.Contains(line, []byte("[EXECUTOR OUTPUT END]")) ||
					bytes.Contains(line, []byte("[MANAGER-BUILTIN ERROR]")) ||
					bytes.Contains(line, []byte("[ERROR]")) {
					w.inPromptBlock = false
					prefix := "[" + w.now().Format(TimeLayout) + "] "
					n, err := io.WriteString(w.out, prefix)
					if err != nil {
						w.mu.Unlock()
						return written, err
					}
					if n != len(prefix) {
						w.mu.Unlock()
						return written, io.ErrShortWrite
					}
					if w.mirrorSink {
						w.sinkBuf.WriteString(prefix)
					}
				}
				// 提示词正文行（角色设定、任务提示词、上下文 JSON、记忆快照）：
				// 保持纯净原始文本输出，不在每一行添加多余时间戳
			} else {
				prefix := "[" + w.now().Format(TimeLayout) + "] "
				n, err := io.WriteString(w.out, prefix)
				if err != nil {
					w.mu.Unlock()
					return written, err
				}
				if n != len(prefix) {
					w.mu.Unlock()
					return written, io.ErrShortWrite
				}
				if w.mirrorSink {
					w.sinkBuf.WriteString(prefix)
				}
			}
			w.started = true
		}

		n, err := w.out.Write(line)
		written += n
		if w.mirrorSink && n > 0 {
			w.sinkBuf.Write(line[:n])
		}
		if n > 0 && line[n-1] == '\n' {
			w.started = false
			if w.mirrorSink {
				completed = append(completed, w.sinkBuf.String())
				w.sinkBuf.Reset()
			}
		}
		if err != nil {
			w.mu.Unlock()
			return written, err
		}
		if n != end {
			w.mu.Unlock()
			return written, io.ErrShortWrite
		}
		p = p[end:]
	}
	w.mu.Unlock()

	if len(completed) > 0 {
		if holder := globalLogSink.Load(); holder != nil && holder.fn != nil {
			for _, ln := range completed {
				holder.fn(ln)
			}
		}
	}
	return written, nil
}

// ConfigureLog timestamps multiline standard-library log records as well.
// Call once at executable startup, before any background work begins.
func ConfigureLog() {
	log.SetFlags(0)
	w := NewWriter(os.Stderr)
	w.mirrorSink = true
	log.SetOutput(w)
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
