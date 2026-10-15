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

type faultACNode struct {
	children [256]*faultACNode
	fail     *faultACNode
	ruleIDs  []int
}

type faultACAutomaton struct {
	root *faultACNode
}

func newFaultACAutomaton(keywords [][]byte, ruleIndices []int) *faultACAutomaton {
	root := &faultACNode{}
	ac := &faultACAutomaton{root: root}

	for idx, kw := range keywords {
		if len(kw) == 0 {
			continue
		}
		ruleIdx := ruleIndices[idx]
		curr := root
		for _, b := range kw {
			next := curr.children[b]
			if next == nil {
				next = &faultACNode{}
				curr.children[b] = next
			}
			curr = next
		}
		curr.ruleIDs = append(curr.ruleIDs, ruleIdx)
	}

	var queue []*faultACNode
	for b := 0; b < 256; b++ {
		child := root.children[b]
		if child != nil {
			child.fail = root
			queue = append(queue, child)
		} else {
			root.children[b] = root
		}
	}

	for len(queue) > 0 {
		curr := queue[0]
		queue = queue[1:]

		for b := 0; b < 256; b++ {
			child := curr.children[b]
			if child != nil {
				child.fail = curr.fail.children[b]
				if len(child.fail.ruleIDs) > 0 {
					child.ruleIDs = append(child.ruleIDs, child.fail.ruleIDs...)
				}
				queue = append(queue, child)
			} else {
				curr.children[b] = curr.fail.children[b]
			}
		}
	}

	return ac
}

func (ac *faultACAutomaton) search(content []byte) []int {
	if ac == nil || ac.root == nil || len(content) == 0 {
		return nil
	}
	var matched []int
	seen := make(map[int]bool)
	curr := ac.root
	for _, b := range content {
		curr = curr.children[b]
		if len(curr.ruleIDs) > 0 {
			for _, id := range curr.ruleIDs {
				if !seen[id] {
					seen[id] = true
					matched = append(matched, id)
				}
			}
		}
	}
	return matched
}

// FaultRuleIndex 故障规则高并发极速匹配索引 (集成 AC 自动机，轻量自包含杜绝循环依赖)
type FaultRuleIndex struct {
	plainRules []*compiledFaultRule
	regexRules []*compiledFaultRule
	ac         *faultACAutomaton
}

// NewFaultRuleIndex 构建故障规则检索索引
func NewFaultRuleIndex(rules []*model.Rule) *FaultRuleIndex {
	if len(rules) == 0 {
		return nil
	}

	var plainRules []*compiledFaultRule
	var regexRules []*compiledFaultRule
	var acKeywords [][]byte
	var acIndices []int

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
			regexRules = append(regexRules, cr)
		} else {
			ruleIdx := len(plainRules)
			plainRules = append(plainRules, cr)
			acKeywords = append(acKeywords, cr.patternLowerB)
			acIndices = append(acIndices, ruleIdx)
		}
	}

	if len(plainRules) == 0 && len(regexRules) == 0 {
		return nil
	}

	var ac *faultACAutomaton
	if len(acKeywords) > 0 {
		ac = newFaultACAutomaton(acKeywords, acIndices)
	}

	return &FaultRuleIndex{
		plainRules: plainRules,
		regexRules: regexRules,
		ac:         ac,
	}
}

// Match 在单行/多行日志块中匹配故障规则，命中时返回第一条优先级最高的规则与其渲染后的故障描述
func (idx *FaultRuleIndex) Match(relPath string, content string) (bool, *model.Rule, string) {
	if idx == nil || (len(idx.plainRules) == 0 && len(idx.regexRules) == 0) || content == "" {
		return false, nil, ""
	}

	contentBytes := []byte(content)
	contentLower := bytes.ToLower(contentBytes)

	// 1. 优先通过 AC 自动机 O(N) 极速检索子串规则
	if idx.ac != nil {
		matchedRuleIDs := idx.ac.search(contentLower)
		for _, rID := range matchedRuleIDs {
			if rID >= 0 && rID < len(idx.plainRules) {
				cr := idx.plainRules[rID]
				if matchRuleFilePath(cr.rule.FilePathPattern, relPath) {
					renderedDesc := renderFaultDescription(cr.rule.Description, contentBytes, cr.regex, cr.rule.ValueMapping)
					if renderedDesc == "" {
						renderedDesc = cr.rule.Description
					}
					return true, cr.rule, renderedDesc
				}
			}
		}
	}

	// 2. 检查少量的正则表达式规则
	for _, cr := range idx.regexRules {
		if !matchRuleFilePath(cr.rule.FilePathPattern, relPath) {
			continue
		}
		if cr.regex != nil && cr.regex.Match(contentBytes) {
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
