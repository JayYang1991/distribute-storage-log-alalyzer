package main

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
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

	if m := adviceRegex.FindString(conclusion); m != "" {
		return m
	}

	if mappings != nil {
		for _, v := range mappings {
			if subMap, ok := v.(map[string]interface{}); ok {
				for _, subV := range subMap {
					str := fmt.Sprintf("%v", subV)
					if m := adviceRegex.FindString(str); m != "" {
						return m
					}
				}
			} else {
				str := fmt.Sprintf("%v", v)
				if m := adviceRegex.FindString(str); m != "" {
					return m
				}
			}
		}
	}

	return "请根据诊断结论排查对应存储组件与 I/O 链路状态"
}

func main() {
	inputFlag := flag.String("i", "", "输入诊断规则 JSON 文件路径 (如 testdata/test_diagnose_rules.json)")
	inputLong := flag.String("input", "", "输入诊断规则 JSON 文件路径")
	outputFlag := flag.String("o", "", "输出目标 CSV / JSON 文件路径 (默认同名 .csv)")
	outputLong := flag.String("output", "", "输出目标文件路径")
	storageTypeFlag := flag.String("s", "", "默认存储组件分类 (如 BLOCK, Ceph, Generic)")
	storageTypeLong := flag.String("storage-type", "", "默认存储组件分类")
	filePatternFlag := flag.String("f", "*", "默认作用日志文件模式 (默认: *)")
	filePatternLong := flag.String("file-pattern", "*", "默认作用日志文件模式")
	formatFlag := flag.String("format", "csv", "输出格式: csv 或 json")
	bomFlag := flag.Bool("bom", true, "输出 CSV 时是否添加 UTF-8 BOM 头以适配 Windows Excel")

	flag.Parse()

	inputFile := *inputFlag
	if inputFile == "" {
		inputFile = *inputLong
	}
	if inputFile == "" {
		fmt.Fprintln(os.Stderr, "错误: 必须通过 -i 或 -input 指定输入的规则 JSON 文件路径")
		fmt.Fprintln(os.Stderr, "示例: go run tools/convert_rules.go -i testdata/test_diagnose_rules.json -o testdata/rules.csv")
		os.Exit(1)
	}

	outputFile := *outputFlag
	if outputFile == "" {
		outputFile = *outputLong
	}
	if outputFile == "" {
		ext := filepath.Ext(inputFile)
		outputFile = strings.TrimSuffix(inputFile, ext) + "." + *formatFlag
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
		fmt.Fprintf(os.Stderr, "读取规则文件失败: %v\n", err)
		os.Exit(1)
	}

	// 移除 UTF-8 BOM (如果存在)
	rawBytes = bytes.TrimPrefix(rawBytes, []byte("\xef\xbb\xbf"))

	// 解析输入 JSON
	var rawRules []RawDiagnoseRule
	if err := json.Unmarshal(rawBytes, &rawRules); err != nil {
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
		}
	}

	if len(rawRules) == 0 {
		fmt.Fprintf(os.Stderr, "未能从 %s 中解析出有效的诊断规则列表\n", inputFile)
		os.Exit(1)
	}

	fmt.Printf("🚀 成功读取并开始转换 %d 条规则...\n", len(rawRules))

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

	var converted []ExportedRule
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
				fmt.Fprintf(os.Stderr, "⚠️ 警告: 第 %d 条规则缺少名称\n", idx+1)
			}
			if strings.TrimSpace(pat) == "" {
				fmt.Fprintf(os.Stderr, "⚠️ 警告: 规则【%s】匹配特征为空，已跳过\n", curName)
				continue
			}
			if isReg {
				if _, err := regexp.Compile(pat); err != nil {
					fmt.Fprintf(os.Stderr, "⚠️ 警告: 规则【%s】正则表达式可能不合法: %v (导入系统时将被严格校验拦截)\n", curName, err)
				}
			}

			layer := 0
			if r.Layer != nil && *r.Layer >= 1 && *r.Layer <= 5 {
				layer = *r.Layer
			}
			role := strings.TrimSpace(strings.ToLower(r.Role))
			// 智能推断架构分层 (Layer 1~5: 1物理硬件层, 2系统内核层, 3持久化层, 4服务层, 5计算业务层) 与角色 (origin / symptom)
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

			converted = append(converted, ExportedRule{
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

	_ = os.MkdirAll(filepath.Dir(outputFile), 0755)

	if *formatFlag == "json" {
		f, err := os.Create(outputFile)
		if err != nil {
			fmt.Fprintf(os.Stderr, "创建输出文件失败: %v\n", err)
			os.Exit(1)
		}
		defer f.Close()
		enc := json.NewEncoder(f)
		enc.SetIndent("", "  ")
		enc.SetEscapeHTML(false)
		if err := enc.Encode(converted); err != nil {
			fmt.Fprintf(os.Stderr, "写入 JSON 失败: %v\n", err)
			os.Exit(1)
		}
	} else {
		f, err := os.Create(outputFile)
		if err != nil {
			fmt.Fprintf(os.Stderr, "创建输出文件失败: %v\n", err)
			os.Exit(1)
		}
		defer f.Close()

		if *bomFlag {
			_, _ = f.Write([]byte("\xef\xbb\xbf")) // 写入 UTF-8 BOM
		}

		w := csv.NewWriter(f)
		headers := []string{"name", "storage_type", "severity", "pattern", "is_regex", "file_path_pattern", "description", "suggestion", "enabled", "value_mapping", "layer", "role"}
		_ = w.Write(headers)

		for _, r := range converted {
			isRegStr := "true"
			if !r.IsRegex {
				isRegStr = "false"
			}
			enStr := "true"
			if !r.Enabled {
				enStr = "false"
			}
			_ = w.Write([]string{
				r.Name,
				r.StorageType,
				r.Severity,
				r.Pattern,
				isRegStr,
				r.FilePathPattern,
				r.Description,
				r.Suggestion,
				enStr,
				r.ValueMapping,
				strconv.Itoa(r.Layer),
				r.Role,
			})
		}
		w.Flush()
	}

	fmt.Printf("✔ 转换完成！共生成 %d 条规则，已写入: %s\n", len(converted), outputFile)
}
