package store

import (
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestStore_AlarmLifecycleAndAggregation(t *testing.T) {
	s, cleanup := setupTestStore(t)
	defer cleanup()

	nodeID := "worker-node-1"
	alarmType := "DISK_FULL"

	// 1. 首次触发告警
	alm1 := &model.Alarm{
		NodeID:    nodeID,
		NodeName:  "Worker 1",
		NodeIP:    "192.168.1.101",
		AlarmType: alarmType,
		Severity:  model.SeverityCritical,
		Title:     "存储空间不足",
		Message:   "可用磁盘空间小于 1GB",
	}

	created, err := s.CreateOrAggregateAlarm(alm1)
	if err != nil {
		t.Fatalf("CreateOrAggregateAlarm failed: %v", err)
	}
	if created.Count != 1 || created.Status != model.AlarmStatusActive {
		t.Errorf("expected count 1 and active status, got count=%d, status=%s", created.Count, created.Status)
	}

	// 2. 同节点同类型重复触发告警 (验证消抖聚合)
	alm2 := &model.Alarm{
		NodeID:    nodeID,
		AlarmType: alarmType,
		Severity:  model.SeverityCritical,
		Message:   "可用磁盘空间剩余 800MB",
	}

	aggregated, err := s.CreateOrAggregateAlarm(alm2)
	if err != nil {
		t.Fatalf("aggregate alarm failed: %v", err)
	}
	if aggregated.ID != created.ID {
		t.Errorf("expected same alarm ID after aggregation, got %s vs %s", aggregated.ID, created.ID)
	}
	if aggregated.Count != 2 {
		t.Errorf("expected count 2, got %d", aggregated.Count)
	}

	// 3. 查询当前活跃告警
	active, err := s.FindActiveAlarm(nodeID, alarmType)
	if err != nil || active == nil {
		t.Fatalf("FindActiveAlarm failed: %v", err)
	}
	if active.ID != created.ID {
		t.Errorf("active alarm ID mismatch")
	}

	// 4. 管理员确认告警 (Acknowledge)
	if err := s.AcknowledgeAlarm(created.ID); err != nil {
		t.Fatalf("AcknowledgeAlarm failed: %v", err)
	}
	acked, _ := s.GetAlarm(created.ID)
	if acked.Status != model.AlarmStatusAcknowledged {
		t.Errorf("expected acknowledged status, got %s", acked.Status)
	}

	// 5. 告警摘要统计 (GetAlarmSummary)
	summary := s.GetAlarmSummary()
	if summary.TotalActive != 1 {
		t.Errorf("expected 1 total active, got %d", summary.TotalActive)
	}
	if summary.CriticalCount != 1 {
		t.Errorf("expected 1 critical, got %d", summary.CriticalCount)
	}

	// 6. 系统自愈消警 (ResolveAlarm)
	resolved, err := s.ResolveAlarm(nodeID, alarmType)
	if err != nil || resolved == nil {
		t.Fatalf("ResolveAlarm failed: %v", err)
	}
	if resolved.Status != model.AlarmStatusResolved || resolved.ResolvedAt == nil {
		t.Errorf("expected resolved status")
	}

	// 再次查询活跃告警应为空
	_, err = s.FindActiveAlarm(nodeID, alarmType)
	if err == nil {
		t.Errorf("expected error when querying resolved alarm as active, got nil")
	}

	// 7. 清理已解除告警 (ClearResolvedAlarms)
	clearedCount, err := s.ClearResolvedAlarms()
	if err != nil {
		t.Fatalf("ClearResolvedAlarms failed: %v", err)
	}
	if clearedCount != 1 {
		t.Errorf("expected 1 cleared alarm, got %d", clearedCount)
	}

	// 验证已被彻底删除
	_, err = s.GetAlarm(created.ID)
	if err == nil {
		t.Errorf("expected error getting cleared alarm, got nil")
	}
}

func TestStore_ManualResolveAlarm(t *testing.T) {
	s, cleanup := setupTestStore(t)
	defer cleanup()

	alm := &model.Alarm{
		NodeID:    "worker-node-2",
		AlarmType: "HIGH_MEMORY",
		Severity:  model.SeverityWarning,
		Title:     "内存过载",
		Message:   "内存使用率 95%",
	}

	created, err := s.CreateOrAggregateAlarm(alm)
	if err != nil {
		t.Fatalf("CreateOrAggregateAlarm failed: %v", err)
	}

	// 手动解除
	if err := s.ManualResolveAlarm(created.ID); err != nil {
		t.Fatalf("ManualResolveAlarm failed: %v", err)
	}

	res, err := s.GetAlarm(created.ID)
	if err != nil || res.Status != model.AlarmStatusResolved {
		t.Errorf("expected resolved status after manual resolve")
	}
	if res.ResolvedAt == nil {
		t.Errorf("expected ResolvedAt timestamp to be set")
	}

	// 按状态列出告警
	alarms, err := s.ListAlarms(model.AlarmStatusResolved)
	if err != nil || len(alarms) != 1 {
		t.Errorf("expected 1 resolved alarm in list")
	}

	// 单独删除告警
	if err := s.DeleteAlarm(created.ID); err != nil {
		t.Fatalf("DeleteAlarm failed: %v", err)
	}
}
