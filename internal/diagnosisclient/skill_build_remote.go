package diagnosisclient

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"dist-log-analyzer/internal/ai"
	"dist-log-analyzer/internal/model"
)

const (
	skillBuildDefaultTimeoutSec = 300
	skillBuildMinTimeoutSec     = 30
	skillBuildMaxTimeoutSec     = 600
	skillBuildMaxLiveBytes      = 64 * 1024
	skillBuildMaxZipBytes       = 2 << 20 // 2 MiB
	skillBuildChunkFlushBytes   = 1024
	skillBuildChunkFlushEvery   = 200 * time.Millisecond
)

var (
	skillBuildIgnoredDirs = map[string]bool{
		".git":          true,
		"__pycache__":   true,
		"node_modules":  true,
		".venv":         true,
		"venv":          true,
		".pytest_cache": true,
		".mypy_cache":   true,
		".idea":         true,
		".vscode":       true,
		"__macosx":      true,
	}
	skillBuildSlugSanitizer = regexp.MustCompile(`[^a-z0-9-]+`)
)

func (c *Client) registerSkillBuildCancel(requestID string, cancel context.CancelFunc, canceled *atomic.Bool) {
	if requestID == "" || cancel == nil {
		return
	}
	c.skillBuildMu.Lock()
	if c.skillBuildCancels == nil {
		c.skillBuildCancels = make(map[string]executorTestCancelEntry)
	}
	c.skillBuildCancels[requestID] = executorTestCancelEntry{cancel: cancel, canceled: canceled}
	c.skillBuildMu.Unlock()
}

func (c *Client) unregisterSkillBuildCancel(requestID string) {
	if requestID == "" {
		return
	}
	c.skillBuildMu.Lock()
	if c.skillBuildCancels != nil {
		delete(c.skillBuildCancels, requestID)
	}
	c.skillBuildMu.Unlock()
}

func (c *Client) cancelSkillBuild(requestID string) bool {
	if requestID == "" {
		return false
	}
	c.skillBuildMu.Lock()
	entry, ok := c.skillBuildCancels[requestID]
	c.skillBuildMu.Unlock()
	if !ok || entry.cancel == nil {
		return false
	}
	if entry.canceled != nil {
		entry.canceled.Store(true)
	}
	c.logf("[AgentClient] received remote cancel for skill build %s", requestID)
	entry.cancel()
	return true
}

func (c *Client) triggerSkillBuildPoll(ctx context.Context) {
	if c == nil || c.Token == "" {
		return
	}
	c.skillBuildRequested.Store(true)
	if !c.isPollingSkillBuild.CompareAndSwap(false, true) {
		return
	}
	go func() {
		holding := true
		defer func() {
			if holding {
				c.isPollingSkillBuild.Store(false)
			}
		}()
		for ctx.Err() == nil {
			c.skillBuildRequested.Store(false)
			for ctx.Err() == nil {
				var req *model.RuntimeSkillBuildRequest
				if err := c.call(ctx, "skill-build-claim", struct{}{}, &req); err != nil {
					c.logf("[AgentClient] claim skill build failed: %v", err)
					break
				}
				if req == nil || req.RequestID == "" {
					break
				}
				go c.runRemoteSkillBuild(ctx, *req)
			}
			if c.skillBuildRequested.Load() {
				continue
			}
			holding = false
			c.isPollingSkillBuild.Store(false)
			if ctx.Err() == nil && c.skillBuildRequested.Load() && c.isPollingSkillBuild.CompareAndSwap(false, true) {
				holding = true
				continue
			}
			return
		}
	}()
}

type skillBuildChunkUploader struct {
	client     *Client
	requestID  string
	executor   *Executor
	onCancel   func()
	mu         sync.Mutex
	buf        strings.Builder
	liveAll    strings.Builder
	pendingSt  string
	closed     bool
	stopCh     chan struct{}
	doneCh     chan struct{}
	uploadCtx  context.Context
	cancelSend context.CancelFunc
}

