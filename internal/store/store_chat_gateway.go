package store

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"
	bolt "go.etcd.io/bbolt"
)

var (
	chatBindingsBucket      = []byte("chat_bindings_v1")
	chatDraftsBucket        = []byte("chat_drafts_v1")
	chatInboundDedupBucket  = []byte("chat_inbound_dedup_v1")
	chatOutboundBucket      = []byte("chat_outbound_v1")
	chatFileUploadsBucket   = []byte("chat_file_uploads_v1")
	chatGroupArchivesBucket = []byte("chat_group_archives_v1")
	chatSessionsBucket      = []byte("chat_sessions_v1")
)

const (
	chatDedupMaxEntries       = 2000
	chatOutboundMaxEntries    = 2000
	chatFileUploadsMaxEntries = 5000
)

var chatGatewayConfigKey = []byte("chat_gateway_config_v1")

func chatBotMessageIndexKey(channel, groupID, botMsgID string) []byte {
	return []byte("msg\x00" + strings.TrimSpace(channel) + "\x00" + strings.TrimSpace(groupID) + "\x00" + strings.TrimSpace(botMsgID))
}

func chatThreadIndexKey(channel, groupID, threadID string) []byte {
	return []byte("thr\x00" + strings.TrimSpace(channel) + "\x00" + strings.TrimSpace(groupID) + "\x00" + strings.TrimSpace(threadID))
}

func chatDedupKey(channel, messageID string) []byte {
	h := sha256.Sum256([]byte(strings.TrimSpace(channel) + "\x00" + strings.TrimSpace(messageID)))
	return []byte(hex.EncodeToString(h[:]))
}

func seqKey(seq uint64) []byte {
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], seq)
	return buf[:]
}

func pruneBucketOldest(b *bolt.Bucket, maxEntries int) {
	if b == nil || maxEntries <= 0 {
		return
	}
	stats := b.Stats()
	excess := stats.KeyN - maxEntries
	if excess <= 0 {
		return
	}
	c := b.Cursor()
	for k, _ := c.First(); k != nil && excess > 0; k, _ = c.Next() {
		_ = c.Delete()
		excess--
	}
}

func (s *Store) SaveChatBinding(rec *model.ChatBindingRecord) error {
	if rec == nil || strings.TrimSpace(rec.ID) == "" {
		return errors.New("chat binding id is required")
	}
	copyRec := *rec
	if copyRec.CreatedAt.IsZero() {
		copyRec.CreatedAt = time.Now().UTC()
	}
	return s.update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists(chatBindingsBucket)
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
		if strings.TrimSpace(copyRec.BotMessageID) != "" {
			if err := b.Put(chatBotMessageIndexKey(copyRec.Channel, copyRec.GroupID, copyRec.BotMessageID), data); err != nil {
				return err
			}
		}
		if strings.TrimSpace(copyRec.ThreadID) != "" && (strings.TrimSpace(copyRec.JobID) != "" || strings.TrimSpace(copyRec.DraftID) != "") {
			if err := b.Put(chatThreadIndexKey(copyRec.Channel, copyRec.GroupID, copyRec.ThreadID), data); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) BindChatBotMessage(bindingID, channel, groupID, botMsgID string) (*model.ChatBindingRecord, error) {
	bindingID = strings.TrimSpace(bindingID)
	botMsgID = strings.TrimSpace(botMsgID)
	if bindingID == "" || botMsgID == "" {
		return nil, errors.New("binding_id and bot_message_id are required")
	}
	var out *model.ChatBindingRecord
	err := s.update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists(chatBindingsBucket)
		if err != nil {
			return err
		}
		raw := b.Get([]byte(bindingID))
		if raw == nil {
			return errors.New("chat binding not found")
		}
		var rec model.ChatBindingRecord
		if err := json.Unmarshal(raw, &rec); err != nil {
			return err
		}
		if strings.TrimSpace(channel) != "" {
			rec.Channel = strings.TrimSpace(channel)
		}
		if strings.TrimSpace(groupID) != "" {
			rec.GroupID = strings.TrimSpace(groupID)
		}
		rec.BotMessageID = botMsgID
		data, err := json.Marshal(&rec)
		if err != nil {
			return err
		}
		if err := b.Put([]byte(rec.ID), data); err != nil {
			return err
		}
		if err := b.Put(chatBotMessageIndexKey(rec.Channel, rec.GroupID, rec.BotMessageID), data); err != nil {
			return err
		}
		if strings.TrimSpace(rec.ThreadID) != "" && (strings.TrimSpace(rec.JobID) != "" || strings.TrimSpace(rec.DraftID) != "") {
			if err := b.Put(chatThreadIndexKey(rec.Channel, rec.GroupID, rec.ThreadID), data); err != nil {
				return err
			}
		}
		out = &rec
		return nil
	})
	return out, err
}

