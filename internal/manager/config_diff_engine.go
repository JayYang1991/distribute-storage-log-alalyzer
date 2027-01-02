package manager

import (
	"bufio"
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"dist-log-analyzer/internal/model"
)

// =========================================================================
// 1. 通用解析原语 (Universal Extraction Primitives)
// =========================================================================

var configSectionRe = regexp.MustCompile(`^\[([a-zA-Z0-9_\.\-]+)\]$`)

// ParseGenericKV 解析通用键值对文本 (支持 INI、Conf、Properties、Sysctl 等)
// delimiter: 分隔符 (默认为 "=", 也可为 ":" 或空格)
// commentPrefixes: 注释前缀 (默认为 "#", ";", "//")
// sectionAware: 是否提取 [section] 并作为键前缀 (如 section.key = val)
func ParseGenericKV(content string, delimiter string, commentPrefixes []string, sectionAware bool) map[string]string {
	result := make(map[string]string)
	if strings.TrimSpace(content) == "" {
		return result
	}

	if delimiter == "" {
		delimiter = "="
	}
	if len(commentPrefixes) == 0 {
		commentPrefixes = []string{"#", ";", "//"}
	}

	currentSection := ""
	scanner := bufio.NewScanner(strings.NewReader(content))
	buf := make([]byte, 64*1024)
	scanner.Buffer(buf, 10*1024*1024)

	sectionRegex := configSectionRe

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}

		// 检查注释行
		isComment := false
		for _, cp := range commentPrefixes {
			if strings.HasPrefix(line, cp) {
				isComment = true
				break
			}
		}
		if isComment {
			continue
		}

		// 检查 [section]
		if sectionAware {
			if sm := sectionRegex.FindStringSubmatch(line); len(sm) == 2 {
				currentSection = sm[1]
				continue
			}
		}

		// 剔除行尾注释 (需小心不破坏引号内的注释符)
		cleanLine := stripTrailingComment(line, commentPrefixes)
		if cleanLine == "" {
			continue
		}

		// 拆分 Key 与 Value
		idx := strings.Index(cleanLine, delimiter)
		if idx <= 0 {
			// 若未找到主分隔符，且主分隔符为 "=" 时，尝试降级兼容 ":"
			if delimiter == "=" {
				idx = strings.Index(cleanLine, ":")
			}
			if idx <= 0 {
				continue
			}
		}

		k := strings.TrimSpace(cleanLine[:idx])
		v := strings.TrimSpace(cleanLine[idx+len(delimiter):])
		v = strings.Trim(v, `"'`) // 去掉包裹的双引号或单引号

		if k == "" {
			continue
		}

		fullKey := k
		if sectionAware && currentSection != "" {
			fullKey = currentSection + "." + k
		}
		result[fullKey] = v
	}

	return result
}

// stripTrailingComment 剔除行尾注释
func stripTrailingComment(line string, commentPrefixes []string) string {
	inQuote := false
	var quoteChar rune
	chars := []rune(line)
	for i := 0; i < len(chars); i++ {
		r := chars[i]
		if (r == '"' || r == '\'') && (i == 0 || chars[i-1] != '\\') {
			if !inQuote {
				inQuote = true
				quoteChar = r
			} else if r == quoteChar {
				inQuote = false
			}
		}
		if !inQuote {
			for _, cp := range commentPrefixes {
				cpRunes := []rune(cp)
				if i+len(cpRunes) <= len(chars) && string(chars[i:i+len(cpRunes)]) == cp {
					return strings.TrimSpace(string(chars[:i]))
				}
			}
		}
	}
	return strings.TrimSpace(line)
}

// ParseHierarchicalFlatten 递归解析层次化结构 (JSON / 简单 YAML) 并拍平为点号字典
func ParseHierarchicalFlatten(content string) (map[string]string, error) {
	result := make(map[string]string)
	trimmed := strings.TrimSpace(content)
	if trimmed == "" {
		return result, nil
	}

	// 1. 尝试直接作为 JSON 解析
	var rawData interface{}
	if err := json.Unmarshal([]byte(trimmed), &rawData); err == nil {
		flattenObject("", rawData, result)
		return result, nil
	}

	// 2. 降级为自研轻量 YAML 缩进拍平解析
	return parseSimpleYAMLFlatten(trimmed), nil
}

