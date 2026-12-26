package store

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"
	bolt "go.etcd.io/bbolt"
)

var (
	chatBindingsBucket     = []byte("chat_bindings_v1")
	chatDraftsBucket       = []byte("chat_drafts_v1")
	chatInboundDedupBucket = []byte("chat_inbound_dedup_v1")
	chatOutboundBucket     = []byte("chat_outbound_v1")
)

const (
	chatDedupMaxEntries    = 2000
	chatOutboundMaxEntries = 2000
)

var chatGatewayConfigKey = []byte("chat_gateway_config_v1")

func chatBotMessageIndexKey(channel, groupID, botMsgID string) []byte {
	return []byte("msg\x00" + strings.TrimSpace(channel) + "\x00" + strings.TrimSpace(groupID) + "\x00" + strings.TrimSpace(botMsgID))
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

func (s *Store) SaveChatDraft(draft *model.ChatPendingDraft) error {
	if draft == nil || strings.TrimSpace(draft.ID) == "" {
		return errors.New("chat draft id is required")
	}
	copyDraft := *draft
	if copyDraft.CreatedAt.IsZero() {
		copyDraft.CreatedAt = time.Now().UTC()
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
		return b.Put([]byte(copyDraft.ID), data)
	})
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