func (s *Store) GetChatBindingByBotMessage(channel, groupID, botMsgID string) (*model.ChatBindingRecord, error) {
	if strings.TrimSpace(botMsgID) == "" {
		return nil, nil
	}
	var out *model.ChatBindingRecord
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(chatBindingsBucket)
		if b == nil {
			return nil
		}
		raw := b.Get(chatBotMessageIndexKey(channel, groupID, botMsgID))
		if raw == nil {
			return nil
		}
		var rec model.ChatBindingRecord
		if err := json.Unmarshal(raw, &rec); err != nil {
			return err
		}
		out = &rec
		return nil
	})
	return out, err
}

// GetLatestChatBindingByThread returns the most recent job/draft binding recorded for the given IM thread.
func (s *Store) GetLatestChatBindingByThread(channel, groupID, threadID string) (*model.ChatBindingRecord, error) {
	threadID = strings.TrimSpace(threadID)
	if threadID == "" {
		return nil, nil
	}
	var out *model.ChatBindingRecord
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(chatBindingsBucket)
		if b == nil {
			return nil
		}
		raw := b.Get(chatThreadIndexKey(channel, groupID, threadID))
		if raw == nil {
			return nil
		}
		var rec model.ChatBindingRecord
		if err := json.Unmarshal(raw, &rec); err != nil {
			return err
		}
		out = &rec
		return nil
	})
	return out, err
}

// HasChatBindingForJob reports whether a chat binding exists for the given (channel, groupID, jobID).
func (s *Store) HasChatBindingForJob(channel, groupID, jobID string) bool {
	ch := strings.TrimSpace(channel)
	gid := strings.TrimSpace(groupID)
	jid := strings.TrimSpace(jobID)
	if ch == "" || gid == "" || jid == "" {
		return false
	}
	found := false
	_ = s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(chatBindingsBucket)
		if b == nil {
			return nil
		}
		c := b.Cursor()
		for k, v := c.First(); k != nil; k, v = c.Next() {
			var rec model.ChatBindingRecord
			if err := json.Unmarshal(v, &rec); err != nil {
				continue
			}
			if rec.JobID == jid && strings.EqualFold(strings.TrimSpace(rec.Channel), ch) && strings.TrimSpace(rec.GroupID) == gid {
				found = true
				return nil
			}
		}
		return nil
	})
	return found
}

// ListChatBindingsByGroup returns chat bindings belonging to (channel, groupID), sorted newest-first.
func (s *Store) ListChatBindingsByGroup(channel, groupID string, limit int) ([]model.ChatBindingRecord, error) {
	ch := strings.TrimSpace(channel)
	if ch == "" {
		ch = "internal"
	}
	gid := strings.TrimSpace(groupID)
	if gid == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = 50
	}
	var list []model.ChatBindingRecord
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(chatBindingsBucket)
		if b == nil {
			return nil
		}
		return b.ForEach(func(k, v []byte) error {
			ks := string(k)
			if strings.HasPrefix(ks, "msg\x00") || strings.HasPrefix(ks, "thr\x00") {
				return nil
			}
			var rec model.ChatBindingRecord
			if err := json.Unmarshal(v, &rec); err != nil {
				return nil
			}
			recCh := strings.TrimSpace(rec.Channel)
			if recCh == "" {
				recCh = "internal"
			}
			if recCh == ch && strings.TrimSpace(rec.GroupID) == gid {
				list = append(list, rec)
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(list, func(i, j int) bool {
		return list[i].CreatedAt.After(list[j].CreatedAt)
	})
	if len(list) > limit {
		list = list[:limit]
	}
	return list, nil
}

func (s *Store) SaveChatDraft(draft *model.ChatPendingDraft) error {
	if draft == nil || strings.TrimSpace(draft.ID) == "" {
		return errors.New("chat draft id is required")
	}
	copyDraft := *draft
	now := time.Now().UTC()
	if copyDraft.CreatedAt.IsZero() {
		copyDraft.CreatedAt = now
	}
	return s.update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists(chatDraftsBucket)
		if err != nil {
			return err
		}
		data, err := json.Marshal(&copyDraft)
		if err != nil {
			return err
		}
		if err := b.Put([]byte(copyDraft.ID), data); err != nil {
			return err
		}
		var expiredKeys [][]byte
		_ = b.ForEach(func(k, v []byte) error {
			var d model.ChatPendingDraft
			if err := json.Unmarshal(v, &d); err == nil && !d.ExpiresAt.IsZero() && now.After(d.ExpiresAt) {
				keyCopy := append([]byte(nil), k...)
				expiredKeys = append(expiredKeys, keyCopy)
			}
			return nil
		})
		for _, k := range expiredKeys {
			_ = b.Delete(k)
		}
		return nil
	})
}

