package extract

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/card"
)

// LogSite represents an extracted log invocation site from source code.
type LogSite struct {
	RepoID           string              `json:"repo_id"`
	Commit           string              `json:"commit"`
	Path             string              `json:"path"`
	Language         string              `json:"language"`
	Symbol           string              `json:"symbol"`
	SymbolAliases    []string            `json:"symbol_aliases,omitempty"`
	StartLine        int                 `json:"start_line"`
	EndLine          int                 `json:"end_line"`
	ByteStart        int                 `json:"byte_start"`
	ByteEnd          int                 `json:"byte_end"`
	Level            string              `json:"level"`
	RawFormat        string              `json:"raw_format"`
	EffectiveFormat  string              `json:"effective_format,omitempty"`
	MacroName        string              `json:"macro_name,omitempty"`
	InjectedFields   []string            `json:"injected_fields,omitempty"`
	MacroDef         *MacroDef           `json:"macro_def,omitempty"`
	TemplateParts    []card.TemplatePart `json:"template_parts"`
	Parameters       []string            `json:"parameters"`
	ErrorCodes       []string            `json:"error_codes"`
	StructuredFields map[string]string   `json:"structured_fields"`
	ParseQuality     string              `json:"parse_quality"` // full_ast, partial_ast, lexical_only
	EnclosingSnippet string              `json:"enclosing_snippet"`
}

// Extractor is the common interface for extracting log sites from a source file.
type Extractor interface {
	ExtractFile(repoID, commit, relPath, fullPath string) ([]LogSite, error)
}

// GoASTExtractor extracts log invocations using Go's official AST parser.
type GoASTExtractor struct {
	RuleSet *CompiledRuleSet
}

type funcRange struct {
	symbol    string
	startLine int
	endLine   int
}

