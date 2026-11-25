package extract

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/card"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/config"
)

// CompiledRuleSet holds precompiled user log extraction rules and mode.
type CompiledRuleSet struct {
	Mode                  string
	Rules                 []*CompiledRule
	Macros                *MacroRegistry
	Wrappers              *WrapperRegistry
	RepoRoot              string
	EnableClangPreprocess bool
}

// CompiledRule is a precompiled config.LogRule for fast matching during extraction.
type CompiledRule struct {
	Raw         config.LogRule
	Langs       map[string]bool
	Style       string
	ExactNames  map[string]bool
	NameRegex   *regexp.Regexp
	CallRegex   *regexp.Regexp
	StreamRegex *regexp.Regexp
}

// CompileRules compiles config.LogRule definitions into a fast CompiledRuleSet.
func CompileRules(mode string, rules []config.LogRule) (*CompiledRuleSet, error) {
	if mode == "" {
		mode = "merge"
	}
	if mode != "merge" && mode != "override" {
		return nil, fmt.Errorf("invalid log_rule_mode %q", mode)
	}
	rs := &CompiledRuleSet{
		Mode:  mode,
		Rules: make([]*CompiledRule, 0, len(rules)),
	}
	for i, r := range rules {
		cr := &CompiledRule{
			Raw:        r,
			Langs:      make(map[string]bool, len(r.Languages)),
			Style:      r.Style,
			ExactNames: make(map[string]bool, len(r.Names)),
		}
		if cr.Style == "" {
			cr.Style = "call"
		}
		for _, l := range r.Languages {
			cr.Langs[strings.ToLower(l)] = true
		}
		for _, n := range r.Names {
			cr.ExactNames[n] = true
		}
		if r.NameRegex != "" {
			re, err := regexp.Compile(r.NameRegex)
			if err != nil {
				return nil, fmt.Errorf("log_rules[%d].name_regex compile error: %w", i, err)
			}
			cr.NameRegex = re
		}

		// Build a combined call-site locator regex for text/regex-based extractors.
		var nameParts []string
		for _, n := range r.Names {
			nameParts = append(nameParts, regexp.QuoteMeta(n))
		}
		if r.NameRegex != "" {
			stripped := strings.TrimPrefix(r.NameRegex, "^")
			stripped = strings.TrimSuffix(stripped, "$")
			nameParts = append(nameParts, "(?:"+stripped+")")
		}
		if len(nameParts) > 0 {
			joined := strings.Join(nameParts, "|")
			callPat := fmt.Sprintf(`\b(%s)\s*\(`, joined)
			re, err := regexp.Compile(callPat)
			if err != nil {
				return nil, fmt.Errorf("log_rules[%d] call regex compile error: %w", i, err)
			}
			cr.CallRegex = re

			if cr.Style == "stream" {
				streamPat := fmt.Sprintf(`\b(%s)\s*\(([^)]*)\)\s*<<\s*(.+)`, joined)
				sre, err := regexp.Compile(streamPat)
				if err != nil {
					return nil, fmt.Errorf("log_rules[%d] stream regex compile error: %w", i, err)
				}
				cr.StreamRegex = sre
			}
		}

		rs.Rules = append(rs.Rules, cr)
	}
	return rs, nil
}

// RulesForLanguage returns rules applicable to the given language.
func (rs *CompiledRuleSet) RulesForLanguage(lang string) []*CompiledRule {
	if rs == nil {
		return nil
	}
	lang = strings.ToLower(lang)
	var out []*CompiledRule
	for _, r := range rs.Rules {
		if r.Langs["all"] || r.Langs[lang] {
			out = append(out, r)
		}
	}
	return out
}

// IsOverride returns true when built-in rules should be suppressed.
func (rs *CompiledRuleSet) IsOverride() bool {
	return rs != nil && rs.Mode == "override"
}

// MatchesName checks if a candidate identifier (e.g. "Func", "pkg.Func", "obj.Method") matches this rule.
func (cr *CompiledRule) MatchesName(candidates ...string) (bool, []string) {
	for _, cand := range candidates {
		if cand == "" {
			continue
		}
		if cr.ExactNames[cand] {
			return true, nil
		}
		if cr.NameRegex != nil {
			if m := cr.NameRegex.FindStringSubmatch(cand); len(m) > 0 {
				return true, m
			}
		}
	}
	return false, nil
}

