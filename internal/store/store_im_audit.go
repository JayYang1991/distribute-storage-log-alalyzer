package store

import (
	"encoding/json"
	"sort"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"
	bolt "go.etcd.io/bbolt"
)

var imAuditLogsBucket = []byte("im_audit_logs_v1")

const imAuditLogsMaxEntries = 10000

// SaveIMActionAudit persists a single IM non-query action audit record in its own bbolt bucket.
func (s *Store) SaveIMActionAudit(entry *model.IMActionAuditLog) error {
	if entry == nil || strings.TrimSpace(entry.ID) == "" {
		return nil
	}
	copyRec := *entry
	if copyRec.Timestamp.IsZero() {
		copyRec.Timestamp = time.Now().UTC()
	}
	return s.update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists(imAuditLogsBucket)
		if err != nil {
			return err
		}
		data, err := json.Marshal(&copyRec)
		if err != nil {
			return err
		}
		if err := b.Put([]byte(copyRec.ID), data); err != nil {
			return err
		}
		pruneBucketOldest(b, imAuditLogsMaxEntries)
		return nil
	})
}

// GetIMActionAudits returns paginated, filtered IM action audit records plus summary stats.
func (s *Store) GetIMActionAudits(f model.IMActionAuditFilter) ([]model.IMActionAuditLog, int, model.IMActionAuditStats, error) {
	if f.Page <= 0 {
		f.Page = 1
	}
	if f.PageSize <= 0 {
		f.PageSize = 20
	}
	if f.PageSize > 200 {
		f.PageSize = 200
	}

	channel := strings.ToLower(strings.TrimSpace(f.Channel))
	groupID := strings.ToLower(strings.TrimSpace(f.GroupID))
	username := strings.ToLower(strings.TrimSpace(f.Username))
	routingMode := strings.ToLower(strings.TrimSpace(f.RoutingMode))
	category := strings.ToLower(strings.TrimSpace(f.Category))
	action := strings.ToLower(strings.TrimSpace(f.Action))
	status := strings.ToLower(strings.TrimSpace(f.Status))
	keyword := strings.ToLower(strings.TrimSpace(f.Keyword))

	var matched []model.IMActionAuditLog
	var stats model.IMActionAuditStats

	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(imAuditLogsBucket)
		if b == nil {
			return nil
		}
		return b.ForEach(func(_, v []byte) error {
			var rec model.IMActionAuditLog
			if err := json.Unmarshal(v, &rec); err != nil {
				return nil
			}
			if channel != "" && !strings.Contains(strings.ToLower(rec.Channel), channel) {
				return nil
			}
			if groupID != "" && !strings.Contains(strings.ToLower(rec.GroupID), groupID) {
				return nil
			}
			if username != "" && !strings.Contains(strings.ToLower(rec.Username), username) && !strings.Contains(strings.ToLower(rec.SenderID), username) {
				return nil
			}
			if routingMode != "" && strings.ToLower(rec.RoutingMode) != routingMode {
				return nil
			}
			if category != "" && strings.ToLower(rec.Category) != category {
				return nil
			}
			if action != "" && !strings.Contains(strings.ToLower(rec.Action), action) {
				return nil
			}
			if status != "" && strings.ToLower(rec.Status) != status {
				return nil
			}
			if f.StartTime != nil && rec.Timestamp.Before(*f.StartTime) {
				return nil
			}
			if f.EndTime != nil && rec.Timestamp.After(*f.EndTime) {
				return nil
			}
			if keyword != "" {
				hay := strings.ToLower(rec.Action + " " + rec.TargetID + " " + rec.ArchiveID + " " + rec.JobID + " " + rec.PipelineID + " " + rec.ToolName + " " + rec.Summary + " " + rec.ErrorMsg + " " + rec.GroupID + " " + rec.Username)
				if !strings.Contains(hay, keyword) {
					return nil
				}
			}
			stats.Total++
			switch strings.ToLower(rec.Status) {
			case "success":
				stats.Success++
			case "failed":
				stats.Failed++
			case "denied":
				stats.Denied++
			case "cancelled":
				stats.Cancelled++
			case "pending":
				stats.Pending++
			}
			matched = append(matched, rec)
			return nil
		})
	})
	if err != nil {
		return nil, 0, stats, err
	}

	sort.Slice(matched, func(i, j int) bool {
		return matched[i].Timestamp.After(matched[j].Timestamp)
	})
	total := len(matched)
	start := (f.Page - 1) * f.PageSize
	if start >= total {
		return []model.IMActionAuditLog{}, total, stats, nil
	}
	end := start + f.PageSize
	if end > total {
		end = total
	}
	return matched[start:end], total, stats, nil
}

// ClearIMActionAudits deletes all dedicated IM action audit records without touching general system AuditLogs.
func (s *Store) ClearIMActionAudits() error {
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(imAuditLogsBucket)
		if b == nil {
			return nil
		}
		return tx.DeleteBucket(imAuditLogsBucket)
	})
}
