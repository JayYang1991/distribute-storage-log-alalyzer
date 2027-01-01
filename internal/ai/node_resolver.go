package ai

import (
	"bufio"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"dist-log-analyzer/internal/model"
)

var (
	// reIPv4Pattern 匹配标准点分十进制、下划线及中划线 IPv4
	reIPv4Pattern = regexp.MustCompile(`\b\d{1,3}(?:[._-]\d{1,3}){3}\b`)

	// reIPv6Bracketed 匹配带中括号及可选端口的 IPv6，如 [2001:db8::1]:6800 或 [fe80::1]
	reIPv6Bracketed = regexp.MustCompile(`\[([0-9a-fA-F:]+)\](?::\d+)?`)

	// reIPv6Underscore 匹配下划线转义的 IPv6 (单冒号转为 _, 双冒号转为 __)，如 2001_db8__1 或 fe80__1
	reIPv6Underscore = regexp.MustCompile(`\b[0-9a-fA-F]{1,4}(?:_[0-9a-fA-F]{1,4}|__)+(?:_[0-9a-fA-F]{1,4})*\b`)

	// reDaemonPrefix 匹配标准存储守护进程命名 (如 osd.2, mon.a, mgr.x, datanode-1)
	reDaemonPrefix = regexp.MustCompile(`(?i)\b(?:osd|mon|mds|mgr|datanode|namenode|journalnode)[.-][a-zA-Z0-9]+\b`)

	// reHostPrefix 匹配常见主机名/节点名目录 (如 node-01, host-2, worker-3, storage-02)
	reHostPrefix = regexp.MustCompile(`(?i)\b(?:node|host|worker|storage|server)[-_][a-zA-Z0-9]+\b`)
)

// NormalizeIPAndVariants 对输入字符串进行 IP 规范化，识别 IPv4/IPv6，并生成点分、下划线、中划线等路径变体
func NormalizeIPAndVariants(raw string) (canonical string, variants []string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}

	// 1. 尝试剔除外层中括号与端口 [2001:db8::1]:6800
	if m := reIPv6Bracketed.FindStringSubmatch(trimmed); len(m) > 1 {
		trimmed = m[1]
	} else {
		// 剔除 IPv4 端口: 192.168.1.10:6800
		if idx := strings.LastIndex(trimmed, ":"); idx > 0 && !strings.Contains(trimmed[:idx], ":") {
			trimmed = trimmed[:idx]
		}
	}

	// 2. 检查是否为标准 IPv4/IPv6
	if parsed := net.ParseIP(trimmed); parsed != nil {
		canonical = parsed.String()
		variants = append(variants, canonical)

		if parsed.To4() != nil {
			// IPv4: 生成下划线和中划线变体
			under := strings.ReplaceAll(canonical, ".", "_")
			hyphen := strings.ReplaceAll(canonical, ".", "-")
			variants = append(variants, under, hyphen)
		} else {
			// IPv6: 生成中括号、下划线、双下划线变体
			variants = append(variants, "["+canonical+"]")
			// 替换 :: 为 __, 替换 : 为 _
			vUnder := strings.ReplaceAll(canonical, "::", "__")
			vUnder = strings.ReplaceAll(vUnder, ":", "_")
			variants = append(variants, vUnder)

			vHyphen := strings.ReplaceAll(canonical, "::", "--")
			vHyphen = strings.ReplaceAll(vHyphen, ":", "-")
			variants = append(variants, vHyphen)
		}
		return canonical, uniqueStrings(variants)
	}

	// 3. 检查是否为下划线/中划线转义的 IPv4 (如 192_168_1_10 或 192-168-1-10)
	if reIPv4Pattern.MatchString(trimmed) {
		dotted := strings.ReplaceAll(trimmed, "_", ".")
		dotted = strings.ReplaceAll(dotted, "-", ".")
		if parsed := net.ParseIP(dotted); parsed != nil && parsed.To4() != nil {
			canonical = parsed.String()
			under := strings.ReplaceAll(canonical, ".", "_")
			hyphen := strings.ReplaceAll(canonical, ".", "-")
			variants = []string{canonical, under, hyphen}
			return canonical, uniqueStrings(variants)
		}
	}

	// 4. 检查是否为下划线转义的 IPv6 (如 fe80__1 或 2001_db8__1)
	if strings.Contains(trimmed, "_") {
		// 还原 __ 为 ::, 还原 _ 为 :
		coloned := strings.ReplaceAll(trimmed, "__", "::")
		coloned = strings.ReplaceAll(coloned, "_", ":")
		if parsed := net.ParseIP(coloned); parsed != nil && parsed.To4() == nil {
			canonical = parsed.String()
			under := strings.ReplaceAll(canonical, "::", "__")
			under = strings.ReplaceAll(under, ":", "_")
			variants = []string{canonical, "[" + canonical + "]", under, trimmed}
			return canonical, uniqueStrings(variants)
		}
	}

	return "", nil
}

