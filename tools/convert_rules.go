package main

import (
	"bytes"
	"dist-log-analyzer/internal/console"
	"encoding/csv"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// RawDiagnoseRule 表示输入的诊断规则 JSON 结构
type RawDiagnoseRule struct {
	ID              string                 `json:"id"`
	Name            string                 `json:"name"`
	StorageType     string                 `json:"storage_type"`
	Severity        string                 `json:"severity"`
	Level           string                 `json:"level"`
	Pattern         string                 `json:"pattern"`
	Patterns        []string               `json:"patterns"`
	IsRegex         *bool                  `json:"is_regex"`
	FilePathPattern string                 `json:"file_path_pattern"`
	FilePattern     string                 `json:"file_pattern"`
	Conclusion      string                 `json:"conclusion"`
	Description     string                 `json:"description"`
	Suggestion      string                 `json:"suggestion"`
	Enabled         *bool                  `json:"enabled"`
	Options         map[string]interface{} `json:"options"`
	Mappings        map[string]interface{} `json:"mappings"`
	ValueMapping    map[string]interface{} `json:"value_mapping"`
	Layer           *int                   `json:"layer"`
	Role            string                 `json:"role"`
}

// RawSettings 表示输入 JSON 中的 settings 配置 (包含未匹配排除模式与初筛正则)
type RawSettings struct {
	UnmatchedLogPrintCount      int      `json:"unmatched_log_print_count"`
	UnmatchedLogFilterPattern   string   `json:"unmatched_log_filter_pattern"`
	UnmatchedLogExcludePatterns []string `json:"unmatched_log_exclude_patterns"`
}

// ExportedRule 表示导出的故障诊断规则结构
type ExportedRule struct {
	Name            string `json:"name"`
	StorageType     string `json:"storage_type"`
	Severity        string `json:"severity"`
	Pattern         string `json:"pattern"`
	IsRegex         bool   `json:"is_regex"`
	FilePathPattern string `json:"file_path_pattern"`
	Description     string `json:"description"`
	Suggestion      string `json:"suggestion"`
	Enabled         bool   `json:"enabled"`
	ValueMapping    string `json:"value_mapping"`
	Layer           int    `json:"layer"`
	Role            string `json:"role"`
}

// ExportedNoiseRule 表示导出的误报与假告警抑制规则结构 (符合系统 AINoiseRule 标准)
type ExportedNoiseRule struct {
	Pattern         string `json:"pattern"`
	MatchType       string `json:"match_type"`
	FilePathPattern string `json:"file_path_pattern"`
	StorageType     string `json:"storage_type"`
	Reason          string `json:"reason"`
	Enabled         bool   `json:"enabled"`
}

var consoleOut = console.NewWriter(os.Stdout)

func normalizeSeverity(sev string) string {
	s := strings.ToUpper(strings.TrimSpace(sev))
	switch s {
	case "FATAL", "PANIC", "EMERGENCY":
		return "FATAL"
	case "ERROR", "ERR", "CRITICAL":
		return "CRITICAL"
	case "WARN", "WARNING":
		return "WARNING"
	case "INFO", "NOTICE", "DEBUG":
		return "INFO"
	default:
		return "CRITICAL"
	}
}

func inferStorageType(ruleID, ruleName, defaultType string) string {
	if defaultType != "" {
		return defaultType
	}
	combined := strings.ToLower(ruleID + " " + ruleName)
	switch {
	case strings.HasPrefix(combined, "block_") || strings.Contains(combined, "block"):
		return "BLOCK"
	case strings.Contains(combined, "ceph") || strings.Contains(combined, "osd") || strings.Contains(combined, "mon"):
		return "Ceph"
	case strings.Contains(combined, "hdfs") || strings.Contains(combined, "datanode"):
		return "HDFS"
	case strings.Contains(combined, "minio") || strings.Contains(combined, "s3"):
		return "MinIO"
	case strings.Contains(combined, "gluster") || strings.Contains(combined, "brick"):
		return "GlusterFS"
	case strings.Contains(combined, "cache"):
		return "CACHE"
	case strings.Contains(combined, "index"):
		return "INDEX"
	case strings.Contains(combined, "kernel") || strings.Contains(combined, "oom") || strings.Contains(combined, "linux"):
		return "Linux"
	default:
		return "Generic"
	}
}

var filterModuleRegex = regexp.MustCompile(`\\?\[([A-Za-z0-9_]+)\\?\]`)

// inferStorageTypeFromFilter 从初筛正则 (如 \[(WARN|ERR|ERROR|WARNING)\].*\[INDEX\]) 中智能提取组件分类
func inferStorageTypeFromFilter(filterPattern, defaultType string) string {
	if defaultType != "" {
		return defaultType
	}
	if filterPattern == "" {
		return "ALL"
	}

	matches := filterModuleRegex.FindAllStringSubmatch(filterPattern, -1)
	for _, m := range matches {
		if len(m) > 1 {
			tag := strings.ToUpper(m[1])
			if tag != "WARN" && tag != "WARNING" && tag != "ERR" && tag != "ERROR" && tag != "INFO" && tag != "FATAL" && tag != "DEBUG" {
				return tag
			}
		}
	}

	lower := strings.ToLower(filterPattern)
	switch {
	case strings.Contains(lower, "index"):
		return "INDEX"
	case strings.Contains(lower, "block"):
		return "BLOCK"
	case strings.Contains(lower, "cache"):
		return "CACHE"
	case strings.Contains(lower, "ceph") || strings.Contains(lower, "osd"):
		return "Ceph"
	case strings.Contains(lower, "hdfs"):
		return "HDFS"
	case strings.Contains(lower, "minio") || strings.Contains(lower, "s3"):
		return "MinIO"
	case strings.Contains(lower, "gluster"):
		return "GlusterFS"
	default:
		return "ALL"
	}
}

var funcNameRegex = regexp.MustCompile(`^([a-zA-Z0-9_]{3,})`)

// extractNoiseReason 智能提炼误报/假告警免检原因
func extractNoiseReason(pattern, storageType string) string {
	cleanPat := strings.TrimSpace(pattern)
	funcName := ""
	if m := funcNameRegex.FindStringSubmatch(cleanPat); len(m) > 1 {
		funcName = m[1]
	}

	prefix := ""
	if storageType != "" && storageType != "ALL" {
		prefix = fmt.Sprintf("[%s] ", storageType)
	}

	if funcName != "" {
		return fmt.Sprintf("%s过滤已知良性误报与抑制打印日志: %s", prefix, funcName)
	}
	return fmt.Sprintf("%s未匹配日志排除模式 (假告警/误报过滤)", prefix)
}

var varRegex = regexp.MustCompile(`(\$)?\{([a-zA-Z0-9_]+)\}`)

func convertConclusionPlaceholders(conclusion string, mappings map[string]interface{}) string {
	if conclusion == "" {
		return ""
	}

	result := varRegex.ReplaceAllStringFunc(conclusion, func(matched string) string {
		if strings.HasPrefix(matched, "$") {
			return matched
		}
		varName := strings.Trim(matched, "{}")
		if strings.HasSuffix(varName, "_raw") {
			return fmt.Sprintf("${%s}", strings.TrimSuffix(varName, "_raw"))
		}
		if _, ok := mappings[varName]; ok {
			return fmt.Sprintf("${map:%s}", varName)
		}
		return fmt.Sprintf("${%s}", varName)
	})

	return result
}

var adviceRegex = regexp.MustCompile(`(需[要]?沿IO流[^\s，。]+|需[要]?[^，。]+继续往下分析|不需要继续往下分析|需[要]?[^，。]+分析|排查[^，。]+|检查[^，。]+)`)

func extractSuggestion(conclusion, explicitSuggestion string, mappings map[string]interface{}) string {
	if strings.TrimSpace(explicitSuggestion) != "" {
		return strings.TrimSpace(explicitSuggestion)
	}

	if m := adviceRegex.FindString(conclusion); m != "" && m != "不需要继续往下分析" {
		return m
	}

	if mappings != nil {
		var candidate string
		var allTexts []string
		var keys []string
		for k := range mappings {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			v := mappings[k]
			if subMap, ok := v.(map[string]interface{}); ok {
				var subKeys []string
				for sk := range subMap {
					subKeys = append(subKeys, sk)
				}
				sort.Strings(subKeys)
				for _, sk := range subKeys {
					allTexts = append(allTexts, fmt.Sprintf("%v", subMap[sk]))
				}
			} else {
				allTexts = append(allTexts, fmt.Sprintf("%v", v))
			}
		}

		for _, txt := range allTexts {
			if m := adviceRegex.FindString(txt); m != "" {
				if m != "不需要继续往下分析" {
					return m
				}
				if candidate == "" {
					candidate = m
				}
			}
		}
		if candidate != "" {
			return candidate
		}
	}

	if m := adviceRegex.FindString(conclusion); m != "" {
		return m
	}

	return "请根据诊断结论排查对应组件与节点链路状态"
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(console.NewWriter(os.Stderr), err)
		os.Exit(1)
	}
}