func flattenObject(prefix string, val interface{}, out map[string]string) {
	switch v := val.(type) {
	case map[string]interface{}:
		for k, subVal := range v {
			newKey := k
			if prefix != "" {
				newKey = prefix + "." + k
			}
			flattenObject(newKey, subVal, out)
		}
	case []interface{}:
		for i, item := range v {
			newKey := fmt.Sprintf("%s[%d]", prefix, i)
			flattenObject(newKey, item, out)
		}
	default:
		if prefix != "" {
			out[prefix] = fmt.Sprintf("%v", v)
		}
	}
}

// parseSimpleYAMLFlatten 轻量 YAML 行缩进递归拍平器
func parseSimpleYAMLFlatten(content string) map[string]string {
	result := make(map[string]string)
	type stackItem struct {
		indent int
		key    string
	}
	var stack []stackItem

	scanner := bufio.NewScanner(strings.NewReader(content))
	for scanner.Scan() {
		line := scanner.Text()
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}

		indent := len(line) - len(strings.TrimLeft(line, " "))
		for len(stack) > 0 && stack[len(stack)-1].indent >= indent {
			stack = stack[:len(stack)-1]
		}

		// 处理 "key: value" 或 "key:"
		colonIdx := strings.Index(trimmed, ":")
		if colonIdx <= 0 {
			continue
		}

		k := strings.TrimSpace(trimmed[:colonIdx])
		v := strings.TrimSpace(trimmed[colonIdx+1:])
		v = stripTrailingComment(v, []string{"#"})
		v = strings.Trim(v, `"'`)

		curPrefix := ""
		for _, s := range stack {
			if curPrefix == "" {
				curPrefix = s.key
			} else {
				curPrefix = curPrefix + "." + s.key
			}
		}

		fullKey := k
		if curPrefix != "" {
			fullKey = curPrefix + "." + k
		}

		if v == "" {
			// 作为目录/节下钻
			stack = append(stack, stackItem{indent: indent, key: k})
		} else {
			result[fullKey] = v
		}
	}
	return result
}

// ParseXMLProperties 解析 XML 属性格式 (典型如 Hadoop/HDFS/HBase/YARN *-site.xml)
func ParseXMLProperties(content string) (map[string]string, error) {
	result := make(map[string]string)
	decoder := xml.NewDecoder(strings.NewReader(content))

	var currentName, currentValue string
	var inName, inValue bool

	for {
		token, err := decoder.Token()
		if err != nil {
			if err == io.EOF {
				break
			}
			return result, err
		}

		switch elem := token.(type) {
		case xml.StartElement:
			if strings.EqualFold(elem.Name.Local, "name") {
				inName = true
				currentName = ""
			} else if strings.EqualFold(elem.Name.Local, "value") {
				inValue = true
				currentValue = ""
			}
		case xml.EndElement:
			if strings.EqualFold(elem.Name.Local, "name") {
				inName = false
			} else if strings.EqualFold(elem.Name.Local, "value") {
				inValue = false
			} else if strings.EqualFold(elem.Name.Local, "property") {
				if currentName != "" {
					result[strings.TrimSpace(currentName)] = strings.TrimSpace(currentValue)
				}
				currentName = ""
				currentValue = ""
			}
		case xml.CharData:
			if inName {
				currentName += string(elem)
			} else if inValue {
				currentValue += string(elem)
			}
		}
	}

	return result, nil
}

// ParseRegexNamed 用户自定义命名正则全量捕获器
// 示例正则: `(?P<key>[a-zA-Z0-9_\.-]+)\s*[:=]\s*(?P<val>[^\r\n#;]+)`
func ParseRegexNamed(content string, pattern string) map[string]string {
	result := make(map[string]string)
	if pattern == "" {
		return result
	}

	re, err := regexp.Compile(pattern)
	if err != nil {
		return result
	}

	subexpNames := re.SubexpNames()
	keyIdx, valIdx := -1, -1
	for i, name := range subexpNames {
		if strings.EqualFold(name, "key") {
			keyIdx = i
		} else if strings.EqualFold(name, "val") || strings.EqualFold(name, "value") {
			valIdx = i
		}
	}

	scanner := bufio.NewScanner(strings.NewReader(content))
	for scanner.Scan() {
		line := scanner.Text()
		matches := re.FindStringSubmatch(line)
		if len(matches) == 0 {
			continue
		}

		var k, v string
		if keyIdx > 0 && valIdx > 0 && len(matches) > keyIdx && len(matches) > valIdx {
			k = strings.TrimSpace(matches[keyIdx])
			v = strings.TrimSpace(matches[valIdx])
		} else if len(matches) >= 3 {
			// 降级使用第 1 和第 2 个捕获组
			k = strings.TrimSpace(matches[1])
			v = strings.TrimSpace(matches[2])
		}

		if k != "" {
			result[k] = strings.Trim(v, `"'`)
		}
	}

	return result
}