// ResolveLevel determines the normalized log level from rule config, name groups, and call arguments.
func (cr *CompiledRule) ResolveLevel(args []string, nameGroups []string) string {
	lr := cr.Raw.Level
	raw := ""
	switch {
	case lr.Fixed != "":
		raw = lr.Fixed
	case lr.FromNameGroup > 0 && lr.FromNameGroup < len(nameGroups):
		raw = nameGroups[lr.FromNameGroup]
	case lr.ArgIndex != nil && *lr.ArgIndex >= 0 && *lr.ArgIndex < len(args):
		raw = strings.TrimSpace(args[*lr.ArgIndex])
		raw = strings.Trim(raw, `"'`)
	}

	if raw != "" {
		if mapped, ok := lr.Map[raw]; ok {
			return normalizeLogLevel(mapped)
		}
		if mapped, ok := lr.Map[strings.ToUpper(raw)]; ok {
			return normalizeLogLevel(mapped)
		}
		return normalizeLogLevel(raw)
	}
	if lr.Default != "" {
		return normalizeLogLevel(lr.Default)
	}
	return "INFO"
}

// ExtractFormatAndParams extracts format string, template parts, and parameters from split arguments.
func (cr *CompiledRule) ExtractFormatAndParams(args []string) (rawFmt string, parts []card.TemplatePart, params []string, isLiteral bool) {
	fmtIdx := 0
	if cr.Raw.Format.ArgIndex != nil {
		fmtIdx = *cr.Raw.Format.ArgIndex
	}

	if fmtIdx == -1 {
		// Auto-detect first string literal argument
		for i, a := range args {
			if lit, ok := extractArgStringLiteral(a); ok {
				fmtIdx = i
				rawFmt = lit
				isLiteral = true
				break
			}
		}
		if !isLiteral {
			return "", nil, nil, false
		}
	} else {
		if fmtIdx < 0 || fmtIdx >= len(args) {
			return "", nil, nil, false
		}
		if lit, ok := extractArgStringLiteral(args[fmtIdx]); ok {
			rawFmt = lit
			isLiteral = true
			parts = parseTemplateByStyle(rawFmt, cr.Raw.Format.TemplateStyle)
		} else {
			// Dynamic / macro / variable format expression fallback
			var dynParams []string
			rawFmt, parts, dynParams, isLiteral = ResolveDynamicTextExpr(args[fmtIdx], nil)
			if rawFmt == "" {
				return "", nil, nil, false
			}
			params = append(params, dynParams...)
		}
	}

	if len(parts) == 0 {
		parts = parseTemplateByStyle(rawFmt, cr.Raw.Format.TemplateStyle)
	}

	paramsFrom := fmtIdx + 1
	if cr.Raw.ParamsFrom != nil {
		paramsFrom = *cr.Raw.ParamsFrom
	}
	if paramsFrom < len(args) {
		for i := paramsFrom; i < len(args); i++ {
			if i == fmtIdx {
				continue
			}
			if trimmed := strings.TrimSpace(args[i]); trimmed != "" {
				params = append(params, trimmed)
			}
		}
	}
	return rawFmt, parts, params, isLiteral
}

// MatchTextLine tries to match this rule on lines[idx] for text-based languages (C/C++, Python, Rust, Java).
func (cr *CompiledRule) MatchTextLine(lines []string, idx int) (matched bool, level string, rawFmt string, parts []card.TemplatePart, params []string, endLine int, combined string, parseQuality string) {
	line := lines[idx]
	if cr.Style == "stream" && cr.StreamRegex != nil {
		combined = line
		endLine = idx + 1
		if !strings.Contains(line, ";") && idx+1 < len(lines) {
			for look := idx + 1; look < len(lines) && look < idx+8; look++ {
				combined += " " + strings.TrimSpace(lines[look])
				endLine = look + 1
				if strings.Contains(lines[look], ";") {
					break
				}
			}
		}
		m := cr.StreamRegex.FindStringSubmatch(combined)
		if len(m) < 4 {
			return false, "", "", nil, nil, 0, "", ""
		}
		var nameGroups []string
		if cr.NameRegex != nil {
			nameGroups = cr.NameRegex.FindStringSubmatch(m[1])
		}
		headerArgs := splitTopLevelArgs(m[2])
		level = cr.ResolveLevel(headerArgs, nameGroups)
		rhs := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(m[3]), ";"))
		// Split stream chain by << to collect literal prefix and streamed expressions
		streamSegs := strings.Split(rhs, "<<")
		if len(streamSegs) > 0 {
			if lit, ok := extractArgStringLiteral(streamSegs[0]); ok {
				rawFmt = lit
				parseQuality = "partial_ast"
			} else {
				rawFmt = "<stream:" + strings.TrimSpace(streamSegs[0]) + ">"
				parseQuality = "lexical_only"
			}
			for _, seg := range streamSegs[1:] {
				if s := strings.TrimSpace(seg); s != "" {
					params = append(params, s)
				}
			}
		}
		parts = parseTemplateByStyle(rawFmt, cr.Raw.Format.TemplateStyle)
		return true, level, rawFmt, parts, params, endLine, combined, parseQuality
	}

	if cr.CallRegex == nil {
		return false, "", "", nil, nil, 0, "", ""
	}
	loc := cr.CallRegex.FindStringSubmatchIndex(line)
	if len(loc) < 4 {
		return false, "", "", nil, nil, 0, "", ""
	}
	matchedName := line[loc[2]:loc[3]]
	var nameGroups []string
	if cr.NameRegex != nil {
		nameGroups = cr.NameRegex.FindStringSubmatch(matchedName)
	}

	combined, endLine = collectBalancedCallFromOffset(lines, idx, loc[1]-1, '(', ')')
	openIdx := strings.IndexByte(combined, '(')
	closeIdx := strings.LastIndexByte(combined, ')')
	if openIdx < 0 || closeIdx <= openIdx {
		return false, "", "", nil, nil, 0, "", ""
	}
	argStr := combined[openIdx+1 : closeIdx]
	args := splitTopLevelArgs(argStr)

	level = cr.ResolveLevel(args, nameGroups)
	var isLiteral bool
	rawFmt, parts, params, isLiteral = cr.ExtractFormatAndParams(args)
	if rawFmt == "" {
		return false, "", "", nil, nil, 0, "", ""
	}
	if isLiteral {
		parseQuality = "partial_ast"
	} else {
		parseQuality = "lexical_only"
	}
	return true, level, rawFmt, parts, params, endLine, combined, parseQuality
}