func run(args []string) error {
	fs := flag.NewFlagSet("convert_rules", flag.ContinueOnError)
	fs.SetOutput(console.NewWriter(os.Stderr))
	inputFlag := fs.String("i", "", "输入诊断规则 JSON 文件路径 (如 testdata/test_diagnose_rules.json)")
	inputLong := fs.String("input", "", "输入诊断规则 JSON 文件路径")
	outputFlag := fs.String("o", "", "输出目标 CSV / JSON 文件路径 (默认同名 .csv)")
	outputLong := fs.String("output", "", "输出目标文件路径")
	noiseOutputFlag := fs.String("on", "", "误报过滤规则输出目标路径 (默认: <输出名>_noise.<format>)")
	noiseOutputLong := fs.String("noise-output", "", "误报过滤规则输出目标路径")
	typeFlag := fs.String("t", "all", "转换类型: all(全部), diagnose(仅诊断规则), noise(仅误报过滤规则)")
	typeLong := fs.String("type", "all", "转换类型: all, diagnose, noise")
	storageTypeFlag := fs.String("s", "", "默认适用组件分类 (如 BLOCK, INDEX, Generic)")
	storageTypeLong := fs.String("storage-type", "", "默认适用组件分类")
	filePatternFlag := fs.String("f", "*", "默认作用日志文件模式 (默认: *)")
	filePatternLong := fs.String("file-pattern", "*", "默认作用日志文件模式")
	noiseMatchTypeFlag := fs.String("noise-match-type", "regex", "误报过滤规则匹配类型: regex, exact, contains, prefix, normalized")
	formatFlag := fs.String("format", "csv", "输出格式: csv 或 json")
	bomFlag := fs.Bool("bom", true, "输出 CSV 时是否添加 UTF-8 BOM 头以适配 Windows Excel")

	if err := fs.Parse(args); err != nil {
		return err
	}

	inputFile := *inputFlag
	if inputFile == "" {
		inputFile = *inputLong
	}
	if inputFile == "" {
		fmt.Fprintln(console.NewWriter(os.Stderr), "错误: 必须通过 -i 或 -input 指定输入的规则 JSON 文件路径")
		fmt.Fprintln(console.NewWriter(os.Stderr), "示例: go run tools/convert_rules.go -i testdata/test_diagnose_rules.json -o testdata/rules.csv")
		return fmt.Errorf("必须通过 -i 或 -input 指定输入的规则 JSON 文件路径")
	}

	outputFile := *outputFlag
	if outputFile == "" {
		outputFile = *outputLong
	}
	if outputFile == "" {
		ext := filepath.Ext(inputFile)
		outputFile = strings.TrimSuffix(inputFile, ext) + "." + *formatFlag
	}

	noiseOutputFile := *noiseOutputFlag
	if noiseOutputFile == "" {
		noiseOutputFile = *noiseOutputLong
	}

	targetType := strings.ToLower(strings.TrimSpace(*typeFlag))
	if targetType == "all" && *typeLong != "all" {
		targetType = strings.ToLower(strings.TrimSpace(*typeLong))
	}
	if targetType != "all" && targetType != "diagnose" && targetType != "noise" {
		targetType = "all"
	}

	storageType := *storageTypeFlag
	if storageType == "" {
		storageType = *storageTypeLong
	}

	filePattern := *filePatternFlag
	if filePattern == "*" && *filePatternLong != "*" {
		filePattern = *filePatternLong
	}

	rawBytes, err := os.ReadFile(inputFile)
	if err != nil {
		fmt.Fprintf(console.NewWriter(os.Stderr), "读取规则文件失败: %v\n", err)
		return fmt.Errorf("读取规则文件失败: %w", err)
	}

	// 移除 UTF-8 BOM (如果存在)
	rawBytes = bytes.TrimPrefix(rawBytes, []byte("\xef\xbb\xbf"))

	// 解析输入 JSON: 支持直接数组、包含 rules/settings 的字典
	var rawRules []RawDiagnoseRule
	var rawSettings RawSettings
	var hasSettings bool

	// 尝试作为直接规则数组解析
	if err := json.Unmarshal(rawBytes, &rawRules); err != nil {
		// 作为对象包装解析
		var wrapper map[string]json.RawMessage
		if err2 := json.Unmarshal(rawBytes, &wrapper); err2 == nil {
			for _, k := range []string{"rules", "data", "items", "list"} {
				if rData, ok := wrapper[k]; ok {
					_ = json.Unmarshal(rData, &rawRules)
					if len(rawRules) > 0 {
						break
					}
				}
			}
			if sData, ok := wrapper["settings"]; ok {
				if errS := json.Unmarshal(sData, &rawSettings); errS == nil {
					hasSettings = true
				}
			} else if sData, ok := wrapper["config"]; ok {
				if errS := json.Unmarshal(sData, &rawSettings); errS == nil {
					hasSettings = true
				}
			}
		}
	}

	// 兼容顶层直接配置 unmatched_log_exclude_patterns
	if !hasSettings {
		var directSettings RawSettings
		if errS := json.Unmarshal(rawBytes, &directSettings); errS == nil && len(directSettings.UnmatchedLogExcludePatterns) > 0 {
			rawSettings = directSettings
			hasSettings = true
		}
	}

	// 判定是否存在有效可转换内容
	hasDiagnose := len(rawRules) > 0 && targetType != "noise"
	hasNoise := hasSettings && len(rawSettings.UnmatchedLogExcludePatterns) > 0 && targetType != "diagnose"

	if !hasDiagnose && !hasNoise {
		fmt.Fprintf(console.NewWriter(os.Stderr), "❌ 未能从 %s 中解析出有效的内容 (有效诊断规则数: %d, 排除模式数: %d, 转换目标模式: %s)\n",
			inputFile, len(rawRules), len(rawSettings.UnmatchedLogExcludePatterns), targetType)
		return fmt.Errorf("未能从 %s 中解析出有效的内容", inputFile)
	}

	// 1. 转换诊断规则
	var convertedDiagnose []ExportedRule
	if hasDiagnose {
		for idx, r := range rawRules {
			ruleID := strings.TrimSpace(r.ID)
			if ruleID == "" {
				ruleID = fmt.Sprintf("rule_%d", idx+1)
			}
			ruleName := strings.TrimSpace(r.Name)
			if ruleName == "" {
				ruleName = ruleID
			}

			st := strings.TrimSpace(r.StorageType)
			if st == "" {
				st = inferStorageType(ruleID, ruleName, storageType)
			}

			sev := r.Severity
			if sev == "" {
				sev = r.Level
			}
			severity := normalizeSeverity(sev)

			fp := strings.TrimSpace(r.FilePathPattern)
			if fp == "" {
				fp = strings.TrimSpace(r.FilePattern)
			}
			if fp == "" {
				fp = filePattern
			}

			patterns := r.Patterns
			if len(patterns) == 0 && r.Pattern != "" {
				patterns = []string{r.Pattern}
			}
			if len(patterns) == 0 {
				continue
			}

			ignoreCase := false
			if r.Options != nil {
				if ic, ok := r.Options["ignore_case"].(bool); ok {
					ignoreCase = ic
				}
			}

			mappings := r.Mappings
			if mappings == nil {
				mappings = r.ValueMapping
			}

			conclusion := strings.TrimSpace(r.Conclusion)
			if conclusion == "" {
				conclusion = strings.TrimSpace(r.Description)
			}
			description := convertConclusionPlaceholders(conclusion, mappings)
			suggestion := extractSuggestion(conclusion, r.Suggestion, mappings)

			mappingStr := ""
			if mappings != nil && len(mappings) > 0 {
				mBytes, _ := json.Marshal(mappings)
				mappingStr = string(mBytes)
			}

			enabled := true
			if r.Enabled != nil {
				enabled = *r.Enabled
			}

			for pIdx, rawPat := range patterns {
				pat := rawPat
				if ignoreCase && !strings.HasPrefix(pat, "(?i)") {
					pat = "(?i)" + pat
				}

				isReg := true
				if r.IsRegex != nil {
					isReg = *r.IsRegex
				}

				curName := ruleName
				if len(patterns) > 1 {
					curName = fmt.Sprintf("%s (模式 %d)", ruleName, pIdx+1)
				}

				if strings.TrimSpace(curName) == "" {
					fmt.Fprintf(console.NewWriter(os.Stderr), "⚠️ 警告: 第 %d 条规则缺少名称\n", idx+1)
				}
				if strings.TrimSpace(pat) == "" {
					fmt.Fprintf(console.NewWriter(os.Stderr), "⚠️ 警告: 规则【%s】匹配特征为空，已跳过\n", curName)
					continue
				}
				if isReg {
					if _, err := regexp.Compile(pat); err != nil {
						fmt.Fprintf(console.NewWriter(os.Stderr), "⚠️ 警告: 规则【%s】正则表达式可能不合法: %v\n", curName, err)
					}
				}

				layer := 0
				if r.Layer != nil && *r.Layer >= 1 && *r.Layer <= 5 {
					layer = *r.Layer
				}
				role := strings.TrimSpace(strings.ToLower(r.Role))
				if layer <= 0 || role == "" {
					comb := strings.ToLower(fmt.Sprintf("%s %s %s %s", curName, pat, st, description))
					switch {
					case strings.Contains(comb, "buffer i/o") || strings.Contains(comb, "medium error") || strings.Contains(comb, "bad sector") || strings.Contains(comb, "smart") || strings.Contains(comb, "disk") || strings.Contains(comb, "nic ") || strings.Contains(comb, "硬件"):
						layer = 1
						role = "origin"
					case strings.Contains(comb, "scsi") || strings.Contains(comb, "out of memory") || strings.Contains(comb, "oom") || strings.Contains(comb, "kernel"):
						layer = 2
						role = "origin"
					case strings.Contains(comb, "task blocked") || strings.Contains(comb, "read-only") || strings.Contains(comb, "mount") || strings.Contains(comb, "client"):
						layer = 5
						role = "symptom"
					case strings.Contains(comb, "qos") || strings.Contains(comb, "token") || strings.Contains(comb, "concur") || strings.Contains(comb, "throttle") || strings.Contains(comb, "vaai") || strings.Contains(comb, "timeout"):
						layer = 4
						role = "symptom"
					default:
						layer = 3
						role = "origin"
					}
				}

				convertedDiagnose = append(convertedDiagnose, ExportedRule{
					Name:            curName,
					StorageType:     st,
					Severity:        severity,
					Pattern:         pat,
					IsRegex:         isReg,
					FilePathPattern: fp,
					Description:     description,
					Suggestion:      suggestion,
					Enabled:         enabled,
					ValueMapping:    mappingStr,
					Layer:           layer,
					Role:            role,
				})
			}
		}
	}

	// 2. 转换误报与假告警过滤规则
	var convertedNoise []ExportedNoiseRule
	if hasNoise {
		noiseStorageType := inferStorageTypeFromFilter(rawSettings.UnmatchedLogFilterPattern, storageType)
		matchType := strings.ToLower(strings.TrimSpace(*noiseMatchTypeFlag))
		if matchType == "" {
			matchType = "regex"
		}

		for idx, pat := range rawSettings.UnmatchedLogExcludePatterns {
			p := strings.TrimSpace(pat)
			if p == "" {
				continue
			}

			// 正则语法验证
			if matchType == "regex" {
				if _, err := regexp.Compile(p); err != nil {
					fmt.Fprintf(console.NewWriter(os.Stderr), "⚠️ 警告: 误报模式 [%d] 正则语法可能不合法: %s (%v)\n", idx+1, p, err)
				}
			}

			reason := extractNoiseReason(p, noiseStorageType)
			convertedNoise = append(convertedNoise, ExportedNoiseRule{
				Pattern:         p,
				MatchType:       matchType,
				FilePathPattern: filePattern,
				StorageType:     noiseStorageType,
				Reason:          reason,
				Enabled:         true,
			})
		}
	}

	// 3. 计算输出路径与写入
	// 3.1 诊断规则输出路径
	diagOut := outputFile
	// 3.2 误报规则输出路径计算
	noiseOut := noiseOutputFile
	if noiseOut == "" {
		if hasDiagnose && hasNoise {
			// 同时存在诊断规则与误报规则时，误报规则写入同目录带有 _noise 的文件
			ext := filepath.Ext(outputFile)
			noiseOut = strings.TrimSuffix(outputFile, ext) + "_noise" + ext
		} else {
			// 若仅转换误报规则，直接写入 outputFile
			noiseOut = outputFile
		}
	}

	// 导出诊断规则
	if hasDiagnose {
		_ = os.MkdirAll(filepath.Dir(diagOut), 0755)
		if *formatFlag == "json" {
			f, err := os.Create(diagOut)
			if err != nil {
				fmt.Fprintf(console.NewWriter(os.Stderr), "创建诊断规则输出文件失败: %v\n", err)
				return fmt.Errorf("创建诊断规则输出文件失败: %w", err)
			}
			defer f.Close()
			enc := json.NewEncoder(f)
			enc.SetIndent("", "  ")
			enc.SetEscapeHTML(false)
			_ = enc.Encode(convertedDiagnose)
		} else {
			f, err := os.Create(diagOut)
			if err != nil {
				fmt.Fprintf(console.NewWriter(os.Stderr), "创建诊断规则输出文件失败: %v\n", err)
				return fmt.Errorf("创建诊断规则输出文件失败: %w", err)
			}
			defer f.Close()
			if *bomFlag {
				_, _ = f.Write([]byte("\xef\xbb\xbf"))
			}
			w := csv.NewWriter(f)
			_ = w.Write([]string{"name", "storage_type", "severity", "pattern", "is_regex", "file_path_pattern", "description", "suggestion", "enabled", "value_mapping", "layer", "role"})
			for _, r := range convertedDiagnose {
				isRegStr := "true"
				if !r.IsRegex {
					isRegStr = "false"
				}
				enStr := "true"
				if !r.Enabled {
					enStr = "false"
				}
				_ = w.Write([]string{
					r.Name, r.StorageType, r.Severity, r.Pattern, isRegStr,
					r.FilePathPattern, r.Description, r.Suggestion, enStr,
					r.ValueMapping, strconv.Itoa(r.Layer), r.Role,
				})
			}
			w.Flush()
		}
		fmt.Fprintf(consoleOut, "✔ [诊断规则] 转换成功: 共 %d 条，已写入: %s\n", len(convertedDiagnose), diagOut)
	}

	// 导出误报与假告警过滤规则
	if hasNoise {
		_ = os.MkdirAll(filepath.Dir(noiseOut), 0755)
		if *formatFlag == "json" {
			f, err := os.Create(noiseOut)
			if err != nil {
				fmt.Fprintf(console.NewWriter(os.Stderr), "创建误报规则输出文件失败: %v\n", err)
				return fmt.Errorf("创建误报规则输出文件失败: %w", err)
			}
			defer f.Close()
			enc := json.NewEncoder(f)
			enc.SetIndent("", "  ")
			enc.SetEscapeHTML(false)
			_ = enc.Encode(convertedNoise)
		} else {
			f, err := os.Create(noiseOut)
			if err != nil {
				fmt.Fprintf(console.NewWriter(os.Stderr), "创建误报规则输出文件失败: %v\n", err)
				return fmt.Errorf("创建误报规则输出文件失败: %w", err)
			}
			defer f.Close()
			if *bomFlag {
				_, _ = f.Write([]byte("\xef\xbb\xbf"))
			}
			w := csv.NewWriter(f)
			_ = w.Write([]string{"pattern", "match_type", "file_path_pattern", "storage_type", "reason", "enabled"})
			for _, r := range convertedNoise {
				enStr := "true"
				if !r.Enabled {
					enStr = "false"
				}
				_ = w.Write([]string{
					r.Pattern, r.MatchType, r.FilePathPattern, r.StorageType, r.Reason, enStr,
				})
			}
			w.Flush()
		}
		fmt.Fprintf(consoleOut, "✔ [误报白名单规则] 转换成功: 共 %d 条，已写入: %s\n", len(convertedNoise), noiseOut)
	}

	// 打印统计概览
	fmt.Fprintln(consoleOut, "\n📊 规则转换统计总览:")
	if hasDiagnose {
		fmt.Fprintf(consoleOut, "  • 故障诊断规则 (Diagnose Rules): %d 条 -> %s\n", len(convertedDiagnose), diagOut)
	}
	if hasNoise {
		fmt.Fprintf(consoleOut, "  • 误报过滤白名单 (Noise Rules):   %d 条 -> %s\n", len(convertedNoise), noiseOut)
		if len(convertedNoise) > 0 {
			fmt.Fprintf(consoleOut, "    - 适用组件分类: %s\n", convertedNoise[0].StorageType)
			fmt.Fprintf(consoleOut, "    - 匹配模式类型: %s\n", convertedNoise[0].MatchType)
		}
	}

	if hasNoise && len(convertedNoise) > 0 {
		fmt.Fprintln(consoleOut, "\n🔍 误报过滤规则样例预览 (前 2 条):")
		for i, r := range convertedNoise[:min(2, len(convertedNoise))] {
			fmt.Fprintf(consoleOut, "  [%d] %s (组件: %s)\n", i+1, r.Reason, r.StorageType)
			fmt.Fprintf(consoleOut, "      Pattern: %s\n", r.Pattern)
		}
	}

	fmt.Fprintln(consoleOut, "\n💡 平台导入使用指引:")
	if hasDiagnose {
		fmt.Fprintf(consoleOut, "  1. 诊断特征规则: 打开 Web 界面 -> 【规则管理】 -> 点击右上角【导入规则】选择 %s\n", diagOut)
	}
	if hasNoise {
		fmt.Fprintf(consoleOut, "  2. 误报过滤规则: 打开 Web 界面 -> 【误报与假告警过滤日志库】 -> 点击【批量导入规则】选择 %s\n", noiseOut)
	}
	fmt.Fprintln(consoleOut)
	return nil
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
