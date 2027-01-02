package chatbridge

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

const (
	defaultContextMaxMessages = 200
	defaultContextMaxFiles    = 60
	defaultContextTTL         = 6 * time.Hour
	defaultContextMaxRunes    = 2000
)

type cachedMessage struct {
	MessageID        string
	ReplyToMessageID string
	ThreadID         string
	SenderID         string
	SenderName       string
	Role             string
	Text             string
	Timestamp        time.Time
	FileRefs         []FileRef
}

type cachedFile struct {
	Ref        FileRef
	RecordedAt time.Time
}

type groupBucket struct {
	messages []cachedMessage
	byID     map[string]int // msgID -> index within messages (rebuilt on prune)
	files    []cachedFile
}

// GroupContextCache stores a bounded, TTL-expiring, in-memory rolling window of group chat
// messages and file metadata references without downloading any remote attachment bytes.
type GroupContextCache struct {
	mu           sync.RWMutex
	groups       map[string]*groupBucket
	maxMessages  int
	maxFiles     int
	ttl          time.Duration
	maxTextRunes int
	nowFn        func() time.Time
}

func NewGroupContextCache() *GroupContextCache {
	return &GroupContextCache{
		groups:       make(map[string]*groupBucket),
		maxMessages:  defaultContextMaxMessages,
		maxFiles:     defaultContextMaxFiles,
		ttl:          defaultContextTTL,
		maxTextRunes: defaultContextMaxRunes,
		nowFn:        time.Now,
	}
}

func groupCacheKey(channel, groupID string) string {
	ch := strings.TrimSpace(channel)
	if ch == "" {
		ch = "internal"
	}
	return ch + "\x00" + strings.TrimSpace(groupID)
}

