package diagnosisclient

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

func TestCompletionValidationErrorBoundedAndRedacted(t *testing.T) {
	const token = "rt-key-private-test-credential"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, "claims must cite platform evidence "+token+strings.Repeat("x", 4000))
	}))
	defer srv.Close()
	c := Client{ManagerURL: srv.URL, Token: token}
	err := c.call(context.Background(), "complete", map[string]string{}, nil)
	if err == nil || !strings.Contains(err.Error(), "claims must cite platform evidence") ||
		!strings.Contains(err.Error(), "[REDACTED]") || strings.Contains(err.Error(), token) || len(err.Error()) > 2100 {
		t.Fatalf("unexpected validation diagnostic: %v", err)
	}
	// Other operations retain their existing error surface.
	err = c.call(context.Background(), "claim", map[string]string{}, nil)
	if err == nil || err.Error() != "manager claim returned HTTP 400" {
		t.Fatalf("unexpected claim diagnostic: %v", err)
	}
}

func TestCompletionValidationCorrectionIsBoundedAndScoped(t *testing.T) {
	for _, tc := range []struct {
		name                                       string
		status, rejections, wantComplete, wantFail int32
	}{
		{"correct rejected finding", 400, 1, 2, 0},
		{"stop after three invalid findings", 400, 9, 3, 1},
		{"do not retry lease conflict", 409, 9, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var submissions, modelCalls, failures atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/complete"):
					if submissions.Add(1) <= tc.rejections {
						http.Error(w, "claim cites unauthorized evidence ev-foreign", int(tc.status))
					} else {
						fmt.Fprint(w, `{}`)
					}
				case strings.HasSuffix(r.URL.Path, "/fail"):
					failures.Add(1)
					fmt.Fprint(w, `{}`)
				case strings.HasSuffix(r.URL.Path, "/heartbeat"):
					fmt.Fprint(w, `{}`)
				default:
					if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
						fmt.Fprint(w, `{}`)
						return
					}
					body, _ := io.ReadAll(r.Body)
					if modelCalls.Add(1) > 1 && (!strings.Contains(string(body), "Previous finding rejected") || !strings.Contains(string(body), "do not expand your file scope")) {
						t.Error("correction omitted validation reason or evidence scope")
					}
					answer := `{"result":{"summary":"need further evidence","verdict":"insufficient","unknowns":["missing request correlation"],"memory":"reviewed evidence"}}`
					data, _ := json.Marshal(map[string]any{"choices": []map[string]any{{"delta": map[string]string{"content": answer}}}})
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", data)
				}
			}))
			defer srv.Close()
			c := Client{ManagerURL: srv.URL, Token: "runtime", WorkDir: t.TempDir(),
				Executors: []Executor{{ID: "api", Kind: "api", Model: model.AIConfig{Enabled: true, Provider: "ollama", BaseURL: srv.URL, Model: "mock"}}}}
			task := diagnosis.Task{JobID: "job", Issue: model.DiagnosisIssue{ID: "issue", Kind: "component", Component: "network"},
				Run:   model.DiagnosisRun{ID: "run", Deadline: time.Now().Add(time.Minute)},
				Agent: model.DiagnosisAgent{ID: "network", Executor: "remote", ExecutorID: "api"}}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			c.execute(ctx, task)
			if submissions.Load() != tc.wantComplete || modelCalls.Load() != tc.wantComplete || failures.Load() != tc.wantFail {
				t.Fatalf("submissions=%d models=%d failures=%d", submissions.Load(), modelCalls.Load(), failures.Load())
			}
		})
	}
}

func TestToolErrorPreservedAndRedacted(t *testing.T) {
	const token = "rt-key-private-tool-credential"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, "tool unavailable for this squad stage; select an archive "+token)
	}))
	defer srv.Close()
	c := Client{ManagerURL: srv.URL, Token: token}
	err := c.call(context.Background(), "tool", map[string]string{}, nil)
	if err == nil || !strings.Contains(err.Error(), "manager tool returned HTTP 400: tool unavailable for this squad stage") ||
		!strings.Contains(err.Error(), "[REDACTED]") || strings.Contains(err.Error(), token) {
		t.Fatalf("unexpected tool diagnostic: %v", err)
	}
}