// ListPendingChatDrafts returns unexpired pending drafts matching the given channel/group (and optional owner), sorted newest-first.
func (s *Store) ListPendingChatDrafts(channel, groupID, owner string, now time.Time) ([]model.ChatPendingDraft, error) {
	ch := strings.TrimSpace(channel)
	gid := strings.TrimSpace(groupID)
	own := strings.TrimSpace(owner)
	if now.IsZero() {
		now = time.Now().UTC()
	}
	out := make([]model.ChatPendingDraft, 0)
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(chatDraftsBucket)
		if b == nil {
			return nil
		}
		return b.ForEach(func(_, v []byte) error {
			var d model.ChatPendingDraft
			if err := json.Unmarshal(v, &d); err != nil {
				return nil
			}
			if !d.ExpiresAt.IsZero() && now.After(d.ExpiresAt) {
				return nil
			}
			if ch != "" && !strings.EqualFold(strings.TrimSpace(d.Channel), ch) {
				return nil
			}
			if strings.TrimSpace(d.GroupID) != gid {
				return nil
			}
			if own != "" && d.Owner != own {
				return nil
			}
			out = append(out, d)
			return nil
		})
	})
	sort.Slice(out, func(i, j int) bool {
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	return out, err
}

func (s *Store) GetChatDraft(id string) (*model.ChatPendingDraft, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, nil
	}
	var out *model.ChatPendingDraft
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(chatDraftsBucket)
		if b == nil {
			return nil
		}
		raw := b.Get([]byte(id))
		if raw == nil {
			return nil
		}
		var d model.ChatPendingDraft
		if err := json.Unmarshal(raw, &d); err != nil {
			return err
		}
		out = &d
		return nil
	})
	return out, err
}

func (s *Store) DeleteChatDraft(id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil
	}
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(chatDraftsBucket)
		if b == nil {
			return nil
		}
		return b.Delete([]byte(id))
	})
}

func (s *Store) GetChatInboundDedup(channel, msgID string) (*model.ChatInboundResponse, error) {
	if strings.TrimSpace(msgID) == "" {
		return nil, nil
	}
	var out *model.ChatInboundResponse
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(chatInboundDedupBucket)
		if b == nil {
			return nil
		}
		raw := b.Get(chatDedupKey(channel, msgID))
		if raw == nil {
			return nil
		}
		var resp model.ChatInboundResponse
		if err := json.Unmarshal(raw, &resp); err != nil {
			return err
		}
		out = &resp
		return nil
	})
	return out, err
}

func (s *Store) SaveChatInboundDedup(channel, msgID string, resp *model.ChatInboundResponse) error {
	if strings.TrimSpace(msgID) == "" || resp == nil {
		return nil
	}
	return s.update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists(chatInboundDedupBucket)
		if err != nil {
			return err
		}
		data, err := json.Marshal(resp)
		if err != nil {
			return err
		}
		if err := b.Put(chatDedupKey(channel, msgID), data); err != nil {
			return err
		}
		pruneBucketOldest(b, chatDedupMaxEntries)
		return nil
	})
}

