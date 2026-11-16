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
	StartLine        int                 `json:"start_line"`
	EndLine          int                 `json:"end_line"`
	ByteStart        int                 `json:"byte_start"`
	ByteEnd          int                 `json:"byte_end"`
	Level            string              `json:"level"`
	RawFormat        string              `json:"raw_format"`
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

// CppExtractor handles C/C++ log extraction using pattern parsing with fallback.
type CppExtractor struct {
	RuleSet *CompiledRuleSet
}

var (
	cppMacroRegex  = regexp.MustCompile(`(STORAGE_LOG|LOG)\s*\(\s*([A-Za-z0-9_]+)\s*,\s*"([^"]+)"`)
	cppStreamRegex = regexp.MustCompile(`LOG_STREAM\s*\(\s*([A-Za-z0-9_]+)\s*\)\s*<<\s*"([^"]+)"`)
	cppFuncDecl    = regexp.MustCompile(`^\s*(?:[A-Za-z0-9_:<>&*]+\s+)+([A-Za-z0-9_~:]+)\s*\([^;]*\)\s*(?:const)?\s*\{`)
)

func (c *CppExtractor) ExtractFile(repoID, commit, relPath, fullPath string) ([]LogSite, error) {
	content, err := os.ReadFile(fullPath)
	if err != nil {
		return nil, err
	}

	lines := strings.Split(string(content), "\n")
	var sites []LogSite

	currentFunc := ""
	braceDepth := 0
	cppRules := c.RuleSet.RulesForLanguage("cpp")
	overrideBuiltin := c.RuleSet.IsOverride()

	for idx := 0; idx < len(lines); idx++ {
		line := lines[idx]
		lineNum := idx + 1
		trimmed := strings.TrimSpace(line)

		// Track C++ function scope
		if fMatch := cppFuncDecl.FindStringSubmatch(line); len(fMatch) > 1 && braceDepth == 0 {
			currentFunc = fMatch[1]
		}
		for _, ch := range line {
			if ch == '{' {
				braceDepth++
			} else if ch == '}' {
				braceDepth--
				if braceDepth <= 0 {
					braceDepth = 0
					currentFunc = ""
				}
			}
		}

		if strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "/*") {
			continue
		}

		// Try user-configured rules first
		if len(cppRules) > 0 {
			ruleMatched := false
			for _, r := range cppRules {
				if matched, lvl, rawFmt, parts, params, endLine, combined, pq := r.MatchTextLine(lines, idx); matched {
					sym := "LOG"
					if len(r.Raw.Names) > 0 {
						sym = r.Raw.Names[0]
					}
					if currentFunc != "" {
						sym = currentFunc
					}
					sites = append(sites, LogSite{
						RepoID:           repoID,
						Commit:           commit,
						Path:             relPath,
						Language:         "cpp",
						Symbol:           sym,
						StartLine:        lineNum,
						EndLine:          endLine,
						Level:            lvl,
						RawFormat:        rawFmt,
						TemplateParts:    parts,
						Parameters:       params,
						ParseQuality:     pq,
						EnclosingSnippet: combined,
					})
					if endLine > lineNum {
						for k := idx + 1; k < endLine; k++ {
							braceDepth = updateBraceDepth(lines[k], braceDepth)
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

		// Support multi-line accumulation if a log invocation opens on this line
		combinedLine := line
		endLineNum := lineNum
		if (strings.Contains(line, "STORAGE_LOG") || strings.Contains(line, "LOG(") || strings.Contains(line, "LOG_STREAM")) &&
			!strings.Contains(line, ";") && idx+1 < len(lines) {
			for lookahead := idx + 1; lookahead < len(lines) && lookahead < idx+6; lookahead++ {
				combinedLine += " " + strings.TrimSpace(lines[lookahead])
				endLineNum = lookahead + 1
				if strings.Contains(lines[lookahead], ";") {
					idx = lookahead // advance outer index
					break
				}
			}
		}

		if matches := cppMacroRegex.FindStringSubmatch(combinedLine); len(matches) > 3 {
			level := strings.ToUpper(matches[2])
			rawFmt := matches[3]
			parts := parsePrintfTemplate(rawFmt)

			sym := "STORAGE_LOG"
			if currentFunc != "" {
				sym = currentFunc
			}

			sites = append(sites, LogSite{
				RepoID:           repoID,
				Commit:           commit,
				Path:             relPath,
				Language:         "cpp",
				Symbol:           sym,
				StartLine:        lineNum,
				EndLine:          endLineNum,
				Level:            level,
				RawFormat:        rawFmt,
				TemplateParts:    parts,
				ParseQuality:     "partial_ast",
				EnclosingSnippet: combinedLine,
			})
		} else if matches := cppStreamRegex.FindStringSubmatch(combinedLine); len(matches) > 2 {
			level := strings.ToUpper(matches[1])
			rawFmt := matches[2]
			parts := []card.TemplatePart{{Type: "literal", Value: rawFmt}}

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
				StartLine:        lineNum,
				EndLine:          endLineNum,
				Level:            level,
				RawFormat:        rawFmt,
				TemplateParts:    parts,
				ParseQuality:     "lexical_only",
				EnclosingSnippet: combinedLine,
			})
		}
	}

	return sites, nil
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
