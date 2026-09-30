package ai

import (
	"errors"
	"path/filepath"
	"regexp"
	"strings"

	"dist-log-analyzer/internal/model"
)

var (
	reIPv4   = regexp.MustCompile(`\b\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3}\b`)
	reHex    = regexp.MustCompile(`\b(0x)?[0-9a-fA-F]{8,}\b`)
	reNum    = regexp.MustCompile(`\d+`)
	reSpaces = regexp.MustCompile(`\s+`)
)

// NormalizeLogContent 提取日志模板指纹，屏蔽易变参数以支持 O(1) 模板匹配
func NormalizeLogContent(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	s = reIPv4.ReplaceAllString(s, "#IP#")
	s = reHex.ReplaceAllString(s, "#HEX#")
	s = reNum.ReplaceAllString(s, "#NUM#")
	s = reSpaces.ReplaceAllString(s, " ")
	return s
}

// CompileDrainTemplateToRegex 将 Drain 聚类算法提炼的模板（包含 <*> 变量槽）安全编译为非贪婪通配正则
func CompileDrainTemplateToRegex(pattern string) (*regexp.Regexp, error) {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" {
		return nil, errors.New("empty pattern")
	}
	parts := strings.Split(pattern, "<*>")
	escapedParts := make([]string, len(parts))
	for i, part := range parts {
		escapedParts[i] = regexp.QuoteMeta(part)
	}
	regexStr := "(?s)" + strings.Join(escapedParts, ".*?")
	return regexp.Compile(regexStr)
}

// Aho-Corasick 算法节点
type acNode struct {
	next   map[rune]*acNode
	fail   *acNode
	output *model.AINoiseRule
}

// ahoCorasick 多模式单遍流式扫描自动机
type ahoCorasick struct {
	root *acNode
}

func newAhoCorasick() *ahoCorasick {
	return &ahoCorasick{root: &acNode{next: make(map[rune]*acNode)}}
}

func (ac *ahoCorasick) insert(pattern string, rule *model.AINoiseRule) {
	node := ac.root
	for _, r := range pattern {
		if node.next[r] == nil {
			node.next[r] = &acNode{next: make(map[rune]*acNode)}
		}
		node = node.next[r]
	}
	node.output = rule
}

func (ac *ahoCorasick) build() {
	queue := make([]*acNode, 0)
	for _, child := range ac.root.next {
		child.fail = ac.root
		queue = append(queue, child)
	}
	for len(queue) > 0 {
		curr := queue[0]
		queue = queue[1:]
		for r, child := range curr.next {
			queue = append(queue, child)
			f := curr.fail
			for f != nil && f.next[r] == nil {
				f = f.fail
			}
			if f == nil {
				child.fail = ac.root
			} else {
				child.fail = f.next[r]
			}
		}
	}
}

func (ac *ahoCorasick) search(text string) *model.AINoiseRule {
	if ac == nil || ac.root == nil {
		return nil
	}
	curr := ac.root
	for _, r := range text {
		for curr != nil && curr.next[r] == nil {
			curr = curr.fail
		}
		if curr == nil {
			curr = ac.root
			continue
		}
		curr = curr.next[r]
		temp := curr
		for temp != nil {
			if temp.output != nil {
				return temp.output
			}
			temp = temp.fail
		}
	}
	return nil
}

type compiledNoise struct {
	rule *model.AINoiseRule
	reg  *regexp.Regexp
}

// NoiseIndex 高性能 O(1) 规则索引引擎
type NoiseIndex struct {
	// Exact 精确匹配哈希表: O(1)
	globalExact map[string]*model.AINoiseRule
	fileExact   map[string]map[string]*model.AINoiseRule

	// Normalized 模板指纹哈希表: O(1)
	globalNorm map[string]*model.AINoiseRule
	fileNorm   map[string]map[string]*model.AINoiseRule

	// Prefix 前缀匹配列表
	globalPrefix []*model.AINoiseRule
	filePrefix   map[string][]*model.AINoiseRule

	// Contains Aho-Corasick 多模自动机: O(M) 与规则总数 N 解耦
	globalAC *ahoCorasick
	fileAC   map[string]*ahoCorasick

	// Regex 兜底正则匹配
	globalRegex []*compiledNoise
	fileRegex   map[string][]*compiledNoise

	// Template 聚类模式通配匹配 (包含 <*> 变量槽)
	globalTemplate []*compiledNoise
	fileTemplate   map[string][]*compiledNoise

	// Glob 文件通配匹配规则 (如 *.log, *osd*.log)
	globRules []*globNoiseRule
}