// ParseLogStartupBanner 从运行日志启动横幅中逆向提取配置
// startMarker: 启动横幅开始标志，如 "started with config:" 或 "Configuration parameters:"
// endMarker: 横幅结束标志，若为空则默认抓取后续 200 行
// kvPattern: 横幅内提取 KV 的规则，可为空 (默认使用通用 generic_kv 抽取)
func ParseLogStartupBanner(content string, startMarker, endMarker, kvPattern string) map[string]string {
	result := make(map[string]string)
	if startMarker == "" {
		return result
	}

	lines := strings.Split(content, "\n")
	bannerLines := make([]string, 0)
	inBanner := false
	capturedCount := 0

	for _, line := range lines {
		if !inBanner {
			if strings.Contains(line, startMarker) {
				inBanner = true
				bannerLines = append(bannerLines, line)
				capturedCount = 1
			}
		} else {
			if endMarker != "" && strings.Contains(line, endMarker) {
				inBanner = false
				break
			}
			bannerLines = append(bannerLines, line)
			capturedCount++
			if endMarker == "" && capturedCount >= 200 {
				break
			}
		}
	}

	if len(bannerLines) == 0 {
		return result
	}

	bannerText := strings.Join(bannerLines, "\n")

	// 若提供了正则提取模式
	if kvPattern != "" {
		return ParseRegexNamed(bannerText, kvPattern)
	}

	// 否则优先尝试 JSON 拍平 (很多微服务/分布式引擎在启动日志中直接打出 JSON 配置对象)
	jsonStart := strings.Index(bannerText, "{")
	jsonEnd := strings.LastIndex(bannerText, "}")
	if jsonStart >= 0 && jsonEnd > jsonStart {
		jsonCandidate := bannerText[jsonStart : jsonEnd+1]
		if kv, err := ParseHierarchicalFlatten(jsonCandidate); err == nil && len(kv) > 0 {
			return kv
		}
	}

	// 兜底使用 generic_kv
	return ParseGenericKV(bannerText, "=", []string{"#", ";", "//"}, false)
}

// ZeroConfigSniff 零配置智能自嗅探 (全自动探测常见配置文件或转储文件)
func ZeroConfigSniff(filename string, content string) (map[string]string, bool) {
	lowerBase := strings.ToLower(filepath.Base(filename))
	ext := strings.ToLower(filepath.Ext(filename))

	// 1. 根据后缀精确调度
	switch ext {
	case ".json":
		if kv, err := ParseHierarchicalFlatten(content); err == nil && len(kv) > 0 {
			return kv, true
		}
	case ".xml":
		if kv, err := ParseXMLProperties(content); err == nil && len(kv) > 0 {
			return kv, true
		}
	case ".yaml", ".yml":
		kv := parseSimpleYAMLFlatten(content)
		if len(kv) > 0 {
			return kv, true
		}
	case ".ini", ".conf", ".cfg", ".cnf", ".properties", ".toml", ".env":
		kv := ParseGenericKV(content, "=", []string{"#", ";", "//"}, true)
		if len(kv) > 0 {
			return kv, true
		}
	}

	// 2. 特殊系统转储文件名检测 (sysctl, limits, meminfo 等)
	if strings.Contains(lowerBase, "sysctl") || strings.Contains(lowerBase, "limits") || strings.Contains(lowerBase, "sys_param") {
		kv := ParseGenericKV(content, "=", []string{"#", ";"}, false)
		if len(kv) > 0 {
			return kv, true
		}
	}

	// 3. 针对非标文本做内容试探 (若包含 3 行以上标准的 key = val 或 key: val)
	kv := ParseGenericKV(content, "=", []string{"#", ";", "//"}, true)
	if len(kv) >= 3 {
		return kv, true
	}

	return nil, false
}

