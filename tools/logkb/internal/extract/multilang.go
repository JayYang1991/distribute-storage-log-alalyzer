package extract

import (
	"os"
	"regexp"
	"strings"

	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/card"
)

var (
	pyCallRegex   = regexp.MustCompile(`(?i)\b(?:logging|self\.logger|logger|log|structlog)\.(error|warning|warn|info|debug|critical|exception)\s*\((.*)`)
	pyFuncRegex   = regexp.MustCompile(`^(\s*)(?:async\s+)?def\s+([A-Za-z_][A-Za-z0-9_]*)\s*\(`)
	pyClassRegex  = regexp.MustCompile(`^(\s*)class\s+([A-Za-z_][A-Za-z0-9_]*)`)
	pyStrLitRegex = regexp.MustCompile(`^(?:[fFrRuU]{0,2})("(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*')`)
	pyAssignRegex = regexp.MustCompile(`^\s*([A-Za-z_][A-Za-z0-9_]*)\s*=\s*(.+)$`)

	rustLogRegex  = regexp.MustCompile(`\b(?:(?:tracing|log)::)?(error|warn|info|debug|trace)!\s*\((.*)`)
	rustImplRegex = regexp.MustCompile(`\bimpl(?:<[^>]+>)?\s+(?:[A-Za-z0-9_:]+?\s+for\s+)?([A-Za-z_][A-Za-z0-9_]*)`)
	rustFnRegex   = regexp.MustCompile(`\bfn\s+([A-Za-z_][A-Za-z0-9_]*)\s*(?:<[^>]*>)?\s*\(`)
	rustKVRegex   = regexp.MustCompile(`\b([A-Za-z_][A-Za-z0-9_]*)\s*=\s*([%?]?[A-Za-z_][A-Za-z0-9_.]*)`)

	javaLogRegex    = regexp.MustCompile(`(?i)\b(?:this\.)?(?:log|logger|s?log|LOGGER|LOG)\.(error|warn|info|debug|trace|fatal)\s*\((.*)`)
	javaClassRegex  = regexp.MustCompile(`\b(?:class|interface|enum|record)\s+([A-Za-z_][A-Za-z0-9_]*)`)
	javaMethodRegex = regexp.MustCompile(`^\s*(?:(?:public|private|protected|static|final|synchronized|abstract|native|default)\s+)*(?:<[^>]+>\s+)?[A-Za-z0-9_<>\[\],\s]+\s+([A-Za-z_][A-Za-z0-9_]*)\s*\([^;]*\)\s*(?:throws\s+[A-Za-z0-9_.,\s]+)?\{`)

	bracePlaceholderRegex = regexp.MustCompile(`(\{[^{}]*\})`)
)

// PythonExtractor extracts log invocations from Python source files.
type PythonExtractor struct {
	RuleSet *CompiledRuleSet
}

type pyScope struct {
	indent int
	name   string
	isCls  bool
}

