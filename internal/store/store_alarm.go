package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"dist-log-analyzer/internal/model"
	bolt "go.etcd.io/bbolt"
)

// ================= 告警数据存取与生命周期管理 =================

// SaveAlarm 保存告警实体
func (s *Store) SaveAlarm(a *model.Alarm) error {
	data, err := json.Marshal(a)
	if err != nil {
		return err
	}
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketAlarms)
		return b.Put([]byte(a.ID), data)
	})
}

// GetAlarm 根据 ID 获取告警
func (s *Store) GetAlarm(id string) (*model.Alarm, error) {
	var a *model.Alarm
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketAlarms)
		data := b.Get([]byte(id))
		if data == nil {
			return errors.New("alarm not found")
		}
		return json.Unmarshal(data, &a)
	})
	return a, err
}

// FindActiveAlarm 查找指定节点上尚未解除的同类型活跃告警 (用于聚合去重)
func (s *Store) FindActiveAlarm(nodeID, alarmType string) (*model.Alarm, error) {
	var target *model.Alarm
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketAlarms)
		return b.ForEach(func(k, v []byte) error {
			var a model.Alarm
			if err := json.Unmarshal(v, &a); err == nil {
				if a.NodeID == nodeID && a.AlarmType == alarmType && a.Status != model.AlarmStatusResolved {
					target = &a
					return nil
				}
			}
			return nil
		})
	})
	if target == nil {
		return nil, errors.New("active alarm not found")
	}
	return target, err
}

// CreateOrAggregateAlarm 创建新告警，或对已存在的活跃告警执行频次累加与更新 (防止告警风暴)
func (s *Store) CreateOrAggregateAlarm(in *model.Alarm) (*model.Alarm, error) {
	var result *model.Alarm
	err := s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketAlarms)
		if b == nil {
			return errors.New("bucket alarms not found")
		}

		var existing *model.Alarm
		c := b.Cursor()
		for k, v := c.First(); k != nil; k, v = c.Next() {
			var a model.Alarm
			if err := json.Unmarshal(v, &a); err == nil {
				if a.NodeID == in.NodeID && a.AlarmType == in.AlarmType && a.Status == model.AlarmStatusActive {
					existing = &a
					break
				}
			}
		}

		now := time.Now()
		if existing != nil {
			existing.Count++
			existing.LastOccurAt = now
			existing.Message = in.Message
			if in.Severity != "" {
				existing.Severity = in.Severity
			}
			if in.Title != "" {
				existing.Title = in.Title
			}
			data, err := json.Marshal(existing)
			if err != nil {
				return err
			}
			if err := b.Put([]byte(existing.ID), data); err != nil {
				return err
			}
			result = existing
			return nil
		}

		if in.ID == "" {
			in.ID = fmt.Sprintf("alm_%d_%s", now.UnixNano()/1e6, in.AlarmType)
		}
		if in.Status == "" {
			in.Status = model.AlarmStatusActive
		}
		if in.Count <= 0 {
			in.Count = 1
		}
		if in.FirstOccurAt.IsZero() {
			in.FirstOccurAt = now
		}
		in.LastOccurAt = now

		data, err := json.Marshal(in)
		if err != nil {
			return err
		}
		if err := b.Put([]byte(in.ID), data); err != nil {
			return err
		}
		result = in
		return nil
	})
	return result, err
}

// ResolveAlarm 自动消警：将指定节点和类型的未恢复告警标记为 resolved
func (s *Store) ResolveAlarm(nodeID, alarmType string) (*model.Alarm, error) {
	var result *model.Alarm
	err := s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketAlarms)
		if b == nil {
			return errors.New("bucket alarms not found")
		}

		var existing *model.Alarm
		c := b.Cursor()
		for k, v := c.First(); k != nil; k, v = c.Next() {
			var a model.Alarm
			if err := json.Unmarshal(v, &a); err == nil {
				if a.NodeID == nodeID && a.AlarmType == alarmType && a.Status != model.AlarmStatusResolved {
					existing = &a
					break
				}
			}
		}

		if existing == nil {
			return nil
		}

		now := time.Now()
		existing.Status = model.AlarmStatusResolved
		existing.ResolvedAt = &now
		data, err := json.Marshal(existing)
		if err != nil {
			return err
		}
		if err := b.Put([]byte(existing.ID), data); err != nil {
			return err
		}
		result = existing
		return nil
	})
	return result, err
}

// ListAlarms 查询告警列表 (按最后发生时间倒序)，支持 statusFilter (active / resolved / all)
func (s *Store) ListAlarms(statusFilter string) ([]*model.Alarm, error) {
	var list []*model.Alarm
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketAlarms)
		return b.ForEach(func(k, v []byte) error {
			var a model.Alarm
			if err := json.Unmarshal(v, &a); err == nil {
				if statusFilter == "" || statusFilter == "all" || a.Status == statusFilter || (statusFilter == "active" && a.Status != model.AlarmStatusResolved) {
					list = append(list, &a)
				}
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}

	// 内存按 LastOccurAt 降序快速排序
	sort.Slice(list, func(i, j int) bool {
		return list[i].LastOccurAt.After(list[j].LastOccurAt)
	})
	return list, nil
}

// AcknowledgeAlarm 管理员确认告警
func (s *Store) AcknowledgeAlarm(id string) error {
	a, err := s.GetAlarm(id)
	if err != nil {
		return err
	}
	if a.Status == model.AlarmStatusResolved {
		return errors.New("已恢复的告警无需确认")
	}
	a.Status = model.AlarmStatusAcknowledged
	return s.SaveAlarm(a)
}

// ManualResolveAlarm 管理员手动消警
func (s *Store) ManualResolveAlarm(id string) error {
	a, err := s.GetAlarm(id)
	if err != nil {
		return err
	}
	now := time.Now()
	a.Status = model.AlarmStatusResolved
	a.ResolvedAt = &now
	return s.SaveAlarm(a)
}

// DeleteAlarm 删除一条告警
func (s *Store) DeleteAlarm(id string) error {
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketAlarms)
		return b.Delete([]byte(id))
	})
}

// ClearResolvedAlarms 清理全部已恢复的历史告警
func (s *Store) ClearResolvedAlarms() (int, error) {
	var count int
	err := s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketAlarms)
		if b == nil {
			return errors.New("bucket alarms not found")
		}
		var toDelete [][]byte
		c := b.Cursor()
		for k, v := c.First(); k != nil; k, v = c.Next() {
			var a model.Alarm
			if err := json.Unmarshal(v, &a); err == nil {
				if a.Status == model.AlarmStatusResolved {
					toDelete = append(toDelete, k)
				}
			}
		}
		for _, k := range toDelete {
			_ = b.Delete(k)
			count++
		}
		return nil
	})
	return count, err
}

// GetAlarmSummary 统计活跃告警数据
func (s *Store) GetAlarmSummary() model.AlarmSummary {
	var sum model.AlarmSummary
	_ = s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketAlarms)
		return b.ForEach(func(k, v []byte) error {
			var a model.Alarm
			if err := json.Unmarshal(v, &a); err == nil {
				if a.Status != model.AlarmStatusResolved {
					sum.TotalActive++
					switch a.Severity {
					case model.SeverityCritical:
						sum.CriticalCount++
					case model.SeverityWarning:
						sum.WarningCount++
					default:
						sum.InfoCount++
					}
				}
			}
			return nil
		})
	})
	return sum
}
