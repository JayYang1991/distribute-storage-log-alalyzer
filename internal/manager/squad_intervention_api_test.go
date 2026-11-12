package manager

import (
	"encoding/json"
	"strings"
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestSquadInterventionAPI(t *testing.T) {
	s, _ := squadServer(t)

	// 1. 创建小队任务
	w := diagnosisRequest(s, "POST", "squad-tasks", "admin-token", map[string]string{
		"squad_id":    "delivery",
		"title":       "Task to test intervention",
		"description": "Intervention squad task",
	})
	var job model.DiagnosisJob
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &job) != nil {
		t.Fatalf("create failed: %d %s", w.Code, w.Body)
	}

	// 1.1 验证 GET /api/diagnosis/jobs/{id} 下发 can_manage 为 true
	w = diagnosisRequest(s, "GET", "jobs/"+job.ID, "admin-token", nil)
	if w.Code != 200 {
		t.Fatalf("get job failed: %d %s", w.Code, w.Body)
	}
	var getResp model.DiagnosisJob
	if err := json.Unmarshal(w.Body.Bytes(), &getResp); err != nil {
		t.Fatalf("unmarshal get job failed: %v", err)
	}
	if !getResp.CanManage {
		t.Fatalf("expected CanManage to be true for admin, got false")
	}

	// 2. 测试 POST /api/diagnosis/squad-tasks/{id}/leader-directive
	w = diagnosisRequest(s, "POST", "squad-tasks/"+job.ID+"/leader-directive", "admin-token", map[string]interface{}{
		"directive":      "下一轮优先指派 worker 进行构建",
		"require_agents": []string{"worker"},
		"exclude_agents": []string{"outsider"},
	})
	if w.Code != 200 {
		t.Fatalf("leader-directive failed: %d %s", w.Code, w.Body)
	}
	var dirResp struct {
		OK        bool                        `json:"ok"`
		Directive *model.SquadLeaderDirective `json:"directive"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &dirResp); err != nil || !dirResp.OK || dirResp.Directive == nil {
		t.Fatalf("decode leader-directive response failed: %v, resp: %s", err, w.Body)
	}
	if dirResp.Directive.Status != "pending" || len(dirResp.Directive.RequireAgents) != 1 || dirResp.Directive.RequireAgents[0] != "worker" {
		t.Fatalf("unexpected directive data: %+v", dirResp.Directive)
	}

	// 3. 测试 POST /api/diagnosis/squad-tasks/{id}/inject-stage
	w = diagnosisRequest(s, "POST", "squad-tasks/"+job.ID+"/inject-stage", "admin-token", map[string]interface{}{
		"agent_id":     "worker",
		"title":        "SRE人工插单任务",
		"instructions": "立即检查服务配置文件完整性",
	})
	if w.Code != 201 {
		t.Fatalf("inject-stage failed: %d %s", w.Code, w.Body)
	}
	var injectResp struct {
		OK    bool                  `json:"ok"`
		Stage *model.DiagnosisIssue `json:"stage"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &injectResp); err != nil || !injectResp.OK || injectResp.Stage == nil {
		t.Fatalf("decode inject-stage response failed: %v, resp: %s", err, w.Body)
	}
	if injectResp.Stage.Kind != "squad_member" || injectResp.Stage.AgentID != "worker" || injectResp.Stage.InjectedBy != "admin" {
		t.Fatalf("unexpected injected stage: %+v", injectResp.Stage)
	}

	// 4. 测试 POST /api/diagnosis/squad-tasks/{id}/stages/{stage_id}/steer 对该插单阶段追加命令
	w = diagnosisRequest(s, "POST", "squad-tasks/"+job.ID+"/stages/"+injectResp.Stage.ID+"/steer", "admin-token", map[string]interface{}{
		"guidance": "顺便查看一下相关端口监听状态",
		"preempt":  false,
	})
	if w.Code != 200 {
		t.Fatalf("steer failed: %d %s", w.Code, w.Body)
	}

	// 5. 校验数据库持久化结果
	updatedJob, err := s.store.GetDiagnosis(job.ID)
	if err != nil {
		t.Fatalf("get job failed: %v", err)
	}
	if len(updatedJob.SquadDirectives) != 1 {
		t.Fatalf("expected 1 directive, got %d", len(updatedJob.SquadDirectives))
	}
	foundStage := false
	for _, issue := range updatedJob.Issues {
		if issue.ID == injectResp.Stage.ID {
			foundStage = true
			if !strings.Contains(issue.Question, "顺便查看一下相关端口监听状态") {
				t.Fatalf("steered command not persisted in stage question: %s", issue.Question)
			}
			break
		}
	}
	if !foundStage {
		t.Fatalf("injected stage %s not found in job issues", injectResp.Stage.ID)
	}
}