func TestSquadCompletionValidationCorrectionGuidesRectification(t *testing.T) {
	var submissions, modelCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/complete"):
			if submissions.Add(1) == 1 {
				http.Error(w, "验收项 C1 未通过，必须补充验证、修复或请求人工处理", http.StatusBadRequest)
			} else {
				fmt.Fprint(w, `{}`)
			}
		case strings.HasSuffix(r.URL.Path, "/heartbeat"):
			fmt.Fprint(w, `{}`)
		default:
			if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
				fmt.Fprint(w, `{}`)
				return
			}
			body, _ := io.ReadAll(r.Body)
			if modelCalls.Add(1) > 1 {
				if !strings.Contains(string(body), "小队流程校验驳回") || !strings.Contains(string(body), "workflow_action='dispatch'") {
					t.Errorf("correction omitted squad dispatch guidance: %s", string(body))
				}
			}
			answer := `{"result":{"summary":"整改任务分派","workflow_action":"dispatch","assignments":[{"request_id":"fix-1","agent_id":"worker","title":"修复","instructions":"修复问题"}],"memory":"已分派整改"}}`
			data, _ := json.Marshal(map[string]any{"choices": []map[string]any{{"delta": map[string]string{"content": answer}}}})
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", data)
		}
	}))
	defer srv.Close()
	c := Client{ManagerURL: srv.URL, Token: "runtime", WorkDir: t.TempDir(),
		Executors: []Executor{{ID: "api", Kind: "api", Model: model.AIConfig{Enabled: true, Provider: "ollama", BaseURL: srv.URL, Model: "mock", ContextWindow: 32768}}}}
	task := diagnosis.Task{Kind: "squad", JobID: "job", Issue: model.DiagnosisIssue{ID: "issue-lead", Kind: "squad_leader"},
		Run:   model.DiagnosisRun{ID: "run-lead", Deadline: time.Now().Add(time.Minute)},
		Agent: model.DiagnosisAgent{ID: "leader", Executor: "remote", ExecutorID: "api"}}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c.execute(ctx, task)
	if submissions.Load() != 2 || modelCalls.Load() != 2 {
		t.Fatalf("submissions=%d models=%d", submissions.Load(), modelCalls.Load())
	}
}

func TestSquadFirstTurnPlanValidationCorrectionGuidesPlan(t *testing.T) {
	var submissions, modelCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/complete"):
			if submissions.Add(1) == 1 {
				http.Error(w, "首次执行必须使用 plan 生成 1..12 条验收标准，不能直接分派或完成", http.StatusBadRequest)
			} else {
				fmt.Fprint(w, `{"ok":true}`)
			}
		case strings.HasSuffix(r.URL.Path, "/heartbeat"):
			fmt.Fprint(w, `{}`)
		default:
			if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
				fmt.Fprint(w, `{}`)
				return
			}
			callIdx := modelCalls.Add(1)
			body, _ := io.ReadAll(r.Body)
			var answer string
			if callIdx == 1 {
				answer = `{"result":{"summary":"直接分派分析","workflow_action":"dispatch","assignments":[{"request_id":"sub-1","agent_id":"worker","title":"分析","instructions":"分析存储"}],"memory":"已分派"}}`
			} else {
				bodyStr := string(body)
				if !strings.Contains(bodyStr, "首次执行必须使用 plan") {
					t.Errorf("expected rejection reason in prompt, got: %s", bodyStr)
				}
				if !strings.Contains(bodyStr, "【首轮强制规划约束】") || !strings.Contains(bodyStr, "workflow_action='plan'") {
					t.Errorf("expected first turn plan constraint in correction prompt, got: %s", bodyStr)
				}
				if strings.Contains(bodyStr, "请使用 workflow_action='dispatch' 分派整改") {
					t.Errorf("first turn correction must not inject dispatch guidance: %s", bodyStr)
				}
				answer = `{"result":{"summary":"制定验收标准","workflow_action":"plan","acceptance_criteria":[{"id":"C1","description":"确认容量指标","verification":"检查容量计算"}],"memory":"已规划标准"}}`
			}
			data, _ := json.Marshal(map[string]any{"choices": []map[string]any{{"delta": map[string]string{"content": answer}}}})
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", data)
		}
	}))
	defer srv.Close()
	c := Client{ManagerURL: srv.URL, Token: "runtime", WorkDir: t.TempDir(),
		Executors: []Executor{{ID: "api", Kind: "api", Model: model.AIConfig{Enabled: true, Provider: "ollama", BaseURL: srv.URL, Model: "mock", ContextWindow: 32768}}}}
	task := diagnosis.Task{Kind: "squad", JobID: "job-plan-1", Issue: model.DiagnosisIssue{ID: "issue-lead-1", Kind: "squad_leader"},
		Run:   model.DiagnosisRun{ID: "run-lead-1", Deadline: time.Now().Add(time.Minute)},
		Agent: model.DiagnosisAgent{ID: "leader", Executor: "remote", ExecutorID: "api"}}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c.execute(ctx, task)
	if submissions.Load() != 2 || modelCalls.Load() != 2 {
		t.Fatalf("submissions=%d models=%d", submissions.Load(), modelCalls.Load())
	}
}

