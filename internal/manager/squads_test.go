package manager

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

func squadServer(t *testing.T) (*Server, model.DiagnosisConfig) {
	t.Helper()
	s, _ := diagnosisServer(t)
	h := sha256.Sum256([]byte("squad-runtime-token"))
	rt := model.DiagnosisRuntime{ID: "squad-runtime", Approved: true, TokenHash: hex.EncodeToString(h[:]), LastSeen: time.Now(), Agents: []model.DiagnosisCapability{{ID: "fixture", Kind: "command", Available: true}}}
	if err := s.store.SaveDiagnosisRuntime(rt); err != nil {
		t.Fatal(err)
	}
	cfg := model.DiagnosisConfig{SREAgentID: "leader", Agents: []model.DiagnosisAgent{{ID: "leader", Name: "Lead", Executor: "remote", RuntimeIDs: []string{rt.ID}, ExecutorID: "fixture", Instructions: "coordinate"}, {ID: "worker", Name: "Worker", Executor: "remote", RuntimeIDs: []string{rt.ID}, ExecutorID: "fixture", Instructions: "deliver"}}, Squads: []model.AgentSquad{{ID: "delivery", Name: "Delivery", LeaderAgentID: "leader", MemberIDs: []string{"leader", "worker"}, Instructions: "coordinate general tasks"}}}
	w := diagnosisRequest(s, "PUT", "config", "admin-token", cfg)
	if w.Code != 200 {
		t.Fatalf("config: %d %s", w.Code, w.Body)
	}
	return s, cfg
}