type globNoiseRule struct {
	filePattern string
	rule        *model.AINoiseRule
	reg         *regexp.Regexp
}

// NewNoiseIndex 构建消噪引擎多级索引
func NewNoiseIndex(rules []model.AINoiseRule) *NoiseIndex {
	idx := &NoiseIndex{
		globalExact:    make(map[string]*model.AINoiseRule),
		fileExact:      make(map[string]map[string]*model.AINoiseRule),
		globalNorm:     make(map[string]*model.AINoiseRule),
		fileNorm:       make(map[string]map[string]*model.AINoiseRule),
		filePrefix:     make(map[string][]*model.AINoiseRule),
		fileAC:         make(map[string]*ahoCorasick),
		fileRegex:      make(map[string][]*compiledNoise),
		fileTemplate:   make(map[string][]*compiledNoise),
	}

	globalACBuilder := newAhoCorasick()
	fileACBuilders := make(map[string]*ahoCorasick)
	hasGlobalAC := false
	hasFileAC := make(map[string]bool)

	for i := range rules {
		r := &rules[i]
		if !r.Enabled || strings.TrimSpace(r.Pattern) == "" {
			continue
		}

		scope := strings.TrimSpace(r.FilePathPattern)
		isGlobal := (scope == "" || scope == "*" || strings.EqualFold(scope, "ALL"))
		isGlob := !isGlobal && strings.ContainsAny(scope, "*?[]")

		mType := strings.ToLower(strings.TrimSpace(r.MatchType))
		if mType == "" {
			// 智能推导类型
			if strings.Contains(r.Pattern, "<*>") {
				mType = "template"
			} else if strings.ContainsAny(r.Pattern, `^$()[]{}*+?|\`) {
				mType = "regex"
			} else {
				mType = "exact"
			}
		} else if mType != "template" && strings.Contains(r.Pattern, "<*>") {
			// 若规则特征明确包含 <*> 变量通配符，自动智能升级为 template 模式
			mType = "template"
		}

		pat := strings.TrimSpace(r.Pattern)

		if isGlob {
			var reg *regexp.Regexp
			if mType == "template" {
				reg, _ = CompileDrainTemplateToRegex(pat)
			} else if mType == "regex" {
				reg, _ = regexp.Compile(pat)
			}
			idx.globRules = append(idx.globRules, &globNoiseRule{
				filePattern: scope,
				rule:        r,
				reg:         reg,
			})
			continue
		}

		cleanScope := ""
		baseScope := ""
		if !isGlobal {
			cleanScope = filepath.Clean(scope)
			baseScope = filepath.Base(cleanScope)
		}

		switch mType {
		case "template":
			if reg, err := CompileDrainTemplateToRegex(pat); err == nil {
				cn := &compiledNoise{rule: r, reg: reg}
				if isGlobal {
					idx.globalTemplate = append(idx.globalTemplate, cn)
				} else {
					idx.fileTemplate[baseScope] = append(idx.fileTemplate[baseScope], cn)
					if cleanScope != baseScope {
						idx.fileTemplate[cleanScope] = append(idx.fileTemplate[cleanScope], cn)
					}
				}
			}

		case "exact":
			if isGlobal {
				idx.globalExact[pat] = r
			} else {
				idx.ensureFileMap(baseScope)[pat] = r
				if cleanScope != baseScope {
					idx.ensureFileMap(cleanScope)[pat] = r
				}
			}

		case "normalized":
			normPat := NormalizeLogContent(pat)
			if isGlobal {
				idx.globalNorm[normPat] = r
			} else {
				idx.ensureNormMap(baseScope)[normPat] = r
				if cleanScope != baseScope {
					idx.ensureNormMap(cleanScope)[normPat] = r
				}
			}

		case "prefix":
			if isGlobal {
				idx.globalPrefix = append(idx.globalPrefix, r)
			} else {
				idx.filePrefix[baseScope] = append(idx.filePrefix[baseScope], r)
				if cleanScope != baseScope {
					idx.filePrefix[cleanScope] = append(idx.filePrefix[cleanScope], r)
				}
			}

		case "contains":
			if isGlobal {
				globalACBuilder.insert(pat, r)
				hasGlobalAC = true
			} else {
				if fileACBuilders[baseScope] == nil {
					fileACBuilders[baseScope] = newAhoCorasick()
				}
				fileACBuilders[baseScope].insert(pat, r)
				hasFileAC[baseScope] = true
				if cleanScope != baseScope {
					if fileACBuilders[cleanScope] == nil {
						fileACBuilders[cleanScope] = newAhoCorasick()
					}
					fileACBuilders[cleanScope].insert(pat, r)
					hasFileAC[cleanScope] = true
				}
			}

		case "regex":
			if reg, err := regexp.Compile(pat); err == nil {
				cn := &compiledNoise{rule: r, reg: reg}
				if isGlobal {
					idx.globalRegex = append(idx.globalRegex, cn)
				} else {
					idx.fileRegex[baseScope] = append(idx.fileRegex[baseScope], cn)
					if cleanScope != baseScope {
						idx.fileRegex[cleanScope] = append(idx.fileRegex[cleanScope], cn)
					}
				}
			}
		}
	}

	// 编译 AC 自动机
	if hasGlobalAC {
		globalACBuilder.build()
		idx.globalAC = globalACBuilder
	}
	for scope, builder := range fileACBuilders {
		if hasFileAC[scope] {
			builder.build()
			idx.fileAC[scope] = builder
		}
	}

	return idx
}

func (idx *NoiseIndex) ensureFileMap(scope string) map[string]*model.AINoiseRule {
	if idx.fileExact[scope] == nil {
		idx.fileExact[scope] = make(map[string]*model.AINoiseRule)
	}
	return idx.fileExact[scope]
}

func (idx *NoiseIndex) ensureNormMap(scope string) map[string]*model.AINoiseRule {
	if idx.fileNorm[scope] == nil {
		idx.fileNorm[scope] = make(map[string]*model.AINoiseRule)
	}
	return idx.fileNorm[scope]
}

var (
	reLeadingTimestamp = regexp.MustCompile(`^\[?\d{4}[-/]\d{2}[-/]\d{2}[ T]\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:[+-]\d{2}:?\d{2}|Z)?\]?\s*`)
	reLeadingLevel     = regexp.MustCompile(`^(?:\[?(?:FATAL|FTL|CRIT(?:ICAL)?|ERROR|ERR|WARN(?:ING)?|WRN|INFO|INF|DEBUG|DBG|TRACE|TRC|NOTICE)\]?[:\s]+)+`)
)

func stripLogTimestampAndLevel(s string) string {
	s = strings.TrimSpace(s)
	if loc := reLeadingTimestamp.FindStringIndex(s); loc != nil && loc[0] == 0 {
		s = strings.TrimSpace(s[loc[1]:])
	}
	if loc := reLeadingLevel.FindStringIndex(s); loc != nil && loc[0] == 0 {
		s = strings.TrimSpace(s[loc[1]:])
	}
	return s
}

// Match 判定某条日志事件是否被抑制。
// 针对数万条规则，绝大多数命中与非命中都将在 O(1) 时间内完成哈希检索。
// 匹配时优先匹配原始整行；若未命中，自动剥离行首时间戳与日志级别标签进行消息体二次匹配。
func (idx *NoiseIndex) Match(filePath, content string) (bool, *model.AINoiseRule) {
	if idx == nil {
		return false, nil
	}
	cleanContent := strings.TrimSpace(content)
	if cleanContent == "" {
		return false, nil
	}

	// 1. 尝试直接整行匹配 (包含时间戳/前缀，适配整行正则或包含时间戳的模式)
	if hit, r := idx.matchSingleContent(filePath, cleanContent); hit {
		return true, r
	}

	// 2. 剥离时间戳与日志级别前缀，尝试日志纯正文匹配 (适配仅录入异常正文的精确/归一化/前缀模式)
	stripped := stripLogTimestampAndLevel(cleanContent)
	if stripped != "" && stripped != cleanContent {
		if hit, r := idx.matchSingleContent(filePath, stripped); hit {
			return true, r
		}
	}

	return false, nil
}

func (idx *NoiseIndex) matchSingleContent(filePath, cleanContent string) (bool, *model.AINoiseRule) {
	baseName := filepath.Base(filePath)
	cleanPath := filepath.Clean(filePath)

	// 1. O(1) 精准匹配 (Exact)
	if m, ok := idx.fileExact[baseName]; ok {
		if r, hit := m[cleanContent]; hit {
			return true, r
		}
	}
	if cleanPath != baseName {
		if m, ok := idx.fileExact[cleanPath]; ok {
			if r, hit := m[cleanContent]; hit {
				return true, r
			}
		}
	}
	if r, hit := idx.globalExact[cleanContent]; hit {
		return true, r
	}

	// 2. O(1) 模板归一化指纹匹配 (Normalized)
	normContent := NormalizeLogContent(cleanContent)
	if normContent != "" {
		if m, ok := idx.fileNorm[baseName]; ok {
			if r, hit := m[normContent]; hit {
				return true, r
			}
		}
		if cleanPath != baseName {
			if m, ok := idx.fileNorm[cleanPath]; ok {
				if r, hit := m[normContent]; hit {
					return true, r
				}
			}
		}
		if r, hit := idx.globalNorm[normContent]; hit {
			return true, r
		}
	}

	// 3. 前缀匹配 (Prefix)
	for _, r := range idx.filePrefix[baseName] {
		if strings.HasPrefix(cleanContent, r.Pattern) {
			return true, r
		}
	}
	if cleanPath != baseName {
		for _, r := range idx.filePrefix[cleanPath] {
			if strings.HasPrefix(cleanContent, r.Pattern) {
				return true, r
			}
		}
	}
	for _, r := range idx.globalPrefix {
		if strings.HasPrefix(cleanContent, r.Pattern) {
			return true, r
		}
	}

	// 4. Aho-Corasick 多模式流式匹配 (Contains)
	if ac, ok := idx.fileAC[baseName]; ok {
		if r := ac.search(cleanContent); r != nil {
			return true, r
		}
	}
	if cleanPath != baseName {
		if ac, ok := idx.fileAC[cleanPath]; ok {
			if r := ac.search(cleanContent); r != nil {
				return true, r
			}
		}
	}
	if idx.globalAC != nil {
		if r := idx.globalAC.search(cleanContent); r != nil {
			return true, r
		}
	}

	// 5. 极少数正则表达式兜底匹配 (Regex)
	for _, cn := range idx.fileRegex[baseName] {
		if cn.reg.MatchString(cleanContent) {
			return true, cn.rule
		}
	}
	if cleanPath != baseName {
		for _, cn := range idx.fileRegex[cleanPath] {
			if cn.reg.MatchString(cleanContent) {
				return true, cn.rule
			}
		}
	}
	for _, cn := range idx.globalRegex {
		if cn.reg.MatchString(cleanContent) {
			return true, cn.rule
		}
	}

	// 6. 聚类模板通配匹配 (Template，含 <*> 动态变量)
	for _, cn := range idx.fileTemplate[baseName] {
		if cn.reg.MatchString(cleanContent) {
			return true, cn.rule
		}
	}
	if cleanPath != baseName {
		for _, cn := range idx.fileTemplate[cleanPath] {
			if cn.reg.MatchString(cleanContent) {
				return true, cn.rule
			}
		}
	}
	for _, cn := range idx.globalTemplate {
		if cn.reg.MatchString(cleanContent) {
			return true, cn.rule
		}
	}

	// 7. Glob 通配文件作用域匹配 (如 *.log, *osd*.log)
	for _, gr := range idx.globRules {
		matched, _ := filepath.Match(gr.filePattern, baseName)
		if !matched && cleanPath != baseName {
			matched, _ = filepath.Match(gr.filePattern, cleanPath)
		}
		if !matched {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(gr.rule.MatchType)) {
		case "exact":
			if cleanContent == gr.rule.Pattern {
				return true, gr.rule
			}
		case "normalized":
			if NormalizeLogContent(cleanContent) == NormalizeLogContent(gr.rule.Pattern) {
				return true, gr.rule
			}
		case "prefix":
			if strings.HasPrefix(cleanContent, gr.rule.Pattern) {
				return true, gr.rule
			}
		case "contains":
			if strings.Contains(cleanContent, gr.rule.Pattern) {
				return true, gr.rule
			}
		case "regex", "template":
			if gr.reg != nil && gr.reg.MatchString(cleanContent) {
				return true, gr.rule
			}
		}
	}

	return false, nil
}
