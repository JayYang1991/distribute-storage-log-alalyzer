package ai

import (
	"bytes"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"dist-log-analyzer/internal/model"
)

// FaultRuleMatch 表示一条故障规则匹配命中明细
type FaultRuleMatch struct {
	Rule        *model.Rule
	Description string
}

type compiledFaultRule struct {
	rule          *model.Rule
	regex         *regexp.Regexp
	patternLower  string
	patternLowerB []byte
}

// FaultRuleIndex 故障规则高并发极速匹配索引 (轻量自包含，杜绝循环依赖)
type FaultRuleIndex struct {
	rules []*compiledFaultRule
}

// NewFaultRuleIndex 构建故障规则检索索引
func NewFaultRuleIndex(rules []*model.Rule) *FaultRuleIndex {
	if len(rules) == 0 {
		return nil
	}

	var compiled []*compiledFaultRule
	for _, r := range rules {
		if r == nil || !r.Enabled || strings.TrimSpace(r.Pattern) == "" {
			continue
		}

		cr := &compiledFaultRule{
			rule:         r,
			patternLower: strings.ToLower(r.Pattern),
		}
		cr.patternLowerB = []byte(cr.patternLower)

		if r.IsRegex {
			if reg, err := regexp.Compile(r.Pattern); err == nil {
				cr.regex = reg
			} else {
				cr.regex = regexp.MustCompile(regexp.QuoteMeta(r.Pattern))
			}
		}

		compiled = append(compiled, cr)
	}

	if len(compiled) == 0 {
		return nil
	}

	return &FaultRuleIndex{
		rules: compiled,
	}
}

// Match 在单行/多行日志块中匹配故障规则，命中时返回第一条优先级最高的规则与其渲染后的故障描述
func (idx *FaultRuleIndex) Match(relPath string, content string) (bool, *model.Rule, string) {
	if idx == nil || len(idx.rules) == 0 || content == "" {
		return false, nil, ""
	}

	contentBytes := []byte(content)
	contentLower := bytes.ToLower(contentBytes)

	for _, cr := range idx.rules {
		// 1. 文件路径作用域限定
		if !matchRuleFilePath(cr.rule.FilePathPattern, relPath) {
			continue
		}

		// 2. 特征内容匹配
		matched := false
		if cr.regex != nil {
			matched = cr.regex.Match(contentBytes)
		} else {
			matched = bytes.Contains(contentLower, cr.patternLowerB)
		}

		if matched {
			renderedDesc := renderFaultDescription(cr.rule.Description, contentBytes, cr.regex, cr.rule.ValueMapping)
			if renderedDesc == "" {
				renderedDesc = cr.rule.Description
			}
			return true, cr.rule, renderedDesc
		}
	}

	return false, nil, ""
}

// matchRuleFilePath 判断日志相对路径是否符合规则定义的文件路径模式
func matchRuleFilePath(pattern string, relPath string) bool {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" || pattern == "*" || pattern == "ALL" {
		return true
	}

	normRel := strings.ToLower(filepath.ToSlash(relPath))
	baseName := strings.ToLower(filepath.Base(relPath))

	var subPatterns []string
	if strings.ContainsAny(pattern, ",;") {
		for _, p := range strings.FieldsFunc(pattern, func(r rune) bool { return r == ',' || r == ';' }) {
			p = strings.TrimSpace(p)
			if p != "" {
				subPatterns = append(subPatterns, p)
			}
		}
	} else {
		subPatterns = []string{pattern}
	}

	for _, p := range subPatterns {
		p = strings.ToLower(filepath.ToSlash(strings.TrimSpace(p)))
		p = strings.TrimPrefix(p, "./")
		p = strings.TrimPrefix(p, "/")

		if !strings.Contains(p, "/") {
			if p == baseName {
				return true
			}
			if matched, _ := path.Match(p, baseName); matched {
				return true
			}
		}

		if p == normRel {
			return true
		}
		if matched, _ := path.Match(p, normRel); matched {
			return true
		}
		if strings.HasSuffix(normRel, "/"+p) {
			return true
		}
		if matched, _ := path.Match("*/"+p, normRel); matched {
			return true
		}
	}
	return false
}

// renderFaultDescription 根据正则表达式子匹配与 ValueMapping 映射渲染易读结论
func renderFaultDescription(descTemplate string, line []byte, reg *regexp.Regexp, mapping map[string]string) string {
	if descTemplate == "" {
		return ""
	}
	if reg == nil {
		return descTemplate
	}

	submatches := reg.FindSubmatch(line)
	if len(submatches) == 0 {
		return descTemplate
	}

	result := descTemplate
	names := reg.SubexpNames()

	// 1. 替换命名分组
	for i, name := range names {
		if i > 0 && i < len(submatches) && name != "" {
			rawVal := string(submatches[i])
			mappedVal, hasMap := model.LookupValueMapping(mapping, name, i, rawVal)
			result = strings.ReplaceAll(result, fmt.Sprintf("${map:%s}", name), mappedVal)
			result = strings.ReplaceAll(result, fmt.Sprintf("$map_%s", name), mappedVal)
			result = strings.ReplaceAll(result, fmt.Sprintf("{map:%s}", name), mappedVal)
			result = strings.ReplaceAll(result, fmt.Sprintf("{%s_raw}", name), rawVal)
			result = strings.ReplaceAll(result, fmt.Sprintf("${%s}", name), rawVal)
			result = strings.ReplaceAll(result, fmt.Sprintf("$%s", name), rawVal)
			if hasMap {
				result = strings.ReplaceAll(result, fmt.Sprintf("{%s}", name), mappedVal)
			} else {
				result = strings.ReplaceAll(result, fmt.Sprintf("{%s}", name), rawVal)
			}
		}
	}

	// 2. 替换数字分组
	hasExplicitMapRef := strings.Contains(result, "$map") || strings.Contains(result, "${map:")

	for i := len(submatches) - 1; i >= 0; i-- {
		rawVal := string(submatches[i])
		var grpName string
		if i < len(names) {
			grpName = names[i]
		}
		mappedVal, hasMap := model.LookupValueMapping(mapping, grpName, i, rawVal)

		result = strings.ReplaceAll(result, fmt.Sprintf("${map:%d}", i), mappedVal)
		result = strings.ReplaceAll(result, fmt.Sprintf("$map%d", i), mappedVal)

		targetVal := rawVal
		if !hasExplicitMapRef && hasMap && i > 0 {
			targetVal = mappedVal
		}

		result = strings.ReplaceAll(result, fmt.Sprintf("${%d}", i), targetVal)
		result = strings.ReplaceAll(result, fmt.Sprintf("$%d", i), targetVal)
	}

	return result
}