func TestSquadTaskAPIExecutionAndAuthorization(t *testing.T) {
	s, _ := squadServer(t)
	w := diagnosisRequest(s, "POST", "squad-tasks", "admin-token", map[string]string{"squad_id": "delivery", "title": "Write a release checklist", "description": "No archive, generic task"})
	var job model.DiagnosisJob
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &job) != nil || job.ArchiveID != "" || job.Kind != "squad" {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	w = diagnosisRequest(s, "GET", "jobs", "admin-token", nil)
	if w.Code != 200 || w.Body.String() != "[]\n" {
		t.Fatalf("squad leaked into diagnostic list: %s", w.Body)
	}
	w = diagnosisRequest(s, "GET", "squad-tasks", "admin-token", nil)
	if w.Code != 200 || !bytes.Contains(w.Body.Bytes(), []byte(job.ID)) {
		t.Fatal("generic task missing from squad list")
	}
	var squadList []map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &squadList); err != nil || len(squadList) == 0 {
		t.Fatalf("failed to decode squad-tasks list: %v", err)
	}
	if _, ok := squadList[0]["duration_ms"]; !ok {
		t.Fatal("squad-tasks list item missing duration_ms")
	}
	if _, ok := squadList[0]["updated_at"]; !ok {
		t.Fatal("squad-tasks list item missing updated_at")
	}
	claim := func() diagnosis.Task {
		t.Helper()
		w := diagnosisRequest(s, "POST", "client/claim", "squad-runtime-token", struct{}{})
		var task diagnosis.Task
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &task) != nil || task.Kind != "squad" {
			t.Fatalf("claim: %d %s", w.Code, w.Body)
		}
		return task
	}
	lead := claim()
	plan := model.DiagnosisFinding{Summary: "criteria generated", Memory: "criteria", WorkflowAction: "plan", AcceptanceCriteria: []model.SquadAcceptanceCriterion{{ID: "C1", Description: "Deliver a release checklist", Verification: "Check the recorded final report"}}}
	w = diagnosisRequest(s, "POST", "client/complete", "squad-runtime-token", map[string]any{"job_id": job.ID, "run_id": lead.Run.ID, "revision": lead.Issue.MemoryRevision, "result": plan})
	if w.Code != 200 {
		t.Fatalf("plan: %d %s", w.Code, w.Body)
	}
	lead = claim()
	if lead.Agent.ID != "leader" || lead.Squad.Instructions == "" {
		t.Fatal("default receiver not briefed")
	}
	if _, err := s.diagnosisTool(context.Background(), job.ID, lead.Run.ID, "squad-runtime", diagnosis.ToolRequest{Name: "read_log_context", File: "storage.log"}); err == nil {
		t.Fatal("general squad gained archive tools")
	}
	if _, err := s.diagnosisTool(context.Background(), job.ID, lead.Run.ID, "squad-runtime", diagnosis.ToolRequest{Name: "list_squad_members"}); err != nil {
		t.Fatal("roster unavailable", err)
	}
	f := model.DiagnosisFinding{Summary: "dispatch", Memory: "notes", WorkflowAction: "dispatch", Assignments: []model.SquadAssignment{{RequestID: "plan", AgentID: "worker", Title: "Write plan", Instructions: "Return a checklist"}}}
	complete := func(task diagnosis.Task, result model.DiagnosisFinding) *httptest.ResponseRecorder {
		return diagnosisRequest(s, "POST", "client/complete", "squad-runtime-token", map[string]any{"job_id": job.ID, "run_id": task.Run.ID, "revision": task.Issue.MemoryRevision, "result": result})
	}
	if w = complete(lead, f); w.Code != 200 {
		t.Fatalf("dispatch: %d %s", w.Code, w.Body)
	}
	if w = complete(lead, f); w.Code != 200 {
		t.Fatalf("replay: %d %s", w.Code, w.Body)
	}
	worker := claim()
	if worker.Agent.ID != "worker" || worker.Squad.Instructions != "" {
		t.Fatal("wrong member briefing")
	}
	if w = complete(worker, f); w.Code != 400 {
		t.Fatal("member delegated outside leader protocol")
	}
	result := model.DiagnosisFinding{Summary: "checklist delivered", Memory: "notes", Report: "Version, configuration, rollback", WorkflowAction: "complete"}
	if w = complete(worker, result); w.Code != 200 {
		t.Fatalf("member complete: %d %s", w.Code, w.Body)
	}
	review := claim()
	if review.Agent.ID != "leader" || review.Issue.ID == lead.Issue.ID {
		t.Fatal("leader not re-triggered")
	}
	result.AcceptanceChecks = []model.SquadAcceptanceCheck{{CriterionID: "C1", Status: "passed", Reason: "Final report provides the requested checklist", EvidenceIssueIDs: []string{review.Issue.ID}}}
	if w = complete(review, result); w.Code != 200 {
		t.Fatalf("delivery: %d %s", w.Code, w.Body)
	}
	saved, err := s.store.GetDiagnosis(job.ID)
	if err != nil || saved.Issues[0].Status != "done" || saved.Issues[0].Result.Report != result.Report {
		t.Fatal("general report was replaced by diagnosis report", err)
	}
	if err = s.store.SaveUser(&model.User{ID: "member-user", Username: "member-user", Role: "user", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	s.sessions.Store("member-token", "member-user")
	for _, path := range []string{"squad-tasks", "jobs/" + job.ID} {
		w = diagnosisRequest(s, "GET", path, "member-token", nil)
		if w.Code != 200 {
			t.Fatalf("nonadmin cannot view global squad task %s: %d", path, w.Code)
		}
	}
}

func TestSquadTaskIdempotencyAndSnapshot(t *testing.T) {
	s, _ := squadServer(t)
	submit := func(title string) *httptest.ResponseRecorder {
		b, _ := json.Marshal(map[string]string{"squad_id": "delivery", "title": title})
		r := httptest.NewRequest("POST", "/api/diagnosis/squad-tasks", bytes.NewReader(b))
		r.Header.Set("Authorization", "Bearer admin-token")
		r.Header.Set("Idempotency-Key", "same-submission")
		w := httptest.NewRecorder()
		s.handleDiagnosis(w, r)
		return w
	}
	w := submit("deliver")
	var original model.DiagnosisJob
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &original) != nil {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	w = submit("deliver")
	var duplicate model.DiagnosisJob
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &duplicate) != nil || duplicate.ID != original.ID {
		t.Fatal("submission replay duplicated task")
	}
	if w = submit("different"); w.Code != 409 {
		t.Fatal("idempotency key accepted changed task")
	}
	cfg, err := s.store.GetDiagnosisConfig()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Squads = nil
	if w = diagnosisRequest(s, "PUT", "config", "admin-token", cfg); w.Code != 200 {
		t.Fatal("cannot remove squad for future tasks")
	}
	saved, _ := s.store.GetDiagnosis(original.ID)
	if saved.Squad.Name != "Delivery" || len(saved.Squad.MemberIDs) != 2 {
		t.Fatal("squad edit changed active task snapshot")
	}
	if task, err := s.claimDiagnosis("squad-runtime"); err != nil || task == nil {
		t.Fatal("historical squad lost routing after deletion", err)
	}
}

