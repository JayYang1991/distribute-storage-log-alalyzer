package manager

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

// TestSquadAutoTimeWindow_InferenceAndDynamicZoom 验证创建小队任务时：
// 1. 自然语言描述（如“下午一点半左右”）在未勾选时间窗口时被自动识别并填入 Job.WindowStart / WindowEnd
// 2. 队长首轮规划 Task 不预置 ConfiguredFiles（零预下载）
// 3. 队长输出 inferred_time_window 时可动态覆盖或固化时间窗口
// 4. 队长分派子任务时支持 assignment 级 window_start / window_end 动态收敛
func TestSquadAutoTimeWindow_InferenceAndDynamicZoom(t *testing.T) {
	s, _ := squadServer(t)

	// 1. 创建任务，仅使用自然语言描述“在下午一点半左右发生异常”
	w := diagnosisRequest(s, "POST", "squad-tasks", "admin-token", map[string]string{
		"squad_id":    "delivery",
		"title":       "排查 OSD 故障",
		"description": "在下午一点半左右发生异常卡死",
	})
	if w.Code != 201 {
		t.Fatalf("create squad task failed, status=%d, body=%s", w.Code, w.Body.String())
	}

	var createdJob model.DiagnosisJob
	if err := json.Unmarshal(w.Body.Bytes(), &createdJob); err != nil {
		t.Fatalf("unmarshal created job failed: %v", err)
	}

	// 验证时间窗口被自动推导为 13:20:00 ~ 13:35:00
	if !strings.HasSuffix(createdJob.WindowStart, "13:20:00") || !strings.HasSuffix(createdJob.WindowEnd, "13:35:00") {
		t.Fatalf("expected inferred time window around 13:20:00~13:35:00, got start=%q, end=%q", createdJob.WindowStart, createdJob.WindowEnd)
	}

	// 2. 验证队长首轮 Task 零预下载
	leadIssue := &createdJob.Issues[1]
	run := model.DiagnosisRun{ID: "run-001", IssueID: leadIssue.ID}
	task := diagnosis.MakeTask(&createdJob, run)
	if len(task.ConfiguredFiles) > 0 {
		t.Fatalf("expected leader first turn plan to have 0 ConfiguredFiles, got %d", len(task.ConfiguredFiles))
	}

	// 3. 队长完成首轮规划，并在 inferred_time_window 中进一步精准缩放到 13:25:00 ~ 13:35:00
	finding := model.DiagnosisFinding{
		Summary:        "首轮规划完成",
		Memory:         "锁定时间窗口",
		WorkflowAction: "plan",
		InferredTimeWindow: &model.TimeWindowInference{
			StartTime: "2026-10-18 13:25:00",
			EndTime:   "2026-10-18 13:35:00",
			Reason:    "聚焦异常前置5分钟",
		},
		AcceptanceCriteria: []model.SquadAcceptanceCriterion{
			{ID: "C1", Description: "确认13:25日志无报错", Verification: "检查无异常"},
		},
	}

	// 强制重置已创建 job 的 WindowStart/End 测试动态覆盖
	_ = s.store.UpdateDiagnosis(createdJob.ID, func(j *model.DiagnosisJob) error {
		j.WindowStart = ""
		j.WindowEnd = ""
		return nil
	})

	now := time.Now().UTC()
	_ = s.store.UpdateDiagnosis(createdJob.ID, func(j *model.DiagnosisJob) error {
		j.Runs = append(j.Runs, model.DiagnosisRun{ID: "run-001", IssueID: leadIssue.ID, Status: "running", StartedAt: now, Deadline: now.Add(time.Hour), LeaseUntil: now.Add(time.Hour)})
		return diagnosis.CompleteSquad(j, "run-001", "", finding, leadIssue.MemoryRevision, now)
	})

	refreshedJob, _ := s.store.GetDiagnosis(createdJob.ID)
	if refreshedJob.WindowStart != "2026-10-18 13:25:00" || refreshedJob.WindowEnd != "2026-10-18 13:35:00" {
		t.Fatalf("expected leader plan to lock time window 2026-10-18 13:25:00 ~ 13:35:00, got start=%q, end=%q", refreshedJob.WindowStart, refreshedJob.WindowEnd)
	}

	// 4. 验证第二轮 dispatch 阶段级动态时间窗口缩小 (Dynamic Zoom-In)
	var nextLeaderIssue *model.DiagnosisIssue
	for idx := range refreshedJob.Issues {
		if refreshedJob.Issues[idx].Kind == "squad_leader" && refreshedJob.Issues[idx].Status == "todo" {
			nextLeaderIssue = &refreshedJob.Issues[idx]
			break
		}
	}
	if nextLeaderIssue == nil {
		t.Fatalf("expected next leader issue ready for dispatch")
	}

	dispatchFinding := model.DiagnosisFinding{
		Summary:        "分派存储专家排查细粒度日志",
		Memory:         "收敛到3分钟微窗口",
		WorkflowAction: "dispatch",
		Assignments: []model.SquadAssignment{
			{
				RequestID:    "req-storage-zoom",
				AgentID:      "worker",
				Component:    "storage-daemon",
				Title:        "核验13:28异常点",
				Instructions: "分析 13:27 ~ 13:30 日志",
				WindowStart:  "2026-10-18 13:27:00",
				WindowEnd:    "2026-10-18 13:30:00",
			},
		},
	}

	_ = s.store.UpdateDiagnosis(refreshedJob.ID, func(j *model.DiagnosisJob) error {
		j.Runs = append(j.Runs, model.DiagnosisRun{ID: "run-002", IssueID: nextLeaderIssue.ID, Status: "running", StartedAt: now, Deadline: now.Add(time.Hour), LeaseUntil: now.Add(time.Hour)})
		return diagnosis.CompleteSquad(j, "run-002", "", dispatchFinding, nextLeaderIssue.MemoryRevision, now)
	})

	dispatchedJob, _ := s.store.GetDiagnosis(refreshedJob.ID)
	var memberIssue *model.DiagnosisIssue
	for idx := range dispatchedJob.Issues {
		if dispatchedJob.Issues[idx].RequestKey == "req-storage-zoom" {
			memberIssue = &dispatchedJob.Issues[idx]
			break
		}
	}
	if memberIssue == nil {
		t.Fatalf("expected dispatched member issue")
	}

	// 验证子任务已继承了阶段专属的缩小时间窗口与组件
	if memberIssue.Component != "storage-daemon" {
		t.Fatalf("expected member issue component to be storage-daemon, got %q", memberIssue.Component)
	}
	if memberIssue.WindowStart != "2026-10-18 13:27:00" || memberIssue.WindowEnd != "2026-10-18 13:30:00" {
		t.Fatalf("expected member issue to have narrowed window 13:27:00 ~ 13:30:00, got %q ~ %q", memberIssue.WindowStart, memberIssue.WindowEnd)
	}

	// 验证子任务组装出来的 Task 正确使用缩小后的时间窗口
	memberRun := model.DiagnosisRun{ID: "run-003", IssueID: memberIssue.ID}
	memberTask := diagnosis.MakeTask(dispatchedJob, memberRun)
	if memberTask.WindowStart != "2026-10-18 13:27:00" || memberTask.WindowEnd != "2026-10-18 13:30:00" {
		t.Fatalf("expected member Task to reflect zoomed window, got start=%q, end=%q", memberTask.WindowStart, memberTask.WindowEnd)
	}
}
