package indexer

import (
	"bufio"
	"context"
	"crypto/md5"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"dist-log-analyzer/internal/model"
)

var (
	reTimestamp = regexp.MustCompile(`^(\d{4}[-/]\d{2}[-/]\d{2}[ T]\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:[+-]\d{2}:?\d{2}|Z)?|\[\d{4}[-/]\d{2}[-/]\d{2}[ T]\d{2}:\d{2}:\d{2}(?:\.\d+)?\]|[A-Z][a-z]{2}\s+\d{1,2}\s+\d{2}:\d{2}:\d{2})`)
	// 全面支持日志级别全拼与常用缩写 (如 ERR, CRIT, WRN, INF, DBG, FTL, TRC)
	reLogLevel = regexp.MustCompile(`(?i)\b(FATAL|FTL|CRIT(?:ICAL)?|ERROR|ERR|WARN(?:ING)?|WRN|INFO|INF|DEBUG|DBG|TRACE|TRC)\b`)
	reIPv4Port = regexp.MustCompile(`\b\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3}(?::\d+)?\b`)
	reUUID     = regexp.MustCompile(`\b[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}\b`)
	reHex      = regexp.MustCompile(`\b0x[0-9a-fA-F]+\b`)
	reDigits   = regexp.MustCompile(`\b\d+\b`)
	reQuoted   = regexp.MustCompile(`"([^"\\]|\\.)*"|'([^'\\]|\\.)*'`)
	reTraceID  = regexp.MustCompile(`(?i)\b(?:trace_?id|request_?id|req_?id|span_?id)[=:]\s*([a-zA-Z0-9_-]+)`)
)

// DrainNode 前缀树节点
type DrainNode struct {
	Children map[string]*DrainNode
	Clusters []*Cluster
}

// Cluster 模板簇
type Cluster struct {
	ID                string
	Tokens            []string
	Sample            string
	SampleFile        string
	SampleLine        int64
	LastLine          int64
	SampleEndLine     int64 // 样本本身连续物理行结束号 (多行堆栈折叠)
	StartByte         int64 // 物理文件起始字节偏移
	EndByte           int64 // 物理文件结束字节偏移
	SampleEndByte     int64 // 捕获样本前缀物理结束字节
	IsSampleTruncated bool  // 是否因超过行数上限发生堆栈折叠截断
	CapturedLineCount int   // 实际捕获包含的连续物理行数
	Count             int64
	Level             string
	FirstSeen         string
	LastSeen          string
	Files             map[string]bool
}

type CompiledPreprocessRule struct {
	Rule  *model.PreprocessRule
	Regex *regexp.Regexp
}

var preprocessRegexCache sync.Map // map[string]*regexp.Regexp，避免全局任何直接调用的重复编译

func getOrCompileRegex(pattern string) (*regexp.Regexp, error) {
	if val, ok := preprocessRegexCache.Load(pattern); ok {
		return val.(*regexp.Regexp), nil
	}
	reg, err := regexp.Compile(pattern)
	if err != nil {
		return nil, err
	}
	preprocessRegexCache.Store(pattern, reg)
	return reg, nil
}

// DrainMiner 日志模式挖掘聚类器
type DrainMiner struct {
	mu                  sync.Mutex
	root                *DrainNode
	maxDepth            int
	simThreshold        float64
	maxClusters         int
	truncatedClusters   int // Phase 3a: 因达到容量上限截断的聚类簇数量
	clusters            []*Cluster
	customRules         []*model.PreprocessRule
	compiledCustomRules []*CompiledPreprocessRule
	allowedLevels       map[string]bool // 为空表示不过滤级别；非空时仅保留在集合内的日志级别
}

// GetTruncatedClusters 返回因达到最大聚类容量上限而被截断丢弃的聚类数
func (d *DrainMiner) GetTruncatedClusters() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.truncatedClusters
}

// SetMaxClusters 设置聚类簇最大容量上限 (0 或负数表示无限制)
func (d *DrainMiner) SetMaxClusters(n int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.maxClusters = n
}

// TreeClusterCount 返回前缀树索引节点中实际驻留的聚类指针总数 (用于测试验证树索引淘汰无残留)
func (d *DrainMiner) TreeClusterCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return countNodeClusters(d.root)
}