func TestSquadOwnerDemotionStopsExecution(t *testing.T) {
	s, _ := squadServer(t)
	w := diagnosisRequest(s, "POST", "squad-tasks", "admin-token", map[string]string{"squad_id": "delivery", "title": "deliver"})
	if w.Code != 201 {
		t.Fatal(w.Body)
	}
	task, err := s.claimDiagnosis("squad-runtime")
	if err != nil || task == nil {
		t.Fatal(err)
	}
	u, _ := s.store.GetUserByUsername("admin")
	u.Role = "user"
	u.Status = "active"
	if err = s.store.SaveUser(u); err != nil {
		t.Fatal(err)
	}
	// Active regular users are permitted to own and run squad tasks
	w = diagnosisRequest(s, "POST", "client/heartbeat", "squad-runtime-token", map[string]any{"job_id": task.JobID, "run_id": task.Run.ID})
	if w.Code != 200 {
		t.Fatalf("active regular user owner should retain execution: %d %s", w.Code, w.Body)
	}
	// Demoting owner to guest must revoke execution
	u.Role = "guest"
	if err = s.store.SaveUser(u); err != nil {
		t.Fatal(err)
	}
	w = diagnosisRequest(s, "POST", "client/heartbeat", "squad-runtime-token", map[string]any{"job_id": task.JobID, "run_id": task.Run.ID})
	if w.Code != 403 {
		t.Fatalf("guest demoted owner retained execution: %d %s", w.Code, w.Body)
	}
	// Disabling regular user owner must revoke execution
	u.Role = "user"
	u.Status = "disabled"
	if err = s.store.SaveUser(u); err != nil {
		t.Fatal(err)
	}
	w = diagnosisRequest(s, "POST", "client/heartbeat", "squad-runtime-token", map[string]any{"job_id": task.JobID, "run_id": task.Run.ID})
	if w.Code != 403 {
		t.Fatalf("disabled owner retained execution: %d %s", w.Code, w.Body)
	}
}

func TestSquadDiscussionAPIAndTools(t *testing.T) {
	s, _ := squadServer(t)
	w := diagnosisRequest(s, "POST", "squad-tasks", "admin-token", map[string]string{"squad_id": "delivery", "title": "discuss"})
	var job model.DiagnosisJob
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &job) != nil {
		t.Fatal(w.Body)
	}
	task, err := s.claimDiagnosis("squad-runtime")
	if err != nil || task == nil {
		t.Fatal(err)
	}
	w = diagnosisRequest(s, "POST", "jobs/"+job.ID+"/human-guidance", "admin-token", map[string]string{"issue_id": task.Issue.ID, "content": "administrator discussion"})
	if w.Code != 200 {
		t.Fatalf("post discussion: %d %s", w.Code, w.Body)
	}
	if _, err = s.diagnosisTool(context.Background(), job.ID, task.Run.ID, "squad-runtime", diagnosis.ToolRequest{Name: "post_squad_message", Summary: "leader update"}); err != nil {
		t.Fatal(err)
	}
	out, err := s.diagnosisTool(context.Background(), job.ID, task.Run.ID, "squad-runtime", diagnosis.ToolRequest{Name: "read_squad_discussion"})
	if err != nil || !bytes.Contains(out, []byte("administrator discussion")) || !bytes.Contains(out, []byte("leader update")) {
		t.Fatalf("discussion unavailable: %s %v", out, err)
	}
	current, _ := s.store.GetDiagnosis(job.ID)
	if current.Messages[0].Author != "admin" || current.Messages[1].AgentID != "leader" {
		t.Fatal("discussion actor identities incorrect")
	}
}