func (s *Store) AppendChatOutboundEvent(ev *model.ChatOutboundEvent) (uint64, error) {
	if ev == nil {
		return 0, errors.New("outbound event is nil")
	}
	var seq uint64
	err := s.update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists(chatOutboundBucket)
		if err != nil {
			return err
		}
		next, err := b.NextSequence()
		if err != nil {
			return err
		}
		seq = next
		copyEv := *ev
		copyEv.Seq = seq
		if copyEv.CreatedAt.IsZero() {
			copyEv.CreatedAt = time.Now().UTC()
		}
		data, err := json.Marshal(&copyEv)
		if err != nil {
			return err
		}
		if err := b.Put(seqKey(seq), data); err != nil {
			return err
		}
		pruneBucketOldest(b, chatOutboundMaxEntries)
		return nil
	})
	if err == nil {
		ev.Seq = seq
	}
	return seq, err
}

func (s *Store) ListChatOutboundEventsAfter(afterSeq uint64, channel string, limit int) ([]model.ChatOutboundEvent, error) {
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	channel = strings.TrimSpace(channel)
	out := make([]model.ChatOutboundEvent, 0)
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(chatOutboundBucket)
		if b == nil {
			return nil
		}
		c := b.Cursor()
		start := seqKey(afterSeq + 1)
		for k, v := c.Seek(start); k != nil; k, v = c.Next() {
			var ev model.ChatOutboundEvent
			if err := json.Unmarshal(v, &ev); err != nil {
				continue
			}
			if ev.Seq <= afterSeq {
				continue
			}
			if channel != "" && ev.Channel != channel {
				continue
			}
			out = append(out, ev)
			if len(out) >= limit {
				break
			}
		}
		return nil
	})
	return out, err
}

// SaveChatGatewayConfig persists the IM chat gateway configuration in bucketSettings
// so it survives restarts and replicates across Active-Standby HA snapshots.
func (s *Store) SaveChatGatewayConfig(cfg *model.ChatGatewayConfig) error {
	if cfg == nil {
		return errors.New("chat gateway config is required")
	}
	copyCfg := *cfg
	copyCfg.Secret = strings.TrimSpace(copyCfg.Secret)
	copyCfg.PublicWebURL = strings.TrimRight(strings.TrimSpace(copyCfg.PublicWebURL), "/")
	return s.update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists(bucketSettings)
		if err != nil {
			return err
		}
		data, err := json.Marshal(&copyCfg)
		if err != nil {
			return err
		}
		return b.Put(chatGatewayConfigKey, data)
	})
}

// GetChatGatewayConfig returns the persisted IM chat gateway configuration, or nil if unset.
func (s *Store) GetChatGatewayConfig() (*model.ChatGatewayConfig, error) {
	var out *model.ChatGatewayConfig
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketSettings)
		if b == nil {
			return nil
		}
		raw := b.Get(chatGatewayConfigKey)
		if len(raw) == 0 {
			return nil
		}
		var cfg model.ChatGatewayConfig
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return err
		}
		out = &cfg
		return nil
	})
	return out, err
}

func chatFileUploadPrimaryKey(archiveID string) []byte {
	return []byte("arc\x00" + strings.TrimSpace(archiveID))
}

func chatFileUploadKeyIndex(channel, groupID, imFileKey string) []byte {
	return []byte("key\x00" + strings.TrimSpace(channel) + "\x00" + strings.TrimSpace(groupID) + "\x00" + strings.TrimSpace(imFileKey))
}

func chatFileUploadSHAIndex(channel, groupID, sha256Hex string) []byte {
	return []byte("sha\x00" + strings.TrimSpace(channel) + "\x00" + strings.TrimSpace(groupID) + "\x00" + strings.ToLower(strings.TrimSpace(sha256Hex)))
}