func (p *PythonExtractor) ExtractFile(repoID, commit, relPath, fullPath string) ([]LogSite, error) {
	content, err := os.ReadFile(fullPath)
	if err != nil {
		return nil, err
	}

	lines := strings.Split(string(content), "\n")
	var sites []LogSite
	var scopeStack []pyScope
	pyVars := make(map[string]string)
	pyRules := p.RuleSet.RulesForLanguage("python")
	overrideBuiltin := p.RuleSet.IsOverride()

	for idx := 0; idx < len(lines); idx++ {
		line := lines[idx]
		lineNum := idx + 1
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}

		indent := countLeadingSpaces(line)
		for len(scopeStack) > 0 && indent <= scopeStack[len(scopeStack)-1].indent {
			scopeStack = scopeStack[:len(scopeStack)-1]
		}

		if m := pyClassRegex.FindStringSubmatch(line); len(m) > 2 {
			scopeStack = append(scopeStack, pyScope{indent: indent, name: m[2], isCls: true})
			continue
		}
		if m := pyFuncRegex.FindStringSubmatch(line); len(m) > 2 {
			scopeStack = append(scopeStack, pyScope{indent: indent, name: m[2], isCls: false})
			pyVars = make(map[string]string)
			continue
		}

		if am := pyAssignRegex.FindStringSubmatch(line); len(am) >= 3 && !strings.Contains(am[2], "==") {
			pyVars[am[1]] = strings.TrimSpace(am[2])
		}

		if len(pyRules) > 0 {
			ruleMatched := false
			for _, r := range pyRules {
				if matched, lvl, rawFmt, parts, params, endLine, _, pq := r.MatchTextLine(lines, idx); matched {
					sites = append(sites, LogSite{
						RepoID:           repoID,
						Commit:           commit,
						Path:             relPath,
						Language:         "python",
						Symbol:           resolvePythonSymbol(scopeStack),
						StartLine:        lineNum,
						EndLine:          endLine,
						Level:            lvl,
						RawFormat:        rawFmt,
						TemplateParts:    parts,
						Parameters:       params,
						ParseQuality:     pq,
						EnclosingSnippet: buildSnippetWindow(lines, lineNum, endLine, 5),
					})
					if endLine > lineNum {
						idx = endLine - 1
					}
					ruleMatched = true
					break
				}
			}
			if ruleMatched {
				continue
			}
		}
		if overrideBuiltin {
			continue
		}

		m := pyCallRegex.FindStringSubmatch(line)
		if len(m) < 3 {
			continue
		}

		level := normalizeLogLevel(m[1])
		combined, endLine := collectBalancedCall(lines, idx, '(', ')')
		if endLine > lineNum {
			idx = endLine - 1
		}

		callMatch := pyCallRegex.FindStringSubmatch(combined)
		if len(callMatch) < 3 {
			continue
		}
		argText := strings.TrimSpace(callMatch[2])
		if last := strings.LastIndex(argText, ")"); last >= 0 {
			argText = strings.TrimSpace(argText[:last])
		}

		rawFmt, isFString, restArgs := extractFirstStringLiteral(argText, true)
		var parts []card.TemplatePart
		var params []string
		if rawFmt == "" {
			if rhs, ok := pyVars[strings.TrimSpace(argText)]; ok {
				rawFmt, isFString, restArgs = extractFirstStringLiteral(rhs, true)
			}
		}
		if rawFmt == "" {
			var dynParams []string
			rawFmt, parts, dynParams, _ = ResolveDynamicTextExpr(argText, nil)
			params = append(params, dynParams...)
			if rawFmt == "" {
				continue
			}
		}

		if len(parts) == 0 {
			if isFString {
				parts, params = parseBraceTemplate(rawFmt)
			} else if strings.Contains(rawFmt, "%") {
				parts = parsePrintfTemplate(rawFmt)
			} else if strings.Contains(rawFmt, "{") {
				parts, _ = parseBraceTemplate(rawFmt)
			} else {
				parts = []card.TemplatePart{{Type: "literal", Value: rawFmt}}
			}
		}
		if restArgs != "" {
			params = append(params, splitTopLevelArgs(restArgs)...)
		}

		sym := resolvePythonSymbol(scopeStack)
		snip := buildSnippetWindow(lines, lineNum, endLine, 5)
		sites = append(sites, LogSite{
			RepoID:           repoID,
			Commit:           commit,
			Path:             relPath,
			Language:         "python",
			Symbol:           sym,
			SymbolAliases:    DeriveSymbolAliases(sym),
			StartLine:        lineNum,
			EndLine:          endLine,
			Level:            level,
			RawFormat:        rawFmt,
			AnchorPhrases:    ExtractAnchorPhrases(parts),
			TemplateParts:    parts,
			Parameters:       params,
			ErrorCodes:       ExtractErrorCodes(params, strings.Split(snip, "\n")),
			ParseQuality:     "partial_ast",
			EnclosingSnippet: snip,
		})
	}

	return sites, nil
}

// RustExtractor extracts log invocations from Rust source files (tracing / log macros).
type RustExtractor struct {
	RuleSet *CompiledRuleSet
}