// ArchiveNodeIndex 维护归档解压包内的节点、IP、主机名与物理日志文件反向映射索引
type ArchiveNodeIndex struct {
	ArchivePath string
	AllFiles    []string            // 归档内全部相对日志文件路径
	NodeFiles   map[string][]string // Key: 标识符 (小写IP/规范化IP/节点名/主机名) -> 文件相对路径切片
	AliasMap    map[string][]string // Key: 标识符 -> 等价同义标识符闭包集合
}

var (
	indexCacheMu sync.RWMutex
	indexCache   = make(map[string]*ArchiveNodeIndex)
)

// BuildArchiveNodeIndexFromFiles indexes authoritative storage metadata without
// opening remote absolute paths on the Manager.
func BuildArchiveNodeIndexFromFiles(files []*model.LogFileItem) *ArchiveNodeIndex {
	idx := &ArchiveNodeIndex{NodeFiles: make(map[string][]string), AliasMap: make(map[string][]string)}
	for _, file := range files {
		if file == nil || file.IsDirectory {
			continue
		}
		rel := filepath.ToSlash(filepath.Clean(file.RelativePath))
		if rel == "." || filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, "../") || model.IsInternalIndexFile(rel) || model.IsChatContextMedia(rel) {
			continue
		}
		idx.AllFiles = append(idx.AllFiles, rel)
		lower := strings.ToLower(rel)
		keys := append(reHostPrefix.FindAllString(lower, -1), reDaemonPrefix.FindAllString(strings.ToLower(filepath.Base(rel)), -1)...)
		for _, part := range strings.Split(lower, "/") {
			if reHostPrefix.MatchString(part) {
				keys = append(keys, part)
			}
			if canon, variants := NormalizeIPAndVariants(part); canon != "" {
				keys = append(keys, variants...)
			}
		}
		for _, key := range uniqueStrings(keys) {
			idx.NodeFiles[key] = append(idx.NodeFiles[key], rel)
		}
	}
	idx.AllFiles = uniqueStrings(idx.AllFiles)
	sort.Strings(idx.AllFiles)
	return idx
}

