package manager

import (
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

const (
	executorTestProtocolTag       = "executor_test_v1"
	executorTestMaxActiveSessions = 64
	executorTestMaxPromptBytes    = 4096
	executorTestDefaultTimeoutSec = 60
	executorTestMinTimeoutSec     = 5
	executorTestMaxTimeoutSec     = 180
	executorTestMaxLiveBytes      = 64 * 1024
	executorTestPersistLiveBytes  = 16 * 1024
	executorTestPersistRespBytes  = 8 * 1024
	executorTestPersistErrorBytes = 2 * 1024
	executorTestQueueTimeout      = 25 * time.Second
	executorTestRunTimeoutMargin  = 20 * time.Second
	executorTestSessionRetention  = 10 * time.Minute
)

type runtimeExecutorTestSession struct {
	runtimeID  string
	executorID string
	request    model.RuntimeExecutorTestRequest
	result     model.RuntimeExecutorTestResult
	liveOutput strings.Builder
	updatedAt  time.Time
}

func truncateManagerTestUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

func isExecutorTestTerminalStatus(status string) bool {
	switch status {
	case "passed", "failed", "timeout", "canceled":
		return true
	default:
		return false
	}
}

func runtimeSupportsExecutorTest(rt model.DiagnosisRuntime) bool {
	if rt.HostCapability == nil || len(rt.HostCapability.ProtocolVersions) == 0 {
		return true
	}
	for _, v := range rt.HostCapability.ProtocolVersions {
		if strings.TrimSpace(v) == executorTestProtocolTag {
			return true
		}
	}
	return false
}

func cloneExecutorTestResult(res model.RuntimeExecutorTestResult) model.RuntimeExecutorTestResult {
	cp := res
	if len(res.Args) > 0 {
		cp.Args = append([]string(nil), res.Args...)
	}
	if len(res.Hints) > 0 {
		cp.Hints = append([]string(nil), res.Hints...)
	}
	// Do not leak full Agents manifest inside per-test status payloads.
	cp.Agents = nil
	return cp
}

func buildPersistedExecutorTestResult(res model.RuntimeExecutorTestResult) model.RuntimeExecutorTestResult {
	cp := cloneExecutorTestResult(res)
	cp.Prompt = truncateManagerTestUTF8(cp.Prompt, executorTestMaxPromptBytes)
	cp.Response = truncateManagerTestUTF8(cp.Response, executorTestPersistRespBytes)
	cp.LiveOutput = truncateManagerTestUTF8(cp.LiveOutput, executorTestPersistLiveBytes)
	cp.Error = truncateManagerTestUTF8(cp.Error, executorTestPersistErrorBytes)
	return cp
}

func (s *Server) snapshotSessionLocked(sess *runtimeExecutorTestSession) model.RuntimeExecutorTestResult {
	res := cloneExecutorTestResult(sess.result)
	if sess.liveOutput.Len() > 0 {
		res.LiveOutput = sess.liveOutput.String()
	}
	if res.Status == "running" && !res.StartedAt.IsZero() && res.DurationMs == 0 {
		res.DurationMs = time.Since(res.StartedAt).Milliseconds()
	}
	return res
}

// settleExpiredTestLocked transitions queued/running sessions past their watchdog deadline to timeout.
// Caller must hold s.executorTestMu.
func (s *Server) settleExpiredTestLocked(sess *runtimeExecutorTestSession, now time.Time) (changed bool, persisted model.RuntimeExecutorTestResult) {
	if sess == nil || isExecutorTestTerminalStatus(sess.result.Status) {
		return false, model.RuntimeExecutorTestResult{}
	}
	if sess.result.Status == "queued" && !sess.request.CreatedAt.IsZero() && now.Sub(sess.request.CreatedAt) > executorTestQueueTimeout {
		sess.result.Status = "timeout"
		sess.result.Success = false
		sess.result.Error = "等待客户端认领测试请求超时（节点可能正忙、离线或未启用控制通道）"
		sess.result.CompletedAt = now
		sess.result.DurationMs = now.Sub(sess.request.CreatedAt).Milliseconds()
		sess.updatedAt = now
		return true, buildPersistedExecutorTestResult(s.snapshotSessionLocked(sess))
	}
	if sess.result.Status == "running" && !sess.result.StartedAt.IsZero() {
		timeoutSec := sess.request.TimeoutSec
		if timeoutSec <= 0 {
			timeoutSec = executorTestDefaultTimeoutSec
		}
		if now.Sub(sess.result.StartedAt) > time.Duration(timeoutSec)*time.Second+executorTestRunTimeoutMargin {
			sess.result.Status = "timeout"
			sess.result.Success = false
			sess.result.Error = "等待客户端上报执行器测试结果超时"
			sess.result.CompletedAt = now
			sess.result.DurationMs = now.Sub(sess.result.StartedAt).Milliseconds()
			sess.updatedAt = now
			return true, buildPersistedExecutorTestResult(s.snapshotSessionLocked(sess))
		}
	}
	return false, model.RuntimeExecutorTestResult{}
}

func (s *Server) pruneExpiredExecutorTestsLocked(now time.Time) []model.RuntimeExecutorTestResult {
	var expired []model.RuntimeExecutorTestResult
	for id, sess := range s.executorTests {
		if changed, persisted := s.settleExpiredTestLocked(sess, now); changed {
			expired = append(expired, persisted)
		}
		if isExecutorTestTerminalStatus(sess.result.Status) && now.Sub(sess.updatedAt) > executorTestSessionRetention {
			delete(s.executorTests, id)
		}
	}
	return expired
}

func (s *Server) persistExecutorTestResults(updates []model.RuntimeExecutorTestResult, runtimeID string) {
	if len(updates) == 0 {
		return
	}
	s.diagnosisMu.Lock()
	defer s.diagnosisMu.Unlock()
	rt, err := s.store.GetDiagnosisRuntime(runtimeID)
	if err != nil {
		return
	}
	if rt.ExecutorTestResults == nil {
		rt.ExecutorTestResults = make(map[string]*model.RuntimeExecutorTestResult)
	}
	for i := range updates {
		cp := buildPersistedExecutorTestResult(updates[i])
		// Only overwrite when newer or same request.
		if cur, ok := rt.ExecutorTestResults[cp.ExecutorID]; ok && cur != nil && cur.RequestID != cp.RequestID {
			if !cur.CompletedAt.IsZero() && !cp.CompletedAt.IsZero() && cp.CompletedAt.Before(cur.CompletedAt) {
				continue
			}
		}
		rt.ExecutorTestResults[cp.ExecutorID] = &cp
	}
	_ = s.store.SaveDiagnosisRuntime(rt)
}

func (s *Server) hasPendingExecutorTest(runtimeID string) bool {
	if runtimeID == "" {
		return false
	}
	now := time.Now().UTC()
	s.executorTestMu.Lock()
	var expired []model.RuntimeExecutorTestResult
	found := false
	for _, sess := range s.executorTests {
		if sess.runtimeID != runtimeID {
			continue
		}
		if changed, persisted := s.settleExpiredTestLocked(sess, now); changed {
			expired = append(expired, persisted)
			continue
		}
		if sess.result.Status == "queued" {
			found = true
		}
	}
	s.executorTestMu.Unlock()
	if len(expired) > 0 {
		s.persistExecutorTestResults(expired, runtimeID)
	}
	return found
}

func (s *Server) activeExecutorTestFor(runtimeID, executorID string) *model.RuntimeExecutorTestResult {
	if runtimeID == "" || executorID == "" {
		return nil
	}
	now := time.Now().UTC()
	s.executorTestMu.Lock()
	var expired []model.RuntimeExecutorTestResult
	var active *model.RuntimeExecutorTestResult
	for _, sess := range s.executorTests {
		if sess.runtimeID != runtimeID || sess.executorID != executorID {
			continue
		}
		if changed, persisted := s.settleExpiredTestLocked(sess, now); changed {
			expired = append(expired, persisted)
			continue
		}
		if !isExecutorTestTerminalStatus(sess.result.Status) {
			snap := s.snapshotSessionLocked(sess)
			active = &snap
		}
	}
	s.executorTestMu.Unlock()
	if len(expired) > 0 {
		s.persistExecutorTestResults(expired, runtimeID)
	}
	return active
}

func findRuntimeExecutorCap(rt model.DiagnosisRuntime, executorID string) *model.DiagnosisCapability {
	for i := range rt.Agents {
		if rt.Agents[i].ID == executorID {
			cp := rt.Agents[i]
			return &cp
		}
	}
	return nil
}

func (s *Server) handleRuntimeExecutorTest(w http.ResponseWriter, r *http.Request, runtimeID, executorID string, subParts []string, u *model.User) {
	// POST /api/diagnosis/runtimes/:id/executors/:exec_id/test
	if len(subParts) == 0 {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		var body struct {
			Prompt     string `json:"prompt,omitempty"`
			TimeoutSec int    `json:"timeout_sec,omitempty"`
		}
		if r.Body != nil && r.ContentLength != 0 {
			if err := diagnosisDecode(w, r, &body); err != nil {
				diagnosisError(w, err)
				return
			}
		}
		prompt := strings.TrimSpace(body.Prompt)
		if len(prompt) > executorTestMaxPromptBytes {
			http.Error(w, fmt.Sprintf("测试提示词过长（上限 %d 字节）", executorTestMaxPromptBytes), http.StatusBadRequest)
			return
		}
		timeoutSec := body.TimeoutSec
		if timeoutSec <= 0 {
			timeoutSec = executorTestDefaultTimeoutSec
		}
		if timeoutSec < executorTestMinTimeoutSec || timeoutSec > executorTestMaxTimeoutSec {
			http.Error(w, fmt.Sprintf("测试超时时间需在 %d-%d 秒之间", executorTestMinTimeoutSec, executorTestMaxTimeoutSec), http.StatusBadRequest)
			return
		}

		s.diagnosisMu.Lock()
		rt, err := s.store.GetDiagnosisRuntime(runtimeID)
		s.diagnosisMu.Unlock()
		if err != nil {
			http.NotFound(w, r)
			return
		}
		now := time.Now().UTC()
		rt.Online = !rt.LastSeen.IsZero() && now.Sub(rt.LastSeen) <= 90*time.Second
		if !rt.Approved {
			http.Error(w, "运行环境尚未批准或已停用，无法发起执行器测试", http.StatusBadRequest)
			return
		}
		if !rt.Online {
			http.Error(w, "运行环境当前离线，无法发起执行器测试", http.StatusBadRequest)
			return
		}
		if !runtimeSupportsExecutorTest(rt) {
			http.Error(w, "该节点 agent-cli 版本暂不支持远程执行器测试 (executor_test_v1)，请先升级客户端", http.StatusBadRequest)
			return
		}
		target := findRuntimeExecutorCap(rt, executorID)
		if target == nil {
			http.Error(w, "未找到指定执行器: "+executorID, http.StatusNotFound)
			return
		}

		reqID := diagnosis.ID("exectest-")
		req := model.RuntimeExecutorTestRequest{
			RequestID:   reqID,
			ExecutorID:  executorID,
			Prompt:      prompt,
			TimeoutSec:  timeoutSec,
			RequestedBy: u.Username,
			CreatedAt:   now,
		}
		res := model.RuntimeExecutorTestResult{
			RequestID:   reqID,
			ExecutorID:  executorID,
			Kind:        target.Kind,
			Status:      "queued",
			Prompt:      prompt,
			RequestedBy: u.Username,
			CreatedAt:   now,
		}
		if target.Config != nil {
			res.Executable = target.Config.Command
			res.InputMode = target.Config.InputMode
			if len(target.Config.Args) > 0 {
				res.Args = append([]string(nil), target.Config.Args...)
			}
		}

		s.executorTestMu.Lock()
		if s.executorTests == nil {
			s.executorTests = make(map[string]*runtimeExecutorTestSession)
		}
		expiredAll := s.pruneExpiredExecutorTestsLocked(now)
		activeCount := 0
		var conflictID string
		for _, sess := range s.executorTests {
			if !isExecutorTestTerminalStatus(sess.result.Status) {
				activeCount++
				if sess.runtimeID == runtimeID && sess.executorID == executorID {
					conflictID = sess.request.RequestID
				}
			}
		}
		if conflictID != "" {
			s.executorTestMu.Unlock()
			if len(expiredAll) > 0 {
				s.persistExecutorTestResults(expiredAll, runtimeID)
			}
			http.Error(w, fmt.Sprintf("该执行器当前已有测试任务在运行 (%s)，请等待完成或先取消", conflictID), http.StatusConflict)
			return
		}
		if activeCount >= executorTestMaxActiveSessions {
			s.executorTestMu.Unlock()
			if len(expiredAll) > 0 {
				s.persistExecutorTestResults(expiredAll, runtimeID)
			}
			http.Error(w, "当前并发执行器测试任务过多，请稍后重试", http.StatusTooManyRequests)
			return
		}
		s.executorTests[reqID] = &runtimeExecutorTestSession{
			runtimeID:  runtimeID,
			executorID: executorID,
			request:    req,
			result:     res,
			updatedAt:  now,
		}
		s.executorTestMu.Unlock()

		for _, exp := range expiredAll {
			s.persistExecutorTestResults([]model.RuntimeExecutorTestResult{exp}, runtimeID)
		}

		s.pushExecutorTest(rt.ID, reqID, executorID)
		s.notifyTaskAvailable()

		s.RecordAuditLog(r, u, "diagnosis", "test_runtime_executor", rt.ID+"/"+executorID, "运行环境执行器测试", fmt.Sprintf("发起执行器在线测试: runtime=%s, executor=%s, request=%s, timeout=%ds", rt.Name, executorID, reqID, timeoutSec), "success", "", 0)

		diagnosisJSON(w, http.StatusOK, map[string]interface{}{
			"status":     "queued",
			"request_id": reqID,
			"test":       cloneExecutorTestResult(res),
		})
		return
	}

	// GET /api/diagnosis/runtimes/:id/executors/:exec_id/test/:request_id
	if len(subParts) == 1 {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		reqID := subParts[0]
		now := time.Now().UTC()

		s.executorTestMu.Lock()
		sess := s.executorTests[reqID]
		var found bool
		var snap model.RuntimeExecutorTestResult
		var expired []model.RuntimeExecutorTestResult
		if sess != nil && sess.runtimeID == runtimeID && sess.executorID == executorID {
			if changed, persisted := s.settleExpiredTestLocked(sess, now); changed {
				expired = append(expired, persisted)
			}
			snap = s.snapshotSessionLocked(sess)
			found = true
		}
		s.executorTestMu.Unlock()

		if len(expired) > 0 {
			s.persistExecutorTestResults(expired, runtimeID)
		}

		s.diagnosisMu.Lock()
		rt, rtErr := s.store.GetDiagnosisRuntime(runtimeID)
		s.diagnosisMu.Unlock()

		if !found {
			if rtErr == nil && rt.ExecutorTestResults != nil {
				if saved := rt.ExecutorTestResults[executorID]; saved != nil && saved.RequestID == reqID {
					snap = cloneExecutorTestResult(*saved)
					found = true
				}
			}
		}
		if !found {
			http.Error(w, "未找到对应的执行器测试任务", http.StatusNotFound)
			return
		}
		resp := map[string]interface{}{
			"test": snap,
		}
		if rtErr == nil {
			resp["executor"] = findRuntimeExecutorCap(rt, executorID)
		}
		diagnosisJSON(w, http.StatusOK, resp)
		return
	}

	// POST /api/diagnosis/runtimes/:id/executors/:exec_id/test/:request_id/cancel
	if len(subParts) == 2 && subParts[1] == "cancel" {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		reqID := subParts[0]
		now := time.Now().UTC()

		s.executorTestMu.Lock()
		sess := s.executorTests[reqID]
		var found bool
		var didCancel bool
		var snap model.RuntimeExecutorTestResult
		var persisted model.RuntimeExecutorTestResult
		if sess != nil && sess.runtimeID == runtimeID && sess.executorID == executorID {
			found = true
			if !isExecutorTestTerminalStatus(sess.result.Status) {
				sess.result.Status = "canceled"
				sess.result.Success = false
				sess.result.Error = "测试已被用户手动取消"
				sess.result.CompletedAt = now
				if !sess.result.StartedAt.IsZero() {
					sess.result.DurationMs = now.Sub(sess.result.StartedAt).Milliseconds()
				} else if !sess.request.CreatedAt.IsZero() {
					sess.result.DurationMs = now.Sub(sess.request.CreatedAt).Milliseconds()
				}
				sess.updatedAt = now
				didCancel = true
				persisted = buildPersistedExecutorTestResult(s.snapshotSessionLocked(sess))
			}
			snap = s.snapshotSessionLocked(sess)
		}
		s.executorTestMu.Unlock()

		if !found {
			s.diagnosisMu.Lock()
			rt, rtErr := s.store.GetDiagnosisRuntime(runtimeID)
			s.diagnosisMu.Unlock()
			if rtErr == nil && rt.ExecutorTestResults != nil {
				if saved := rt.ExecutorTestResults[executorID]; saved != nil && saved.RequestID == reqID {
					diagnosisJSON(w, http.StatusOK, map[string]interface{}{
						"status": saved.Status,
						"test":   cloneExecutorTestResult(*saved),
					})
					return
				}
			}
			http.Error(w, "未找到对应的执行器测试任务", http.StatusNotFound)
			return
		}

		if didCancel {
			s.persistExecutorTestResults([]model.RuntimeExecutorTestResult{persisted}, runtimeID)
			s.pushExecutorTestCancel(runtimeID, reqID, executorID)
			s.RecordAuditLog(r, u, "diagnosis", "cancel_runtime_executor_test", runtimeID+"/"+executorID, "运行环境执行器测试", fmt.Sprintf("取消执行器在线测试: runtime=%s, executor=%s, request=%s", runtimeID, executorID, reqID), "success", "", 0)
		}
		diagnosisJSON(w, http.StatusOK, map[string]interface{}{
			"status": snap.Status,
			"test":   snap,
		})
		return
	}

	http.NotFound(w, r)
}

func (s *Server) handleClientExecutorTestClaim(w http.ResponseWriter, r *http.Request, rt model.DiagnosisRuntime) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	now := time.Now().UTC()
	s.executorTestMu.Lock()
	var expired []model.RuntimeExecutorTestResult
	var chosen *runtimeExecutorTestSession
	for _, sess := range s.executorTests {
		if sess.runtimeID != rt.ID {
			continue
		}
		if changed, persisted := s.settleExpiredTestLocked(sess, now); changed {
			expired = append(expired, persisted)
			continue
		}
		if sess.result.Status == "queued" {
			if chosen == nil || sess.request.CreatedAt.Before(chosen.request.CreatedAt) {
				chosen = sess
			}
		}
	}
	var req *model.RuntimeExecutorTestRequest
	if chosen != nil {
		chosen.result.Status = "running"
		chosen.result.StartedAt = now
		chosen.updatedAt = now
		cp := chosen.request
		req = &cp
	}
	s.executorTestMu.Unlock()

	if len(expired) > 0 {
		s.persistExecutorTestResults(expired, rt.ID)
	}
	diagnosisJSON(w, http.StatusOK, req)
}