func (r *RustExtractor) ExtractFile(repoID, commit, relPath, fullPath string) ([]LogSite, error) {
	content, err := os.ReadFile(fullPath)
	if err != nil {
		return nil, err
	}

	lines := strings.Split(string(content), "\n")
	var sites []LogSite

	currentImpl := ""
	implDepth := -1
	currentFn := ""
	fnDepth := -1
	braceDepth := 0
	rsRules := r.RuleSet.RulesForLanguage("rust")
	overrideBuiltin := r.RuleSet.IsOverride()

	for idx := 0; idx < len(lines); idx++ {
		line := lines[idx]
		lineNum := idx + 1
		trimmed := strings.TrimSpace(line)

		if !strings.HasPrefix(trimmed, "//") {
			if m := rustImplRegex.FindStringSubmatch(line); len(m) > 1 && strings.Contains(line, "{") {
				currentImpl = m[1]
				implDepth = braceDepth
			}
			if m := rustFnRegex.FindStringSubmatch(line); len(m) > 1 {
				currentFn = m[1]
				fnDepth = braceDepth
			}
		}

		if len(rsRules) > 0 && !strings.HasPrefix(trimmed, "//") {
			ruleMatched := false
			for _, cr := range rsRules {
				if matched, lvl, rawFmt, parts, params, endLine, _, pq := cr.MatchTextLine(lines, idx); matched {
					if endLine > lineNum {
						for k := idx; k < endLine; k++ {
							braceDepth = updateBraceDepth(lines[k], braceDepth)
						}
						idx = endLine - 1
					} else {
						braceDepth = updateBraceDepth(line, braceDepth)
					}
					sym := currentFn
					if sym == "" {
						sym = "unknown"
					} else if currentImpl != "" {
						sym = currentImpl + "::" + sym
					}
					sites = append(sites, LogSite{
						RepoID:           repoID,
						Commit:           commit,
						Path:             relPath,
						Language:         "rust",
						Symbol:           sym,
						StartLine:        lineNum,
						EndLine:          endLine,
						Level:            lvl,
						RawFormat:        rawFmt,
						TemplateParts:    parts,
						Parameters:       params,
						ParseQuality:     pq,
						EnclosingSnippet: buildSnippetWindow(lines, lineNum, endLine, 5),
					})
					ruleMatched = true
					break
				}
			}
			if ruleMatched {
				if currentFn != "" && braceDepth <= fnDepth {
					currentFn = ""
					fnDepth = -1
				}
				if currentImpl != "" && braceDepth <= implDepth {
					currentImpl = ""
					implDepth = -1
				}
				continue
			}
		}

		if !overrideBuiltin {
			if m := rustLogRegex.FindStringSubmatch(line); len(m) >= 3 && !strings.HasPrefix(trimmed, "//") {
				level := normalizeLogLevel(m[1])
				combined, endLine := collectBalancedCall(lines, idx, '(', ')')
				if endLine > lineNum {
					for k := idx; k < endLine; k++ {
						braceDepth = updateBraceDepth(lines[k], braceDepth)
					}
					idx = endLine - 1
				} else {
					braceDepth = updateBraceDepth(line, braceDepth)
				}

				callMatch := rustLogRegex.FindStringSubmatch(combined)
				if len(callMatch) >= 3 {
					argText := strings.TrimSpace(callMatch[2])
					if last := strings.LastIndex(argText, ")"); last >= 0 {
						argText = strings.TrimSpace(argText[:last])
					}

					fields := make(map[string]string)
					rawFmt, _, restArgs := extractFirstStringLiteral(argText, false)
					if rawFmt == "" {
						// Handle structured-only tracing macro: error!(err = %e, "msg")
						for _, kv := range rustKVRegex.FindAllStringSubmatch(argText, -1) {
							if len(kv) > 2 {
								fields[kv[1]] = kv[2]
							}
						}
						if qIdx := strings.Index(argText, "\""); qIdx >= 0 {
							rawFmt, _, restArgs = extractFirstStringLiteral(argText[qIdx:], false)
						}
					} else if restArgs != "" {
						for _, kv := range rustKVRegex.FindAllStringSubmatch(restArgs, -1) {
							if len(kv) > 2 {
								fields[kv[1]] = kv[2]
							}
						}
					}

					if rawFmt != "" {
						parts, _ := parseBraceTemplate(rawFmt)
						var params []string
						if restArgs != "" {
							params = splitTopLevelArgs(restArgs)
						}
						sym := currentFn
						if sym == "" {
							sym = "unknown"
						} else if currentImpl != "" {
							sym = currentImpl + "::" + sym
						}
						snip := buildSnippetWindow(lines, lineNum, endLine, 5)
						sites = append(sites, LogSite{
							RepoID:           repoID,
							Commit:           commit,
							Path:             relPath,
							Language:         "rust",
							Symbol:           sym,
							SymbolAliases:    DeriveSymbolAliases(sym),
							StartLine:        lineNum,
							EndLine:          endLine,
							Level:            level,
							RawFormat:        rawFmt,
							AnchorPhrases:    ExtractAnchorPhrases(parts),
							TemplateParts:    parts,
							Parameters:       params,
							ErrorCodes:       ExtractErrorCodes(params, strings.Split(snip, "\n")),
							StructuredFields: fields,
							ParseQuality:     "partial_ast",
							EnclosingSnippet: snip,
						})
					}
				}
			} else {
				braceDepth = updateBraceDepth(line, braceDepth)
			}
		} else {
			braceDepth = updateBraceDepth(line, braceDepth)
		}

		if currentFn != "" && braceDepth <= fnDepth {
			currentFn = ""
			fnDepth = -1
		}
		if currentImpl != "" && braceDepth <= implDepth {
			currentImpl = ""
			implDepth = -1
		}
	}

	return sites, nil
}