// BuildArchiveNodeIndex 单遍遍历归档解压目录，快速构建内存拓扑反向索引 (单归档仅构建一次)
func BuildArchiveNodeIndex(archivePath string) (*ArchiveNodeIndex, error) {
	if archivePath == "" {
		return nil, fmt.Errorf("archive path is empty")
	}

	cleanBase := filepath.Clean(archivePath)
	if fi, err := os.Stat(cleanBase); err != nil || !fi.IsDir() {
		return nil, fmt.Errorf("archive directory invalid: %w", err)
	}

	indexCacheMu.RLock()
	if cached, ok := indexCache[cleanBase]; ok {
		indexCacheMu.RUnlock()
		return cached, nil
	}
	indexCacheMu.RUnlock()

	idx := &ArchiveNodeIndex{
		ArchivePath: cleanBase,
		AllFiles:    make([]string, 0, 128),
		NodeFiles:   make(map[string][]string),
		AliasMap:    make(map[string][]string),
	}

	addMapping := func(key, relPath string) {
		keyClean := strings.ToLower(strings.TrimSpace(key))
		if keyClean == "" || relPath == "" {
			return
		}
		idx.NodeFiles[keyClean] = append(idx.NodeFiles[keyClean], relPath)
	}

	addAlias := func(k1, k2 string) {
		k1Clean := strings.ToLower(strings.TrimSpace(k1))
		k2Clean := strings.ToLower(strings.TrimSpace(k2))
		if k1Clean == "" || k2Clean == "" || k1Clean == k2Clean {
			return
		}
		idx.AliasMap[k1Clean] = append(idx.AliasMap[k1Clean], k2Clean)
		idx.AliasMap[k2Clean] = append(idx.AliasMap[k2Clean], k1Clean)
	}

	var configFiles []string

	_ = filepath.WalkDir(cleanBase, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		rel, rErr := filepath.Rel(cleanBase, p)
		if rErr != nil || model.IsInternalIndexFile(rel) || model.IsChatContextMedia(rel) {
			return nil
		}

		relSlash := filepath.ToSlash(rel)
		baseName := filepath.Base(p)
		lowerRel := strings.ToLower(relSlash)
		lowerBase := strings.ToLower(baseName)

		// 检查是否为配置文件，预留后续嗅探
		if lowerBase == "hosts" || strings.HasSuffix(lowerBase, ".conf") || lowerBase == "topology.json" {
			configFiles = append(configFiles, p)
		}

		// 仅对日志或文本类文件做反向索引
		isLogFile := strings.HasSuffix(lowerBase, ".log") || strings.HasSuffix(lowerBase, ".txt") ||
			strings.Contains(lowerRel, "/log") || strings.Contains(lowerRel, "log/")
		if !isLogFile {
			return nil
		}

		idx.AllFiles = append(idx.AllFiles, relSlash)

		// 1. 探测路径中包含的 IP 模式 (IPv4/IPv6 包括下划线和中划线)
		for _, part := range strings.Split(lowerRel, "/") {
			if canon, variants := NormalizeIPAndVariants(part); canon != "" {
				addMapping(canon, relSlash)
				for _, v := range variants {
					addMapping(v, relSlash)
					addAlias(canon, v)
				}
			}
		}

		// 2. 探测目录中的主机名/节点名
		for _, m := range reHostPrefix.FindAllString(lowerRel, -1) {
			addMapping(m, relSlash)
		}

		// 3. 探测文件名中的组件标识 (如 osd.2, mon.a, ceph-osd.2)
		for _, m := range reDaemonPrefix.FindAllString(lowerBase, -1) {
			addMapping(m, relSlash)
			// 同时登记去掉前缀的标识 (如 ceph-osd.2 -> osd.2)
			if strings.HasPrefix(m, "ceph-") {
				addMapping(strings.TrimPrefix(m, "ceph-"), relSlash)
			}
		}

		return nil
	})

	// 嗅探并解析归档内 hosts 与 ceph.conf 建立拓扑同义词闭包
	for _, cfgPath := range configFiles {
		sniffConfigFile(cfgPath, addAlias)
	}

	// 对映射表去重
	for k, list := range idx.NodeFiles {
		idx.NodeFiles[k] = uniqueStrings(list)
	}
	for k, list := range idx.AliasMap {
		idx.AliasMap[k] = uniqueStrings(list)
	}

	indexCacheMu.Lock()
	indexCache[cleanBase] = idx
	indexCacheMu.Unlock()

	return idx, nil
}

// sniffConfigFile 嗅探 hosts 或 ceph.conf 建立 IP 与节点名绑定
func sniffConfigFile(filePath string, addAlias func(string, string)) {
	f, err := os.Open(filePath)
	if err != nil {
		return
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	var currentSection string

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}

		// INI Section [osd.2]
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			currentSection = strings.Trim(line, "[] \t")
			continue
		}

		// 匹配 hosts 文件: 192.168.1.10 node-02
		fields := strings.Fields(line)
		if len(fields) >= 2 {
			if canon, _ := NormalizeIPAndVariants(fields[0]); canon != "" {
				for _, h := range fields[1:] {
					addAlias(canon, h)
				}
			}
		}

		// 匹配 ceph.conf 内部: host = node-02 或 addr = 192.168.1.10
		if currentSection != "" && strings.Contains(line, "=") {
			kv := strings.SplitN(line, "=", 2)
			k := strings.ToLower(strings.TrimSpace(kv[0]))
			v := strings.TrimSpace(kv[1])
			if k == "host" || k == "public_addr" || k == "cluster_addr" || k == "addr" {
				if canon, _ := NormalizeIPAndVariants(v); canon != "" {
					addAlias(currentSection, canon)
				} else {
					addAlias(currentSection, v)
				}
			}
		}
	}
}