// =========================================================================
// 2. 环境噪点自适应过滤 (Noise Filtering)
// =========================================================================

var defaultNoiseKeywords = []string{
	"uuid", "guid", "node_id", "instance_id", "peer_id",
	"ip", "local_ip", "bind_ip", "listen_ip", "address",
	"hostname", "host_name", "host",
	"timestamp", "startup_time", "uptime",
	"temp_dir", "scratch_dir", "pid_file",
}

// FilterNoiseKeys 过滤环境噪点参数，防止因节点 IP、UUID、临时路径等引发海量无意义误报
func FilterNoiseKeys(kv map[string]string, customNoisePatterns []string) map[string]string {
	result := make(map[string]string)

	patterns := append([]string{}, customNoisePatterns...)

	for k, v := range kv {
		lowerK := strings.ToLower(k)
		isNoise := false

		// 检查自定义通配模式
		for _, pat := range patterns {
			pat = strings.TrimSpace(pat)
			if pat == "" {
				continue
			}
			if matched, _ := filepath.Match(strings.ToLower(pat), lowerK); matched {
				isNoise = true
				break
			}
			if strings.Contains(lowerK, strings.ToLower(pat)) {
				isNoise = true
				break
			}
		}

		if isNoise {
			continue
		}

		// 检查默认关键字 (若 key 的末尾片段完全匹配默认噪点)
		segments := strings.Split(lowerK, ".")
		lastSegment := segments[len(segments)-1]
		for _, kw := range defaultNoiseKeywords {
			if lastSegment == kw || strings.HasSuffix(lastSegment, "_"+kw) {
				isNoise = true
				break
			}
		}

		if !isNoise {
			result[k] = v
		}
	}

	return result
}

// =========================================================================
// 3. 动态风险求值引擎 (Dynamic SRE Evaluator)
// =========================================================================

// EvaluateParamRisk 评估参数变更的风险等级与建议
func EvaluateParamRisk(key, baseVal, targetVal string, rules []model.DynamicRiskRule) (level, reason, advice string) {
	for _, rule := range rules {
		// 检查 key 匹配 (支持通配符或前缀)
		if !matchRuleKey(key, rule.KeyPrefix) {
			continue
		}

		// 针对待测目标值 targetVal 进行运算符判定
		if evaluateCondition(targetVal, rule.Operator, rule.Threshold) {
			return rule.RiskLevel, rule.Description, rule.Advice
		}
	}
	return "", "", ""
}

func matchRuleKey(key, prefix string) bool {
	prefix = strings.TrimSpace(prefix)
	if prefix == "" || prefix == "*" {
		return true
	}
	if matched, _ := filepath.Match(strings.ToLower(prefix), strings.ToLower(key)); matched {
		return true
	}
	return strings.HasPrefix(strings.ToLower(key), strings.ToLower(prefix)) || strings.EqualFold(key, prefix)
}

// evaluateCondition 动态条件求值器
func evaluateCondition(actualVal, operator, threshold string) bool {
	actualVal = strings.TrimSpace(actualVal)
	threshold = strings.TrimSpace(threshold)

	switch operator {
	case "==", "=":
		// 布尔归一化比对
		if b1, ok1 := parseBool(actualVal); ok1 {
			if b2, ok2 := parseBool(threshold); ok2 {
				return b1 == b2
			}
		}
		// 容量/时间数值换算比对
		if n1, ok1 := parseMetricValue(actualVal); ok1 {
			if n2, ok2 := parseMetricValue(threshold); ok2 {
				return n1 == n2
			}
		}
		return strings.EqualFold(actualVal, threshold)

	case "!=":
		return !evaluateCondition(actualVal, "==", threshold)

	case ">", ">=", "<", "<=":
		n1, ok1 := parseMetricValue(actualVal)
		n2, ok2 := parseMetricValue(threshold)
		if !ok1 || !ok2 {
			return false
		}
		switch operator {
		case ">":
			return n1 > n2
		case ">=":
			return n1 >= n2
		case "<":
			return n1 < n2
		case "<=":
			return n1 <= n2
		}

	case "in":
		// threshold 以逗号分隔
		parts := strings.Split(threshold, ",")
		for _, p := range parts {
			if strings.EqualFold(strings.TrimSpace(p), actualVal) {
				return true
			}
		}
		return false

	case "not_in":
		return !evaluateCondition(actualVal, "in", threshold)

	case "contains":
		return strings.Contains(strings.ToLower(actualVal), strings.ToLower(threshold))

	case "regex":
		if re, err := regexp.Compile(threshold); err == nil {
			return re.MatchString(actualVal)
		}
	}

	return false
}