func collectBalancedCallFromOffset(lines []string, startIdx, startCol int, openCh, closeCh byte) (string, int) {
	var sb strings.Builder
	depth := 0
	started := false
	inQuote := byte(0)
	escaped := false

	endIdx := startIdx
	for i := startIdx; i < len(lines) && i < startIdx+12; i++ {
		seg := lines[i]
		if i == startIdx && startCol > 0 && startCol < len(seg) {
			seg = seg[startCol:]
		}
		if i > startIdx {
			sb.WriteByte(' ')
		}
		sb.WriteString(strings.TrimSpace(seg))
		endIdx = i

		for j := 0; j < len(seg); j++ {
			ch := seg[j]
			if escaped {
				escaped = false
				continue
			}
			if inQuote != 0 {
				if ch == '\\' {
					escaped = true
				} else if ch == inQuote {
					inQuote = 0
				}
				continue
			}
			if ch == '"' || ch == '\'' {
				inQuote = ch
				continue
			}
			if ch == openCh {
				depth++
				started = true
			} else if ch == closeCh && started {
				depth--
				if depth <= 0 {
					return sb.String(), endIdx + 1
				}
			}
		}
	}
	return sb.String(), endIdx + 1
}

// extractArgStringLiteral extracts and concatenates adjacent string literals in an argument expression
// (e.g., `"chunk " "failed %d"` -> `"chunk failed %d"`).
func extractArgStringLiteral(arg string) (string, bool) {
	s := strings.TrimSpace(arg)
	if s == "" {
		return "", false
	}
	// Support optional Python f/r/u prefix
	if len(s) >= 2 && (s[1] == '"' || s[1] == '\'') && strings.ContainsRune("fFrRuU", rune(s[0])) {
		s = s[1:]
	}
	if s[0] != '"' && s[0] != '\'' && s[0] != '`' {
		return "", false
	}

	var out strings.Builder
	found := false
	i := 0
	for i < len(s) {
		for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == '\n' || s[i] == '\r') {
			i++
		}
		if i >= len(s) {
			break
		}
		quote := s[i]
		if quote != '"' && quote != '\'' && quote != '`' {
			// Trailing non-literal tokens (e.g., `"err: " + msg`), cannot treat whole arg as pure literal
			return "", false
		}
		j := i + 1
		escaped := false
		for j < len(s) {
			if quote != '`' && escaped {
				escaped = false
				j++
				continue
			}
			if quote != '`' && s[j] == '\\' {
				escaped = true
				j++
				continue
			}
			if s[j] == quote {
				break
			}
			j++
		}
		if j >= len(s) {
			return "", false
		}
		rawToken := s[i : j+1]
		if quote == '"' {
			if uq, err := strconv.Unquote(rawToken); err == nil {
				out.WriteString(uq)
			} else {
				out.WriteString(s[i+1 : j])
			}
		} else {
			out.WriteString(s[i+1 : j])
		}
		found = true
		i = j + 1
	}
	return out.String(), found
}

func parseTemplateByStyle(rawFmt, style string) []card.TemplatePart {
	switch style {
	case "printf":
		return parsePrintfTemplate(rawFmt)
	case "brace":
		parts, _ := parseBraceTemplate(rawFmt)
		return parts
	case "literal":
		return []card.TemplatePart{{Type: "literal", Value: rawFmt}}
	default: // "auto"
		if strings.Contains(rawFmt, "%") {
			return parsePrintfTemplate(rawFmt)
		}
		if strings.Contains(rawFmt, "{") && strings.Contains(rawFmt, "}") {
			parts, _ := parseBraceTemplate(rawFmt)
			return parts
		}
		return []card.TemplatePart{{Type: "literal", Value: rawFmt}}
	}
}