func TestSquadMemberCompletionValidationCorrectionGuidesMemberComplete(t *testing.T) {
	var submissions, modelCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/complete"):
			if submissions.Add(1) == 1 {
				http.Error(w, "只有队长可以生成标准或提交任务验收", http.StatusBadRequest)
			} else {
				fmt.Fprint(w, `{"ok":true}`)
			}
		case strings.HasSuffix(r.URL.Path, "/heartbeat"):
			fmt.Fprint(w, `{}`)
		default:
			if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
				fmt.Fprint(w, `{}`)
				return
			}
			callIdx := modelCalls.Add(1)
			body, _ := io.ReadAll(r.Body)
			var answer string
			if callIdx == 1 {
				// Member mistakenly includes acceptance checks
				answer = `{"result":{"summary":"成员排查完成","workflow_action":"complete","acceptance_checks":[{"criterion_id":"C1","status":"passed","reason":"ok"}],"report":"分析报告","memory":"已完成"}}`
			} else {
				bodyStr := string(body)
				if !strings.Contains(bodyStr, "只有队长可以生成标准或提交任务验收") {
					t.Errorf("expected rejection reason in prompt, got: %s", bodyStr)
				}
				if !strings.Contains(bodyStr, "【队员整改引导】") || !strings.Contains(bodyStr, "workflow_action='complete'") {
					t.Errorf("expected member correction guide in prompt, got: %s", bodyStr)
				}
				if strings.Contains(bodyStr, "请使用 workflow_action='dispatch' 分派整改") {
					t.Errorf("member correction must NEVER inject dispatch guidance: %s", bodyStr)
				}
				answer = `{"result":{"summary":"成员排查完成","workflow_action":"complete","report":"分析报告","memory":"已完成"}}`
			}
			data, _ := json.Marshal(map[string]any{"choices": []map[string]any{{"delta": map[string]string{"content": answer}}}})
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", data)
		}
	}))
	defer srv.Close()
	c := Client{ManagerURL: srv.URL, Token: "runtime", WorkDir: t.TempDir(),
		Executors: []Executor{{ID: "api", Kind: "api", Model: model.AIConfig{Enabled: true, Provider: "ollama", BaseURL: srv.URL, Model: "mock", ContextWindow: 32768}}}}
	task := diagnosis.Task{Kind: "squad", JobID: "job-member-1", Issue: model.DiagnosisIssue{ID: "issue-worker-1", Kind: "squad_member"},
		Run:   model.DiagnosisRun{ID: "run-worker-1", Deadline: time.Now().Add(time.Minute)},
		Agent: model.DiagnosisAgent{ID: "worker", Executor: "remote", ExecutorID: "api"}}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c.execute(ctx, task)
	if submissions.Load() != 2 || modelCalls.Load() != 2 {
		t.Fatalf("submissions=%d models=%d", submissions.Load(), modelCalls.Load())
	}
}