func countNodeClusters(node *DrainNode) int {
	if node == nil {
		return 0
	}
	total := len(node.Clusters)
	for _, child := range node.Children {
		total += countNodeClusters(child)
	}
	return total
}

func (d *DrainMiner) rebuildTreeLocked() {
	d.root = &DrainNode{Children: make(map[string]*DrainNode)}
	for _, c := range d.clusters {
		d.treeAdd(d.root, c)
	}
}

// NewDrainMiner 创建 Drain 挖掘器 (默认无硬性聚类容量上限，保持与历史调用方兼容)
func NewDrainMiner(simThreshold float64, maxDepth int) *DrainMiner {
	if simThreshold <= 0 {
		simThreshold = 0.55
	}
	if maxDepth <= 0 {
		maxDepth = 4
	}
	return &DrainMiner{
		root:         &DrainNode{Children: make(map[string]*DrainNode)},
		maxDepth:     maxDepth,
		simThreshold: simThreshold,
		maxClusters:  0, // 默认无限制，单文件扫描时显式配置
	}
}

// SetPreprocessRules 注入管理员定制文本预处理与掩码规则 (提前预编译正则表达式)
func (d *DrainMiner) SetPreprocessRules(rules []*model.PreprocessRule) {
	var compiled []*CompiledPreprocessRule
	for _, r := range rules {
		if r != nil && r.Enabled && r.Pattern != "" {
			if reg, err := getOrCompileRegex(r.Pattern); err == nil {
				compiled = append(compiled, &CompiledPreprocessRule{
					Rule:  r,
					Regex: reg,
				})
			}
		}
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	d.customRules = rules
	d.compiledCustomRules = compiled
}

// GetCustomRules 获取当前配置的预处理规则列表
func (d *DrainMiner) GetCustomRules() []*model.PreprocessRule {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.customRules
}

// SetAllowedLevels 设置允许纳入聚类挖掘的日志级别集合 (如 WARN, ERROR, FATAL, CRITICAL)；为空或 nil 时不过滤
func (d *DrainMiner) SetAllowedLevels(levels map[string]bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(levels) == 0 {
		d.allowedLevels = nil
		return
	}
	d.allowedLevels = make(map[string]bool, len(levels))
	for k, v := range levels {
		if v {
			d.allowedLevels[strings.ToUpper(strings.TrimSpace(k))] = true
		}
	}
}

// GetAllowedLevels 获取当前配置的日志级别过滤集合
func (d *DrainMiner) GetAllowedLevels() map[string]bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.allowedLevels == nil {
		return nil
	}
	cp := make(map[string]bool, len(d.allowedLevels))
	for k, v := range d.allowedLevels {
		cp[k] = v
	}
	return cp
}

// PreprocessLog 清洗原始单行日志，剥离时间戳、提取级别并泛化动态变量
func PreprocessLog(raw string) (cleaned string, level string, ts string) {
	return PreprocessLogWithRules(raw, nil)
}

// PreprocessLogWithRules 清洗日志并应用管理员自定义的掩码与级别映射规则
func PreprocessLogWithRules(raw string, rules []*model.PreprocessRule) (cleaned string, level string, ts string) {
	cleaned, level, ts, _ = PreprocessLogWithRulesDetailed(raw, rules)
	return cleaned, level, ts
}

