package manager

import (
	"encoding/json"
	"net/http"
	"time"

	"dist-log-analyzer/internal/model"
)

type runtimeControlEvent struct {
	Type       string `json:"type"` // "task.available" | "run.cancel" | "executor.test" | "executor.test.cancel"
	RuntimeID  string `json:"runtime_id,omitempty"`
	JobID      string `json:"job_id,omitempty"`
	RunID      string `json:"run_id,omitempty"`
	RequestID  string `json:"request_id,omitempty"`
	ExecutorID string `json:"executor_id,omitempty"`
	Reason     string `json:"reason,omitempty"`
}

func (s *Server) subscribeRuntimeControl(runtimeID string) (<-chan runtimeControlEvent, func()) {
	ch := make(chan runtimeControlEvent, 16)
	s.runtimeStreamsMu.Lock()
	if s.runtimeStreams == nil {
		s.runtimeStreams = make(map[string]map[chan runtimeControlEvent]struct{})
	}
	subs := s.runtimeStreams[runtimeID]
	if subs == nil {
		subs = make(map[chan runtimeControlEvent]struct{})
		s.runtimeStreams[runtimeID] = subs
	}
	subs[ch] = struct{}{}
	s.runtimeStreamsMu.Unlock()

	unsub := func() {
		s.runtimeStreamsMu.Lock()
		if cur := s.runtimeStreams[runtimeID]; cur != nil {
			delete(cur, ch)
			if len(cur) == 0 {
				delete(s.runtimeStreams, runtimeID)
			}
		}
		s.runtimeStreamsMu.Unlock()
	}
	return ch, unsub
}

func (s *Server) notifyRuntimeControl(runtimeID string, ev runtimeControlEvent) {
	if runtimeID == "" {
		return
	}
	ev.RuntimeID = runtimeID
	s.runtimeStreamsMu.Lock()
	subs := s.runtimeStreams[runtimeID]
	for ch := range subs {
		select {
		case ch <- ev:
		default:
		}
	}
	s.runtimeStreamsMu.Unlock()
}

const taskBroadcastCoalesceWindow = 100 * time.Millisecond

func (s *Server) flushBroadcastTaskAvailableLocked() {
	ev := runtimeControlEvent{Type: "task.available"}
	s.runtimeStreamsMu.Lock()
	for rtID, subs := range s.runtimeStreams {
		ev.RuntimeID = rtID
		for ch := range subs {
			select {
			case ch <- ev:
			default:
			}
		}
	}
	s.runtimeStreamsMu.Unlock()
}

func (s *Server) broadcastTaskAvailableToRuntimes(targetRuntimeIDs []string) {
	if len(targetRuntimeIDs) == 0 {
		nowNano := time.Now().UnixNano()
		last := s.lastTaskBroadcastNano.Load()
		if last != 0 && time.Duration(nowNano-last) < taskBroadcastCoalesceWindow {
			if s.taskBroadcastPending.CompareAndSwap(false, true) {
				wait := taskBroadcastCoalesceWindow - time.Duration(nowNano-last)
				if wait < 5*time.Millisecond {
					wait = 5 * time.Millisecond
				}
				time.AfterFunc(wait, func() {
					s.taskBroadcastPending.Store(false)
					s.lastTaskBroadcastNano.Store(time.Now().UnixNano())
					s.flushBroadcastTaskAvailableLocked()
				})
			}
			return
		}
		s.lastTaskBroadcastNano.Store(nowNano)
		s.flushBroadcastTaskAvailableLocked()
		return
	}
	ev := runtimeControlEvent{Type: "task.available"}
	s.runtimeStreamsMu.Lock()
	for _, rtID := range targetRuntimeIDs {
		ev.RuntimeID = rtID
		for ch := range s.runtimeStreams[rtID] {
			select {
			case ch <- ev:
			default:
			}
		}
	}
	s.runtimeStreamsMu.Unlock()
}

func (s *Server) pushRunCancel(runtimeID, jobID, runID, reason string) {
	if runtimeID == "" || runID == "" {
		return
	}
	s.notifyRuntimeControl(runtimeID, runtimeControlEvent{
		Type:   "run.cancel",
		JobID:  jobID,
		RunID:  runID,
		Reason: reason,
	})
}

func (s *Server) pushExecutorTest(runtimeID, requestID, executorID string) {
	if runtimeID == "" || requestID == "" {
		return
	}
	s.notifyRuntimeControl(runtimeID, runtimeControlEvent{
		Type:       "executor.test",
		RequestID:  requestID,
		ExecutorID: executorID,
	})
}

func (s *Server) pushExecutorTestCancel(runtimeID, requestID, executorID string) {
	if runtimeID == "" || requestID == "" {
		return
	}
	s.notifyRuntimeControl(runtimeID, runtimeControlEvent{
		Type:       "executor.test.cancel",
		RequestID:  requestID,
		ExecutorID: executorID,
	})
}

func (s *Server) pushSkillBuild(runtimeID, requestID, executorID string) {
	if runtimeID == "" || requestID == "" {
		return
	}
	s.notifyRuntimeControl(runtimeID, runtimeControlEvent{
		Type:       "skill.build",
		RequestID:  requestID,
		ExecutorID: executorID,
	})
}

func (s *Server) pushSkillBuildCancel(runtimeID, requestID, executorID string) {
	if runtimeID == "" || requestID == "" {
		return
	}
	s.notifyRuntimeControl(runtimeID, runtimeControlEvent{
		Type:       "skill.build.cancel",
		RequestID:  requestID,
		ExecutorID: executorID,
	})
}

func (s *Server) pushCancelledRunsDiff(before, after *model.DiagnosisJob, reason string) {
	if before == nil || after == nil {
		return
	}
	runningBefore := make(map[string]string)
	for _, r := range before.Runs {
		if r.Status == "running" && r.RuntimeID != "" {
			runningBefore[r.ID] = r.RuntimeID
		}
	}
	if len(runningBefore) == 0 {
		return
	}
	for _, r := range after.Runs {
		if rtID, wasRunning := runningBefore[r.ID]; wasRunning && r.Status == "cancelled" {
			s.pushRunCancel(rtID, after.ID, r.ID, reason)
		}
	}
}

func (s *Server) handleDiagnosisControlStream(w http.ResponseWriter, r *http.Request, rt model.DiagnosisRuntime) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	ch, unsub := s.subscribeRuntimeControl(rt.ID)
	defer unsub()

	_, _ = w.Write([]byte(": connected\n\n"))
	flusher.Flush()

	heartbeat := time.NewTicker(25 * time.Second)
	defer heartbeat.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-s.ServerContext().Done():
			return
		case <-heartbeat.C:
			if _, err := w.Write([]byte(": keepalive\n\n")); err != nil {
				return
			}
			flusher.Flush()
		case ev := <-ch:
			data, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			if _, err := w.Write([]byte("event: " + ev.Type + "\ndata: " + string(data) + "\n\n")); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}
