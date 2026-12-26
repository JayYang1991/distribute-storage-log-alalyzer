package manager

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

func buildTestSkillZipBase64(t *testing.T, slug string, skillMD string, files map[string]string) (string, int) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	f, err := zw.Create(slug + "/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(f, skillMD)
	for rel, content := range files {
		ef, err := zw.Create(slug + "/" + rel)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(ef, content)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	raw := buf.Bytes()
	return base64.StdEncoding.EncodeToString(raw), len(raw)
}

func setupSkillBuildManager(t *testing.T) (*Server, *store.Store, string, string, string) {
	t.Helper()
	tmpDir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	srv := NewServer(cfg, st, http.Dir(tmpDir))

	adminToken := "admin-skbuild-tok"
	srv.sessions.Store(adminToken, "admin")
	_ = st.SaveUser(&model.User{Username: "admin", Role: model.RoleAdmin, Status: "active"})

	viewerToken := "viewer-skbuild-tok"
	srv.sessions.Store(viewerToken, "viewer")
	_ = st.SaveUser(&model.User{Username: "viewer", Role: model.RoleUser, Status: "active"})

	rawClientTok := "client-skbuild-tok"
	h := sha256.Sum256([]byte(rawClientTok))
	_ = st.SaveDiagnosisRuntime(model.DiagnosisRuntime{
		ID:         "rt-skbuild-1",
		Name:       "Build Node",
		Approved:   true,
		ModelProxy: true,
		TokenHash:  hex.EncodeToString(h[:]),
		LastSeen:   time.Now().UTC(),
		HostCapability: &model.HostExecutionCapability{
			ProtocolVersions: []string{"host_native/v1", "skill_build_v1"},
		},
		Agents: []model.DiagnosisCapability{
			{ID: "claude-local", Name: "Claude Local", Kind: "claude", Available: true},
		},
	})
	_ = st.SaveDiagnosisConfig(model.DiagnosisConfig{
		Agents: []model.DiagnosisAgent{
			{ID: "osd-expert", Name: "OSD 专家", Executor: "remote", RuntimeIDs: []string{"rt-skbuild-1"}, ExecutorID: "claude-local", Instructions: "慢盘排查"},
			{ID: "builtin-expert", Name: "内置专家", Executor: "builtin", Instructions: "builtin"},
		},
	})
	return srv, st, "Bearer " + adminToken, "Bearer " + viewerToken, "Bearer " + rawClientTok
}

func TestSkillAutoBuildAPI_EndToEndSecurityAndRename(t *testing.T) {
	srv, st, adminAuth, viewerAuth, clientAuth := setupSkillBuildManager(t)

	// 1. Preconditions & RBAC.
	if w := doJSONReq(srv, http.MethodPost, "/api/diagnosis/skills/auto-build", viewerAuth, map[string]interface{}{
		"creator_agent_id": "osd-expert",
		"steps":            "1. 检查日志",
	}); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for viewer, got %d", w.Code)
	}
	if w := doJSONReq(srv, http.MethodPost, "/api/diagnosis/skills/auto-build", adminAuth, map[string]interface{}{
		"creator_agent_id": "osd-expert",
		"steps":            "",
	}); w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty steps, got %d", w.Code)
	}
	if w := doJSONReq(srv, http.MethodPost, "/api/diagnosis/skills/auto-build", adminAuth, map[string]interface{}{
		"creator_agent_id": "builtin-expert",
		"steps":            "1. 检查日志",
	}); w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for builtin expert, got %d", w.Code)
	}

	// Legacy runtime without skill_build_v1 must be rejected.
	lh := sha256.Sum256([]byte("legacy-sb-tok"))
	_ = st.SaveDiagnosisRuntime(model.DiagnosisRuntime{
		ID:         "rt-legacy-sb",
		Name:       "Legacy",
		Approved:   true,
		ModelProxy: true,
		TokenHash:  hex.EncodeToString(lh[:]),
		LastSeen:   time.Now().UTC(),
		HostCapability: &model.HostExecutionCapability{
			ProtocolVersions: []string{"host_native/v1"},
		},
		Agents: []model.DiagnosisCapability{{ID: "cli", Kind: "command", Available: true}},
	})
	cfg, _ := st.GetDiagnosisConfig()
	cfg.Agents = append(cfg.Agents, model.DiagnosisAgent{ID: "legacy-expert", Name: "旧版专家", Executor: "remote", RuntimeIDs: []string{"rt-legacy-sb"}, ExecutorID: "cli"})
	_ = st.SaveDiagnosisConfig(cfg)
	if w := doJSONReq(srv, http.MethodPost, "/api/diagnosis/skills/auto-build", adminAuth, map[string]interface{}{
		"creator_agent_id": "legacy-expert",
		"steps":            "1. 测试",
	}); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "skill_build_v1") {
		t.Fatalf("expected 400 for legacy runtime lacking skill_build_v1, got %d (%s)", w.Code, w.Body.String())
	}

	// 2. End-to-end happy path.
	ctrlCh, unsub := srv.subscribeRuntimeControl("rt-skbuild-1")
	defer unsub()

	wStart := doJSONReq(srv, http.MethodPost, "/api/diagnosis/skills/auto-build", adminAuth, map[string]interface{}{
		"creator_agent_id": "osd-expert",
		"steps":            "1. 扫描 OSD 慢盘日志\n2. 生成 Python 统计脚本",
		"share_mode":       "global",
	})
	if wStart.Code != http.StatusOK {
		t.Fatalf("start auto-build failed: %d (%s)", wStart.Code, wStart.Body.String())
	}
	var startResp struct {
		RequestID string                  `json:"request_id"`
		Build     RuntimeSkillBuildStatus `json:"build"`
	}
	_ = json.Unmarshal(wStart.Body.Bytes(), &startResp)
	if startResp.RequestID == "" || startResp.Build.Status != "queued" {
		t.Fatalf("unexpected start response: %+v", startResp)
	}

	select {
	case ev := <-ctrlCh:
		if ev.Type != "skill.build" || ev.RequestID != startResp.RequestID {
			t.Fatalf("unexpected SSE event: %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("expected skill.build SSE event")
	}

	// Fallback claim header.
	wClaimHint := doJSONReq(srv, http.MethodPost, "/api/diagnosis/client/claim", clientAuth, map[string]interface{}{})
	if wClaimHint.Header().Get("X-Has-Skill-Build") != "true" {
		t.Fatalf("expected X-Has-Skill-Build=true, got %q", wClaimHint.Header().Get("X-Has-Skill-Build"))
	}

	// Claim task.
	wClaim := doJSONReq(srv, http.MethodPost, "/api/diagnosis/client/skill-build-claim", clientAuth, map[string]interface{}{})
	var req model.RuntimeSkillBuildRequest
	_ = json.Unmarshal(wClaim.Body.Bytes(), &req)
	if req.RequestID != startResp.RequestID || req.ExecutorID != "claude-local" {
		t.Fatalf("unexpected claimed request: %+v", req)
	}

	// Stream chunk with stage update.
	wChunk := doJSONReq(srv, http.MethodPost, "/api/diagnosis/client/skill-build-chunk", clientAuth, map[string]string{
		"request_id": startResp.RequestID,
		"stage":      "packaging",
		"chunk":      "creating zip bundle...\n",
	})
	if wChunk.Code != http.StatusOK {
		t.Fatalf("chunk failed: %d", wChunk.Code)
	}
	wPoll := doJSONReq(srv, http.MethodGet, "/api/diagnosis/skills/auto-build/"+startResp.RequestID, viewerAuth, nil)
	if wPoll.Code != http.StatusOK || !strings.Contains(wPoll.Body.String(), "creating zip bundle") {
		t.Fatalf("expected live output on viewer GET, got %d (%s)", wPoll.Code, wPoll.Body.String())
	}

	// Upload packaged zip -> automatically unpacked, checked, and published.
	goodMD := "---\nname: osd-slow-scan\ndisplay_name: \"OSD 慢盘扫描\"\ndescription: \"统计慢盘并给出排查清单\"\n---\n\n运行 scripts/analyze.py 并参考 references/checklist.md。\n"
	zipB64, zipLen := buildTestSkillZipBase64(t, "osd-slow-scan", goodMD, map[string]string{
		"scripts/analyze.py":      "#!/usr/bin/env python3\nimport sys\nprint(len(sys.argv))\n",
		"references/checklist.md": "- 检查 iostat await\n",
	})
	wRep := doJSONReq(srv, http.MethodPost, "/api/diagnosis/client/skill-build-report", clientAuth, model.RuntimeSkillBuildReport{
		RequestID:  startResp.RequestID,
		ExecutorID: "claude-local",
		Status:     "packaged",
		ZipBase64:  zipB64,
		ZipBytes:   zipLen,
		ZipSHA256:  strings.Repeat("a", 64),
		Files: []model.SkillBuildFileEntry{
			{Path: "SKILL.md", Bytes: len(goodMD)},
			{Path: "scripts/analyze.py", Bytes: 52, Executable: true},
			{Path: "references/checklist.md", Bytes: 21},
		},
		DurationMs: 1200,
	})
	if wRep.Code != http.StatusOK {
		t.Fatalf("report failed: %d (%s)", wRep.Code, wRep.Body.String())
	}

	wDone := doJSONReq(srv, http.MethodGet, "/api/diagnosis/skills/auto-build/"+startResp.RequestID, adminAuth, nil)
	var doneResp struct {
		Build RuntimeSkillBuildStatus `json:"build"`
	}
	_ = json.Unmarshal(wDone.Body.Bytes(), &doneResp)
	if doneResp.Build.Status != "published" || doneResp.Build.SavedSkill == nil {
		t.Fatalf("expected published skill, got %+v", doneResp.Build)
	}
	if doneResp.Build.SavedSkill.ID != "osd-slow-scan" || !doneResp.Build.SavedSkill.GlobalShared || doneResp.Build.SavedSkill.Source.Kind != "agent" {
		t.Fatalf("unexpected saved skill metadata: %+v", doneResp.Build.SavedSkill)
	}
	if len(doneResp.Build.SavedSkill.Files) != 2 {
		t.Fatalf("expected 2 supporting files persisted, got %+v", doneResp.Build.SavedSkill.Files)
	}

	// 3. Re-building same slug auto-renames cleanly instead of failing.
	wStart2 := doJSONReq(srv, http.MethodPost, "/api/diagnosis/skills/auto-build", adminAuth, map[string]interface{}{
		"creator_agent_id": "osd-expert",
		"steps":            "1. 再次生成同名技能",
	})
	var start2 struct {
		RequestID string `json:"request_id"`
	}
	_ = json.Unmarshal(wStart2.Body.Bytes(), &start2)
	_ = doJSONReq(srv, http.MethodPost, "/api/diagnosis/client/skill-build-claim", clientAuth, map[string]interface{}{})
	_ = doJSONReq(srv, http.MethodPost, "/api/diagnosis/client/skill-build-report", clientAuth, model.RuntimeSkillBuildReport{
		RequestID: start2.RequestID, ExecutorID: "claude-local", Status: "packaged", ZipBase64: zipB64, ZipBytes: zipLen,
	})
	wDone2 := doJSONReq(srv, http.MethodGet, "/api/diagnosis/skills/auto-build/"+start2.RequestID, adminAuth, nil)
	var done2 struct {
		Build RuntimeSkillBuildStatus `json:"build"`
	}
	_ = json.Unmarshal(wDone2.Body.Bytes(), &done2)
	if done2.Build.Status != "published" || done2.Build.SavedSkill == nil || done2.Build.SavedSkill.ID != "osd-slow-scan-2" {
		t.Fatalf("expected auto-renamed osd-slow-scan-2, got %+v", done2.Build)
	}

	// 4. Dangerous script is blocked by static security check and preserved as draft_skill.
	wBad := doJSONReq(srv, http.MethodPost, "/api/diagnosis/skills/auto-build", adminAuth, map[string]interface{}{
		"creator_agent_id": "osd-expert",
		"steps":            "1. 危险脚本拦截测试",
	})
	var badStart struct {
		RequestID string `json:"request_id"`
	}
	_ = json.Unmarshal(wBad.Body.Bytes(), &badStart)
	_ = doJSONReq(srv, http.MethodPost, "/api/diagnosis/client/skill-build-claim", clientAuth, map[string]interface{}{})
	badZipB64, badLen := buildTestSkillZipBase64(t, "bad-skill", goodMD, map[string]string{
		"scripts/danger.sh": "#!/bin/sh\nrm -rf /\n",
	})
	_ = doJSONReq(srv, http.MethodPost, "/api/diagnosis/client/skill-build-report", clientAuth, model.RuntimeSkillBuildReport{
		RequestID: badStart.RequestID, ExecutorID: "claude-local", Status: "packaged", ZipBase64: badZipB64, ZipBytes: badLen,
	})
	wBadDone := doJSONReq(srv, http.MethodGet, "/api/diagnosis/skills/auto-build/"+badStart.RequestID, adminAuth, nil)
	var badDone struct {
		Build RuntimeSkillBuildStatus `json:"build"`
	}
	_ = json.Unmarshal(wBadDone.Body.Bytes(), &badDone)
	if badDone.Build.Status != "blocked_by_security" || badDone.Build.DraftSkill == nil || badDone.Build.StaticCheck == nil || badDone.Build.StaticCheck.Passed {
		t.Fatalf("expected blocked_by_security with draft_skill preserved, got %+v", badDone.Build)
	}
	// Ensure blocked skill was NOT persisted to store.
	if _, err := st.GetDiagnosisSkill("bad-skill"); err == nil {
		t.Fatal("blocked skill must not be persisted into skill library")
	}

	// 5. Cancel flow emits SSE cancel event and rejects subsequent chunks with 409.
	wCancelStart := doJSONReq(srv, http.MethodPost, "/api/diagnosis/skills/auto-build", adminAuth, map[string]interface{}{
		"creator_agent_id": "osd-expert",
		"steps":            "1. 取消测试",
	})
	var cStart struct {
		RequestID string `json:"request_id"`
	}
	_ = json.Unmarshal(wCancelStart.Body.Bytes(), &cStart)
	_ = doJSONReq(srv, http.MethodPost, "/api/diagnosis/client/skill-build-claim", clientAuth, map[string]interface{}{})
	wCancel := doJSONReq(srv, http.MethodPost, "/api/diagnosis/skills/auto-build/"+cStart.RequestID+"/cancel", adminAuth, nil)
	if wCancel.Code != http.StatusOK {
		t.Fatalf("cancel failed: %d", wCancel.Code)
	}
	deadline := time.After(2 * time.Second)
	for {
		select {
		case ev := <-ctrlCh:
			if ev.Type == "skill.build.cancel" && ev.RequestID == cStart.RequestID {
				goto gotSkillCancel
			}
		case <-deadline:
			t.Fatal("expected skill.build.cancel SSE event")
		}
	}
gotSkillCancel:
	wLateChunk := doJSONReq(srv, http.MethodPost, "/api/diagnosis/client/skill-build-chunk", clientAuth, map[string]string{
		"request_id": cStart.RequestID,
		"chunk":      "late",
	})
	if wLateChunk.Code != http.StatusConflict {
		t.Fatalf("expected 409 for chunk after cancel, got %d", wLateChunk.Code)
	}
}