// PreprocessLogWithRulesDetailed 清洗日志并返回清洗结果、提取级别、时间戳及命中的规则名称列表
func PreprocessLogWithRulesDetailed(raw string, rules []*model.PreprocessRule) (cleaned string, level string, ts string, matchedRules []string) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", "INFO", "", nil
	}

	// 1. 提取并剥离时间戳
	if loc := reTimestamp.FindStringIndex(s); loc != nil && loc[0] == 0 {
		ts = strings.Trim(s[:loc[1]], "[]")
		s = strings.TrimSpace(s[loc[1]:])
	}

	// 2. 提取并规范化日志级别 (原生支持 ERR, CRIT, WRN 等各种缩写)
	level = "INFO"
	if match := reLogLevel.FindString(s); match != "" {
		u := strings.ToUpper(match)
		if strings.HasPrefix(u, "WARN") || u == "WRN" {
			level = "WARN"
		} else if strings.HasPrefix(u, "ERR") {
			level = "ERROR"
		} else if u == "FATAL" || strings.HasPrefix(u, "CRIT") || u == "FTL" {
			level = "FATAL"
		} else if strings.HasPrefix(u, "INF") {
			level = "INFO"
		} else if strings.HasPrefix(u, "DBG") || u == "DEBUG" {
			level = "DEBUG"
		} else if strings.HasPrefix(u, "TRC") || u == "TRACE" {
			level = "TRACE"
		} else {
			level = u
		}
	}

	// 3. 通用变量通配替换 (前置字符快速短路跳过 + 高性能词法扫描)
	if strings.Count(s, ".") >= 3 {
		s = reIPv4Port.ReplaceAllString(s, "<*>")
	}
	if len(s) >= 36 && strings.Count(s, "-") >= 4 {
		s = reUUID.ReplaceAllString(s, "<*>")
	}
	if strings.Contains(s, "0x") || strings.Contains(s, "0X") {
		s = reHex.ReplaceAllString(s, "<*>")
	}
	if strings.IndexByte(s, '"') != -1 || strings.IndexByte(s, '\'') != -1 {
		s = reQuoted.ReplaceAllString(s, `"<*>"`)
	}
	s = fastReplaceDigits(s)

	// 4. 应用管理员定制预处理扩展规则 (Mask 变量泛化与 Level Mapping)
	for _, rule := range rules {
		if rule == nil || !rule.Enabled || rule.Pattern == "" {
			continue
		}
		reg, err := getOrCompileRegex(rule.Pattern)
		if err != nil {
			continue
		}

		rule.Normalize()
		ruleName := rule.Name
		if ruleName == "" {
			ruleName = rule.ID
		}

		if rule.Type == model.PreprocessTypeLevelMapping {
			if reg.MatchString(raw) || reg.MatchString(s) {
				targetLvl := strings.ToUpper(strings.TrimSpace(rule.Replacement))
				if targetLvl != "" {
					level = targetLvl
				}
				matchedRules = append(matchedRules, ruleName)
			}
		} else {
			// mask 类型替换
			if reg.MatchString(s) || reg.MatchString(raw) {
				replacement := rule.Replacement
				if replacement == "" {
					replacement = "<*>"
				}
				s = reg.ReplaceAllString(s, replacement)
				matchedRules = append(matchedRules, ruleName)
			}
		}
	}

	return s, level, ts, matchedRules
}

// PreprocessLogWithCompiledRules 使用预编译好的规则极速清洗单行日志 (零重复编译与极低内存分配)
func PreprocessLogWithCompiledRules(raw string, compiledRules []*CompiledPreprocessRule) (cleaned string, level string, ts string) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", "INFO", ""
	}

	// 1. 提取并剥离时间戳
	if loc := reTimestamp.FindStringIndex(s); loc != nil && loc[0] == 0 {
		ts = strings.Trim(s[:loc[1]], "[]")
		s = strings.TrimSpace(s[loc[1]:])
	}

	// 2. 提取并规范化日志级别
	level = "INFO"
	if match := reLogLevel.FindString(s); match != "" {
		u := strings.ToUpper(match)
		if strings.HasPrefix(u, "WARN") || u == "WRN" {
			level = "WARN"
		} else if strings.HasPrefix(u, "ERR") {
			level = "ERROR"
		} else if u == "FATAL" || strings.HasPrefix(u, "CRIT") || u == "FTL" {
			level = "FATAL"
		} else if strings.HasPrefix(u, "INF") {
			level = "INFO"
		} else if strings.HasPrefix(u, "DBG") || u == "DEBUG" {
			level = "DEBUG"
		} else if strings.HasPrefix(u, "TRC") || u == "TRACE" {
			level = "TRACE"
		} else {
			level = u
		}
	}

	// 3. 通用变量通配替换 (前置字符快速短路跳过 + 高性能词法扫描)
	if strings.Count(s, ".") >= 3 {
		s = reIPv4Port.ReplaceAllString(s, "<*>")
	}
	if len(s) >= 36 && strings.Count(s, "-") >= 4 {
		s = reUUID.ReplaceAllString(s, "<*>")
	}
	if strings.Contains(s, "0x") || strings.Contains(s, "0X") {
		s = reHex.ReplaceAllString(s, "<*>")
	}
	if strings.IndexByte(s, '"') != -1 || strings.IndexByte(s, '\'') != -1 {
		s = reQuoted.ReplaceAllString(s, `"<*>"`)
	}
	s = fastReplaceDigits(s)

	// 4. 应用管理员定制预处理扩展规则 (直接使用已编译好的 Regex 指针)
	for _, cr := range compiledRules {
		if cr == nil || cr.Rule == nil || !cr.Rule.Enabled || cr.Regex == nil {
			continue
		}

		if cr.Rule.Type == model.PreprocessTypeLevelMapping {
			if cr.Regex.MatchString(raw) || cr.Regex.MatchString(s) {
				targetLvl := strings.ToUpper(strings.TrimSpace(cr.Rule.Replacement))
				if targetLvl != "" {
					level = targetLvl
				}
			}
		} else {
			replacement := cr.Rule.Replacement
			if replacement == "" {
				replacement = "<*>"
			}
			s = cr.Regex.ReplaceAllString(s, replacement)
		}
	}

	return s, level, ts
}