func clampRunes(s string, max int) string {
	if max <= 0 {
		return s
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "..."
}

func (c *GroupContextCache) now() time.Time {
	if c.nowFn != nil {
		return c.nowFn().UTC()
	}
	return time.Now().UTC()
}

func (b *groupBucket) rebuildIndex() {
	if b.byID == nil {
		b.byID = make(map[string]int, len(b.messages))
	} else {
		for k := range b.byID {
			delete(b.byID, k)
		}
	}
	for i := range b.messages {
		if id := b.messages[i].MessageID; id != "" {
			b.byID[id] = i
		}
	}
}

func (c *GroupContextCache) pruneLocked(b *groupBucket, cutoff time.Time) {
	if b == nil {
		return
	}
	kept := b.messages[:0]
	for _, m := range b.messages {
		if m.Timestamp.IsZero() || !m.Timestamp.Before(cutoff) {
			kept = append(kept, m)
		}
	}
	if len(kept) > c.maxMessages {
		kept = kept[len(kept)-c.maxMessages:]
	}
	newMsgs := make([]cachedMessage, len(kept))
	copy(newMsgs, kept)
	b.messages = newMsgs
	b.rebuildIndex()

	keptFiles := b.files[:0]
	for _, f := range b.files {
		if f.RecordedAt.IsZero() || !f.RecordedAt.Before(cutoff) {
			keptFiles = append(keptFiles, f)
		}
	}
	if len(keptFiles) > c.maxFiles {
		keptFiles = keptFiles[len(keptFiles)-c.maxFiles:]
	}
	newFiles := make([]cachedFile, len(keptFiles))
	copy(newFiles, keptFiles)
	b.files = newFiles
}

// Record stores an inbound message (context-only or triggered) and indexes any file metadata.
func (c *GroupContextCache) Record(msg InboundMessage) {
	gid := strings.TrimSpace(msg.GroupID)
	if gid == "" {
		return
	}
	ts := msg.Timestamp
	if ts.IsZero() {
		ts = c.now()
	} else {
		ts = ts.UTC()
	}
	cutoff := c.now().Add(-c.ttl)

	refs := make([]FileRef, 0, len(msg.FileRefs))
	for i, r := range msg.FileRefs {
		r.Name = strings.TrimSpace(r.Name)
		if r.MessageID == "" {
			r.MessageID = msg.MessageID
		}
		if r.SenderID == "" {
			r.SenderID = msg.SenderID
		}
		if r.SenderName == "" {
			r.SenderName = msg.SenderName
		}
		if r.Timestamp.IsZero() {
			r.Timestamp = ts
		}
		if r.RefID == "" {
			if r.IMFileKey != "" {
				r.RefID = "f-" + sanitizeRefToken(r.IMFileKey)
			} else {
				r.RefID = fmt.Sprintf("f-%s-%d", sanitizeRefToken(msg.MessageID), i+1)
			}
		}
		refs = append(refs, r)
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	key := groupCacheKey(msg.Channel, gid)
	b, ok := c.groups[key]
	if !ok {
		b = &groupBucket{byID: make(map[string]int)}
		c.groups[key] = b
	}

	// Build short snippet from current text and up to 2 preceding messages.
	var snippetParts []string
	start := len(b.messages) - 2
	if start < 0 {
		start = 0
	}
	for i := start; i < len(b.messages); i++ {
		if t := strings.TrimSpace(b.messages[i].Text); t != "" {
			snippetParts = append(snippetParts, clampRunes(t, 40))
		}
	}
	if t := strings.TrimSpace(msg.Text); t != "" {
		snippetParts = append(snippetParts, clampRunes(t, 60))
	}
	snippet := clampRunes(strings.Join(snippetParts, " | "), 140)

	role := strings.ToLower(strings.TrimSpace(msg.Role))
	if role == "" {
		role = "user"
	}
	cm := cachedMessage{
		MessageID:        strings.TrimSpace(msg.MessageID),
		ReplyToMessageID: strings.TrimSpace(msg.ReplyToMessageID),
		ThreadID:         strings.TrimSpace(msg.ThreadID),
		SenderID:         strings.TrimSpace(msg.SenderID),
		SenderName:       strings.TrimSpace(msg.SenderName),
		Role:             role,
		Text:             clampRunes(strings.TrimSpace(msg.Text), c.maxTextRunes),
		Timestamp:        ts,
		FileRefs:         refs,
	}

	if cm.MessageID != "" {
		if idx, exists := b.byID[cm.MessageID]; exists {
			b.messages[idx] = cm
		} else {
			b.messages = append(b.messages, cm)
			b.byID[cm.MessageID] = len(b.messages) - 1
		}
	} else {
		b.messages = append(b.messages, cm)
	}

	for _, r := range refs {
		if r.Snippet == "" {
			r.Snippet = snippet
		}
		if r.Source == "" {
			r.Source = "recent"
		}
		b.files = append(b.files, cachedFile{Ref: r, RecordedAt: ts})
	}

	c.pruneLocked(b, cutoff)
}

// RecordBotReply writes a sent assistant reply into the group's rolling context cache.
// Upsert by messageID ensures IM platforms that echo bot messages back do not duplicate turns.
func (c *GroupContextCache) RecordBotReply(channel, groupID, threadID, messageID, replyToID, text string) {
	if strings.TrimSpace(groupID) == "" || strings.TrimSpace(text) == "" {
		return
	}
	c.Record(InboundMessage{
		Channel:          channel,
		GroupID:          groupID,
		ThreadID:         threadID,
		MessageID:        messageID,
		ReplyToMessageID: replyToID,
		SenderID:         "assistant",
		SenderName:       "AI助理",
		Role:             "assistant",
		Text:             text,
		Timestamp:        c.now(),
	})
}

func sanitizeRefToken(s string) string {
	var out strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			out.WriteRune(r)
		} else if out.Len() > 0 {
			out.WriteByte('-')
		}
		if out.Len() >= 20 {
			break
		}
	}
	res := strings.Trim(out.String(), "-_")
	if res == "" {
		return "ref"
	}
	return res
}