// SaveChatFileUpload persists a mapping between an IM file identifier/hash and a platform archive ID.
func (s *Store) SaveChatFileUpload(rec *model.ChatFileUploadRecord) error {
	if rec == nil || strings.TrimSpace(rec.ArchiveID) == "" {
		return errors.New("chat file upload archive_id is required")
	}
	copyRec := *rec
	copyRec.Channel = strings.TrimSpace(copyRec.Channel)
	if copyRec.Channel == "" {
		copyRec.Channel = "internal"
	}
	copyRec.GroupID = strings.TrimSpace(copyRec.GroupID)
	copyRec.IMFileKey = strings.TrimSpace(copyRec.IMFileKey)
	copyRec.SHA256 = strings.ToLower(strings.TrimSpace(copyRec.SHA256))
	copyRec.ArchiveID = strings.TrimSpace(copyRec.ArchiveID)
	if copyRec.CreatedAt.IsZero() {
		copyRec.CreatedAt = time.Now().UTC()
	}
	return s.update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists(chatFileUploadsBucket)
		if err != nil {
			return err
		}
		data, err := json.Marshal(&copyRec)
		if err != nil {
			return err
		}
		if err := b.Put(chatFileUploadPrimaryKey(copyRec.ArchiveID), data); err != nil {
			return err
		}
		if copyRec.IMFileKey != "" && copyRec.GroupID != "" {
			if err := b.Put(chatFileUploadKeyIndex(copyRec.Channel, copyRec.GroupID, copyRec.IMFileKey), []byte(copyRec.ArchiveID)); err != nil {
				return err
			}
		}
		if copyRec.SHA256 != "" && copyRec.GroupID != "" {
			if err := b.Put(chatFileUploadSHAIndex(copyRec.Channel, copyRec.GroupID, copyRec.SHA256), []byte(copyRec.ArchiveID)); err != nil {
				return err
			}
		}
		pruneBucketOldest(b, chatFileUploadsMaxEntries)
		return nil
	})
}

func (s *Store) findChatFileUploadByIndex(idxKey []byte) (*model.ChatFileUploadRecord, error) {
	var out *model.ChatFileUploadRecord
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(chatFileUploadsBucket)
		if b == nil {
			return nil
		}
		arcID := b.Get(idxKey)
		if len(arcID) == 0 {
			return nil
		}
		raw := b.Get(chatFileUploadPrimaryKey(string(arcID)))
		if len(raw) == 0 {
			return nil
		}
		var rec model.ChatFileUploadRecord
		if err := json.Unmarshal(raw, &rec); err != nil {
			return err
		}
		out = &rec
		return nil
	})
	return out, err
}

// FindChatFileUploadByKey looks up a previously uploaded archive by IM file key inside the same channel and group.
func (s *Store) FindChatFileUploadByKey(channel, groupID, imFileKey string) (*model.ChatFileUploadRecord, error) {
	if strings.TrimSpace(groupID) == "" || strings.TrimSpace(imFileKey) == "" {
		return nil, nil
	}
	ch := strings.TrimSpace(channel)
	if ch == "" {
		ch = "internal"
	}
	return s.findChatFileUploadByIndex(chatFileUploadKeyIndex(ch, groupID, imFileKey))
}

// FindChatFileUploadBySHA256 looks up a previously uploaded archive by SHA256 inside the same channel and group.
func (s *Store) FindChatFileUploadBySHA256(channel, groupID, sha256Hex string) (*model.ChatFileUploadRecord, error) {
	if strings.TrimSpace(groupID) == "" || strings.TrimSpace(sha256Hex) == "" {
		return nil, nil
	}
	ch := strings.TrimSpace(channel)
	if ch == "" {
		ch = "internal"
	}
	return s.findChatFileUploadByIndex(chatFileUploadSHAIndex(ch, groupID, sha256Hex))
}

// GetChatFileUploadByArchive returns the IM upload metadata record for a given archive ID, if it came from IM.
func (s *Store) GetChatFileUploadByArchive(archiveID string) (*model.ChatFileUploadRecord, error) {
	archiveID = strings.TrimSpace(archiveID)
	if archiveID == "" {
		return nil, nil
	}
	var out *model.ChatFileUploadRecord
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(chatFileUploadsBucket)
		if b == nil {
			return nil
		}
		raw := b.Get(chatFileUploadPrimaryKey(archiveID))
		if len(raw) == 0 {
			return nil
		}
		var rec model.ChatFileUploadRecord
		if err := json.Unmarshal(raw, &rec); err != nil {
			return err
		}
		out = &rec
		return nil
	})
	return out, err
}