func isDigit(b byte) bool {
	return b >= '0' && b <= '9'
}

func fastReplaceDigits(s string) string {
	hasDigit := false
	for i := 0; i < len(s); i++ {
		if isDigit(s[i]) {
			hasDigit = true
			break
		}
	}
	if !hasDigit {
		return s
	}

	var buf strings.Builder
	buf.Grow(len(s))
	n := len(s)
	i := 0

	for i < n {
		b := s[i]
		if isDigit(b) {
			prevIsWord := i > 0 && isWordByte(s[i-1])
			start := i
			for i < n && isDigit(s[i]) {
				i++
			}
			nextIsWord := i < n && isWordByte(s[i])

			if !prevIsWord && !nextIsWord {
				buf.WriteString("<*>")
			} else {
				buf.WriteString(s[start:i])
			}
		} else {
			buf.WriteByte(b)
			i++
		}
	}
	return buf.String()
}

func isWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

// AddLog 向聚类器投递一条日志 (默认行号为 1)
func (d *DrainMiner) AddLog(raw string, file string) {
	d.AddLogWithLine(raw, file, 1)
}

// AddLogWithLine 向聚类器投递一条日志，并携带该行在文件中的具体物理行号
func (d *DrainMiner) AddLogWithLine(raw string, file string, lineNo int64) {
	d.AddLogWithLineSpan(raw, file, lineNo, lineNo)
}

// AddLogWithLineSpan 向聚类器投递一条日志，并携带物理起止行号 (全面支持多行堆栈折叠)
func (d *DrainMiner) AddLogWithLineSpan(raw string, file string, startLine, endLine int64) *Cluster {
	return d.AddLogWithLineSpanAndOffsets(raw, file, startLine, endLine, 0, 0)
}

// AddLogWithLineSpanAndOffsets 向聚类器投递一条日志，并携带物理起止行号与字节偏移 (全面支持多行堆栈折叠与物理定位)
func (d *DrainMiner) AddLogWithLineSpanAndOffsets(raw string, file string, startLine, endLine, startByte, endByte int64) *Cluster {
	return d.AddLogWithLineSpanOffsetsAndTruncation(raw, file, startLine, endLine, startByte, endByte, endLine, endByte, false, 1)
}