// JavaExtractor extracts log invocations from Java source files (SLF4J / Log4j2 / JUL).
type JavaExtractor struct {
	RuleSet *CompiledRuleSet
}

func (j *JavaExtractor) ExtractFile(repoID, commit, relPath, fullPath string) ([]LogSite, error) {
	content, err := os.ReadFile(fullPath)
	if err != nil {
		return nil, err
	}

	lines := strings.Split(string(content), "\n")
	var sites []LogSite

	currentClass := ""
	classDepth := -1
	currentMethod := ""
	methodDepth := -1
	braceDepth := 0
	javaRules := j.RuleSet.RulesForLanguage("java")
	overrideBuiltin := j.RuleSet.IsOverride()

	for idx := 0; idx < len(lines); idx++ {
		line := lines[idx]
		lineNum := idx + 1
		trimmed := strings.TrimSpace(line)

		if !strings.HasPrefix(trimmed, "//") && !strings.HasPrefix(trimmed, "*") {
			if m := javaClassRegex.FindStringSubmatch(line); len(m) > 1 {
				currentClass = m[1]
				classDepth = braceDepth
			} else if m := javaMethodRegex.FindStringSubmatch(line); len(m) > 1 {
				currentMethod = m[1]
				methodDepth = braceDepth
			}
		}

		if len(javaRules) > 0 && !strings.HasPrefix(trimmed, "//") {
			ruleMatched := false
			for _, cr := range javaRules {
				if matched, lvl, rawFmt, parts, params, endLine, _, pq := cr.MatchTextLine(lines, idx); matched {
					if endLine > lineNum {
						for k := idx; k < endLine; k++ {
							braceDepth = updateBraceDepth(lines[k], braceDepth)
						}
						idx = endLine - 1
					} else {
						braceDepth = updateBraceDepth(line, braceDepth)
					}
					sym := currentMethod
					if sym == "" {
						sym = "unknown"
					} else if currentClass != "" {
						sym = currentClass + "." + sym
					}
					sites = append(sites, LogSite{
						RepoID:           repoID,
						Commit:           commit,
						Path:             relPath,
						Language:         "java",
						Symbol:           sym,
						StartLine:        lineNum,
						EndLine:          endLine,
						Level:            lvl,
						RawFormat:        rawFmt,
						TemplateParts:    parts,
						Parameters:       params,
						ParseQuality:     pq,
						EnclosingSnippet: buildSnippetWindow(lines, lineNum, endLine, 5),
					})
					ruleMatched = true
					break
				}
			}
			if ruleMatched {
				if currentMethod != "" && braceDepth <= methodDepth {
					currentMethod = ""
					methodDepth = -1
				}
				if currentClass != "" && braceDepth <= classDepth {
					currentClass = ""
					classDepth = -1
				}
				continue
			}
		}

		if !overrideBuiltin {
			if m := javaLogRegex.FindStringSubmatch(line); len(m) >= 3 && !strings.HasPrefix(trimmed, "//") {
				level := normalizeLogLevel(m[1])
				combined, endLine := collectBalancedCall(lines, idx, '(', ')')
				if endLine > lineNum {
					for k := idx; k < endLine; k++ {
						braceDepth = updateBraceDepth(lines[k], braceDepth)
					}
					idx = endLine - 1
				} else {
					braceDepth = updateBraceDepth(line, braceDepth)
				}

				callMatch := javaLogRegex.FindStringSubmatch(combined)
				if len(callMatch) >= 3 {
					argText := strings.TrimSpace(callMatch[2])
					if last := strings.LastIndex(argText, ")"); last >= 0 {
						argText = strings.TrimSpace(argText[:last])
					}

					rawFmt, _, restArgs := extractFirstStringLiteral(argText, false)
					var parts []card.TemplatePart
					var params []string
					if rawFmt == "" {
						var dynParams []string
						rawFmt, parts, dynParams, _ = ResolveDynamicTextExpr(argText, nil)
						params = append(params, dynParams...)
					}
					if rawFmt != "" {
						if len(parts) == 0 {
							if strings.Contains(rawFmt, "{}") {
								parts, _ = parseBraceTemplate(rawFmt)
							} else if strings.Contains(rawFmt, "%") {
								parts = parsePrintfTemplate(rawFmt)
							} else {
								parts = []card.TemplatePart{{Type: "literal", Value: rawFmt}}
							}
						}
						if restArgs != "" {
							params = append(params, splitTopLevelArgs(restArgs)...)
						}
						sym := currentMethod
						if sym == "" {
							sym = "unknown"
						} else if currentClass != "" {
							sym = currentClass + "." + sym
						}

						snip := buildSnippetWindow(lines, lineNum, endLine, 5)
						sites = append(sites, LogSite{
							RepoID:           repoID,
							Commit:           commit,
							Path:             relPath,
							Language:         "java",
							Symbol:           sym,
							SymbolAliases:    DeriveSymbolAliases(sym),
							StartLine:        lineNum,
							EndLine:          endLine,
							Level:            level,
							RawFormat:        rawFmt,
							AnchorPhrases:    ExtractAnchorPhrases(parts),
							TemplateParts:    parts,
							Parameters:       params,
							ErrorCodes:       ExtractErrorCodes(params, strings.Split(snip, "\n")),
							ParseQuality:     "partial_ast",
							EnclosingSnippet: snip,
						})
					}
				}
			} else {
				braceDepth = updateBraceDepth(line, braceDepth)
			}
		} else {
			braceDepth = updateBraceDepth(line, braceDepth)
		}

		if currentMethod != "" && braceDepth <= methodDepth {
			currentMethod = ""
			methodDepth = -1
		}
		if currentClass != "" && braceDepth <= classDepth {
			currentClass = ""
			classDepth = -1
		}
	}

	return sites, nil
}