func (g *GoASTExtractor) ExtractFile(repoID, commit, relPath, fullPath string) ([]LogSite, error) {
	content, err := os.ReadFile(fullPath)
	if err != nil {
		return nil, err
	}

	fset := token.NewFileSet()
	node, err := parser.ParseFile(fset, fullPath, content, parser.ParseComments)
	if err != nil {
		return nil, err
	}

	var sites []LogSite
	lines := strings.Split(string(content), "\n")

	// 1. Pre-scan all top-level functions to determine enclosing symbol scopes
	var funcRanges []funcRange
	for _, decl := range node.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok {
			sym := fn.Name.Name
			if fn.Recv != nil && len(fn.Recv.List) > 0 {
				recvType := ""
				switch t := fn.Recv.List[0].Type.(type) {
				case *ast.StarExpr:
					if ident, ok := t.X.(*ast.Ident); ok {
						recvType = "*" + ident.Name
					}
				case *ast.Ident:
					recvType = t.Name
				}
				if recvType != "" {
					sym = recvType + "." + sym
				}
			}
			fStart := fset.Position(fn.Pos()).Line
			fEnd := fset.Position(fn.End()).Line
			funcRanges = append(funcRanges, funcRange{
				symbol:    sym,
				startLine: fStart,
				endLine:   fEnd,
			})
		}
	}

	findEnclosingSymbol := func(line int, fallback string) string {
		for _, fr := range funcRanges {
			if line >= fr.startLine && line <= fr.endLine {
				return fr.symbol
			}
		}
		return fallback
	}

	goRules := g.RuleSet.RulesForLanguage("go")
	overrideBuiltin := g.RuleSet.IsOverride()

	ast.Inspect(node, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}

		fnName := ""
		pkgName := ""
		switch fun := call.Fun.(type) {
		case *ast.SelectorExpr:
			fnName = fun.Sel.Name
			if pkgIdent, ok := fun.X.(*ast.Ident); ok {
				pkgName = pkgIdent.Name
			} else if innerSel, ok := fun.X.(*ast.SelectorExpr); ok {
				pkgName = innerSel.Sel.Name
			} else if _, ok := fun.X.(*ast.CallExpr); ok {
				// e.g. zap.L().Error(...)
				pkgName = "logger"
			}
		case *ast.Ident:
			fnName = fun.Name
		default:
			return true
		}

		var matchedRule *CompiledRule
		var matchedGroups []string
		if len(goRules) > 0 {
			qualName := ""
			if pkgName != "" {
				qualName = pkgName + "." + fnName
			}
			for _, r := range goRules {
				if ok, groups := r.MatchesName(qualName, fnName); ok {
					matchedRule = r
					matchedGroups = groups
					break
				}
			}
		}

		isLog := false
		level := "INFO"
		rawFmt := ""
		var templateParts []card.TemplatePart
		var params []string
		fields := make(map[string]string)
		parseQuality := "full_ast"

		if matchedRule != nil {
			rawArgs := make([]string, 0, len(call.Args))
			for _, arg := range call.Args {
				argPos := fset.Position(arg.Pos())
				argEnd := fset.Position(arg.End())
				if argPos.Offset < len(content) && argEnd.Offset <= len(content) {
					rawArgs = append(rawArgs, string(content[argPos.Offset:argEnd.Offset]))
				} else {
					rawArgs = append(rawArgs, "")
				}
			}
			level = matchedRule.ResolveLevel(rawArgs, matchedGroups)
			var isLit bool
			rawFmt, templateParts, params, isLit = matchedRule.ExtractFormatAndParams(rawArgs)
			if rawFmt == "" {
				return true
			}
			if !isLit {
				parseQuality = "partial_ast"
			}
			isLog = true
		} else if !overrideBuiltin && pkgName != "" {
			upperFn := strings.ToUpper(fnName)
			lowerPkg := strings.ToLower(pkgName)

			isLoggerPkg := lowerPkg == "log" || lowerPkg == "slog" ||
				strings.Contains(lowerPkg, "log") || strings.Contains(lowerPkg, "console") ||
				strings.Contains(lowerPkg, "zap")

			isLogMethod := strings.HasPrefix(upperFn, "ERROR") ||
				strings.HasPrefix(upperFn, "WARN") ||
				strings.HasPrefix(upperFn, "DEBUG") ||
				strings.HasPrefix(upperFn, "INFO") ||
				strings.HasPrefix(upperFn, "FATAL") ||
				strings.HasPrefix(upperFn, "PANIC") ||
				strings.HasPrefix(upperFn, "PRINT")

			if isLoggerPkg || isLogMethod {
				switch {
				case strings.HasPrefix(upperFn, "ERROR"):
					level = "ERROR"
					isLog = true
				case strings.HasPrefix(upperFn, "WARN"):
					level = "WARN"
					isLog = true
				case strings.HasPrefix(upperFn, "DEBUG"):
					level = "DEBUG"
					isLog = true
				case strings.HasPrefix(upperFn, "FATAL") || strings.HasPrefix(upperFn, "PANIC"):
					level = "FATAL"
					isLog = true
				case strings.HasPrefix(upperFn, "INFO"):
					level = "INFO"
					isLog = true
				case isLoggerPkg && strings.HasPrefix(upperFn, "PRINT"):
					level = "INFO"
					isLog = true
				}
			}

			if isLog && len(call.Args) > 0 {
				if lit, ok := call.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
					strVal, _ := strconv.Unquote(lit.Value)
					rawFmt = strVal
					templateParts = parsePrintfTemplate(strVal)
				}
				for i := 1; i < len(call.Args); i++ {
					argPos := fset.Position(call.Args[i].Pos())
					argEnd := fset.Position(call.Args[i].End())
					if argPos.Offset < len(content) && argEnd.Offset <= len(content) {
						params = append(params, string(content[argPos.Offset:argEnd.Offset]))
					}
				}
			}
		}

		if !isLog {
			return true
		}

		startPos := fset.Position(call.Pos())
		endPos := fset.Position(call.End())

		// Enclosing function snippet
		snipStart := startPos.Line - 5
		if snipStart < 1 {
			snipStart = 1
		}
		snipEnd := endPos.Line + 5
		if snipEnd > len(lines) {
			snipEnd = len(lines)
		}
		snippet := strings.Join(lines[snipStart-1:snipEnd], "\n")

		enclosingSymbol := findEnclosingSymbol(startPos.Line, fnName)

		sites = append(sites, LogSite{
			RepoID:           repoID,
			Commit:           commit,
			Path:             relPath,
			Language:         "go",
			Symbol:           enclosingSymbol,
			SymbolAliases:    DeriveSymbolAliases(enclosingSymbol),
			StartLine:        startPos.Line,
			EndLine:          endPos.Line,
			ByteStart:        startPos.Offset,
			ByteEnd:          endPos.Offset,
			Level:            level,
			RawFormat:        rawFmt,
			TemplateParts:    templateParts,
			Parameters:       params,
			StructuredFields: fields,
			ParseQuality:     parseQuality,
			EnclosingSnippet: snippet,
		})

		return true
	})

	return sites, nil
}

