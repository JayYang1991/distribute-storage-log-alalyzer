package manager

import (
	"context"
	"strings"
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestHasMeaningfulChatSymptom(t *testing.T) {
	cases := []struct {
		text string
		want bool
	}{
		{"", false},
		{"   ", false},
		{"\u2005将刚刚上传的日志包下发给AI小队分析", false},
		{"请分析刚刚上传的日志归档", false},
		{"帮我排查一下这个日志包", false},
		{"node-3 14:20 写入超时", true},
		{"OSD 心跳超时导致掉线", true},
		{"NVMe reset / I/O hang", true},
		{"[无预设现象，执行全量异常巡检模式]\n请执行体检", true},
	}
	for _, tc := range cases {
		if got := hasMeaningfulChatSymptom(tc.text); got != tc.want {
			t.Errorf("hasMeaningfulChatSymptom(%q) = %v, want %v", tc.text, got, tc.want)
		}
	}
	for _, skip := range []string{"跳过", "全局体检", "skip", "healthcheck"} {
		if !isSkipSymptomWord(skip) {
			t.Errorf("expected %q to be recognized as skip symptom word", skip)
		}
	}
}

func TestSymptomGateTierCAndTierBAndPipelineResume(t *testing.T) {
	srv, admin, _ := newPipelineTestServer(t)
	st := srv.store

	// Register a minimal squad so createAndBindChatTask can resolve it.
	_ = st.SaveDiagnosisConfig(model.DiagnosisConfig{
		Agents: []model.DiagnosisAgent{{ID: "lead", Name: "Lead"}},
		Squads: []model.AgentSquad{{ID: "sq-sre", Name: "SRE", LeaderAgentID: "lead", MemberIDs: []string{"lead"}}},
	})

	// Tier C: no symptom and no archive report -> runUploadFollowUp returns symptom_required draft.
	inReq := model.ChatInboundRequest{Channel: "im", GroupID: "grp-sym-c", MessageID: "m-sym-c", SenderID: admin.Username}
	respC := srv.runUploadFollowUp(admin, inReq, "arc-no-report", &model.ChatBridgeUploadFollowUp{
		Kind:        "squad",
		SquadID:     "sq-sre",
		Description: "\u2005将刚刚上传的日志包下发给AI小队分析",
	}, "", "")
	if respC.Action != "symptom_required" || respC.DraftID == "" {
		t.Fatalf("expected symptom_required draft in Tier C, got %+v", respC)
	}
	if !strings.Contains(respC.ReplyText, "全局体检") {
		t.Fatalf("expected skip/global-scan escape hatch in prompt, got: %s", respC.ReplyText)
	}

	// Tier B: no symptom, but archive report has high-severity root cause -> shows numbered option.
	_ = st.SaveArchive(&model.LogArchive{ID: "arc-hint", Filename: "h.tar.gz", Status: "ready", HasReport: true})
	_ = st.SaveReport(&model.DiagnosisReport{
		ArchiveID:       "arc-hint",
		HealthScore:     58,
		SeveritySummary: map[string]int{"FATAL": 1, "CRITICAL": 2},
		RootCauses:      []model.DiagnosisEvent{{RuleName: "OSD_HB_TIMEOUT"}},
	})
	respB := srv.runUploadFollowUp(admin, inReq, "arc-hint", &model.ChatBridgeUploadFollowUp{
		Kind:    "squad",
		SquadID: "sq-sre",
	}, "", "")
	if respB.Action != "symptom_required" || !strings.Contains(respB.ReplyText, "OSD_HB_TIMEOUT") {
		t.Fatalf("expected Tier B precheck hint with OSD_HB_TIMEOUT, got %+v", respB)
	}
	draftB, _ := st.GetChatDraft(respB.DraftID)
	if draftB == nil || len(draftB.Options) == 0 {
		t.Fatalf("expected draft options populated for Tier B, got %+v", draftB)
	}
	if chosen := resolveSymptomDraftChoice(draftB, "1"); !strings.Contains(chosen, "OSD_HB_TIMEOUT") {
		t.Fatalf("expected choice 1 to resolve to OSD_HB_TIMEOUT symptom, got %q", chosen)
	}
	if skipped := resolveSymptomDraftChoice(draftB, "全局体检"); !strings.Contains(skipped, "全量异常巡检模式") {
		t.Fatalf("expected skip to produce exploratory prompt, got %q", skipped)
	}

	// Pipeline pauses in waiting_confirm with collect_symptom draft, then resumes when user replies with symptom.
	p, err := srv.createChatPipeline(admin, chatPipelineStartParams{
		SourceMode:      "executor_mcp",
		Preset:          "upload_and_squad",
		Channel:         "im",
		GroupID:         "grp-sym-p",
		ArchiveIDs:      []string{"arc-hint"},
		SquadID:         "sq-sre",
		Description:     "将刚刚上传的日志包下发给AI小队分析",
		AlreadyUploaded: true,
	})
	if err != nil {
		t.Fatalf("create pipeline failed: %v", err)
	}
	if p.Status != "waiting_confirm" || p.DraftID == "" {
		t.Fatalf("expected pipeline paused in waiting_confirm with draft, got status=%s draft=%s", p.Status, p.DraftID)
	}
	binding := &model.ChatBindingRecord{ID: "cbind-sym-1", Channel: "im", GroupID: "grp-sym-p", DraftID: p.DraftID, Owner: admin.Username}
	resumeResp := srv.handleBoundChatReply(context.Background(), admin, model.ChatInboundRequest{Channel: "im", GroupID: "grp-sym-p", SenderID: admin.Username, MessageID: "m-sym-reply"}, binding, "node-2 15:10 写入卡死")
	if resumeResp.Action != "pipeline_started" || resumeResp.PipelineID != p.ID {
		t.Fatalf("expected pipeline_started after supplying symptom, got %+v", resumeResp)
	}
	afterP, _ := st.GetChatPipeline(p.ID)
	if afterP.Description != "node-2 15:10 写入卡死" {
		t.Fatalf("expected updated pipeline description, got %q", afterP.Description)
	}
}

func TestMCPSubmitChatPipelineSymptomSoftGate(t *testing.T) {
	srv, admin, _ := newPipelineTestServer(t)
	_ = srv.store.SaveArchive(&model.LogArchive{ID: "arc-mcp-sym", Filename: "m.tar.gz", Status: "ready", HasReport: true})

	// Blank/generic symptom on upload_and_squad without allow_blank_symptom -> rejected.
	if _, err := srv.mcpSubmitChatPipeline(context.Background(), admin, map[string]interface{}{
		"preset":      "upload_and_squad",
		"archive_ids": []interface{}{"arc-mcp-sym"},
		"squad_id":    "sq-sre",
		"description": "将刚刚上传的日志包下发给AI小队分析",
	}); err == nil || !strings.Contains(err.Error(), "allow_blank_symptom") {
		t.Fatalf("expected soft gate error mentioning allow_blank_symptom, got %v", err)
	}

	// Explicit allow_blank_symptom=true -> accepted with exploratory triage prompt.
	res, err := srv.mcpSubmitChatPipeline(context.Background(), admin, map[string]interface{}{
		"preset":              "upload_and_squad",
		"archive_ids":         []interface{}{"arc-mcp-sym"},
		"squad_id":            "sq-sre",
		"allow_blank_symptom": true,
	})
	if err != nil {
		t.Fatalf("expected allow_blank_symptom=true to pass, got %v", err)
	}
	m := res.(map[string]interface{})
	p, _ := srv.store.GetChatPipeline(m["pipeline_id"].(string))
	if p == nil || !strings.Contains(p.Description, "全量异常巡检模式") {
		t.Fatalf("expected exploratory triage prompt on pipeline description, got %+v", p)
	}
}

func TestEffectiveChatResultSummaryFallback(t *testing.T) {
	title := "抓包.7z 丢包原因分析（操作系统专家）"
	report := "# 抓包.7z 丢包原因分析（操作系统视角）\n\n## 结论摘要\n结论 probable：18:46:29 出现 1ms 微突发触发 RX Ring 丢包，TCP 重传升至 183 次/秒，建议调大 Ring Buffer。"

	// Title-like summary ("...（操作系统视角）") falls back to report summary section.
	got := effectiveChatResultSummary(title, &model.DiagnosisFinding{
		Summary: "抓包.7z 丢包原因分析（操作系统视角）",
		Report:  report,
	})
	if !strings.Contains(got, "18:46:29 出现 1ms 微突发") {
		t.Fatalf("expected fallback to report summary section, got %q", got)
	}

	// Empty summary falls back to report summary section.
	gotEmpty := effectiveChatResultSummary(title, &model.DiagnosisFinding{
		Summary: "",
		Report:  report,
	})
	if !strings.Contains(gotEmpty, "183 次/秒") {
		t.Fatalf("expected empty summary fallback to report summary section, got %q", gotEmpty)
	}

	// Substantive summary is preserved verbatim.
	realSummary := "已定位到 OSD.12 网络微突发丢包（rx_discards_phy +42），TCP 重传突增至 183 次/秒，建议扩容 Ring Buffer。"
	gotReal := effectiveChatResultSummary(title, &model.DiagnosisFinding{
		Summary: realSummary,
		Report:  report,
	})
	if gotReal != realSummary {
		t.Fatalf("expected substantive summary preserved verbatim, got %q", gotReal)
	}
}