// parseBool 字符串布尔归一化
func parseBool(s string) (bool, bool) {
	switch strings.ToLower(s) {
	case "true", "1", "yes", "on", "enable", "enabled":
		return true, true
	case "false", "0", "no", "off", "disable", "disabled":
		return false, true
	default:
		return false, false
	}
}

// parseMetricValue 将各种运维单位 (容量、时间、百分比、纯数字) 换算为标准浮点数值
func parseMetricValue(s string) (float64, bool) {
	s = strings.TrimSpace(strings.ToLower(s))
	if s == "" {
		return 0, false
	}

	// 纯数字
	if v, err := strconv.ParseFloat(s, 64); err == nil {
		return v, true
	}

	// 容量换算 (折算为 Bytes)
	capacityUnits := map[string]float64{
		"kb": 1024, "kib": 1024, "k": 1024,
		"mb": 1024 * 1024, "mib": 1024 * 1024, "m": 1024 * 1024,
		"gb": 1024 * 1024 * 1024, "gib": 1024 * 1024 * 1024, "g": 1024 * 1024 * 1024,
		"tb": 1024 * 1024 * 1024 * 1024, "tib": 1024 * 1024 * 1024 * 1024, "t": 1024 * 1024 * 1024 * 1024,
		"b": 1,
	}
	for unit, mult := range capacityUnits {
		if strings.HasSuffix(s, unit) {
			numPart := strings.TrimSpace(strings.TrimSuffix(s, unit))
			if v, err := strconv.ParseFloat(numPart, 64); err == nil {
				return v * mult, true
			}
		}
	}

	// 时间换算 (折算为 Milliseconds)
	timeUnits := map[string]float64{
		"ms": 1,
		"s":  1000,
		"m":  60 * 1000,
		"h":  3600 * 1000,
		"d":  86400 * 1000,
		"us": 0.001, "µs": 0.001,
		"ns": 0.000001,
	}
	for unit, mult := range timeUnits {
		if strings.HasSuffix(s, unit) {
			numPart := strings.TrimSpace(strings.TrimSuffix(s, unit))
			if v, err := strconv.ParseFloat(numPart, 64); err == nil {
				return v * mult, true
			}
		}
	}

	return 0, false
}

// AreValuesEquivalent 检查两值在业务上是否等价 (如 1024MB == 1GB, true == 1)
func AreValuesEquivalent(v1, v2 string) bool {
	v1 = strings.TrimSpace(v1)
	v2 = strings.TrimSpace(v2)
	if v1 == v2 {
		return true
	}
	// 布尔等价性
	if b1, ok1 := parseBool(v1); ok1 {
		if b2, ok2 := parseBool(v2); ok2 {
			return b1 == b2
		}
	}
	// 单位容量/时间等价性
	if n1, ok1 := parseMetricValue(v1); ok1 {
		if n2, ok2 := parseMetricValue(v2); ok2 {
			return n1 == n2
		}
	}
	return false
}

// =========================================================================
// 4. 统一差分对比计算器 (Diff Runner)
// =========================================================================