func newSkillBuildChunkUploader(parent context.Context, c *Client, requestID string, e *Executor, onCancel func()) *skillBuildChunkUploader {
	uploadCtx, cancelSend := context.WithCancel(parent)
	u := &skillBuildChunkUploader{
		client:     c,
		requestID:  requestID,
		executor:   e,
		onCancel:   onCancel,
		stopCh:     make(chan struct{}),
		doneCh:     make(chan struct{}),
		uploadCtx:  uploadCtx,
		cancelSend: cancelSend,
	}
	go u.loop()
	return u
}

func (u *skillBuildChunkUploader) loop() {
	defer close(u.doneCh)
	ticker := time.NewTicker(skillBuildChunkFlushEvery)
	defer ticker.Stop()
	for {
		select {
		case <-u.stopCh:
			u.flushOnce()
			return
		case <-ticker.C:
			u.flushOnce()
		}
	}
}

func (u *skillBuildChunkUploader) Append(chunk string) {
	if chunk == "" {
		return
	}
	safe := u.client.redactExecutorTestText(chunk, u.executor)
	var shouldFlush bool
	u.mu.Lock()
	if u.closed {
		u.mu.Unlock()
		return
	}
	remaining := skillBuildMaxLiveBytes - u.liveAll.Len()
	if remaining > 0 {
		clipped := truncateExecutorTestUTF8(safe, remaining)
		u.liveAll.WriteString(clipped)
		u.buf.WriteString(clipped)
		shouldFlush = u.buf.Len() >= skillBuildChunkFlushBytes
	}
	u.mu.Unlock()
	if shouldFlush {
		u.flushOnce()
	}
}

func (u *skillBuildChunkUploader) SetStage(stage, line string) {
	u.mu.Lock()
	if u.closed {
		u.mu.Unlock()
		return
	}
	u.pendingSt = stage
	if line != "" {
		safe := u.client.redactExecutorTestText(line, u.executor)
		remaining := skillBuildMaxLiveBytes - u.liveAll.Len()
		if remaining > 0 {
			clipped := truncateExecutorTestUTF8(safe, remaining)
			u.liveAll.WriteString(clipped)
			u.buf.WriteString(clipped)
		}
	}
	u.mu.Unlock()
	u.flushOnce()
}

func (u *skillBuildChunkUploader) flushOnce() {
	u.mu.Lock()
	if u.buf.Len() == 0 && u.pendingSt == "" {
		u.mu.Unlock()
		return
	}
	payload := u.buf.String()
	stage := u.pendingSt
	u.buf.Reset()
	u.pendingSt = ""
	u.mu.Unlock()

	body := map[string]string{
		"request_id": u.requestID,
		"chunk":      payload,
	}
	if stage != "" {
		body["stage"] = stage
	}
	sendCtx, cancel := context.WithTimeout(u.uploadCtx, 5*time.Second)
	defer cancel()
	err := u.client.call(sendCtx, "skill-build-chunk", body, nil)
	if err != nil {
		var httpErr *clientHTTPError
		if errors.As(err, &httpErr) && (httpErr.StatusCode == http.StatusConflict || httpErr.StatusCode == http.StatusGone) {
			if u.onCancel != nil {
				u.onCancel()
			}
		}
	}
}

func (u *skillBuildChunkUploader) CloseAndSnapshot() string {
	u.mu.Lock()
	if !u.closed {
		u.closed = true
		close(u.stopCh)
	}
	u.mu.Unlock()
	<-u.doneCh
	u.cancelSend()
	u.mu.Lock()
	out := u.liveAll.String()
	u.mu.Unlock()
	return out
}