// CppExtractor handles C/C++ log extraction using lexical scope tracking and macro expansion.
type CppExtractor struct {
	RuleSet *CompiledRuleSet
	Macros  *MacroRegistry
}

var (
	cppMacroRegex  = regexp.MustCompile(`(STORAGE_LOG|LOG)\s*\(\s*([A-Za-z0-9_]+)\s*,\s*"([^"]+)"`)
	cppStreamRegex = regexp.MustCompile(`LOG_STREAM\s*\(\s*([A-Za-z0-9_]+)\s*\)\s*<<\s*"([^"]+)"`)
	cppCallIdentRe = regexp.MustCompile(`\b([A-Za-z_][A-Za-z0-9_]*)\s*\(`)
)

func (c *CppExtractor) resolveMacros(relPath, content string) *MacroRegistry {
	var reg *MacroRegistry
	if c.Macros != nil {
		reg = c.Macros
	} else if c.RuleSet != nil && c.RuleSet.Macros != nil {
		reg = c.RuleSet.Macros
	} else {
		reg = NewMacroRegistry()
	}
	// Always scan the current file as well so file-local #define macros are captured.
	localReg := NewMacroRegistry()
	localReg.ScanContent(relPath, content)
	if len(localReg.Macros) > 0 && reg != nil {
		merged := NewMacroRegistry()
		for k, v := range reg.Macros {
			merged.Macros[k] = v
		}
		for k, v := range localReg.Macros {
			merged.Macros[k] = v
		}
		return merged
	}
	return reg
}