// ResolveQuote reconstructs a quoted message (plus up to maxDepth ancestor quotes) from cache.
func (c *GroupContextCache) ResolveQuote(channel, groupID, replyToID string, maxDepth int) *QuotedMessage {
	replyToID = strings.TrimSpace(replyToID)
	if replyToID == "" || maxDepth <= 0 {
		return nil
	}
	c.mu.RLock()
	defer c.mu.RUnlock()

	b, ok := c.groups[groupCacheKey(channel, groupID)]
	if !ok {
		return nil
	}
	cutoff := c.now().Add(-c.ttl)
	visited := make(map[string]struct{})
	var build func(id string, depth int) *QuotedMessage
	build = func(id string, depth int) *QuotedMessage {
		if id == "" || depth <= 0 {
			return nil
		}
		if _, seen := visited[id]; seen {
			return nil
		}
		idx, exists := b.byID[id]
		if !exists || idx < 0 || idx >= len(b.messages) {
			return nil
		}
		m := b.messages[idx]
		if !m.Timestamp.IsZero() && m.Timestamp.Before(cutoff) {
			return nil
		}
		visited[id] = struct{}{}
		refs := make([]FileRef, len(m.FileRefs))
		for i, r := range m.FileRefs {
			r.LocalPath = ""
			r.Source = "quoted"
			refs[i] = r
		}
		q := &QuotedMessage{
			MessageID:        m.MessageID,
			ReplyToMessageID: m.ReplyToMessageID,
			SenderID:         m.SenderID,
			SenderName:       m.SenderName,
			Text:             m.Text,
			Timestamp:        m.Timestamp,
			FileRefs:         refs,
		}
		if m.ReplyToMessageID != "" && depth > 1 {
			q.ParentQuote = build(m.ReplyToMessageID, depth-1)
		}
		return q
	}
	return build(replyToID, maxDepth)
}

// Snapshot returns chronological context messages and deduplicated candidate files for a group,
// stripping LocalPath so internal host paths never leak to Manager.
func (c *GroupContextCache) Snapshot(channel, groupID, threadID, excludeMsgID string, windowMinutes, maxMsgs, maxFiles int) ([]ContextMessage, []FileRef) {
	if maxMsgs <= 0 {
		maxMsgs = 60
	}
	if maxFiles <= 0 {
		maxFiles = 20
	}
	win := c.ttl
	if windowMinutes > 0 {
		candidate := time.Duration(windowMinutes) * time.Minute
		if candidate < win {
			win = candidate
		}
	}
	cutoff := c.now().Add(-win)

	c.mu.RLock()
	defer c.mu.RUnlock()

	b, ok := c.groups[groupCacheKey(channel, groupID)]
	if !ok {
		return nil, nil
	}

	threadID = strings.TrimSpace(threadID)
	excludeMsgID = strings.TrimSpace(excludeMsgID)

	var msgs []ContextMessage
	for _, m := range b.messages {
		if m.MessageID != "" && m.MessageID == excludeMsgID {
			continue
		}
		if !m.Timestamp.IsZero() && m.Timestamp.Before(cutoff) {
			continue
		}
		if threadID != "" && m.ThreadID != "" && m.ThreadID != threadID {
			continue
		}
		refs := stripLocalPathFromRefs(m.FileRefs)
		msgs = append(msgs, ContextMessage{
			MessageID:        m.MessageID,
			ReplyToMessageID: m.ReplyToMessageID,
			SenderID:         m.SenderID,
			SenderName:       m.SenderName,
			Role:             m.Role,
			Text:             m.Text,
			Timestamp:        m.Timestamp,
			FileRefs:         refs,
		})
	}
	if len(msgs) > maxMsgs {
		msgs = msgs[len(msgs)-maxMsgs:]
	}

	seen := make(map[string]struct{})
	var filesRev []FileRef
	for i := len(b.files) - 1; i >= 0; i-- {
		cf := b.files[i]
		if !cf.RecordedAt.IsZero() && cf.RecordedAt.Before(cutoff) {
			continue
		}
		r := cf.Ref
		r.LocalPath = ""
		r.Source = "recent"
		key := r.IMFileKey
		if key == "" {
			key = r.RefID + "|" + r.Name
		}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		filesRev = append(filesRev, r)
		if len(filesRev) >= maxFiles {
			break
		}
	}
	// Restore chronological order.
	files := make([]FileRef, len(filesRev))
	for i := range filesRev {
		files[len(filesRev)-1-i] = filesRev[i]
	}
	return msgs, files
}