func buildSkillAuthoringPrompts(req model.RuntimeSkillBuildRequest, isAPI bool) (systemPrompt, userPrompt string) {
	var sys strings.Builder
	sys.WriteString("你是分布式存储日志分析平台的专家 Skill 构建工程师。")
	if name := strings.TrimSpace(req.AgentName); name != "" {
		fmt.Fprintf(&sys, "你当前代表专家「%s」（ID: %s）。", name, req.AgentID)
	}
	if inst := strings.TrimSpace(req.AgentInstructions); inst != "" {
		fmt.Fprintf(&sys, "\n\n【专家职责】\n%s", truncateExecutorTestUTF8(inst, 4000))
	}
	if know := strings.TrimSpace(req.AgentKnowledge); know != "" {
		fmt.Fprintf(&sys, "\n\n【领域知识】\n%s", truncateExecutorTestUTF8(know, 4000))
	}

	if isAPI {
		sys.WriteString(`

请严格只返回一个完整的 JSON 对象（不要包含额外说明文字）：
{
  "id": "lowercase-kebab-skill-id",
  "name": "Skill 中文名称",
  "description": "一句话说明适用场景",
  "compatibility": "all 或 remote",
  "tags": ["tag1"],
  "components": ["osd"],
  "requires_bins": [],
  "requires_tools": [],
  "content": "完整的 SKILL.md 正文（不要重复 YAML frontmatter）",
  "files": {
    "scripts/analyze.py": "#!/usr/bin/env python3\n...",
    "references/checklist.md": "# 检查清单\n..."
  }
}
要求：
1. 脚本必须完整、只读安全、无 TODO/FIXME/TBD 占位符，包含 shebang 与错误处理，严禁包含危险命令（如 rm -rf、curl|sh、sudo 等）。
2. SKILL.md 正文中引用的 scripts/* 与 references/* 必须在 files 中真实提供。`)
	} else {
		sys.WriteString(`

请直接在**当前工作目录**中创建完整、可复用的 Skill 文件包（严禁修改工作目录以外的任何文件）：
1. 必须生成 ` + "`SKILL.md`" + `，顶部包含标准 YAML frontmatter：
` + "```yaml" + `
---
name: <lowercase-kebab-skill-id>
display_name: <Skill 中文名称>
description: "<一句话适用场景>"
compatibility: <all 或 remote；若含可执行脚本推荐 remote>
tags: ["tag1"]
components: ["osd"]
requires_bins: ["python3"]
---
` + "```" + `
2. 正文精炼清晰：说明适用场景、触发条件、分步执行流程、验证与反证方法、失败处理及输出格式；引用的辅助文件必须真实存在。
3. 根据需要创建完整、可执行的只读辅助脚本（如 ` + "`scripts/analyze.py`" + ` 或 ` + "`scripts/check.sh`" + `）与参考清单（如 ` + "`references/checklist.md`" + `）：
   - 脚本须带 shebang、参数校验与错误处理，严禁留有 TODO/FIXME/TBD 占位符。
   - 严禁编写危险或破坏性命令（如 rm -rf /、sudo、curl|sh、wget|bash 等）。
   - 若执行环境允许，可用 ` + "`python3 -m py_compile`" + ` 或 ` + "`sh -n`" + ` 自检语法，并确保结束后清理 ` + "`__pycache__`" + `。
4. 若当前执行器无本地文件写入能力，请直接输出一个完整 JSON 代码块：{"id":"...","name":"...","description":"...","compatibility":"...","tags":[],"components":[],"requires_bins":[],"requires_tools":[],"content":"...","files":{"scripts/...":"...","references/...":"..."}} 作为兜底。
完成后简要汇报生成的文件清单。`)
	}

	var usr strings.Builder
	usr.WriteString("请根据以下主要步骤创建完整 Skill（包括 SKILL.md 与所需脚本/参考文件）：\n\n")
	usr.WriteString(strings.TrimSpace(req.Steps))
	if sid := strings.TrimSpace(req.SuggestedSkillID); sid != "" {
		fmt.Fprintf(&usr, "\n\n建议使用的技能 ID：%s", sid)
	}
	return sys.String(), usr.String()
}

func sanitizeSkillSlug(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.ReplaceAll(s, "_", "-")
	s = skillBuildSlugSanitizer.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	if len(s) > 64 {
		s = strings.Trim(s[:64], "-")
	}
	if s == "" || !model.IsValidSkillID(s) {
		return ""
	}
	return s
}