func (c *CppExtractor) ExtractFile(repoID, commit, relPath, fullPath string) ([]LogSite, error) {
	content, err := os.ReadFile(fullPath)
	if err != nil {
		return nil, err
	}

	contentStr := string(content)
	lines := strings.Split(contentStr, "\n")
	var sites []LogSite

	tracker := &cppScopeTracker{}
	macros := c.resolveMacros(relPath, contentStr)
	cppRules := c.RuleSet.RulesForLanguage("cpp")
	overrideBuiltin := c.RuleSet.IsOverride()

	for idx := 0; idx < len(lines); idx++ {
		line := lines[idx]
		lineNum := idx + 1
		trimmed := strings.TrimSpace(line)

		tracker.FeedLine(line)

		if trimmed == "" || strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "/*") || strings.HasPrefix(trimmed, "#") {
			continue
		}

		currentFunc := tracker.CurrentFunction()

		// Try user-configured rules first
		if len(cppRules) > 0 {
			ruleMatched := false
			for _, r := range cppRules {
				if matched, lvl, rawFmt, parts, params, endLine, combined, pq := r.MatchTextLine(lines, idx); matched {
					macroName := ""
					if r.CallRegex != nil {
						if cm := r.CallRegex.FindStringSubmatch(combined); len(cm) > 1 {
							macroName = cm[1]
						}
					}
					if macroName == "" && len(r.Raw.Names) > 0 {
						macroName = r.Raw.Names[0]
					}
					sym := macroName
					if sym == "" {
						sym = "LOG"
					}
					if currentFunc != "" {
						sym = currentFunc
					}

					effFmt, injected, mDef := macros.ExpandFormat(macroName, rawFmt)
					if r.Raw.MacroExpansion != nil {
						if r.Raw.MacroExpansion.PrefixTemplate != "" {
							effFmt = r.Raw.MacroExpansion.PrefixTemplate + rawFmt
						}
						if len(r.Raw.MacroExpansion.InjectedFields) > 0 {
							injected = append([]string(nil), r.Raw.MacroExpansion.InjectedFields...)
						}
					}

					sites = append(sites, LogSite{
						RepoID:           repoID,
						Commit:           commit,
						Path:             relPath,
						Language:         "cpp",
						Symbol:           sym,
						SymbolAliases:    DeriveSymbolAliases(sym),
						StartLine:        lineNum,
						EndLine:          endLine,
						Level:            lvl,
						RawFormat:        rawFmt,
						EffectiveFormat:  effFmt,
						MacroName:        macroName,
						InjectedFields:   injected,
						MacroDef:         mDef,
						TemplateParts:    parts,
						Parameters:       params,
						ParseQuality:     pq,
						EnclosingSnippet: combined,
					})
					if endLine > lineNum {
						for k := idx + 1; k < endLine; k++ {
							tracker.FeedLine(lines[k])
						}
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

		// Support multi-line accumulation if a built-in log invocation opens on this line
		combinedLine := line
		endLineNum := lineNum
		if (strings.Contains(line, "STORAGE_LOG") || strings.Contains(line, "LOG(") || strings.Contains(line, "LOG_STREAM")) &&
			!strings.Contains(line, ";") && idx+1 < len(lines) {
			for lookahead := idx + 1; lookahead < len(lines) && lookahead < idx+6; lookahead++ {
				tracker.FeedLine(lines[lookahead])
				combinedLine += " " + strings.TrimSpace(lines[lookahead])
				endLineNum = lookahead + 1
				if strings.Contains(lines[lookahead], ";") {
					idx = lookahead // advance outer index
					break
				}
			}
		}

		if matches := cppMacroRegex.FindStringSubmatch(combinedLine); len(matches) > 3 {
			macroName := matches[1]
			level := strings.ToUpper(matches[2])
			rawFmt := matches[3]
			parts := parsePrintfTemplate(rawFmt)
			effFmt, injected, mDef := macros.ExpandFormat(macroName, rawFmt)

			sym := macroName
			if currentFunc != "" {
				sym = currentFunc
			}

			sites = append(sites, LogSite{
				RepoID:           repoID,
				Commit:           commit,
				Path:             relPath,
				Language:         "cpp",
				Symbol:           sym,
				SymbolAliases:    DeriveSymbolAliases(sym),
				StartLine:        lineNum,
				EndLine:          endLineNum,
				Level:            level,
				RawFormat:        rawFmt,
				EffectiveFormat:  effFmt,
				MacroName:        macroName,
				InjectedFields:   injected,
				MacroDef:         mDef,
				TemplateParts:    parts,
				ParseQuality:     "partial_ast",
				EnclosingSnippet: combinedLine,
			})
		} else if matches := cppStreamRegex.FindStringSubmatch(combinedLine); len(matches) > 2 {
			level := strings.ToUpper(matches[1])
			rawFmt := matches[2]
			parts := []card.TemplatePart{{Type: "literal", Value: rawFmt}}
			effFmt, injected, mDef := macros.ExpandFormat("LOG_STREAM", rawFmt)

			sym := "LOG_STREAM"
			if currentFunc != "" {
				sym = currentFunc
			}

			sites = append(sites, LogSite{
				RepoID:           repoID,
				Commit:           commit,
				Path:             relPath,
				Language:         "cpp",
				Symbol:           sym,
				SymbolAliases:    DeriveSymbolAliases(sym),
				StartLine:        lineNum,
				EndLine:          endLineNum,
				Level:            level,
				RawFormat:        rawFmt,
				EffectiveFormat:  effFmt,
				MacroName:        "LOG_STREAM",
				InjectedFields:   injected,
				MacroDef:         mDef,
				TemplateParts:    parts,
				ParseQuality:     "lexical_only",
				EnclosingSnippet: combinedLine,
			})
		} else if matched, mName, lvl, rawFmt, parts, params, mEnd, mCombined := matchKnownCppMacro(lines, idx, macros); matched {
			effFmt, injected, mDef := macros.ExpandFormat(mName, rawFmt)
			sym := mName
			if currentFunc != "" {
				sym = currentFunc
			}
			sites = append(sites, LogSite{
				RepoID:           repoID,
				Commit:           commit,
				Path:             relPath,
				Language:         "cpp",
				Symbol:           sym,
				SymbolAliases:    DeriveSymbolAliases(sym),
				StartLine:        lineNum,
				EndLine:          mEnd,
				Level:            lvl,
				RawFormat:        rawFmt,
				EffectiveFormat:  effFmt,
				MacroName:        mName,
				InjectedFields:   injected,
				MacroDef:         mDef,
				TemplateParts:    parts,
				Parameters:       params,
				ParseQuality:     "partial_ast",
				EnclosingSnippet: mCombined,
			})
			if mEnd > lineNum {
				for k := idx + 1; k < mEnd; k++ {
					tracker.FeedLine(lines[k])
				}
				idx = mEnd - 1
			}
		}
	}

	return sites, nil
}

func matchKnownCppMacro(lines []string, idx int, macros *MacroRegistry) (matched bool, macroName, level, rawFmt string, parts []card.TemplatePart, params []string, endLine int, combined string) {
	if macros == nil || len(macros.Macros) == 0 {
		return false, "", "", "", nil, nil, 0, ""
	}
	line := lines[idx]
	locs := cppCallIdentRe.FindAllStringSubmatchIndex(line, -1)
	for _, loc := range locs {
		name := line[loc[2]:loc[3]]
		def, ok := macros.Lookup(name)
		if !ok {
			continue
		}
		combined, endLine = collectBalancedCallFromOffset(lines, idx, loc[1]-1, '(', ')')
		openIdx := strings.IndexByte(combined, '(')
		closeIdx := strings.LastIndexByte(combined, ')')
		if openIdx < 0 || closeIdx <= openIdx {
			continue
		}
		args := splitTopLevelArgs(combined[openIdx+1 : closeIdx])
		fmtIdx := -1
		for i, a := range args {
			if lit, ok := extractArgStringLiteral(a); ok {
				fmtIdx = i
				rawFmt = lit
				break
			}
		}
		if fmtIdx < 0 || rawFmt == "" {
			continue
		}
		for i := fmtIdx + 1; i < len(args); i++ {
			if p := strings.TrimSpace(args[i]); p != "" {
				params = append(params, p)
			}
		}
		level = def.InferredLevel
		if level == "" {
			level = "INFO"
		}
		parts = parseTemplateByStyle(rawFmt, "auto")
		return true, name, level, rawFmt, parts, params, endLine, combined
	}
	return false, "", "", "", nil, nil, 0, ""
}

// GetExtractor returns an Extractor suitable for the given file extension with default built-in rules.
func GetExtractor(filePath string) Extractor {
	return GetExtractorWithRules(filePath, nil)
}

// GetExtractorWithRules returns an Extractor configured with custom user log rules.
func GetExtractorWithRules(filePath string, ruleSet *CompiledRuleSet) Extractor {
	ext := strings.ToLower(filepath.Ext(filePath))
	switch ext {
	case ".go":
		return &GoASTExtractor{RuleSet: ruleSet}
	case ".cpp", ".cc", ".c", ".h", ".hpp", ".cxx":
		return &CppExtractor{RuleSet: ruleSet}
	case ".py":
		return &PythonExtractor{RuleSet: ruleSet}
	case ".rs":
		return &RustExtractor{RuleSet: ruleSet}
	case ".java":
		return &JavaExtractor{RuleSet: ruleSet}
	default:
		return nil
	}
}

func parsePrintfTemplate(format string) []card.TemplatePart {
	re := regexp.MustCompile(`(%[0-9\.\-\+]*[a-zA-Z%])`)
	indices := re.FindAllStringIndex(format, -1)
	if len(indices) == 0 {
		return []card.TemplatePart{{Type: "literal", Value: format}}
	}

	var parts []card.TemplatePart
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
		last = idx[1]
	}
	if last < len(format) {
		parts = append(parts, card.TemplatePart{
			Type:  "literal",
			Value: format[last:],
		})
	}
	return parts
}