func TestSquadTask_ArchiveTagAndLabelEnrichment(t *testing.T) {
	s, _ := squadServer(t)

	// 1. 创建带标签的归档包
	arc := &model.LogArchive{
		ID:          "arc_prod_ceph",
		Filename:    "ceph-cluster-node1.tar.gz",
		Tags:        []string{"上海生产-OSD异常", "核心集群"},
		Status:      "ready",
		ExtractPath: "/tmp/extract/ceph",
	}
	if err := s.store.SaveArchive(arc); err != nil {
		t.Fatalf("failed to save archive: %v", err)
	}

	// 2. 创建关联该归档的小队任务
	w := diagnosisRequest(s, "POST", "squad-tasks", "admin-token", map[string]string{
		"squad_id":    "delivery",
		"title":       "排查上海生产OSD高延迟告警",
		"description": "分析日志中的slow request及心跳丢失",
		"archive_id":  "arc_prod_ceph",
	})
	if w.Code != 201 {
		t.Fatalf("create squad task failed: %d %s", w.Code, w.Body)
	}
	var job model.DiagnosisJob
	if err := json.Unmarshal(w.Body.Bytes(), &job); err != nil {
		t.Fatalf("unmarshal created job: %v", err)
	}
	if job.ArchiveTag != "上海生产-OSD异常" {
		t.Errorf("expected job.ArchiveTag to be '上海生产-OSD异常', got '%s'", job.ArchiveTag)
	}
	if job.ArchiveName != "ceph-cluster-node1.tar.gz" {
		t.Errorf("expected job.ArchiveName to be 'ceph-cluster-node1.tar.gz', got '%s'", job.ArchiveName)
	}
	if len(job.ArchiveTags) != 2 || job.ArchiveTags[0] != "上海生产-OSD异常" {
		t.Errorf("expected job.ArchiveTags to have 2 tags, got %+v", job.ArchiveTags)
	}

	// 3. 验证 GET /api/diagnosis/squad-tasks 列表正确富集标签
	wList := diagnosisRequest(s, "GET", "squad-tasks", "admin-token", nil)
	if wList.Code != 200 {
		t.Fatalf("get squad tasks list failed: %d %s", wList.Code, wList.Body)
	}
	var tasksList []map[string]interface{}
	if err := json.Unmarshal(wList.Body.Bytes(), &tasksList); err != nil {
		t.Fatalf("unmarshal squad tasks list: %v", err)
	}
	var matchedItem map[string]interface{}
	for _, item := range tasksList {
		if item["id"] == job.ID {
			matchedItem = item
			break
		}
	}
	if matchedItem == nil {
		t.Fatalf("did not find job %s in squad tasks list", job.ID)
	}
	if tag, ok := matchedItem["archive_tag"].(string); !ok || tag != "上海生产-OSD异常" {
		t.Errorf("expected item archive_tag '上海生产-OSD异常', got '%v'", matchedItem["archive_tag"])
	}
	if name, ok := matchedItem["archive_name"].(string); !ok || name != "ceph-cluster-node1.tar.gz" {
		t.Errorf("expected item archive_name 'ceph-cluster-node1.tar.gz', got '%v'", matchedItem["archive_name"])
	}
	if tags, ok := matchedItem["archive_tags"].([]interface{}); !ok || len(tags) != 2 {
		t.Errorf("expected item archive_tags with 2 items, got '%v'", matchedItem["archive_tags"])
	}

	// 4. 验证动态标签更新能力：修改归档标签后，小队任务列表立即动态反映新标签
	arc.Tags = []string{"深圳生产-OSD新标签"}
	if err := s.store.SaveArchive(arc); err != nil {
		t.Fatalf("failed to update archive tags: %v", err)
	}
	wListAfter := diagnosisRequest(s, "GET", "squad-tasks", "admin-token", nil)
	var tasksListAfter []map[string]interface{}
	if err := json.Unmarshal(wListAfter.Body.Bytes(), &tasksListAfter); err != nil {
		t.Fatalf("unmarshal squad tasks list after tag update: %v", err)
	}
	for _, item := range tasksListAfter {
		if item["id"] == job.ID {
			if tag, ok := item["archive_tag"].(string); !ok || tag != "深圳生产-OSD新标签" {
				t.Errorf("expected updated archive_tag '深圳生产-OSD新标签', got '%v'", item["archive_tag"])
			}
		}
	}

	// 5. 验证 GET /api/diagnosis/jobs/:id 详情获取时的标签富集
	wDetail := diagnosisRequest(s, "GET", "jobs/"+job.ID, "admin-token", nil)
	if wDetail.Code != 200 {
		t.Fatalf("get job detail failed: %d %s", wDetail.Code, wDetail.Body)
	}
	var jobDetail model.DiagnosisJob
	if err := json.Unmarshal(wDetail.Body.Bytes(), &jobDetail); err != nil {
		t.Fatalf("unmarshal job detail: %v", err)
	}
	if jobDetail.ArchiveID != "arc_prod_ceph" {
		t.Errorf("expected ArchiveID 'arc_prod_ceph', got '%s'", jobDetail.ArchiveID)
	}
}