func formatPackagedSkillMD(id, name, desc, compat string, tags, components, reqBins, reqTools []string, body string) string {
	var b strings.Builder
	b.WriteString("---\n")
	fmt.Fprintf(&b, "name: %s\n", id)
	cleanDesc := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(desc, "\r", " "), "\n", " "))
	if cleanDesc == "" {
		cleanDesc = name
	}
	descJSON, _ := json.Marshal(cleanDesc)
	fmt.Fprintf(&b, "description: %s\n", string(descJSON))
	if strings.TrimSpace(name) != "" {
		nameJSON, _ := json.Marshal(strings.TrimSpace(name))
		fmt.Fprintf(&b, "display_name: %s\n", string(nameJSON))
	}
	if c := model.NormalizeSkillCompatibility(compat); c != "" && c != "all" {
		fmt.Fprintf(&b, "compatibility: %s\n", c)
	}
	writeList := func(k string, items []string) {
		if len(items) == 0 {
			return
		}
		j, _ := json.Marshal(items)
		fmt.Fprintf(&b, "%s: %s\n", k, string(j))
	}
	writeList("tags", tags)
	writeList("components", components)
	writeList("requires_bins", reqBins)
	writeList("requires_tools", reqTools)
	b.WriteString("---\n\n")
	b.WriteString(strings.TrimLeft(stripLeadingYAMLFrontmatter(body), "\r\n"))
	return b.String()
}

type jsonSkillDraftPayload struct {
	ID            string            `json:"id"`
	Name          string            `json:"name"`
	Description   string            `json:"description"`
	Compatibility string            `json:"compatibility"`
	Tags          []string          `json:"tags"`
	Components    []string          `json:"components"`
	RequiresBins  []string          `json:"requires_bins"`
	RequiresTools []string          `json:"requires_tools"`
	Content       string            `json:"content"`
	Files         map[string]string `json:"files"`
}

func extractJSONSkillDraft(raw string) (*jsonSkillDraftPayload, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, false
	}
	candidates := []string{trimmed}
	// Extract fenced json blocks if present.
	rest := trimmed
	for {
		idx := strings.Index(rest, "```")
		if idx < 0 {
			break
		}
		rest = rest[idx+3:]
		nl := strings.IndexByte(rest, '\n')
		if nl < 0 {
			break
		}
		lang := strings.ToLower(strings.TrimSpace(rest[:nl]))
		rest = rest[nl+1:]
		end := strings.Index(rest, "```")
		if end < 0 {
			break
		}
		block := strings.TrimSpace(rest[:end])
		rest = rest[end+3:]
		if (lang == "" || lang == "json") && strings.HasPrefix(block, "{") {
			candidates = append(candidates, block)
		}
	}
	if first := strings.IndexByte(trimmed, '{'); first >= 0 {
		if last := strings.LastIndexByte(trimmed, '}'); last > first {
			candidates = append(candidates, trimmed[first:last+1])
		}
	}
	for _, cand := range candidates {
		var p jsonSkillDraftPayload
		if err := json.Unmarshal([]byte(cand), &p); err == nil {
			if strings.TrimSpace(p.Content) != "" || len(p.Files) > 0 {
				return &p, true
			}
		}
	}
	return nil, false
}

func isIgnoredSkillBuildRel(rel string) bool {
	parts := strings.Split(filepath.ToSlash(rel), "/")
	for _, p := range parts {
		if p == "" {
			continue
		}
		lower := strings.ToLower(p)
		if skillBuildIgnoredDirs[lower] {
			return true
		}
		if lower == ".ds_store" || strings.HasSuffix(lower, ".pyc") {
			return true
		}
	}
	return false
}