// ResolveTargetToFile 根据 Agent 传入的目标标识 (IP/节点名/主机名) 智能解析匹配归档内最相关的日志相对路径
func (idx *ArchiveNodeIndex) ResolveTargetToFile(target string, preferredComponent string) (matchedRelPath string, score int) {
	if idx == nil || len(idx.AllFiles) == 0 {
		return "", 0
	}

	trimmedTarget := strings.ToLower(strings.TrimSpace(target))
	if trimmedTarget == "" {
		return "", 0
	}

	// 1. 生成目标及其衍生变体 (包括 IPv4/IPv6 的点与下划线互转)
	candidateKeys := []string{trimmedTarget}
	if canon, variants := NormalizeIPAndVariants(trimmedTarget); canon != "" {
		candidateKeys = append(candidateKeys, canon)
		candidateKeys = append(candidateKeys, variants...)
	}

	// 2. 收集同义词别名
	expandedKeys := make(map[string]bool)
	for _, k := range candidateKeys {
		expandedKeys[k] = true
		if aliases, ok := idx.AliasMap[k]; ok {
			for _, a := range aliases {
				expandedKeys[a] = true
				if aCanon, aVars := NormalizeIPAndVariants(a); aCanon != "" {
					expandedKeys[aCanon] = true
					for _, av := range aVars {
						expandedKeys[av] = true
					}
				}
			}
		}
	}

	type fileScore struct {
		relPath string
		score   int
	}
	var scoredList []fileScore

	preferredClean := strings.ToLower(strings.TrimSpace(preferredComponent))

	for _, file := range idx.AllFiles {
		lowerFile := strings.ToLower(file)
		curScore := 0

		// Level 1: 直接全路径或文件名完全包含目标标识
		for key := range expandedKeys {
			if strings.Contains(lowerFile, "/"+key+"/") || strings.HasPrefix(lowerFile, key+"/") {
				curScore = maxInt(curScore, 90) // 命中父目录
			}
			baseName := filepath.Base(lowerFile)
			if strings.Contains(baseName, key) {
				curScore = maxInt(curScore, 100) // 直接命中文件名
			} else if strings.Contains(lowerFile, key) {
				curScore = maxInt(curScore, 80) // 路径片段命中
			}
		}

		// Level 2: 映射索引直接命中
		for key := range expandedKeys {
			if files, ok := idx.NodeFiles[key]; ok {
				for _, f := range files {
					if f == file {
						curScore = maxInt(curScore, 85)
					}
				}
			}
		}

		// Level 3: 同构组件加权 (如分析 osd.0 时对端也是 osd 日志)
		if curScore >= 80 && preferredClean != "" && strings.Contains(lowerFile, preferredClean) {
			curScore += 10
		}

		if curScore >= 60 {
			scoredList = append(scoredList, fileScore{relPath: file, score: curScore})
		}
	}

	if len(scoredList) == 0 {
		return "", 0
	}

	// 按照打分降序排列
	sort.Slice(scoredList, func(i, j int) bool {
		return scoredList[i].score > scoredList[j].score
	})

	return scoredList[0].relPath, scoredList[0].score
}

// GetTopologySummary 提炼归档包内组件节点摘要 (如果节点数 <= 30，直接返回紧凑文本供 Prompt 注入)
func (idx *ArchiveNodeIndex) GetTopologySummary(maxNodes int) string {
	if idx == nil || len(idx.NodeFiles) == 0 {
		return ""
	}
	if maxNodes <= 0 {
		maxNodes = 30
	}

	type nodeSummary struct {
		key   string
		files []string
	}
	var summaries []nodeSummary
	seenFiles := make(map[string]bool)

	// 优先挑选节点守护进程与 IP
	for k, files := range idx.NodeFiles {
		if strings.Contains(k, ".") || strings.Contains(k, "_") || strings.HasPrefix(k, "osd") || strings.HasPrefix(k, "mon") {
			mainFile := files[0]
			if !seenFiles[mainFile] {
				seenFiles[mainFile] = true
				summaries = append(summaries, nodeSummary{key: k, files: files})
			}
		}
		if len(summaries) >= maxNodes {
			break
		}
	}

	if len(summaries) == 0 {
		return ""
	}

	var sb strings.Builder
	sb.WriteString("【当前归档包内已探知关联节点与文件清单】:\n")
	for i, s := range summaries {
		sb.WriteString(fmt.Sprintf("%d. `%s` -> `%s`\n", i+1, s.key, s.files[0]))
	}

	return sb.String()
}

func uniqueStrings(in []string) []string {
	seen := make(map[string]bool)
	var out []string
	for _, s := range in {
		trimmed := strings.TrimSpace(s)
		if trimmed != "" && !seen[trimmed] {
			seen[trimmed] = true
			out = append(out, trimmed)
		}
	}
	return out
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