func TestSquadTasksListIncludesProgressAndAcceptanceSummary(t *testing.T) {
	s, cfg := squadServer(t)
	now := time.Now().UTC()
	job := model.DiagnosisJob{
		ID:                   "squad-progress-1",
		Kind:                 "squad",
		Owner:                "admin",
		Symptom:              "OSD 心跳超时与延迟飙升",
		TaskDescription:      "排查 10:00 ~ 10:15 节点间心跳丢包",
		WindowStart:          "2026-11-27 10:00:00",
		WindowEnd:            "2026-11-27 10:15:00",
		EnableLogKBPreTriage: true,
		CreatedAt:            now.Add(-3 * time.Minute),
		UpdatedAt:            now,
		Config:               cfg,
		Squad:                &cfg.Squads[0],
		Issues: []model.DiagnosisIssue{
			{ID: "root", Kind: "root", Status: "in_progress", Phase: "dispatch"},
			{ID: "st-1", Kind: "squad_leader", AgentID: "leader", Title: "制定验收标准", Status: "done"},
			{ID: "st-2", Kind: "squad_member", AgentID: "worker", Title: "检查 OSD 网络丢包", Status: "in_progress"},
			{ID: "st-3", Kind: "squad_member", AgentID: "worker", Title: "核验磁盘队列", Status: "blocked"},
		},
		Acceptance: &model.SquadAcceptance{
			Version: 1,
			Status:  "pending",
			Criteria: []model.SquadAcceptanceCriterion{
				{ID: "C1", Description: "定位网络抖动源", Verification: "netstat"},
				{ID: "C2", Description: "验证磁盘队列深度", Verification: "iostat"},
			},
			Checks: []model.SquadAcceptanceCheck{
				{CriterionID: "C1", Status: "passed", Reason: "已确认交换机端口丢包"},
			},
		},
	}
	if err := s.store.CreateDiagnosis(&job); err != nil {
		t.Fatalf("create diagnosis: %v", err)
	}

	w := diagnosisRequest(s, "GET", "squad-tasks", "admin-token", nil)
	if w.Code != 200 {
		t.Fatalf("GET squad-tasks failed: %d %s", w.Code, w.Body)
	}
	var list []map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
		t.Fatalf("unmarshal squad-tasks: %v", err)
	}
	var item map[string]interface{}
	for _, entry := range list {
		if entry["id"] == job.ID {
			item = entry
			break
		}
	}
	if item == nil {
		t.Fatalf("expected job %s in squad-tasks list", job.ID)
	}
	if item["description"] != job.TaskDescription {
		t.Errorf("expected description %q, got %v", job.TaskDescription, item["description"])
	}
	if item["window_start"] != job.WindowStart || item["window_end"] != job.WindowEnd {
		t.Errorf("expected time window %s~%s, got %v~%v", job.WindowStart, job.WindowEnd, item["window_start"], item["window_end"])
	}
	if item["enable_logkb_pre_triage"] != true {
		t.Errorf("expected enable_logkb_pre_triage true, got %v", item["enable_logkb_pre_triage"])
	}
	if item["active_stage_title"] != "Worker · 检查 OSD 网络丢包" {
		t.Errorf("expected active_stage_title %q, got %v", "Worker · 检查 OSD 网络丢包", item["active_stage_title"])
	}
	prog, ok := item["stage_progress"].(map[string]interface{})
	if !ok {
		t.Fatalf("missing stage_progress: %+v", item["stage_progress"])
	}
	if prog["total"] != float64(3) || prog["done"] != float64(1) || prog["running"] != float64(1) || prog["blocked"] != float64(1) {
		t.Errorf("unexpected stage_progress: %+v", prog)
	}
	acc, ok := item["acceptance_summary"].(map[string]interface{})
	if !ok {
		t.Fatalf("missing acceptance_summary: %+v", item["acceptance_summary"])
	}
	if acc["status"] != "pending" || acc["passed"] != float64(1) || acc["total"] != float64(2) {
		t.Errorf("unexpected acceptance_summary: %+v", acc)
	}
}