// CompareParamMaps 比对两份扁平化参数字典并生成结构化差分明细
func CompareParamMaps(baseKV, targetKV map[string]string, riskRules []model.DynamicRiskRule, sourceFile string) []model.ConfigParamDiffItem {
	var items []model.ConfigParamDiffItem

	// 1. 比对 targetKV 中的修改与新增
	for k, targetV := range targetKV {
		if baseV, exists := baseKV[k]; exists {
			if !AreValuesEquivalent(baseV, targetV) {
				item := model.ConfigParamDiffItem{
					Key:         k,
					BaseValue:   baseV,
					TargetValue: targetV,
					Status:      "MODIFIED",
					SourceFile:  sourceFile,
				}
				level, reason, advice := EvaluateParamRisk(k, baseV, targetV, riskRules)
				item.RiskLevel = level
				item.RiskReason = reason
				item.Advice = advice
				items = append(items, item)
			}
		} else {
			item := model.ConfigParamDiffItem{
				Key:         k,
				BaseValue:   "-",
				TargetValue: targetV,
				Status:      "ADDED",
				SourceFile:  sourceFile,
			}
			level, reason, advice := EvaluateParamRisk(k, "-", targetV, riskRules)
			item.RiskLevel = level
			item.RiskReason = reason
			item.Advice = advice
			items = append(items, item)
		}
	}

	// 2. 比对基准端独有的删除项
	for k, baseV := range baseKV {
		if _, exists := targetKV[k]; !exists {
			item := model.ConfigParamDiffItem{
				Key:         k,
				BaseValue:   baseV,
				TargetValue: "-",
				Status:      "DELETED",
				SourceFile:  sourceFile,
			}
			level, reason, advice := EvaluateParamRisk(k, baseV, "-", riskRules)
			item.RiskLevel = level
			item.RiskReason = reason
			item.Advice = advice
			items = append(items, item)
		}
	}

	// 排序：CRITICAL > WARNING > NOTICE > 正常，同级按 Key 字母升序
	sort.Slice(items, func(i, j int) bool {
		weight := func(lvl string) int {
			switch strings.ToUpper(lvl) {
			case string(model.SeverityCritical):
				return 3
			case string(model.SeverityWarning):
				return 2
			case "NOTICE":
				return 1
			default:
				return 0
			}
		}
		wI := weight(items[i].RiskLevel)
		wJ := weight(items[j].RiskLevel)
		if wI != wJ {
			return wI > wJ
		}
		return items[i].Key < items[j].Key
	})

	return items
}

// CompareScopedConfigs 扫描两端作用域目录，执行配置项与系统参数差分对比 (默认 context.Background)
func (s *Server) CompareScopedConfigs(extractA, subPathA, extractB, subPathB string, profile *model.ConfigDiffProfile) *model.ConfigDiffReport {
	rep, _ := s.CompareScopedConfigsContext(context.Background(), extractA, subPathA, extractB, subPathB, profile)
	return rep
}

