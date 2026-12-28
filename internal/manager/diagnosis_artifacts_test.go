package manager

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

func TestBuiltinSubmitArtifactAndDownloadAndShareAuth(t *testing.T) {
	s, _ := diagnosisServer(t)
	admin := &model.User{Username: "admin", Role: "admin", Status: "active"}
	if err := s.store.SaveUser(admin); err != nil {
		t.Fatal(err)
	}
	gwCfg := s.effectiveChatGatewayConfig()
	gwCfg.PublicWebURL = "https://logs.example.com"
	if err := s.store.SaveChatGatewayConfig(&gwCfg); err != nil {
		t.Fatal(err)
	}

	// Archive-less solo job with builtin executor.
	cfg := model.DiagnosisConfig{
		SREAgentID: "expert",
		Agents: []model.DiagnosisAgent{{
			ID:           "expert",
			Name:         "Expert",
			Instructions: "analyze",
			Executor:     "builtin",
		}},
	}
	job, err := diagnosis.NewSoloJob("admin", "生成磁盘巡检脚本", "输出可下载的巡检脚本和二进制报告", "expert", "", cfg)
	if err != nil {
		t.Fatal(err)
	}
	run, err := diagnosis.Claim(job, "builtin/0", time.Now().UTC())
	if err != nil || run == nil {
		t.Fatalf("claim failed: %v", err)
	}
	if err := s.store.CreateDiagnosis(job); err != nil {
		t.Fatal(err)
	}

	// 1. UTF-8 script artifact via builtin diagnosisTool (no archive required).
	rawOut, err := s.diagnosisTool(context.Background(), job.ID, run.ID, "builtin/0", diagnosis.ToolRequest{
		Name:        "submit_analysis_artifact",
		Filename:    "health_check.sh",
		Description: "用于现场批量巡检 OSD 磁盘健康状态",
		Content:     "#!/bin/sh\necho ok\n",
	})
	if err != nil {
		t.Fatalf("builtin submit_analysis_artifact (utf-8) failed: %v", err)
	}
	var toolRes struct {
		ArtifactID       string `json:"artifact_id"`
		Filename         string `json:"filename"`
		FileType         string `json:"file_type"`
		Description      string `json:"description"`
		DownloadURL      string `json:"download_url"`
		ShareDownloadURL string `json:"share_download_url"`
		Status           string `json:"status"`
	}
	if err := json.Unmarshal(rawOut, &toolRes); err != nil {
		t.Fatalf("unmarshal tool result: %v", err)
	}
	if toolRes.Status != "finalized" || toolRes.FileType != "script" || !strings.Contains(toolRes.ShareDownloadURL, "?share=sh_") {
		t.Fatalf("unexpected tool result: %+v", toolRes)
	}

	// 2. Base64 binary-like .html artifact to verify safe download headers.
	htmlPayload := "<script>alert(1)</script>"
	rawOut2, err := s.diagnosisTool(context.Background(), job.ID, run.ID, "builtin/0", diagnosis.ToolRequest{
		Name:            "submit_analysis_artifact",
		Filename:        "summary.html",
		Description:     "离线可视化摘要",
		Content:         base64.StdEncoding.EncodeToString([]byte(htmlPayload)),
		ContentEncoding: "base64",
	})
	if err != nil {
		t.Fatalf("builtin submit_analysis_artifact (base64) failed: %v", err)
	}
	var htmlRes struct {
		ArtifactID       string `json:"artifact_id"`
		ShareDownloadURL string `json:"share_download_url"`
	}
	if err := json.Unmarshal(rawOut2, &htmlRes); err != nil {
		t.Fatal(err)
	}

	// 3. Extract share token and verify guest download works with safe headers.
	shareIdx := strings.Index(toolRes.ShareDownloadURL, "?share=")
	if shareIdx < 0 {
		t.Fatalf("missing share token in %s", toolRes.ShareDownloadURL)
	}
	shareToken := toolRes.ShareDownloadURL[shareIdx+len("?share="):]

	reqDL := httptest.NewRequest(http.MethodGet, "/api/diagnosis/jobs/"+job.ID+"/artifacts/"+htmlRes.ArtifactID+"/download?share="+shareToken, nil)
	wDL := httptest.NewRecorder()
	s.handleDiagnosis(wDL, reqDL)
	if wDL.Code != http.StatusOK {
		t.Fatalf("guest download status=%d body=%s", wDL.Code, wDL.Body.String())
	}
	if got := wDL.Body.String(); got != htmlPayload {
		t.Fatalf("download body=%q, want %q", got, htmlPayload)
	}
	if ct := wDL.Header().Get("Content-Type"); ct != "application/octet-stream" {
		t.Fatalf("expected application/octet-stream for .html, got %q", ct)
	}
	if disp := wDL.Header().Get("Content-Disposition"); !strings.HasPrefix(disp, "attachment;") {
		t.Fatalf("expected attachment Content-Disposition, got %q", disp)
	}
	if nosniff := wDL.Header().Get("X-Content-Type-Options"); nosniff != "nosniff" {
		t.Fatalf("expected nosniff, got %q", nosniff)
	}
	if csp := wDL.Header().Get("Content-Security-Policy"); csp != "sandbox" {
		t.Fatalf("expected sandbox CSP, got %q", csp)
	}

	// 4. HEAD request works.
	reqHead := httptest.NewRequest(http.MethodHead, "/api/diagnosis/jobs/"+job.ID+"/artifacts/"+toolRes.ArtifactID+"/download", nil)
	reqHead.Header.Set("Authorization", "Bearer admin-token")
	wHead := httptest.NewRecorder()
	s.handleDiagnosis(wHead, reqHead)
	if wHead.Code != http.StatusOK {
		t.Fatalf("owner HEAD status=%d", wHead.Code)
	}

	// 5. Cross-job guest access using job's share token must return 403.
	otherJob, err := diagnosis.NewSoloJob("admin", "other task", "desc", "expert", "", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.store.CreateDiagnosis(otherJob); err != nil {
		t.Fatal(err)
	}
	otherArt, err := s.createDirectTaskArtifact(otherJob, "r-other", "", "builtin/0", model.TaskOutputFileSpec{
		Filename: "secret.txt",
		Content:  "secret",
	}, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	reqCross := httptest.NewRequest(http.MethodGet, "/api/diagnosis/jobs/"+otherJob.ID+"/artifacts/"+otherArt.ID+"/download?share="+shareToken, nil)
	wCross := httptest.NewRecorder()
	s.handleDiagnosis(wCross, reqCross)
	if wCross.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-job guest artifact download, got %d", wCross.Code)
	}

	// 6. Verify DELETE job removes disk artifact files.
	diskPath := s.artifactDataPath(toolRes.ArtifactID)
	if _, err := os.Stat(diskPath); err != nil {
		t.Fatalf("expected artifact file on disk before delete: %v", err)
	}
	wDel := diagnosisRequest(s, http.MethodDelete, "jobs/"+job.ID, "admin-token", nil)
	if wDel.Code != http.StatusOK {
		t.Fatalf("delete job status=%d body=%s", wDel.Code, wDel.Body.String())
	}
	if _, err := os.Stat(diskPath); !os.IsNotExist(err) {
		t.Fatalf("expected artifact disk file removed after delete, err=%v", err)
	}
}

func TestFindingOutputFilesMaterializeAndIMNotificationIncludesLinks(t *testing.T) {
	s, _ := diagnosisServer(t)
	admin := &model.User{Username: "admin", Role: "admin", Status: "active"}
	if err := s.store.SaveUser(admin); err != nil {
		t.Fatal(err)
	}
	gwCfg := s.effectiveChatGatewayConfig()
	gwCfg.PublicWebURL = "https://analyzer.internal.local"
	if err := s.store.SaveChatGatewayConfig(&gwCfg); err != nil {
		t.Fatal(err)
	}

	cfg := model.DiagnosisConfig{
		SREAgentID: "leader",
		Agents: []model.DiagnosisAgent{{
			ID:           "leader",
			Name:         "Leader",
			Instructions: "lead",
			Executor:     "builtin",
		}},
		Squads: []model.AgentSquad{{
			ID:            "sq1",
			Name:          "Squad",
			LeaderAgentID: "leader",
			MemberIDs:     []string{"leader"},
		}},
	}
	job, err := diagnosis.NewSoloJob("admin", "导出异常统计", "生成统计报告 CSV", "leader", "", cfg)
	if err != nil {
		t.Fatal(err)
	}
	job.ExternalChannel = "im"
	job.ExternalGroupID = "grp-art-1"
	job.ExternalThreadID = "thr-art-1"
	job.ExternalMessageID = "msg-art-1"
	run, err := diagnosis.Claim(job, "builtin/0", time.Now().UTC())
	if err != nil || run == nil {
		t.Fatalf("claim failed: %v", err)
	}
	if err := s.store.CreateDiagnosis(job); err != nil {
		t.Fatal(err)
	}

	// Materialize result.output_files declaratively.
	longSummary := strings.Repeat("这是很长的排查摘要内容，用于确认生成文件链接不会被截断。", 40)
	finding := model.DiagnosisFinding{
		Summary: longSummary,
		Report:  "ok",
		OutputFiles: []model.TaskOutputFileSpec{{
			Filename:    "osd_latency.csv",
			Description: "各 OSD P99 延迟分布明细表",
			Content:     "osd,p99_ms\nosd.1,42\n",
		}},
	}
	s.materializeFindingOutputFiles(job, run.ID, run.IssueID, "builtin/0", &finding)
	if finding.OutputFiles[0].ArtifactID == "" || finding.OutputFiles[0].Content != "" {
		t.Fatalf("expected ArtifactID populated and inline Content cleared, got %+v", finding.OutputFiles[0])
	}

	// Reload job, mark root done, and publish IM completion event.
	updated, err := s.store.GetDiagnosis(job.ID)
	if err != nil {
		t.Fatal(err)
	}
	updated.Issues[0].Result = &finding
	updated.Issues[0].Status = "done"
	s.publishChatJobEvent(updated, "done", nil)

	events, err := s.store.ListChatOutboundEventsAfter(0, "", 20)
	if err != nil || len(events) == 0 {
		t.Fatalf("expected outbound IM event, got len=%d err=%v", len(events), err)
	}
	ev := events[len(events)-1]
	if len(ev.Artifacts) != 1 {
		t.Fatalf("expected 1 artifact link on IM event, got %+v", ev.Artifacts)
	}
	art := ev.Artifacts[0]
	if art.Filename != "osd_latency.csv" || art.Description != "各 OSD P99 延迟分布明细表" || !strings.Contains(art.DownloadURL, "?share=sh_") {
		t.Fatalf("unexpected IM artifact link: %+v", art)
	}
	if !strings.Contains(ev.Text, "osd_latency.csv") || !strings.Contains(ev.Text, "作用：各 OSD P99 延迟分布明细表") || !strings.Contains(ev.Text, art.DownloadURL) {
		t.Fatalf("expected IM text to include filename, description, and download URL, got:\n%s", ev.Text)
	}
	if ev.WebURL != "" && !strings.Contains(ev.Text, ev.WebURL) {
		t.Fatalf("expected job web URL not truncated in IM text, got:\n%s", ev.Text)
	}

	// Verify MCP upload_task_artifact, get_task, and get_task_result.
	upRes, err := s.executeMCPTool(context.Background(), admin, "upload_task_artifact", map[string]interface{}{
		"job_id":      job.ID,
		"filename":    "fix_plan.md",
		"description": "现场止血与回滚操作清单",
		"content":     "# Fix Plan\n",
	})
	if err != nil {
		t.Fatalf("mcp upload_task_artifact failed: %v", err)
	}
	upMap, _ := upRes.(map[string]interface{})
	if dl, _ := upMap["share_download_url"].(string); !strings.Contains(dl, "?share=sh_") {
		t.Fatalf("expected share_download_url from MCP upload, got %+v", upMap)
	}

	compact, err := s.executeMCPTool(context.Background(), admin, "get_task", map[string]interface{}{"job_id": job.ID, "compact": true})
	if err != nil {
		t.Fatalf("mcp get_task compact failed: %v", err)
	}
	compactMap, _ := compact.(map[string]interface{})
	if arts, ok := compactMap["artifacts"].([]map[string]interface{}); !ok || len(arts) != 2 {
		t.Fatalf("expected 2 artifacts in compact get_task, got %#v", compactMap["artifacts"])
	}

	taskResult, err := s.executeMCPTool(context.Background(), admin, "get_task_result", map[string]interface{}{"job_id": job.ID})
	if err != nil {
		t.Fatalf("mcp get_task_result failed: %v", err)
	}
	resMap, _ := taskResult.(map[string]interface{})
	if arts, ok := resMap["artifacts"].([]map[string]interface{}); !ok || len(arts) != 2 {
		t.Fatalf("expected 2 artifacts in get_task_result, got %#v", resMap["artifacts"])
	}
}