func (s *Server) handleClientExecutorTestChunk(w http.ResponseWriter, r *http.Request, rt model.DiagnosisRuntime) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		RequestID string `json:"request_id"`
		Chunk     string `json:"chunk"`
	}
	if err := diagnosisDecode(w, r, &body); err != nil {
		diagnosisError(w, err)
		return
	}
	if body.RequestID == "" {
		http.Error(w, "missing request_id", http.StatusBadRequest)
		return
	}
	now := time.Now().UTC()
	s.executorTestMu.Lock()
	sess := s.executorTests[body.RequestID]
	if sess == nil || sess.runtimeID != rt.ID {
		s.executorTestMu.Unlock()
		http.Error(w, "executor test session not found", http.StatusGone)
		return
	}
	if sess.result.Status == "canceled" {
		s.executorTestMu.Unlock()
		http.Error(w, "executor test canceled", http.StatusConflict)
		return
	}
	if isExecutorTestTerminalStatus(sess.result.Status) {
		s.executorTestMu.Unlock()
		http.Error(w, "executor test already finished", http.StatusConflict)
		return
	}
	if body.Chunk != "" {
		remaining := executorTestMaxLiveBytes - sess.liveOutput.Len()
		if remaining > 0 {
			sess.liveOutput.WriteString(truncateManagerTestUTF8(body.Chunk, remaining))
		}
	}
	sess.updatedAt = now
	s.executorTestMu.Unlock()
	diagnosisJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleClientExecutorTestReport(w http.ResponseWriter, r *http.Request, rt model.DiagnosisRuntime) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var report model.RuntimeExecutorTestResult
	if err := diagnosisDecodeLimit(w, r, &report, 512<<10); err != nil {
		diagnosisError(w, err)
		return
	}
	if report.RequestID == "" || report.ExecutorID == "" {
		http.Error(w, "missing request_id or executor_id", http.StatusBadRequest)
		return
	}
	now := time.Now().UTC()
	if report.CompletedAt.IsZero() {
		report.CompletedAt = now
	}
	if !isExecutorTestTerminalStatus(report.Status) {
		if report.Success {
			report.Status = "passed"
		} else {
			report.Status = "failed"
		}
	}

	var persisted model.RuntimeExecutorTestResult
	s.executorTestMu.Lock()
	sess := s.executorTests[report.RequestID]
	if sess != nil && sess.runtimeID == rt.ID {
		if sess.result.Status == "canceled" {
			// Preserve explicit user cancellation instead of overwriting with failed/canceled race.
			if sess.liveOutput.Len() == 0 && report.LiveOutput != "" {
				sess.liveOutput.WriteString(truncateManagerTestUTF8(report.LiveOutput, executorTestMaxLiveBytes))
			}
			sess.updatedAt = now
			persisted = buildPersistedExecutorTestResult(s.snapshotSessionLocked(sess))
		} else {
			if report.LiveOutput == "" && sess.liveOutput.Len() > 0 {
				report.LiveOutput = sess.liveOutput.String()
			} else if report.LiveOutput != "" {
				sess.liveOutput.Reset()
				sess.liveOutput.WriteString(truncateManagerTestUTF8(report.LiveOutput, executorTestMaxLiveBytes))
			}
			if report.RequestedBy == "" {
				report.RequestedBy = sess.result.RequestedBy
			}
			if report.CreatedAt.IsZero() {
				report.CreatedAt = sess.request.CreatedAt
			}
			if report.StartedAt.IsZero() {
				report.StartedAt = sess.result.StartedAt
			}
			if report.Prompt == "" {
				report.Prompt = sess.request.Prompt
			}
			sess.result = cloneExecutorTestResult(report)
			sess.updatedAt = now
			persisted = buildPersistedExecutorTestResult(s.snapshotSessionLocked(sess))
		}
	} else {
		persisted = buildPersistedExecutorTestResult(report)
	}
	s.executorTestMu.Unlock()

	s.diagnosisMu.Lock()
	latest, err := s.store.GetDiagnosisRuntime(rt.ID)
	if err != nil {
		latest = rt
	}
	if len(report.Agents) > 0 {
		latest.Agents = report.Agents
		// Clean up persisted test entries for executors that no longer exist.
		validIDs := make(map[string]bool, len(report.Agents))
		for _, a := range report.Agents {
			validIDs[a.ID] = true
		}
		for k := range latest.ExecutorTestResults {
			if !validIDs[k] {
				delete(latest.ExecutorTestResults, k)
			}
		}
	}
	if latest.ExecutorTestResults == nil {
		latest.ExecutorTestResults = make(map[string]*model.RuntimeExecutorTestResult)
	}
	cp := persisted
	latest.ExecutorTestResults[cp.ExecutorID] = &cp
	latest.LastSeen = now
	saveErr := s.store.SaveDiagnosisRuntime(latest)
	s.diagnosisMu.Unlock()
	if saveErr != nil {
		diagnosisError(w, saveErr)
		return
	}
	diagnosisJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}