// ListChatFileUploadsByGroup returns IM file upload records belonging to (channel, groupID), sorted newest-first.
func (s *Store) ListChatFileUploadsByGroup(channel, groupID string, limit int) ([]model.ChatFileUploadRecord, error) {
	ch := strings.TrimSpace(channel)
	if ch == "" {
		ch = "internal"
	}
	gid := strings.TrimSpace(groupID)
	if gid == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = 50
	}
	var list []model.ChatFileUploadRecord
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(chatFileUploadsBucket)
		if b == nil {
			return nil
		}
		return b.ForEach(func(k, v []byte) error {
			if !strings.HasPrefix(string(k), "arc\x00") {
				return nil
			}
			var rec model.ChatFileUploadRecord
			if err := json.Unmarshal(v, &rec); err != nil {
				return nil
			}
			recCh := strings.TrimSpace(rec.Channel)
			if recCh == "" {
				recCh = "internal"
			}
			if recCh == ch && strings.TrimSpace(rec.GroupID) == gid {
				list = append(list, rec)
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(list, func(i, j int) bool {
		return list[i].CreatedAt.After(list[j].CreatedAt)
	})
	if len(list) > limit {
		list = list[:limit]
	}
	return list, nil
}

// MarkChatFilePrecheckNotified atomically records that a precheck alert has been sent for archiveID.
// Returns (true, nil) if this call transitioned PrecheckNotified from false to true.
func (s *Store) MarkChatFilePrecheckNotified(archiveID string) (bool, error) {
	archiveID = strings.TrimSpace(archiveID)
	if archiveID == "" {
		return false, nil
	}
	updated := false
	err := s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(chatFileUploadsBucket)
		if b == nil {
			return nil
		}
		pk := chatFileUploadPrimaryKey(archiveID)
		raw := b.Get(pk)
		if len(raw) == 0 {
			return nil
		}
		var rec model.ChatFileUploadRecord
		if err := json.Unmarshal(raw, &rec); err != nil {
			return err
		}
		if rec.PrecheckNotified {
			return nil
		}
		rec.PrecheckNotified = true
		data, err := json.Marshal(&rec)
		if err != nil {
			return err
		}
		if err := b.Put(pk, data); err != nil {
			return err
		}
		updated = true
		return nil
	})
	return updated, err
}

func chatGroupArchiveKey(channel, groupID string) []byte {
	return []byte(strings.ToLower(strings.TrimSpace(channel)) + "\x00" + strings.TrimSpace(groupID))
}

// SaveChatGroupArchive persists the active single-append archive binding for a (channel, group_id) pair.
func (s *Store) SaveChatGroupArchive(rec *model.ChatGroupArchiveRecord) error {
	if rec == nil || strings.TrimSpace(rec.GroupID) == "" || strings.TrimSpace(rec.ArchiveID) == "" {
		return errors.New("chat group archive record requires group_id and archive_id")
	}
	copyRec := *rec
	copyRec.Channel = strings.TrimSpace(copyRec.Channel)
	copyRec.GroupID = strings.TrimSpace(copyRec.GroupID)
	copyRec.GroupName = strings.TrimSpace(copyRec.GroupName)
	copyRec.ArchiveID = strings.TrimSpace(copyRec.ArchiveID)
	now := time.Now().UTC()
	if copyRec.CreatedAt.IsZero() {
		copyRec.CreatedAt = now
	}
	copyRec.UpdatedAt = now
	raw, err := json.Marshal(&copyRec)
	if err != nil {
		return err
	}
	return s.update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists(chatGroupArchivesBucket)
		if err != nil {
			return err
		}
		return b.Put(chatGroupArchiveKey(copyRec.Channel, copyRec.GroupID), raw)
	})
}

// GetChatGroupArchive looks up the active single-append archive binding for (channel, groupID).
func (s *Store) GetChatGroupArchive(channel, groupID string) (*model.ChatGroupArchiveRecord, error) {
	if strings.TrimSpace(groupID) == "" {
		return nil, nil
	}
	var out *model.ChatGroupArchiveRecord
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(chatGroupArchivesBucket)
		if b == nil {
			return nil
		}
		raw := b.Get(chatGroupArchiveKey(channel, groupID))
		if len(raw) == 0 {
			return nil
		}
		var rec model.ChatGroupArchiveRecord
		if err := json.Unmarshal(raw, &rec); err != nil {
			return err
		}
		out = &rec
		return nil
	})
	return out, err
}