// CompareScopedConfigsContext 扫描两端作用域目录，执行配置项与系统参数差分对比，支持实时感知 context 取消
func (s *Server) CompareScopedConfigsContext(ctx context.Context, extractA, subPathA, extractB, subPathB string, profile *model.ConfigDiffProfile) (*model.ConfigDiffReport, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	dirA := resolveScopedLocalDir(extractA, subPathA)
	dirB := resolveScopedLocalDir(extractB, subPathB)

	report := &model.ConfigDiffReport{
		Items:         make([]model.ConfigParamDiffItem, 0),
		FileSummaries: make([]model.ConfigFileDiffItem, 0),
	}

	var activeProfile *model.ConfigDiffProfile
	if profile != nil {
		activeProfile = profile
	} else if s.store != nil {
		profiles, _ := s.store.ListConfigProfiles()
		for _, p := range profiles {
			if p.Enabled {
				activeProfile = p
				break
			}
		}
	}

	filesA := make(map[string]string)
	if _, err := os.Stat(dirA); err == nil {
		_ = filepath.WalkDir(dirA, func(path string, d fs.DirEntry, err error) error {
			if ctx.Err() != nil {
				return filepath.SkipAll
			}
			if err != nil || d.IsDir() {
				return nil
			}
			rel, _ := filepath.Rel(dirA, path)
			if !model.IsInternalIndexFile(rel) && !model.IsChatContextMedia(rel) {
				filesA[rel] = path
			}
			return nil
		})
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	filesB := make(map[string]string)
	if _, err := os.Stat(dirB); err == nil {
		_ = filepath.WalkDir(dirB, func(path string, d fs.DirEntry, err error) error {
			if ctx.Err() != nil {
				return filepath.SkipAll
			}
			if err != nil || d.IsDir() {
				return nil
			}
			rel, _ := filepath.Rel(dirB, path)
			if !model.IsInternalIndexFile(rel) && !model.IsChatContextMedia(rel) {
				filesB[rel] = path
			}
			return nil
		})
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// 辅助读取文本 (限制 4MB 防止 OOM)
	readFileSafe := func(path string) string {
		if fi, err := os.Stat(path); err != nil || fi.Size() > 4*1024*1024 {
			return ""
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return ""
		}
		return string(data)
	}

	// 场景 1: 使用用户定义的自研系统扩展规则 (Profile)
	if activeProfile != nil && len(activeProfile.Targets) > 0 {
		for _, target := range activeProfile.Targets {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			pattern := target.FilePathPattern
			if pattern == "" {
				pattern = "*"
			}

			// 收集匹配此 target 的文件对
			matchedA := make(map[string]string)
			for rel, full := range filesA {
				if matchGlobOrRegex(rel, pattern) {
					matchedA[rel] = full
				}
			}
			matchedB := make(map[string]string)
			for rel, full := range filesB {
				if matchGlobOrRegex(rel, pattern) {
					matchedB[rel] = full
				}
			}

			allMatched := make(map[string]bool)
			for rel := range matchedA {
				allMatched[rel] = true
			}
			for rel := range matchedB {
				allMatched[rel] = true
			}

			for rel := range allMatched {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				fullA := matchedA[rel]
				fullB := matchedB[rel]

				var kvA, kvB map[string]string
				if fullA != "" {
					contentA := readFileSafe(fullA)
					kvA = parseByPrimitive(contentA, target.Primitive, target.Options)
				}
				if fullB != "" {
					contentB := readFileSafe(fullB)
					kvB = parseByPrimitive(contentB, target.Primitive, target.Options)
				}

				kvA = FilterNoiseKeys(kvA, activeProfile.NoiseKeys)
				kvB = FilterNoiseKeys(kvB, activeProfile.NoiseKeys)

				diffItems := CompareParamMaps(kvA, kvB, activeProfile.RiskRules, rel)
				report.Items = append(report.Items, diffItems...)

				report.FileSummaries = append(report.FileSummaries, model.ConfigFileDiffItem{
					FilePath:    rel,
					DriftCount:  len(diffItems),
					BaseExists:  fullA != "",
					TargetExist: fullB != "",
				})
			}
		}
	} else {
		// 场景 2: 零配置智能自嗅探 (ZeroConfigSniff)
		allFiles := make(map[string]bool)
		for rel := range filesA {
			allFiles[rel] = true
		}
		for rel := range filesB {
			allFiles[rel] = true
		}

		for rel := range allFiles {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			fullA := filesA[rel]
			fullB := filesB[rel]

			var kvA, kvB map[string]string
			sniffed := false

			if fullA != "" {
				contentA := readFileSafe(fullA)
				if kv, ok := ZeroConfigSniff(rel, contentA); ok {
					kvA = kv
					sniffed = true
				}
			}
			if fullB != "" {
				contentB := readFileSafe(fullB)
				if kv, ok := ZeroConfigSniff(rel, contentB); ok {
					kvB = kv
					sniffed = true
				}
			}

			if sniffed {
				kvA = FilterNoiseKeys(kvA, nil)
				kvB = FilterNoiseKeys(kvB, nil)
				diffItems := CompareParamMaps(kvA, kvB, nil, rel)
				report.Items = append(report.Items, diffItems...)

				report.FileSummaries = append(report.FileSummaries, model.ConfigFileDiffItem{
					FilePath:    rel,
					DriftCount:  len(diffItems),
					BaseExists:  fullA != "",
					TargetExist: fullB != "",
				})
			}
		}
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// 汇总统计
	report.TotalDriftCount = len(report.Items)
	for _, it := range report.Items {
		if strings.EqualFold(it.RiskLevel, string(model.SeverityCritical)) {
			report.CriticalCount++
		} else if strings.EqualFold(it.RiskLevel, string(model.SeverityWarning)) {
			report.WarningCount++
		}
	}

	return report, nil
}

func parseByPrimitive(content, primitive string, opts map[string]string) map[string]string {
	if opts == nil {
		opts = make(map[string]string)
	}
	switch strings.ToLower(primitive) {
	case "hierarchical_flatten", "json", "yaml":
		kv, _ := ParseHierarchicalFlatten(content)
		return kv
	case "xml_property", "xml":
		kv, _ := ParseXMLProperties(content)
		return kv
	case "regex_named_capture", "regex":
		return ParseRegexNamed(content, opts["pattern"])
	case "log_startup_banner", "banner":
		return ParseLogStartupBanner(content, opts["banner_start"], opts["banner_end"], opts["kv_pattern"])
	case "generic_kv", "ini", "toml", "conf", "properties":
		fallthrough
	default:
		delimiter := opts["delimiter"]
		if delimiter == "" {
			delimiter = "="
		}
		return ParseGenericKV(content, delimiter, []string{"#", ";", "//"}, true)
	}
}

func matchGlobOrRegex(pathStr, pattern string) bool {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" || pattern == "*" || pattern == "**/*" {
		return true
	}
	base := filepath.Base(pathStr)
	if m, _ := filepath.Match(pattern, pathStr); m {
		return true
	}
	if m, _ := filepath.Match(pattern, base); m {
		return true
	}
	if strings.Contains(pattern, "**") {
		cleanPat := strings.ReplaceAll(pattern, "**/", "")
		if m, _ := filepath.Match(cleanPat, base); m {
			return true
		}
	}
	if re, err := regexp.Compile(pattern); err == nil {
		return re.MatchString(pathStr) || re.MatchString(base)
	}
	return false
}

// CompareTimeRangeConfigs 从单日志文件中提取两时间段内的配置变更或启动参数差分
func CompareTimeRangeConfigs(linesA, linesB []string, profile *model.ConfigDiffProfile, filePath string) *model.ConfigDiffReport {
	report := &model.ConfigDiffReport{
		Items:         make([]model.ConfigParamDiffItem, 0),
		FileSummaries: make([]model.ConfigFileDiffItem, 0),
	}

	textA := strings.Join(linesA, "\n")
	textB := strings.Join(linesB, "\n")

	var kvA, kvB map[string]string
	var riskRules []model.DynamicRiskRule
	var noiseKeys []string

	if profile != nil {
		riskRules = profile.RiskRules
		noiseKeys = profile.NoiseKeys
		for _, target := range profile.Targets {
			if target.Primitive == "log_startup_banner" || matchGlobOrRegex(filePath, target.FilePathPattern) {
				kvA = parseByPrimitive(textA, target.Primitive, target.Options)
				kvB = parseByPrimitive(textB, target.Primitive, target.Options)
				break
			}
		}
	}

	if len(kvA) == 0 && len(kvB) == 0 {
		// 自动嗅探日志中的配置输出行 (如 "config: key=val", "set param key=val")
		bannerRegex := `(?i)(?:config|parameter|init|setting|variable|option)[\s:=]+([a-zA-Z0-9_\.\-]+)\s*[:=]\s*([^\s,;]+)`
		re := regexp.MustCompile(bannerRegex)
		extractLineKV := func(lines []string) map[string]string {
			res := make(map[string]string)
			for _, l := range lines {
				matches := re.FindAllStringSubmatch(l, -1)
				for _, m := range matches {
					if len(m) >= 3 {
						res[strings.TrimSpace(m[1])] = strings.Trim(strings.TrimSpace(m[2]), `"'`)
					}
				}
			}
			return res
		}
		kvA = extractLineKV(linesA)
		kvB = extractLineKV(linesB)
	}

	if len(kvA) > 0 || len(kvB) > 0 {
		kvA = FilterNoiseKeys(kvA, noiseKeys)
		kvB = FilterNoiseKeys(kvB, noiseKeys)
		diffItems := CompareParamMaps(kvA, kvB, riskRules, filePath)
		report.Items = diffItems
		report.TotalDriftCount = len(diffItems)
		for _, it := range diffItems {
			if strings.EqualFold(it.RiskLevel, string(model.SeverityCritical)) {
				report.CriticalCount++
			} else if strings.EqualFold(it.RiskLevel, string(model.SeverityWarning)) {
				report.WarningCount++
			}
		}
		report.FileSummaries = append(report.FileSummaries, model.ConfigFileDiffItem{
			FilePath:    filePath,
			DriftCount:  len(diffItems),
			BaseExists:  len(kvA) > 0,
			TargetExist: len(kvB) > 0,
		})
	}

	return report
}