func TestSquadFailureAttributionChainPreserved(t *testing.T) {
	var submissions atomic.Int32
	var failReported atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/complete"):
			if submissions.Add(1) < 3 {
				http.Error(w, "验收项 C5 未通过，必须补充验证、修复或请求人工处理", http.StatusBadRequest)
			} else {
				http.Error(w, `workflow_action 必须为 plan、complete、dispatch 或 blocked（实际值: "invalid"）`, http.StatusBadRequest)
			}
		case strings.HasSuffix(r.URL.Path, "/fail"):
			body, _ := io.ReadAll(r.Body)
			failReported.Store(string(body))
			fmt.Fprint(w, `{"ok":true}`)
		case strings.HasSuffix(r.URL.Path, "/heartbeat"):
			fmt.Fprint(w, `{}`)
		case strings.HasSuffix(r.URL.Path, "/problem"):
			fmt.Fprint(w, `{}`)
		default:
			if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
				fmt.Fprint(w, `{}`)
				return
			}
			answer := `{"result":{"summary":"结果","workflow_action":"complete","memory":"ok"}}`
			data, _ := json.Marshal(map[string]any{"choices": []map[string]any{{"delta": map[string]string{"content": answer}}}})
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", data)
		}
	}))
	defer srv.Close()
	c := Client{ManagerURL: srv.URL, Token: "runtime", WorkDir: t.TempDir(),
		Executors: []Executor{{ID: "api", Kind: "api", Model: model.AIConfig{Enabled: true, Provider: "ollama", BaseURL: srv.URL, Model: "mock", ContextWindow: 32768}}}}
	task := diagnosis.Task{Kind: "squad", JobID: "job-attr-1", Issue: model.DiagnosisIssue{ID: "issue-lead-1", Kind: "squad_leader"},
		Run:   model.DiagnosisRun{ID: "run-lead-1", Deadline: time.Now().Add(time.Minute)},
		Agent: model.DiagnosisAgent{ID: "leader", Executor: "remote", ExecutorID: "api"}}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c.execute(ctx, task)

	reported, _ := failReported.Load().(string)
	if !strings.Contains(reported, "前序阶段曾被校验驳回") || !strings.Contains(reported, "验收项 C5 未通过") {
		t.Fatalf("expected fail report to preserve validation attribution, got: %s", reported)
	}
}

func TestSquadValidationRetryDynamicCriteriaAndNoAccumulation(t *testing.T) {
	var submissions, modelCalls atomic.Int32
	var capturedBodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/complete"):
			call := submissions.Add(1)
			if call == 1 {
				http.Error(w, "反幻觉门禁拦截：验收项 SPEC_A 未提供物理日志证据", http.StatusBadRequest)
			} else if call == 2 {
				http.Error(w, "阶段交付报告已在平台完整记录（详见任务上下文及 task.squad.tasks）。严禁因报告截断返回 blocked 中断任务！", http.StatusBadRequest)
			} else {
				fmt.Fprint(w, `{"ok":true}`)
			}
		case strings.HasSuffix(r.URL.Path, "/heartbeat"):
			fmt.Fprint(w, `{}`)
		default:
			if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
				fmt.Fprint(w, `{}`)
				return
			}
			body, _ := io.ReadAll(r.Body)
			capturedBodies = append(capturedBodies, string(body))
			callIdx := modelCalls.Add(1)
			var answer string
			if callIdx == 1 {
				answer = `{"result":{"summary":"未核实证据","workflow_action":"complete","memory":"ok","acceptance_checks":[{"criterion_id":"SPEC_A","status":"passed","reason":"ok"}]}}`
			} else if callIdx == 2 {
				answer = `{"result":{"summary":"阶段未补充证据","workflow_action":"complete","memory":"partial","acceptance_checks":[{"criterion_id":"SPEC_A","status":"passed","reason":"partial"}]}}`
			} else {
				answer = `{"result":{"summary":"完成核对","workflow_action":"complete","memory":"done","acceptance_checks":[{"criterion_id":"SPEC_A","status":"passed","reason":"ok"}]}}`
			}
			data, _ := json.Marshal(map[string]any{"choices": []map[string]any{{"delta": map[string]string{"content": answer}}}})
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", data)
		}
	}))
	defer srv.Close()

	c := Client{ManagerURL: srv.URL, Token: "runtime", WorkDir: t.TempDir(),
		Executors: []Executor{{ID: "api", Kind: "api", Model: model.AIConfig{Enabled: true, Provider: "ollama", BaseURL: srv.URL, Model: "mock", ContextWindow: 32768}}}}
	task := diagnosis.Task{
		Kind:  "squad",
		JobID: "job-dyn-crit",
		Issue: model.DiagnosisIssue{ID: "issue-lead-dyn", Kind: "squad_leader"},
		Run:   model.DiagnosisRun{ID: "run-lead-dyn", Deadline: time.Now().Add(time.Minute)},
		Agent: model.DiagnosisAgent{ID: "leader", Executor: "remote", ExecutorID: "api", Instructions: "ORIGINAL_BASE_INSTRUCTIONS"},
		Squad: &diagnosis.SquadContext{
			Acceptance: &model.SquadAcceptance{
				Criteria: []model.SquadAcceptanceCriterion{
					{ID: "SPEC_A", Description: "自定义标准A"},
					{ID: "SPEC_B", Description: "自定义标准B"},
				},
			},
		},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c.execute(ctx, task)

	if submissions.Load() != 3 || modelCalls.Load() != 3 {
		t.Fatalf("expected 3 submissions and model calls, got sub=%d models=%d", submissions.Load(), modelCalls.Load())
	}

	// Turn 2 should contain anti-hallucination guidance
	if !strings.Contains(capturedBodies[1], "【诊断证据门禁整改引导】") {
		t.Errorf("turn 2 should contain anti-hallucination guidance")
	}

	// Turn 3 should dynamically mention SPEC_A and SPEC_B instead of hardcoded C1-C6
	if !strings.Contains(capturedBodies[2], "SPEC_A, SPEC_B") {
		t.Errorf("turn 3 prompt should dynamically mention criteria IDs SPEC_A, SPEC_B: %s", capturedBodies[2])
	}
	if strings.Contains(capturedBodies[2], "C1-C6") {
		t.Errorf("turn 3 prompt should not hardcode C1-C6")
	}

	// Turn 3 should NOT accumulate turn 2's anti-hallucination guide on top of base instructions
	if strings.Count(capturedBodies[2], "ORIGINAL_BASE_INSTRUCTIONS") != strings.Count(capturedBodies[0], "ORIGINAL_BASE_INSTRUCTIONS") {
		t.Errorf("base instructions count should match initial turn: turn3=%d turn1=%d",
			strings.Count(capturedBodies[2], "ORIGINAL_BASE_INSTRUCTIONS"), strings.Count(capturedBodies[0], "ORIGINAL_BASE_INSTRUCTIONS"))
	}
	if strings.Contains(capturedBodies[2], "【诊断证据门禁整改引导】") {
		t.Errorf("turn 3 should reset to base instructions, not accumulate turn 2's evidence gate guide")
	}
}