// DeleteChatGroupArchive removes the active single-append archive binding for (channel, groupID).
func (s *Store) DeleteChatGroupArchive(channel, groupID string) error {
	if strings.TrimSpace(groupID) == "" {
		return nil
	}
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(chatGroupArchivesBucket)
		if b == nil {
			return nil
		}
		return b.Delete(chatGroupArchiveKey(channel, groupID))
	})
}

// ListChatGroupArchives returns all persisted group single-append archive bindings.
func (s *Store) ListChatGroupArchives() ([]*model.ChatGroupArchiveRecord, error) {
	var out []*model.ChatGroupArchiveRecord
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(chatGroupArchivesBucket)
		if b == nil {
			return nil
		}
		return b.ForEach(func(_, v []byte) error {
			var rec model.ChatGroupArchiveRecord
			if err := json.Unmarshal(v, &rec); err != nil {
				return err
			}
			out = append(out, &rec)
			return nil
		})
	})
	return out, err
}

// ChatSessionKey builds a normalized composite key isolating chat sessions by (channel, group_id, thread_id).
func ChatSessionKey(channel, groupID, threadID string) string {
	ch := strings.TrimSpace(channel)
	if ch == "" {
		ch = "internal"
	}
	return ch + "\x00" + strings.TrimSpace(groupID) + "\x00" + strings.TrimSpace(threadID)
}

// GetChatSession loads persisted session memory for (channel, groupID, threadID). Returns (nil, nil) if absent.
func (s *Store) GetChatSession(channel, groupID, threadID string) (*model.ChatSessionState, error) {
	if strings.TrimSpace(groupID) == "" {
		return nil, nil
	}
	key := []byte(ChatSessionKey(channel, groupID, threadID))
	var out *model.ChatSessionState
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(chatSessionsBucket)
		if b == nil {
			return nil
		}
		raw := b.Get(key)
		if len(raw) == 0 {
			return nil
		}
		var rec model.ChatSessionState
		if err := json.Unmarshal(raw, &rec); err != nil {
			return err
		}
		out = &rec
		return nil
	})
	return out, err
}

// SaveChatSession persists the given chat session state in bbolt (replicated via bbolt HA snapshots).
func (s *Store) SaveChatSession(sess *model.ChatSessionState) error {
	if sess == nil || strings.TrimSpace(sess.GroupID) == "" {
		return errors.New("chat session group_id is required")
	}
	cp := *sess
	cp.Channel = strings.TrimSpace(cp.Channel)
	if cp.Channel == "" {
		cp.Channel = "internal"
	}
	cp.GroupID = strings.TrimSpace(cp.GroupID)
	cp.ThreadID = strings.TrimSpace(cp.ThreadID)
	cp.SessionKey = ChatSessionKey(cp.Channel, cp.GroupID, cp.ThreadID)
	cp.UpdatedAt = time.Now().UTC()
	return s.update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists(chatSessionsBucket)
		if err != nil {
			return err
		}
		data, err := json.Marshal(&cp)
		if err != nil {
			return err
		}
		return b.Put([]byte(cp.SessionKey), data)
	})
}

// ResetChatSession clears active pointers, summaries, and hot turns for a session and stamps ResetAt.
func (s *Store) ResetChatSession(channel, groupID, threadID string) (*model.ChatSessionState, error) {
	if strings.TrimSpace(groupID) == "" {
		return nil, errors.New("chat session group_id is required")
	}
	ch := strings.TrimSpace(channel)
	if ch == "" {
		ch = "internal"
	}
	now := time.Now().UTC()
	cleared := &model.ChatSessionState{
		SessionKey: ChatSessionKey(ch, groupID, threadID),
		Channel:    ch,
		GroupID:    strings.TrimSpace(groupID),
		ThreadID:   strings.TrimSpace(threadID),
		UpdatedAt:  now,
		ResetAt:    now,
	}
	if err := s.SaveChatSession(cleared); err != nil {
		return nil, err
	}
	return cleared, nil
}