func normalizeLogLevel(raw string) string {
	switch strings.ToUpper(raw) {
	case "ERROR", "CRITICAL", "FATAL", "EXCEPTION":
		if strings.ToUpper(raw) == "CRITICAL" || strings.ToUpper(raw) == "FATAL" {
			return "FATAL"
		}
		return "ERROR"
	case "WARN", "WARNING":
		return "WARN"
	case "DEBUG", "TRACE":
		return "DEBUG"
	default:
		return "INFO"
	}
}

func countLeadingSpaces(line string) int {
	n := 0
	for _, ch := range line {
		if ch == ' ' {
			n++
		} else if ch == '\t' {
			n += 4
		} else {
			break
		}
	}
	return n
}

func resolvePythonSymbol(stack []pyScope) string {
	var clsName, fnName string
	for _, s := range stack {
		if s.isCls {
			clsName = s.name
		} else {
			fnName = s.name
		}
	}
	if clsName != "" && fnName != "" {
		return clsName + "." + fnName
	}
	if fnName != "" {
		return fnName
	}
	if clsName != "" {
		return clsName
	}
	return "module"
}

func collectBalancedCall(lines []string, startIdx int, openCh, closeCh byte) (string, int) {
	var sb strings.Builder
	depth := 0
	started := false
	inQuote := byte(0)
	escaped := false

	endIdx := startIdx
	for i := startIdx; i < len(lines) && i < startIdx+8; i++ {
		if i > startIdx {
			sb.WriteByte(' ')
		}
		trimmed := strings.TrimSpace(lines[i])
		sb.WriteString(trimmed)
		endIdx = i

		for j := 0; j < len(lines[i]); j++ {
			ch := lines[i][j]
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

func extractFirstStringLiteral(argText string, allowSingleQuote bool) (literal string, isFString bool, rest string) {
	argText = strings.TrimSpace(argText)
	if argText == "" {
		return "", false, ""
	}
	if allowSingleQuote {
		if m := pyStrLitRegex.FindStringSubmatchIndex(argText); len(m) >= 4 {
			prefix := strings.ToLower(argText[m[0]:m[2]])
			isF := strings.Contains(prefix, "f")
			quoted := argText[m[2]:m[3]]
			unquoted := quoted[1 : len(quoted)-1]
			remainder := strings.TrimSpace(argText[m[1]:])
			remainder = strings.TrimPrefix(remainder, ",")
			return unquoted, isF, strings.TrimSpace(remainder)
		}
		return "", false, ""
	}

	if strings.HasPrefix(argText, "\"") {
		escaped := false
		for i := 1; i < len(argText); i++ {
			if escaped {
				escaped = false
				continue
			}
			if argText[i] == '\\' {
				escaped = true
				continue
			}
			if argText[i] == '"' {
				unquoted := argText[1:i]
				remainder := strings.TrimSpace(argText[i+1:])
				remainder = strings.TrimPrefix(remainder, ",")
				return unquoted, false, strings.TrimSpace(remainder)
			}
		}
	}
	return "", false, ""
}

func parseBraceTemplate(format string) ([]card.TemplatePart, []string) {
	indices := bracePlaceholderRegex.FindAllStringIndex(format, -1)
	if len(indices) == 0 {
		return []card.TemplatePart{{Type: "literal", Value: format}}, nil
	}

	var parts []card.TemplatePart
	var exprs []string
	last := 0
	for _, idx := range indices {
		if idx[0] > last {
			parts = append(parts, card.TemplatePart{
				Type:  "literal",
				Value: format[last:idx[0]],
			})
		}
		spec := format[idx[0]:idx[1]]
		parts = append(parts, card.TemplatePart{
			Type:      "placeholder",
			Value:     spec,
			Specifier: spec,
		})
		inner := strings.TrimSpace(spec[1 : len(spec)-1])
		if inner != "" && !strings.HasPrefix(inner, ":") {
			exprs = append(exprs, inner)
		}
		last = idx[1]
	}
	if last < len(format) {
		parts = append(parts, card.TemplatePart{
			Type:  "literal",
			Value: format[last:],
		})
	}
	return parts, exprs
}

func splitTopLevelArgs(argStr string) []string {
	var out []string
	var cur strings.Builder
	depth := 0
	inQuote := byte(0)
	escaped := false

	for i := 0; i < len(argStr); i++ {
		ch := argStr[i]
		if escaped {
			cur.WriteByte(ch)
			escaped = false
			continue
		}
		if inQuote != 0 {
			cur.WriteByte(ch)
			if ch == '\\' {
				escaped = true
			} else if ch == inQuote {
				inQuote = 0
			}
			continue
		}
		if ch == '"' || ch == '\'' {
			inQuote = ch
			cur.WriteByte(ch)
			continue
		}
		if ch == '(' || ch == '[' || ch == '{' {
			depth++
		} else if (ch == ')' || ch == ']' || ch == '}') && depth > 0 {
			depth--
		} else if ch == ',' && depth == 0 {
			if s := strings.TrimSpace(cur.String()); s != "" {
				out = append(out, s)
			}
			cur.Reset()
			continue
		}
		cur.WriteByte(ch)
	}
	if s := strings.TrimSpace(cur.String()); s != "" {
		out = append(out, s)
	}
	return out
}

func updateBraceDepth(line string, depth int) int {
	inQuote := byte(0)
	escaped := false
	for i := 0; i < len(line); i++ {
		ch := line[i]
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
		if ch == '/' && i+1 < len(line) && line[i+1] == '/' {
			break
		}
		if ch == '"' || ch == '\'' {
			inQuote = ch
			continue
		}
		if ch == '{' {
			depth++
		} else if ch == '}' && depth > 0 {
			depth--
		}
	}
	return depth
}

func buildSnippetWindow(lines []string, startLine, endLine, pad int) string {
	s := startLine - pad
	if s < 1 {
		s = 1
	}
	e := endLine + pad
	if e > len(lines) {
		e = len(lines)
	}
	return strings.Join(lines[s-1:e], "\n")
}
