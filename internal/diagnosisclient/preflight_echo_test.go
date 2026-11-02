package diagnosisclient

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

// TestPreflightConsoleEcho verifies that the client sends detailed real-time
// console echo logs covering all pre-agent stages (workspace directory creation,
// skill injection, executor check, log pre-materialization download) before
// the command reaches the agent.
func TestPreflightConsoleEcho(t *testing.T) {
	var mu sync.Mutex
	var capturedLogs strings.Builder

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/heartbeat"):
			body, _ := io.ReadAll(r.Body)
			var payload struct {
				LogChunk string `json:"log_chunk"`
			}
			_ = json.Unmarshal(body, &payload)
			if payload.LogChunk != "" {
				mu.Lock()
				capturedLogs.WriteString(payload.LogChunk)
				mu.Unlock()
			}
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, `{}`)
		case strings.HasSuffix(r.URL.Path, "/complete"):
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, `{}`)
		case strings.HasSuffix(r.URL.Path, "/fail"):
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, `{}`)
		case strings.HasSuffix(r.URL.Path, "/tool"):
			body, _ := io.ReadAll(r.Body)
			var req struct {
				Tool diagnosis.ToolRequest `json:"tool"`
			}
			_ = json.Unmarshal(body, &req)
			if req.Tool.Name == "find_files" {
				w.WriteHeader(http.StatusOK)
				fmt.Fprint(w, `{"entries":[{"path":"storage/osd.log","name":"osd.log"}]}`)
				return
			}
			if req.Tool.Name == "plan_log_analysis" {
				w.WriteHeader(http.StatusOK)
				fmt.Fprint(w, `{"entries":[{"file":"storage/osd.log","size_bytes":1024}]}`)
				return
			}
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, `{}`)
		case strings.HasSuffix(r.URL.Path, "/materializations"):
			dummy := strings.Repeat("A", 1024)
			h := sha256.Sum256([]byte(dummy))
			shaHex := hex.EncodeToString(h[:])
			w.WriteHeader(http.StatusOK)
			fmt.Fprintf(w, `{"materialization_id":"mat-123","local_relative_path":"inputs/storage/osd.log","content_size":1024,"content_sha256":%q,"selection":{"kind":"full"}}`, shaHex)
		case strings.Contains(r.URL.Path, "/materializations/mat-123/content"):
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, strings.Repeat("A", 1024))
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			answer := `{"result":{"summary":"diagnosis completed successfully","verdict":"supported","memory":"all clear"}}`
			data, _ := json.Marshal(map[string]any{"choices": []map[string]any{{"delta": map[string]string{"content": answer}}}})
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", data)
		default:
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, `{}`)
		}
	}))
	defer srv.Close()

	c := Client{
		ManagerURL: srv.URL,
		Token:      "echo-test-token",
		WorkDir:    t.TempDir(),
		Executors: []Executor{{
			ID:   "api",
			Kind: "api",
			Model: model.AIConfig{
				Enabled:  true,
				Provider: "ollama",
				BaseURL:  srv.URL,
				Model:    "mock",
			},
		}},
	}

	task := diagnosis.Task{
		JobID: "job-echo-test",
		Issue: model.DiagnosisIssue{
			ID:        "issue-storage-1",
			Title:     "存储节点 IO 延迟剧增",
			Kind:      "component",
			Component: "storage",
		},
		Run: model.DiagnosisRun{
			ID:       "run-echo-001",
			Deadline: time.Now().Add(2 * time.Hour),
		},
		Agent: model.DiagnosisAgent{
			ID:          "storage",
			Name:        "存储组件排障专家",
			Executor:    "remote",
			ExecutorID:  "api",
			Instructions: "深入分析存储日志",
		},
		Skills: []model.DiagnosisSkill{{
			ID:          "ceph-log-skill",
			Name:        "Ceph 日志解读技能",
			Description: "解析 Ceph OSD 日志的关键标志位",
			Content:     "## Ceph OSD Skill\nCheck for heartbeat timeout...",
		}},
		ConfiguredFiles: []string{"storage/osd.log"},
	}

	c.execute(context.Background(), task)

	mu.Lock()
	logs := capturedLogs.String()
	mu.Unlock()

	// 1. Verify Step 1: Task Claim and Initialization
	if !strings.Contains(logs, "[STEP 1/5 任务认领]") ||
		!strings.Contains(logs, "存储组件排障专家") ||
		!strings.Contains(logs, "job-echo-test") {
		t.Fatalf("expected Step 1 metadata echo in console, got:\n%s", logs)
	}

	// 2. Verify Step 2: Directory Structure Creation
	if !strings.Contains(logs, "[STEP 2/5 目录创建]") ||
		!strings.Contains(logs, "manifests/") ||
		!strings.Contains(logs, "inputs/") ||
		!strings.Contains(logs, "workspace/") ||
		!strings.Contains(logs, "outputs/") ||
		!strings.Contains(logs, "tmp/") {
		t.Fatalf("expected Step 2 directory creation echo in console, got:\n%s", logs)
	}

	// 3. Verify Step 3: Skill Loading
	if !strings.Contains(logs, "[STEP 3/5 技能加载]") ||
		!strings.Contains(logs, "Ceph 日志解读技能") ||
		!strings.Contains(logs, "ceph-log-skill") {
		t.Fatalf("expected Step 3 skill loading echo in console, got:\n%s", logs)
	}

	// 4. Verify Step 4: Executor and Config Check
	if !strings.Contains(logs, "[STEP 4/5 环境检查]") {
		t.Fatalf("expected Step 4 environment check echo in console, got:\n%s", logs)
	}

	// 5. Verify Step 5: Log Discovery, Planned Manifest, and Downloaded Completion Summary
	if !strings.Contains(logs, "[STEP 5/5 日志准备]") ||
		!strings.Contains(logs, "[STEP 5/5 待下载清单]") ||
		!strings.Contains(logs, "待下载 1/1") ||
		!strings.Contains(logs, "storage/osd.log") ||
		!strings.Contains(logs, "[STEP 5/5 下载完成汇总]") ||
		!strings.Contains(logs, "inputs/storage/osd.log") {
		t.Fatalf("expected Step 5 planned manifest and download summary echo in console, got:\n%s", logs)
	}

	// 6. Verify Handover Banner to Agent
	if !strings.Contains(logs, "前置流程全部就绪，命令正式下达至 Agent") {
		t.Fatalf("expected handover banner in console, got:\n%s", logs)
	}

	// 7. Verify prompt contains the injected local inputs manifest and dual-engine instructions
	if !strings.Contains(logs, "## [本地已就绪物理日志清单 / LOCAL LOGS READY (HIGH PRIORITY)]") {
		t.Fatalf("expected dispatched prompt to contain local logs ready inventory block, got:\n%s", logs)
	}
	if !strings.Contains(logs, "../inputs/storage/osd.log") || !strings.Contains(logs, "mat-123") {
		t.Fatalf("expected dispatched prompt to list materialized file and id, got:\n%s", logs)
	}
	if !strings.Contains(logs, "【双引擎自由协同】") {
		t.Fatalf("expected dispatched prompt to contain dual engine guidance, got:\n%s", logs)
	}
}