func TestSquadAcceptanceCheckCorrectionGuidance(t *testing.T) {
	var submissions, modelCalls atomic.Int32
	var capturedBodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/complete"):
			call := submissions.Add(1)
			if call == 1 {
				http.Error(w, `验收结论引用的标准 ID "INVALID_C" 无效，必须引用已固化的标准 ID（已固化标准: C1, C2）`, http.StatusBadRequest)
			} else {
				fmt.Fprint(w, `{"ok":true}`)
			}
		case strings.HasSuffix(r.URL.Path, "/heartbeat"):
			fmt.Fprint(w, `{}`)
		default:
			if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
				fmt.Fprint(w, `{}`)
				return
			}
			body, _ := io.ReadAll(r.Body)
			capturedBodies = append(capturedBodies, string(body))
			callIdx := modelCalls.Add(1)
			var answer string
			if callIdx == 1 {
				answer = `{"result":{"summary":"复核","workflow_action":"complete","memory":"ok","acceptance_checks":[{"criterion_id":"INVALID_C","status":"passed","reason":"ok"}]}}`
			} else {
				answer = `{"result":{"summary":"复核","workflow_action":"complete","memory":"ok","acceptance_checks":[{"criterion_id":"C1","status":"passed","reason":"ok"},{"criterion_id":"C2","status":"passed","reason":"ok"}]}}`
			}
			data, _ := json.Marshal(map[string]any{"choices": []map[string]any{{"delta": map[string]string{"content": answer}}}})
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", data)
		}
	}))
	defer srv.Close()

	c := Client{ManagerURL: srv.URL, Token: "runtime", WorkDir: t.TempDir(),
		Executors: []Executor{{ID: "api", Kind: "api", Model: model.AIConfig{Enabled: true, Provider: "ollama", BaseURL: srv.URL, Model: "mock", ContextWindow: 32768}}}}
	task := diagnosis.Task{
		Kind:  "squad",
		JobID: "job-crit-guidance",
		Issue: model.DiagnosisIssue{ID: "issue-lead-crit", Kind: "squad_leader"},
		Run:   model.DiagnosisRun{ID: "run-lead-crit", Deadline: time.Now().Add(time.Minute)},
		Agent: model.DiagnosisAgent{ID: "leader", Executor: "remote", ExecutorID: "api"},
		Squad: &diagnosis.SquadContext{
			Acceptance: &model.SquadAcceptance{
				Criteria: []model.SquadAcceptanceCriterion{
					{ID: "C1", Description: "标准1"},
					{ID: "C2", Description: "标准2"},
				},
			},
		},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c.execute(ctx, task)

	if submissions.Load() != 2 || modelCalls.Load() != 2 {
		t.Fatalf("expected 2 submissions and model calls, got sub=%d models=%d", submissions.Load(), modelCalls.Load())
	}

	turn2Body := capturedBodies[1]
	if !strings.Contains(turn2Body, "【验收核对格式与依据整改引导】") {
		t.Errorf("turn 2 should contain acceptance checks correction guide, got: %s", turn2Body)
	}
	if !strings.Contains(turn2Body, "C1, C2") {
		t.Errorf("turn 2 should contain solid criteria C1, C2, got: %s", turn2Body)
	}
	if strings.Contains(turn2Body, "不得在验收项未全通过时提交 complete") {
		t.Errorf("turn 2 must not inject false complete blocker guidance, got: %s", turn2Body)
	}
}