func findSkillDirInWorkspace(workspaceDir string) (skillDir string, skillMDPath string) {
	// Prefer root SKILL.md directly.
	rootMD := filepath.Join(workspaceDir, "SKILL.md")
	if info, err := os.Lstat(rootMD); err == nil && info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 {
		return workspaceDir, rootMD
	}
	type cand struct {
		dir   string
		md    string
		depth int
	}
	var cands []cand
	_ = filepath.WalkDir(workspaceDir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, rerr := filepath.Rel(workspaceDir, p)
		if rerr != nil || rel == "." {
			return nil
		}
		slashRel := filepath.ToSlash(rel)
		if isIgnoredSkillBuildRel(slashRel) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		depth := strings.Count(slashRel, "/")
		if d.IsDir() {
			if depth >= 4 {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.EqualFold(d.Name(), "SKILL.md") {
			info, lerr := os.Lstat(p)
			if lerr == nil && info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 {
				cands = append(cands, cand{dir: filepath.Dir(p), md: p, depth: depth})
			}
		}
		return nil
	})
	if len(cands) == 0 {
		return "", ""
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].depth != cands[j].depth {
			return cands[i].depth < cands[j].depth
		}
		return cands[i].md < cands[j].md
	})
	return cands[0].dir, cands[0].md
}

func collectFilesFromDir(baseDir string, includeSkillMD bool) (skillMD string, files map[string]string, err error) {
	files = make(map[string]string)
	walkErr := filepath.WalkDir(baseDir, func(p string, d os.DirEntry, werr error) error {
		if werr != nil || p == baseDir {
			return nil
		}
		rel, rerr := filepath.Rel(baseDir, p)
		if rerr != nil {
			return nil
		}
		slashRel := filepath.ToSlash(rel)
		if isIgnoredSkillBuildRel(slashRel) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		info, lerr := os.Lstat(p)
		if lerr != nil || info.Mode()&os.ModeSymlink != 0 {
			if info != nil && info.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if info.IsDir() {
			return nil
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		cleaned := path.Clean(slashRel)
		if cleaned == "." || strings.HasPrefix(cleaned, "/") || strings.Contains(cleaned, "..") {
			return nil
		}
		if strings.EqualFold(cleaned, "SKILL.md") {
			if !includeSkillMD {
				return nil
			}
			if info.Size() > model.MaxDiagnosisSkillContentLen {
				return fmt.Errorf("SKILL.md 超过大小上限 (%d 字节)", model.MaxDiagnosisSkillContentLen)
			}
			data, rerr := os.ReadFile(p)
			if rerr != nil || !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
				return errors.New("SKILL.md 必须是有效的 UTF-8 文本文件")
			}
			skillMD = string(data)
			return nil
		}
		if len(files) >= model.MaxDiagnosisSkillFilesCount {
			return nil
		}
		if info.Size() > model.MaxDiagnosisSkillFileLen {
			return nil
		}
		data, rerr := os.ReadFile(p)
		if rerr != nil || !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
			return nil
		}
		files[cleaned] = string(data)
		return nil
	})
	return skillMD, files, walkErr
}

type packagedSkillBundle struct {
	Slug      string
	ZipBytes  []byte
	ZipSHA256 string
	Files     []model.SkillBuildFileEntry
	Source    string // workspace or fallback
}

