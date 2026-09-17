package rules

import (
	"path/filepath"
	"regexp"
	"strings"

	"dist-log-analyzer/internal/model"
)

// IdentifyArchiveCategory 根据文件名、解压后文件相对路径及管理员配置的识别规则判定压缩包分类
// 如未匹配到任何自定义分类，则默认归类为 Generic ("通用 Linux 操作系统与底层硬件")
func IdentifyArchiveCategory(filename string, files []*model.LogFileItem, categories []*model.ComponentCategory) string {
	if len(categories) == 0 {
		return "Generic"
	}

	lowerFilename := strings.ToLower(filename)

	for _, cat := range categories {
		if cat == nil || strings.EqualFold(cat.Name, "Generic") {
			continue
		}
		patternStr := strings.TrimSpace(cat.DetectPattern)
		if patternStr == "" {
			continue
		}

		patterns := strings.Split(patternStr, ",")
		for _, rawPat := range patterns {
			pat := strings.TrimSpace(rawPat)
			if pat == "" {
				continue
			}

			// 1. 匹配压缩包文件名
			if matchPattern(lowerFilename, pat) {
				return cat.Name
			}

			// 2. 匹配解包后的文件相对路径列表
			for _, file := range files {
				if file == nil {
					continue
				}
				relLower := strings.ToLower(file.RelativePath)
				if matchPattern(relLower, pat) {
					return cat.Name
				}
			}
		}
	}

	return "Generic"
}

// matchPattern 支持通配符(*, ?)与正则匹配
func matchPattern(text, pattern string) bool {
	lowerText := strings.ToLower(text)
	lowerPat := strings.ToLower(pattern)

	// 通配符匹配 (如 *k8s*, *kubelet*.log)
	if strings.Contains(lowerPat, "*") || strings.Contains(lowerPat, "?") {
		// 路径可能包含多级目录，通过逐段或通配全量测试
		if ok, _ := filepath.Match(lowerPat, lowerText); ok {
			return true
		}
		if ok, _ := filepath.Match(lowerPat, filepath.Base(lowerText)); ok {
			return true
		}
		// 转换为等效子串判断 (如 *kafka* -> contains "kafka")
		trimmed := strings.Trim(lowerPat, "*")
		if trimmed != "" && !strings.ContainsAny(trimmed, "*?[]") && strings.Contains(lowerText, trimmed) {
			return true
		}
	}

	// 纯子串匹配
	if strings.Contains(lowerText, lowerPat) {
		return true
	}

	// 正则匹配尝试
	if reg, err := regexp.Compile(pattern); err == nil {
		if reg.MatchString(text) {
			return true
		}
	}

	return false
}