func TestSquadMemberMemoryRecordValidationCorrectionGuidance(t *testing.T) {
	var submissions, modelCalls atomic.Int32
	var capturedBodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/complete"):
			call := submissions.Add(1)
			if call == 1 {
				http.Error(w, "invalid memory record size", http.StatusBadRequest)
			} else {
				fmt.Fprint(w, `{"ok":true}`)
			}
		case strings.HasSuffix(r.URL.Path, "/heartbeat"):
			fmt.Fprint(w, `{}`)
		default:
			if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
				fmt.Fprint(w, `{}`)
				return
			}
			body, _ := io.ReadAll(r.Body)
			capturedBodies = append(capturedBodies, string(body))
			callIdx := modelCalls.Add(1)
			var answer string
			if callIdx == 1 {
				answer = `{"result":{"summary":"阶段分析","workflow_action":"complete","memory":"ok","report":"details"}}`
			} else {
				answer = `{"result":{"summary":"阶段分析","workflow_action":"complete","memory":"ok","memory_records":[{"id":"D1","kind":"decision","content":"concise summary"}],"report":"details"}}`
			}
			data, _ := json.Marshal(map[string]any{"choices": []map[string]any{{"delta": map[string]string{"content": answer}}}})
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", data)
		}
	}))
	defer srv.Close()

	c := Client{ManagerURL: srv.URL, Token: "runtime", WorkDir: t.TempDir(),
		Executors: []Executor{{ID: "api", Kind: "api", Model: model.AIConfig{Enabled: true, Provider: "ollama", BaseURL: srv.URL, Model: "mock", ContextWindow: 32768}}}}
	task := diagnosis.Task{
		Kind:  "squad",
		JobID: "job-mem-guidance",
		Issue: model.DiagnosisIssue{ID: "issue-mem-1", Kind: "squad_member"},
		Run:   model.DiagnosisRun{ID: "run-mem-1", Deadline: time.Now().Add(time.Minute)},
		Agent: model.DiagnosisAgent{ID: "worker-1", Executor: "remote", ExecutorID: "api"},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c.execute(ctx, task)

	if submissions.Load() != 2 || modelCalls.Load() != 2 {
		t.Fatalf("expected 2 submissions and model calls, got sub=%d models=%d", submissions.Load(), modelCalls.Load())
	}
	turn2Body := capturedBodies[1]
	if !strings.Contains(turn2Body, "【结构化记忆字段与长度整改引导】") {
		t.Errorf("turn 2 should contain memory record correction guide, got: %s", turn2Body)
	}
	if strings.Contains(turn2Body, "【队员整改引导】：你是小队队员，无权制定验收标准") {
		t.Errorf("turn 2 must not fall back to generic squad member dispatch rejection guide, got: %s", turn2Body)
	}
}