func collectAndPackageSkillWorkspace(workspaceDir, responseText, suggestedID string) (*packagedSkillBundle, error) {
	var skillMD string
	files := make(map[string]string)
	dirSlug := ""
	sourceMode := "workspace"

	if skillDir, _ := findSkillDirInWorkspace(workspaceDir); skillDir != "" {
		md, foundFiles, err := collectFilesFromDir(skillDir, true)
		if err != nil {
			return nil, err
		}
		skillMD = md
		files = foundFiles
		if filepath.Clean(skillDir) != filepath.Clean(workspaceDir) {
			dirSlug = sanitizeSkillSlug(filepath.Base(skillDir))
		}
	} else {
		// Collect any stray scripts/references written to workspaceDir to merge with fallback SKILL.md.
		if _, foundFiles, err := collectFilesFromDir(workspaceDir, false); err == nil {
			for k, v := range foundFiles {
				files[k] = v
			}
		}
		sourceMode = "fallback"
		if parsed, ok := extractJSONSkillDraft(responseText); ok {
			id := sanitizeSkillSlug(suggestedID)
			if id == "" {
				id = sanitizeSkillSlug(parsed.ID)
			}
			if id == "" {
				id = sanitizeSkillSlug(parsed.Name)
			}
			if id == "" {
				id = "expert-skill"
			}
			name := strings.TrimSpace(parsed.Name)
			if name == "" {
				name = id
			}
			compat := strings.TrimSpace(parsed.Compatibility)
			if compat == "" && len(parsed.Files) > 0 {
				for fn := range parsed.Files {
					if strings.HasPrefix(strings.ToLower(fn), "scripts/") {
						compat = "remote"
						break
					}
				}
			}
			skillMD = formatPackagedSkillMD(id, name, parsed.Description, compat, parsed.Tags, parsed.Components, parsed.RequiresBins, parsed.RequiresTools, parsed.Content)
			for relPath, content := range parsed.Files {
				norm := path.Clean(strings.ReplaceAll(strings.TrimPrefix(strings.TrimSpace(relPath), "./"), "\\", "/"))
				if norm == "." || norm == "" || strings.HasPrefix(norm, "/") || strings.Contains(norm, "..") || strings.EqualFold(norm, "SKILL.md") {
					continue
				}
				if len(files) >= model.MaxDiagnosisSkillFilesCount {
					break
				}
				files[norm] = content
			}
			dirSlug = id
		} else if strings.TrimSpace(responseText) != "" {
			id := sanitizeSkillSlug(suggestedID)
			if id == "" {
				id = "expert-skill"
			}
			meta, body := parseLocalSkillFrontmatter(responseText)
			if strings.TrimSpace(meta["name"]) != "" || strings.TrimSpace(meta["description"]) != "" {
				skillMD = responseText
				if s := sanitizeSkillSlug(parseLocalSkillYAMLVal(meta["name"])); s != "" && sanitizeSkillSlug(suggestedID) == "" {
					id = s
				}
			} else {
				skillMD = formatPackagedSkillMD(id, id, "由专家执行器自动生成的共享技能", "", nil, nil, nil, nil, body)
			}
			dirSlug = id
		}
	}

	if strings.TrimSpace(skillMD) == "" {
		return nil, errors.New("未在工作区或执行器输出中检测到有效的 SKILL.md 内容")
	}

	meta, _ := parseLocalSkillFrontmatter(skillMD)
	slug := sanitizeSkillSlug(suggestedID)
	if slug == "" {
		slug = sanitizeSkillSlug(parseLocalSkillYAMLVal(meta["name"]))
	}
	if slug == "" {
		slug = dirSlug
	}
	if slug == "" {
		slug = "expert-skill"
	}

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	entries := make([]model.SkillBuildFileEntry, 0, len(files)+1)

	mdHeader := &zip.FileHeader{
		Name:   slug + "/SKILL.md",
		Method: zip.Deflate,
	}
	mdHeader.SetMode(0644)
	w, err := zw.CreateHeader(mdHeader)
	if err != nil {
		return nil, err
	}
	if _, err := io.WriteString(w, skillMD); err != nil {
		return nil, err
	}
	entries = append(entries, model.SkillBuildFileEntry{Path: "SKILL.md", Bytes: len(skillMD)})

	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	totalUncompressed := len(skillMD)
	for _, name := range names {
		content := files[name]
		totalUncompressed += len(content)
		if totalUncompressed > skillBuildMaxZipBytes {
			return nil, errors.New("生成的技能文件解压总大小超过 2 MiB 上限")
		}
		isExec := strings.HasPrefix(strings.ToLower(name), "scripts/") || strings.HasPrefix(content, "#!")
		fh := &zip.FileHeader{
			Name:   slug + "/" + name,
			Method: zip.Deflate,
		}
		if isExec {
			fh.SetMode(0755)
		} else {
			fh.SetMode(0644)
		}
		fw, err := zw.CreateHeader(fh)
		if err != nil {
			return nil, err
		}
		if _, err := io.WriteString(fw, content); err != nil {
			return nil, err
		}
		entries = append(entries, model.SkillBuildFileEntry{Path: name, Bytes: len(content), Executable: isExec})
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	zipBytes := buf.Bytes()
	if len(zipBytes) > skillBuildMaxZipBytes {
		return nil, errors.New("打包后的 Skill Zip 超过 2 MiB 上限")
	}
	sum := sha256.Sum256(zipBytes)
	return &packagedSkillBundle{
		Slug:      slug,
		ZipBytes:  zipBytes,
		ZipSHA256: hex.EncodeToString(sum[:]),
		Files:     entries,
		Source:    sourceMode,
	}, nil
}

func (c *Client) runRemoteSkillBuild(parent context.Context, req model.RuntimeSkillBuildRequest) {
	startedAt := time.Now().UTC()
	timeoutSec := req.TimeoutSec
	if timeoutSec <= 0 {
		timeoutSec = skillBuildDefaultTimeoutSec
	}
	if timeoutSec < skillBuildMinTimeoutSec {
		timeoutSec = skillBuildMinTimeoutSec
	}
	if timeoutSec > skillBuildMaxTimeoutSec {
		timeoutSec = skillBuildMaxTimeoutSec
	}
	timeout := time.Duration(timeoutSec) * time.Second

	var canceled atomic.Bool
	runCtx, cancel := context.WithTimeout(parent, timeout)
	c.registerSkillBuildCancel(req.RequestID, cancel, &canceled)
	defer func() {
		c.unregisterSkillBuildCancel(req.RequestID)
		cancel()
	}()

	executor, selErr := c.selectedExecutor(req.ExecutorID)
	var execPtr *Executor
	if selErr == nil {
		cp := executor
		execPtr = &cp
	}

	uploader := newSkillBuildChunkUploader(context.Background(), c, req.RequestID, execPtr, func() {
		canceled.Store(true)
		cancel()
	})

	finishReport := func(report model.RuntimeSkillBuildReport) {
		report.RequestID = req.RequestID
		report.ExecutorID = req.ExecutorID
		report.StartedAt = startedAt
		report.CompletedAt = time.Now().UTC()
		report.DurationMs = report.CompletedAt.Sub(startedAt).Milliseconds()
		report.LiveOutput = uploader.CloseAndSnapshot()
		if report.Error != "" {
			report.Error = truncateExecutorTestUTF8(c.redactExecutorTestText(report.Error, execPtr), executorTestMaxErrorBytes)
		}
		if report.Summary != "" {
			report.Summary = truncateExecutorTestUTF8(c.redactExecutorTestText(report.Summary, execPtr), 1024)
		}
		reportCtx, reportCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer reportCancel()
		if err := c.call(reportCtx, "skill-build-report", report, nil); err != nil {
			c.logf("[AgentClient] failed to upload skill build report %s: %v", req.RequestID, err)
		}
	}

	if selErr != nil {
		finishReport(model.RuntimeSkillBuildReport{Status: "failed", Error: selErr.Error()})
		return
	}

	baseWorkDir := c.WorkDir
	if baseWorkDir != "" {
		_ = os.MkdirAll(baseWorkDir, 0700)
	}
	buildsRoot := filepath.Join(baseWorkDir, "skill-builds")
	if baseWorkDir != "" {
		_ = os.MkdirAll(buildsRoot, 0700)
	} else {
		buildsRoot = ""
	}
	rootDir, err := os.MkdirTemp(buildsRoot, "build-")
	if err != nil {
		finishReport(model.RuntimeSkillBuildReport{Status: "failed", Error: fmt.Sprintf("创建临时工作区失败: %v", err)})
		return
	}
	defer os.RemoveAll(rootDir)
	workspaceDir := filepath.Join(rootDir, "workspace")
	if err := os.MkdirAll(workspaceDir, 0700); err != nil {
		finishReport(model.RuntimeSkillBuildReport{Status: "failed", Error: fmt.Sprintf("创建隔离目录失败: %v", err)})
		return
	}

	isAPI := executor.Kind == "api"
	sysPrompt, userPrompt := buildSkillAuthoringPrompts(req, isAPI)
	uploader.SetStage("generating", fmt.Sprintf("已启动隔离工作区，正在调用执行器 %s (%s) 生成 SKILL.md 与配套脚本...\n", executor.ID, executor.Kind))

	var responseText string
	var execErr error
	if isAPI {
		if executor.ForwardOnly && (executor.Model.BaseURL == "" || executor.Model.Model == "") {
			execErr = errors.New("仅透传 (forward_only) API 执行器未配置固定模型，请选择绑定的 CLI 或已配置模型的执行器")
		} else {
			modelCfg := executor.Model
			if modelCfg.APIKey == "" && strings.TrimSpace(executor.APIKeyEnv) != "" {
				modelCfg.APIKey = os.Getenv(strings.TrimSpace(executor.APIKeyEnv))
			}
			llm := ai.NewClient(modelCfg)
			var respBuf strings.Builder
			outcome, err := llm.StreamChatWithOutcome(runCtx, userPrompt, ai.AssemblyResult{SystemPrompt: sysPrompt, Prompt: userPrompt}, func(chunk string) error {
				respBuf.WriteString(chunk)
				uploader.Append(chunk)
				return nil
			})
			responseText = respBuf.String()
			execErr = err
			if execErr == nil && outcome != nil && !outcome.Completed {
				execErr = errors.New("模型输出流未正常完成")
			}
		}
	} else {
		var sendMu sync.Mutex
		reporter := &streamingReporter{
			send: func(chunk string) {
				sendMu.Lock()
				defer sendMu.Unlock()
				uploader.Append(chunk)
			},
		}
		metaCtx := WithTaskMeta(runCtx, TaskMeta{
			JobID:   req.RequestID,
			RunID:   req.RequestID,
			IssueID: req.RequestID,
		})
		metaCtx = context.WithValue(metaCtx, testReporterKey{}, reporter)
		responseText, execErr = c.commandCompleteIn(metaCtx, executor, sysPrompt, userPrompt, workspaceDir, nil)
		reporter.Flush()
	}

	if canceled.Load() {
		finishReport(model.RuntimeSkillBuildReport{Status: "canceled", Error: "构建任务已被取消"})
		return
	}
	if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		finishReport(model.RuntimeSkillBuildReport{Status: "timeout", Error: fmt.Sprintf("执行器生成超时（%ds）", timeoutSec)})
		return
	}
	if execErr != nil {
		// If the executor actually created SKILL.md on disk before returning a minor exit error, we still fail fast for transparency.
		finishReport(model.RuntimeSkillBuildReport{Status: "failed", Error: execErr.Error()})
		return
	}

	uploader.SetStage("packaging", "\n正在收集生成文件并打包为标准 Skill Zip 包...\n")
	bundle, err := collectAndPackageSkillWorkspace(workspaceDir, responseText, req.SuggestedSkillID)
	if err != nil {
		finishReport(model.RuntimeSkillBuildReport{Status: "failed", Error: err.Error()})
		return
	}
	uploader.SetStage("uploading", fmt.Sprintf("打包完成：%s.zip（%d 个文件，%d 字节，来源：%s），正在上传至技能库...\n", bundle.Slug, len(bundle.Files), len(bundle.ZipBytes), bundle.Source))

	finishReport(model.RuntimeSkillBuildReport{
		Status:    "packaged",
		ZipBase64: base64.StdEncoding.EncodeToString(bundle.ZipBytes),
		ZipBytes:  len(bundle.ZipBytes),
		ZipSHA256: bundle.ZipSHA256,
		Files:     bundle.Files,
		Summary:   fmt.Sprintf("已自动生成并打包 %d 个文件（%d 字节）", len(bundle.Files), len(bundle.ZipBytes)),
	})
}