// AddLogWithLineSpanOffsetsAndTruncation 向聚类器投递一条日志，显式区分捕获前缀区间与原始多行堆栈折叠范围
func (d *DrainMiner) AddLogWithLineSpanOffsetsAndTruncation(
	raw string,
	file string,
	startLine, endLine, startByte, endByte int64,
	sampleEndLine, sampleEndByte int64,
	isTruncated bool,
	capturedLines int,
) *Cluster {
	// Phase 3a: 单条原始日志样本硬截断保护 (最多保留 4096 字节，防止异常长行引发内存无界膨胀)
	const maxSampleBytes = 4096
	if len(raw) > maxSampleBytes {
		raw = raw[:maxSampleBytes] + " ...[样本超长截断]"
		isTruncated = true
		if sampleEndByte <= 0 || sampleEndByte > startByte+maxSampleBytes {
			sampleEndByte = startByte + maxSampleBytes
		}
	}

	d.mu.Lock()
	rules := d.compiledCustomRules
	d.mu.Unlock()

	var cleaned, level, ts string
	if len(rules) > 0 {
		cleaned, level, ts = PreprocessLogWithCompiledRules(raw, rules)
	} else {
		cleaned, level, ts = PreprocessLog(raw)
	}
	if cleaned == "" {
		return nil
	}

	// 检查是否受日志级别过滤约束 (如设置了仅允许 WARN, ERROR, FATAL 等)
	d.mu.Lock()
	if len(d.allowedLevels) > 0 {
		uLevel := strings.ToUpper(level)
		// 容错别名对齐
		match := d.allowedLevels[uLevel]
		if !match {
			if uLevel == "ERROR" && d.allowedLevels["ERR"] {
				match = true
			} else if uLevel == "FATAL" && (d.allowedLevels["CRITICAL"] || d.allowedLevels["CRITIC"]) {
				match = true
			} else if uLevel == "WARN" && d.allowedLevels["WARNING"] {
				match = true
			}
		}
		if !match {
			d.mu.Unlock()
			return nil
		}
	}
	d.mu.Unlock()

	// 按空白切分 Token
	rawTokens := strings.Fields(cleaned)
	if len(rawTokens) == 0 {
		return nil
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	// 1. 树状导航查找候选簇
	cluster := d.treeSearch(d.root, rawTokens)

	if cluster != nil {
		// 命中已有聚类，更新通配模板与频次
		cluster.Count++
		cluster.LastSeen = ts
		if endLine > cluster.LastLine {
			cluster.LastLine = endLine
		}
		if file != "" {
			cluster.Files[file] = true
		}
		if levelPriority(level) > levelPriority(cluster.Level) {
			cluster.Level = level
		}
		// 若新样本在某位置存在差异，将该位置转为通配符
		minLen := len(cluster.Tokens)
		if len(rawTokens) < minLen {
			minLen = len(rawTokens)
		}
		for i := 0; i < minLen; i++ {
			if cluster.Tokens[i] != rawTokens[i] {
				cluster.Tokens[i] = "<*>"
			}
		}
		return cluster
	} else {
		// 创建新簇
		if d.maxClusters > 0 && len(d.clusters) >= d.maxClusters {
			// 若为高危日志 (FATAL/CRITICAL)，优先淘汰频次较低的低危簇 (levelPriority <= 2)，确保致命错误不被漏掉
			if levelPriority(level) >= 4 {
				evictIdx := -1
				var lowestCount int64 = 1<<62 - 1
				for idx, c := range d.clusters {
					if levelPriority(c.Level) <= 2 && c.Count < lowestCount {
						lowestCount = c.Count
						evictIdx = idx
					}
				}
				if evictIdx >= 0 {
					d.truncatedClusters++
					d.clusters = append(d.clusters[:evictIdx], d.clusters[evictIdx+1:]...)
					d.rebuildTreeLocked()
				} else {
					d.truncatedClusters++
					return nil
				}
			} else {
				d.truncatedClusters++
				return nil
			}
		}
		clusterID := fmt.Sprintf("tpl_%x", md5.Sum([]byte(strings.Join(rawTokens, " "))))[:10]
		if sampleEndLine <= 0 {
			sampleEndLine = endLine
		}
		if sampleEndByte <= 0 {
			sampleEndByte = endByte
		}
		if capturedLines <= 0 {
			capturedLines = 1
		}
		newCluster := &Cluster{
			ID:                clusterID,
			Tokens:            rawTokens,
			Sample:            raw,
			SampleFile:        file,
			SampleLine:        startLine,
			LastLine:          endLine,
			SampleEndLine:     sampleEndLine,
			StartByte:         startByte,
			EndByte:           endByte,
			SampleEndByte:     sampleEndByte,
			IsSampleTruncated: isTruncated,
			CapturedLineCount: capturedLines,
			Count:             1,
			Level:             level,
			FirstSeen:         ts,
			LastSeen:          ts,
			Files:             make(map[string]bool),
		}
		if file != "" {
			newCluster.Files[file] = true
		}
		d.clusters = append(d.clusters, newCluster)
		d.treeAdd(d.root, newCluster)
		return newCluster
	}
}

func levelPriority(lvl string) int {
	switch strings.ToUpper(lvl) {
	case "FATAL", "CRITICAL":
		return 4
	case "ERROR":
		return 3
	case "WARN", "WARNING":
		return 2
	default:
		return 1
	}
}

var tokenLenKeyTable [256]string

func init() {
	for i := 0; i < 256; i++ {
		tokenLenKeyTable[i] = fmt.Sprintf("L%d", i)
	}
}

func getLenKey(tokenLen int) string {
	if tokenLen >= 0 && tokenLen < len(tokenLenKeyTable) {
		return tokenLenKeyTable[tokenLen]
	}
	return "L" + strconv.Itoa(tokenLen)
}

func (d *DrainMiner) treeSearch(root *DrainNode, tokens []string) *Cluster {
	tokenLen := len(tokens)
	lenKey := getLenKey(tokenLen)

	cur, ok := root.Children[lenKey]
	if !ok {
		return nil
	}

	// 按前缀最多导航 maxDepth 层
	depth := 1
	for depth < d.maxDepth && depth < tokenLen {
		token := tokens[depth-1]
		if next, exists := cur.Children[token]; exists {
			cur = next
		} else if wildcard, wExists := cur.Children["<*>"]; wExists {
			cur = wildcard
		} else {
			break
		}
		depth++
	}

	// 在叶节点的簇集合中计算序列相似度
	var bestCluster *Cluster
	maxSim := -1.0
	for _, c := range cur.Clusters {
		sim := seqSimilarity(c.Tokens, tokens)
		if sim >= d.simThreshold && sim > maxSim {
			maxSim = sim
			bestCluster = c
		}
	}
	return bestCluster
}

func (d *DrainMiner) treeAdd(root *DrainNode, c *Cluster) {
	tokens := c.Tokens
	tokenLen := len(tokens)
	lenKey := getLenKey(tokenLen)

	cur, ok := root.Children[lenKey]
	if !ok {
		cur = &DrainNode{Children: make(map[string]*DrainNode)}
		root.Children[lenKey] = cur
	}

	depth := 1
	for depth < d.maxDepth && depth < tokenLen {
		token := tokens[depth-1]
		if hasDigit(token) {
			token = "<*>"
		}
		next, exists := cur.Children[token]
		if !exists {
			next = &DrainNode{Children: make(map[string]*DrainNode)}
			cur.Children[token] = next
		}
		cur = next
		depth++
	}
	cur.Clusters = append(cur.Clusters, c)
}

func hasDigit(s string) bool {
	for _, r := range s {
		if unicode.IsDigit(r) {
			return true
		}
	}
	return false
}

func seqSimilarity(seq1, seq2 []string) float64 {
	if len(seq1) != len(seq2) {
		return 0.0
	}
	match := 0
	for i := 0; i < len(seq1); i++ {
		if seq1[i] == seq2[i] {
			match++
		}
	}
	return float64(match) / float64(len(seq1))
}

// GetTemplates 获取挖掘出的模板列表，按命中频次倒序排列
func (d *DrainMiner) GetTemplates() []model.LogTemplate {
	d.mu.Lock()
	defer d.mu.Unlock()

	res := make([]model.LogTemplate, 0, len(d.clusters))
	for _, c := range d.clusters {
		files := make([]string, 0, len(c.Files))
		for f := range c.Files {
			files = append(files, f)
		}
		sort.Strings(files)

		res = append(res, model.LogTemplate{
			ID:         c.ID,
			Pattern:    strings.Join(c.Tokens, " "),
			Sample:     c.Sample,
			SampleFile: c.SampleFile,
			SampleLine: c.SampleLine,
			LastLine:   c.LastLine,
			Count:      c.Count,
			Level:      c.Level,
			FirstSeen:  c.FirstSeen,
			LastSeen:   c.LastSeen,
			Files:      files,
		})
	}

	sort.Slice(res, func(i, j int) bool {
		return res[i].Count > res[j].Count
	})

	return res
}

// GetClusters 返回挖掘出的聚类簇浅拷贝列表 (保留聚类器内部结构)
func (d *DrainMiner) GetClusters() []*Cluster {
	d.mu.Lock()
	defer d.mu.Unlock()

	res := make([]*Cluster, len(d.clusters))
	copy(res, d.clusters)
	return res
}

// MergeWithMapping 将另一个 DrainMiner 的挖掘聚类簇合并到当前 Miner 中，并返回源 Miner 局部簇 ID 到合并后目标全局簇 ID 的精确映射
func (d *DrainMiner) MergeWithMapping(other *DrainMiner) map[string]string {
	mapping := make(map[string]string)
	if other == nil {
		return mapping
	}
	other.mu.Lock()
	otherClusters := make([]*Cluster, len(other.clusters))
	copy(otherClusters, other.clusters)
	otherTruncated := other.truncatedClusters
	other.mu.Unlock()

	d.mu.Lock()
	defer d.mu.Unlock()

	d.truncatedClusters += otherTruncated

	for _, oc := range otherClusters {
		cluster := d.treeSearch(d.root, oc.Tokens)
		if cluster != nil {
			mapping[oc.ID] = cluster.ID
			cluster.Count += oc.Count
			if oc.LastLine > cluster.LastLine {
				cluster.LastLine = oc.LastLine
				if oc.LastSeen != "" {
					cluster.LastSeen = oc.LastSeen
				}
			} else if cluster.LastSeen == "" && oc.LastSeen != "" {
				cluster.LastSeen = oc.LastSeen
			}

			// 保留更早出现的物理采样锚点与其连续物理行号、样本内容、字节偏移与 FirstSeen
			if oc.SampleLine > 0 && (cluster.SampleLine <= 0 || oc.SampleLine < cluster.SampleLine) {
				cluster.SampleLine = oc.SampleLine
				cluster.SampleEndLine = oc.SampleEndLine
				cluster.Sample = oc.Sample
				cluster.SampleFile = oc.SampleFile
				cluster.FirstSeen = oc.FirstSeen
				cluster.StartByte = oc.StartByte
				cluster.EndByte = oc.EndByte
				cluster.SampleEndByte = oc.SampleEndByte
				cluster.IsSampleTruncated = oc.IsSampleTruncated
				cluster.CapturedLineCount = oc.CapturedLineCount
			} else if cluster.SampleEndLine <= 0 && oc.SampleEndLine > 0 {
				cluster.SampleEndLine = oc.SampleEndLine
				cluster.SampleEndByte = oc.SampleEndByte
				cluster.IsSampleTruncated = oc.IsSampleTruncated
				cluster.CapturedLineCount = oc.CapturedLineCount
			}
			for f := range oc.Files {
				cluster.Files[f] = true
			}
			if levelPriority(oc.Level) > levelPriority(cluster.Level) {
				cluster.Level = oc.Level
			}
			minLen := len(cluster.Tokens)
			if len(oc.Tokens) < minLen {
				minLen = len(oc.Tokens)
			}
			for i := 0; i < minLen; i++ {
				if cluster.Tokens[i] != oc.Tokens[i] {
					cluster.Tokens[i] = "<*>"
				}
			}
		} else {
			if d.maxClusters > 0 && len(d.clusters) >= d.maxClusters {
				// 若为高危模式 (FATAL/CRITICAL)，优先淘汰低危簇
				if levelPriority(oc.Level) >= 4 {
					evictIdx := -1
					var lowestCount int64 = 1<<62 - 1
					for idx, c := range d.clusters {
						if levelPriority(c.Level) <= 2 && c.Count < lowestCount {
							lowestCount = c.Count
							evictIdx = idx
						}
					}
					if evictIdx >= 0 {
						d.truncatedClusters++
						d.clusters = append(d.clusters[:evictIdx], d.clusters[evictIdx+1:]...)
						d.rebuildTreeLocked()
					} else {
						d.truncatedClusters++
						// 丢弃淘汰的簇严禁映射，防止后续合并死灰复燃！
						continue
					}
				} else {
					d.truncatedClusters++
					// 丢弃淘汰的簇严禁映射，防止后续合并死灰复燃！
					continue
				}
			}
			copiedFiles := make(map[string]bool, len(oc.Files))
			for f := range oc.Files {
				copiedFiles[f] = true
			}
			tokensCopy := make([]string, len(oc.Tokens))
			copy(tokensCopy, oc.Tokens)
			newC := &Cluster{
				ID:                oc.ID,
				Tokens:            tokensCopy,
				Sample:            oc.Sample,
				SampleFile:        oc.SampleFile,
				SampleLine:        oc.SampleLine,
				LastLine:          oc.LastLine,
				SampleEndLine:     oc.SampleEndLine,
				StartByte:         oc.StartByte,
				EndByte:           oc.EndByte,
				SampleEndByte:     oc.SampleEndByte,
				IsSampleTruncated: oc.IsSampleTruncated,
				CapturedLineCount: oc.CapturedLineCount,
				Count:             oc.Count,
				Level:             oc.Level,
				FirstSeen:         oc.FirstSeen,
				LastSeen:          oc.LastSeen,
				Files:             copiedFiles,
			}
			d.clusters = append(d.clusters, newC)
			d.treeAdd(d.root, newC)
			mapping[oc.ID] = newC.ID
		}
	}
	return mapping
}

// Merge 将另一个 DrainMiner 的挖掘聚类簇合并到当前 Miner 中 (单线程批量合并，无高频锁争用)
func (d *DrainMiner) Merge(other *DrainMiner) {
	d.MergeWithMapping(other)
}

var mineBufPool = sync.Pool{
	New: func() interface{} {
		b := make([]byte, 1024*1024)
		return &b
	},
}

// MineFile 流式分析单个日志文件，提取模板 (默认 context.Background)
func (d *DrainMiner) MineFile(filePath string, maxLines int) error {
	return d.MineFileContext(context.Background(), filePath, maxLines)
}

// MineFileContext 流式分析单个日志文件，支持实时感知 context 取消
func (d *DrainMiner) MineFileContext(ctx context.Context, filePath string, maxLines int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f, err := os.Open(filePath)
	if err != nil {
		return err
	}
	defer f.Close()

	bufPtr := mineBufPool.Get().(*[]byte)
	defer mineBufPool.Put(bufPtr)

	scanner := bufio.NewScanner(f)
	scanner.Buffer(*bufPtr, 10*1024*1024)

	count := 0
	for scanner.Scan() {
		count++
		if count%512 == 0 && ctx.Err() != nil {
			return ctx.Err()
		}
		line := scanner.Text()
		d.AddLogWithLine(line, filePath, int64(count))
		if maxLines > 0 && count >= maxLines {
			break
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return scanner.Err()
}

// MineFileChunkRange 在指定的物理字节区间和起始行号范围内挖掘日志模板 (默认 context.Background)
func (d *DrainMiner) MineFileChunkRange(filePath string, startOffset, endOffset, startLine int64, maxLines int) error {
	return d.MineFileChunkRangeContext(context.Background(), filePath, startOffset, endOffset, startLine, maxLines)
}

// MineFileChunkRangeContext 在指定的物理字节区间和起始行号范围内挖掘日志模板，支持实时感知 context 取消
func (d *DrainMiner) MineFileChunkRangeContext(ctx context.Context, filePath string, startOffset, endOffset, startLine int64, maxLines int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f, err := os.Open(filePath)
	if err != nil {
		return err
	}
	defer f.Close()

	if startOffset > 0 {
		if _, err := f.Seek(startOffset, io.SeekStart); err != nil {
			return err
		}
	}

	var reader io.Reader = f
	if endOffset > startOffset {
		reader = io.LimitReader(f, endOffset-startOffset)
	}

	bufPtr := mineBufPool.Get().(*[]byte)
	defer mineBufPool.Put(bufPtr)

	scanner := bufio.NewScanner(reader)
	scanner.Buffer(*bufPtr, 10*1024*1024)

	currentLine := startLine
	count := 0
	for scanner.Scan() {
		count++
		if count%512 == 0 && ctx.Err() != nil {
			return ctx.Err()
		}
		line := scanner.Text()
		d.AddLogWithLine(line, filePath, currentLine)
		currentLine++
		if maxLines > 0 && count >= maxLines {
			break
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return scanner.Err()
}

// ExtractTraceID 从任意日志行中自动提取分布式调用链路追踪 ID (TraceID/RequestID)
func ExtractTraceID(line string) string {
	if line == "" {
		return ""
	}
	if matches := reTraceID.FindStringSubmatch(line); len(matches) > 1 {
		return strings.TrimSpace(matches[1])
	}
	// 针对纯 JSON 日志中的 "trace_id": "xxx" 或 "traceId": "xxx"
	idx := strings.Index(line, `"trace_id"`)
	if idx < 0 {
		idx = strings.Index(line, `"traceId"`)
	}
	if idx < 0 {
		idx = strings.Index(line, `"requestId"`)
	}
	if idx >= 0 {
		sub := line[idx:]
		colonIdx := strings.Index(sub, ":")
		if colonIdx >= 0 {
			valPart := strings.TrimSpace(sub[colonIdx+1:])
			if strings.HasPrefix(valPart, `"`) {
				valPart = valPart[1:]
				endQuote := strings.Index(valPart, `"`)
				if endQuote > 0 {
					return valPart[:endQuote]
				}
			}
		}
	}
	return ""
}
