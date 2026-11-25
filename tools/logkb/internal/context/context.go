package context

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/card"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/extract"
)

// ContextBundle gathers all relevant surrounding code evidence for a LogSite.
type ContextBundle struct {
	Site            extract.LogSite        `json:"site"`
	Evidence        []card.EvidenceItem    `json:"evidence"`
	Edges           []card.PropagationEdge `json:"edges"`
	OmittedEvidence []string               `json:"omitted_evidence"`
	EstimatedTokens int                    `json:"estimated_tokens"`
}

// RepoSymbolIndex caches repository-wide candidate source/header paths to avoid repeated WalkDir I/O.
type RepoSymbolIndex struct {
	CandidateFiles []string
}

// BuildRepoSymbolIndex scans repoRoot once for source and header files.
func BuildRepoSymbolIndex(repoRoot string) *RepoSymbolIndex {
	if repoRoot == "" {
		return nil
	}
	var files []string
	_ = filepath.WalkDir(repoRoot, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == "vendor" || name == "third_party" || name == "build" || name == "node_modules" || name == ".test-artifacts" {
				return filepath.SkipDir
			}
			return nil
		}
		if len(files) >= 5000 {
			return filepath.SkipAll
		}
		if rel, rErr := filepath.Rel(repoRoot, path); rErr == nil {
			files = append(files, filepath.ToSlash(rel))
		}
		return nil
	})
	return &RepoSymbolIndex{CandidateFiles: files}
}

type BuilderOptions struct {
	MaxCallDepth int
	MaxSymbols   int
	MaxTokens    int
	SymbolIndex  *RepoSymbolIndex
}

// DefaultBuilderOptions returns standard budget limits as specified in Section 4.1.
func DefaultBuilderOptions() BuilderOptions {
	return BuilderOptions{
		MaxCallDepth: 2,
		MaxSymbols:   20,
		MaxTokens:    12000,
	}
}

// BuildContextBundle collects enclosing function, branch conditions, and caller/callee context.
func BuildContextBundle(site extract.LogSite, repoRoot string, opts BuilderOptions) (*ContextBundle, error) {
	bundle := &ContextBundle{
		Site:            site,
		Evidence:        make([]card.EvidenceItem, 0),
		Edges:           make([]card.PropagationEdge, 0),
		OmittedEvidence: make([]string, 0),
	}

	fullPath := filepath.Join(repoRoot, site.Path)
	content, err := os.ReadFile(fullPath)
	if err != nil {
		return nil, fmt.Errorf("failed to read source file %s: %w", site.Path, err)
	}

	lines := strings.Split(string(content), "\n")

	// 1. Determine function boundaries (AST-based for Go, line-based fallback for others)
	fnStart := site.StartLine - 10
	if fnStart < 1 {
		fnStart = 1
	}
	fnEnd := site.EndLine + 10
	if fnEnd > len(lines) {
		fnEnd = len(lines)
	}

	var goAstFile *ast.File
	var goFset *token.FileSet
	switch site.Language {
	case "go":
		goFset = token.NewFileSet()
		if f, pErr := parser.ParseFile(goFset, fullPath, content, parser.ParseComments); pErr == nil {
			goAstFile = f
			for _, decl := range f.Decls {
				if fn, ok := decl.(*ast.FuncDecl); ok {
					sPos := goFset.Position(fn.Pos()).Line
					ePos := goFset.Position(fn.End()).Line
					if site.StartLine >= sPos && site.EndLine <= ePos {
						fnStart = sPos
						fnEnd = ePos
						break
					}
				}
			}
		}
	case "python":
		if sLine, eLine, ok := findPythonFuncBounds(lines, site.StartLine); ok {
			fnStart = sLine
			fnEnd = eLine
		}
	case "rust", "java", "cpp":
		if sLine, eLine, ok := findBraceFuncBounds(lines, site.StartLine); ok {
			fnStart = sLine
			fnEnd = eLine
		}
	}

	snippet := strings.Join(lines[fnStart-1:fnEnd], "\n")
	if len(snippet) > card.MaxSnippetBytes {
		snippet = snippet[:card.MaxSnippetBytes]
	}

	h := sha256.Sum256([]byte(snippet))
	evID1 := fmt.Sprintf("ev-func-%s-%d", filepath.Base(site.Path), site.StartLine)

	bundle.Evidence = append(bundle.Evidence, card.EvidenceItem{
		EvidenceID:   evID1,
		RepoID:       site.RepoID,
		Commit:       site.Commit,
		Path:         site.Path,
		Symbol:       site.Symbol,
		LineStart:    fnStart,
		LineEnd:      fnEnd,
		Snippet:      snippet,
		SnippetSHA:   hex.EncodeToString(h[:]),
		EvidenceType: "enclosing_function",
	})

	// 1b. Attach macro definition evidence when log site expands a known macro
	if site.MacroDef != nil && site.MacroDef.Body != "" {
		macroParams := strings.Join(site.MacroDef.Params, ", ")
		if site.MacroDef.Variadic {
			if macroParams != "" {
				macroParams += ", ..."
			} else {
				macroParams = "..."
			}
		}
		macroSnippet := fmt.Sprintf("#define %s(%s) %s", site.MacroDef.Name, macroParams, site.MacroDef.Body)
		if len(macroSnippet) > card.MaxSnippetBytes {
			macroSnippet = macroSnippet[:card.MaxSnippetBytes]
		}
		mh := sha256.Sum256([]byte(macroSnippet))
		macroPath := site.MacroDef.File
		if macroPath == "" {
			macroPath = site.Path
		}
		bundle.Evidence = append(bundle.Evidence, card.EvidenceItem{
			EvidenceID:   fmt.Sprintf("ev-macro-%s-%d", site.MacroDef.Name, site.StartLine),
			RepoID:       site.RepoID,
			Commit:       site.Commit,
			Path:         macroPath,
			Symbol:       site.MacroDef.Name,
			LineStart:    site.MacroDef.StartLine,
			LineEnd:      site.MacroDef.EndLine,
			Snippet:      macroSnippet,
			SnippetSHA:   hex.EncodeToString(mh[:]),
			EvidenceType: "macro_definition",
		})
	}

	// 1c. Attach log wrapper function definition evidence when available
	if site.WrapperDef != nil && site.WrapperDef.Body != "" {
		wSnippet := site.WrapperDef.Body
		if len(wSnippet) > card.MaxSnippetBytes {
			wSnippet = wSnippet[:card.MaxSnippetBytes]
		}
		wh := sha256.Sum256([]byte(wSnippet))
		wPath := site.WrapperDef.File
		if wPath == "" {
			wPath = site.Path
		}
		bundle.Evidence = append(bundle.Evidence, card.EvidenceItem{
			EvidenceID:   fmt.Sprintf("ev-wrapper-%s-%d", site.WrapperDef.Name, site.StartLine),
			RepoID:       site.RepoID,
			Commit:       site.Commit,
			Path:         wPath,
			Symbol:       site.WrapperDef.Name,
			LineStart:    site.WrapperDef.StartLine,
			LineEnd:      site.WrapperDef.EndLine,
			Snippet:      wSnippet,
			SnippetSHA:   hex.EncodeToString(wh[:]),
			EvidenceType: "log_wrapper",
		})
	}

	// 2. Branch condition & Callee evidence (for Go AST)
	if site.Language == "go" && goAstFile != nil && goFset != nil {
		calleeNames := make(map[string]bool)

		ast.Inspect(goAstFile, func(n ast.Node) bool {
			if ifStmt, ok := n.(*ast.IfStmt); ok {
				ifPos := goFset.Position(ifStmt.Pos())
				ifEnd := goFset.Position(ifStmt.End())
				// Check if log site is inside this if-statement
				if site.StartLine >= ifPos.Line && site.EndLine <= ifEnd.Line {
					condPos := goFset.Position(ifStmt.Cond.Pos())
					condEnd := goFset.Position(ifStmt.Cond.End())
					condSnippet := string(content[condPos.Offset:condEnd.Offset])

					// Collect callees in the init statement or condition (e.g., err := writeToDisk(...))
					if ifStmt.Init != nil {
						initPos := goFset.Position(ifStmt.Init.Pos())
						initEnd := goFset.Position(ifStmt.Init.End())
						condSnippet = string(content[initPos.Offset:initEnd.Offset]) + "; " + condSnippet
						ast.Inspect(ifStmt.Init, func(initN ast.Node) bool {
							if call, ok := initN.(*ast.CallExpr); ok {
								if ident, ok := call.Fun.(*ast.Ident); ok {
									calleeNames[ident.Name] = true
								}
							}
							return true
						})
					}

					condHash := sha256.Sum256([]byte(condSnippet))
					evID2 := fmt.Sprintf("ev-branch-%s-%d", filepath.Base(site.Path), ifPos.Line)

					bundle.Evidence = append(bundle.Evidence, card.EvidenceItem{
						EvidenceID:   evID2,
						RepoID:       site.RepoID,
						Commit:       site.Commit,
						Path:         site.Path,
						Symbol:       site.Symbol,
						LineStart:    ifPos.Line,
						LineEnd:      ifPos.Line,
						Snippet:      condSnippet,
						SnippetSHA:   hex.EncodeToString(condHash[:]),
						EvidenceType: "branch_condition",
					})

					bundle.Edges = append(bundle.Edges, card.PropagationEdge{
						FromEvidenceID: evID2,
						ToEvidenceID:   evID1,
						RelationType:   "returns_error_from",
						Description:    fmt.Sprintf("Branch condition [%s] triggers log invocation", condSnippet),
					})
				}
			}
			return true
		})

		// Find callee function definitions within the same file if any
		for _, decl := range goAstFile.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && calleeNames[fn.Name.Name] {
				calleeStart := goFset.Position(fn.Pos()).Line
				calleeEnd := goFset.Position(fn.End()).Line
				calleeSnippet := strings.Join(lines[calleeStart-1:calleeEnd], "\n")
				if len(calleeSnippet) > card.MaxSnippetBytes {
					calleeSnippet = calleeSnippet[:card.MaxSnippetBytes]
				}
				calleeHash := sha256.Sum256([]byte(calleeSnippet))
				calleeEvID := fmt.Sprintf("ev-callee-%s-%d", filepath.Base(site.Path), calleeStart)

				bundle.Evidence = append(bundle.Evidence, card.EvidenceItem{
					EvidenceID:   calleeEvID,
					RepoID:       site.RepoID,
					Commit:       site.Commit,
					Path:         site.Path,
					Symbol:       fn.Name.Name,
					LineStart:    calleeStart,
					LineEnd:      calleeEnd,
					Snippet:      calleeSnippet,
					SnippetSHA:   hex.EncodeToString(calleeHash[:]),
					EvidenceType: "callee_function",
				})

				bundle.Edges = append(bundle.Edges, card.PropagationEdge{
					FromEvidenceID: calleeEvID,
					ToEvidenceID:   evID1,
					RelationType:   "calls",
					Description:    fmt.Sprintf("Direct callee [%s] called in error branch", fn.Name.Name),
				})
			}
		}
	} else if site.Language != "go" {
		// Non-Go branch condition extraction (C/C++, Rust, Java, Python)
		if condSnippet, condLine, ok := findEnclosingBranchCond(lines, fnStart, site.StartLine); ok {
			condHash := sha256.Sum256([]byte(condSnippet))
			evIDBranch := fmt.Sprintf("ev-branch-%s-%d", filepath.Base(site.Path), condLine)
			bundle.Evidence = append(bundle.Evidence, card.EvidenceItem{
				EvidenceID:   evIDBranch,
				RepoID:       site.RepoID,
				Commit:       site.Commit,
				Path:         site.Path,
				Symbol:       site.Symbol,
				LineStart:    condLine,
				LineEnd:      condLine,
				Snippet:      condSnippet,
				SnippetSHA:   hex.EncodeToString(condHash[:]),
				EvidenceType: "branch_condition",
			})
			bundle.Edges = append(bundle.Edges, card.PropagationEdge{
				FromEvidenceID: evIDBranch,
				ToEvidenceID:   evID1,
				RelationType:   "returns_error_from",
				Description:    fmt.Sprintf("Branch condition [%s] triggers log invocation", condSnippet),
			})
		}
	}

	// 3. Cross-file error code definition lookup (e.g. ERR_DISK_FULL in headers)
	if len(site.ErrorCodes) > 0 && repoRoot != "" {
		attachErrorCodeDefinitions(bundle, site, repoRoot, evID1, opts.SymbolIndex)
	}

	// 4. Non-Go callee function lookup (same file or same directory)
	if site.Language != "go" && repoRoot != "" {
		attachNonGoCalleeFunctions(bundle, site, lines, fnStart, repoRoot, evID1, opts.SymbolIndex)
	}

	// Token estimation: approx 1 token per 4 chars
	totalChars := 0
	for _, ev := range bundle.Evidence {
		totalChars += len(ev.Snippet)
	}
	bundle.EstimatedTokens = totalChars / 4

	return bundle, nil
}

func indentWidth(line string) int {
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

func findPythonFuncBounds(lines []string, targetLine int) (int, int, bool) {
	if targetLine < 1 || targetLine > len(lines) {
		return 0, 0, false
	}
	targetIndent := indentWidth(lines[targetLine-1])
	defIdx := -1
	defIndent := -1
	for i := targetLine - 1; i >= 0; i-- {
		trimmed := strings.TrimSpace(lines[i])
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		ind := indentWidth(lines[i])
		if ind < targetIndent && (strings.HasPrefix(trimmed, "def ") || strings.HasPrefix(trimmed, "async def ")) {
			defIdx = i
			defIndent = ind
			break
		}
	}
	if defIdx < 0 {
		return 0, 0, false
	}

	endIdx := defIdx
	for i := defIdx + 1; i < len(lines); i++ {
		trimmed := strings.TrimSpace(lines[i])
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if indentWidth(lines[i]) <= defIndent {
			break
		}
		endIdx = i
	}
	return defIdx + 1, endIdx + 1, true
}

func findBraceFuncBounds(lines []string, targetLine int) (int, int, bool) {
	if targetLine < 1 || targetLine > len(lines) {
		return 0, 0, false
	}
	// Walk backwards from targetLine to find the enclosing function's opening '{'
	// (skipping inner control-flow blocks like if/for/while/switch/catch/else).
	balance := 0
	openLineIdx := -1
	for i := targetLine - 1; i >= 0; i-- {
		line := lines[i]
		for j := len(line) - 1; j >= 0; j-- {
			if line[j] == '}' {
				balance++
			} else if line[j] == '{' {
				if balance == 0 {
					trimmed := strings.TrimSpace(line[:j])
					isInnerBlock := false
					for _, kw := range []string{"if", "else", "for", "while", "switch", "catch", "try", "do"} {
						if strings.HasPrefix(trimmed, kw+" ") || strings.HasPrefix(trimmed, kw+"(") || trimmed == kw || strings.HasPrefix(trimmed, "} else") {
							isInnerBlock = true
							break
						}
					}
					if !isInnerBlock {
						openLineIdx = i
						break
					}
					continue
				}
				balance--
			}
		}
		if openLineIdx >= 0 {
			break
		}
	}
	if openLineIdx < 0 {
		return 0, 0, false
	}

	// Walk forward from openLineIdx to find matching '}'
	depth := 0
	started := false
	for i := openLineIdx; i < len(lines); i++ {
		for j := 0; j < len(lines[i]); j++ {
			if lines[i][j] == '{' {
				depth++
				started = true
			} else if lines[i][j] == '}' && started {
				depth--
				if depth == 0 {
					sigStart := openLineIdx
					for back := 1; back <= 4 && sigStart > 0; back++ {
						prev := strings.TrimSpace(lines[sigStart-1])
						if prev == "" || strings.HasSuffix(prev, ";") || strings.HasSuffix(prev, "}") || strings.HasSuffix(prev, "{") || strings.HasPrefix(prev, "#") {
							break
						}
						sigStart--
					}
					return sigStart + 1, i + 1, true
				}
			}
		}
	}
	return 0, 0, false
}

var reIfBranchHeader = regexp.MustCompile(`^(?:\}\s*else\s+)?if\s*(\(.+\)|.+:)`)

func findEnclosingBranchCond(lines []string, fnStart, targetLine int) (string, int, bool) {
	if fnStart < 1 {
		fnStart = 1
	}
	balance := 0
	for i := targetLine - 2; i >= fnStart-1; i-- {
		line := lines[i]
		trimmed := strings.TrimSpace(line)
		for j := len(line) - 1; j >= 0; j-- {
			if line[j] == '}' {
				balance++
			} else if line[j] == '{' {
				if balance == 0 {
					if m := reIfBranchHeader.FindStringSubmatch(trimmed); len(m) > 1 {
						return strings.TrimSpace(m[1]), i + 1, true
					}
					return "", 0, false
				}
				balance--
			}
		}
		if strings.HasPrefix(trimmed, "if ") && strings.HasSuffix(trimmed, ":") {
			return strings.TrimSuffix(strings.TrimPrefix(trimmed, "if "), ":"), i + 1, true
		}
	}
	return "", 0, false
}

func collectCandidateFiles(repoRoot, priorityRelDir string, exts map[string]bool, symIdx *RepoSymbolIndex) []string {
	seen := make(map[string]bool)
	var files []string

	priorityAbs := filepath.Join(repoRoot, priorityRelDir)
	if entries, err := os.ReadDir(priorityAbs); err == nil {
		for _, ent := range entries {
			if ent.IsDir() {
				continue
			}
			if exts[strings.ToLower(filepath.Ext(ent.Name()))] {
				rel := filepath.ToSlash(filepath.Join(priorityRelDir, ent.Name()))
				if !seen[rel] {
					seen[rel] = true
					files = append(files, rel)
				}
			}
		}
	}

	if symIdx != nil {
		for _, rel := range symIdx.CandidateFiles {
			if exts[strings.ToLower(filepath.Ext(rel))] && !seen[rel] {
				seen[rel] = true
				files = append(files, rel)
			}
		}
		return files
	}

	_ = filepath.WalkDir(repoRoot, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == "vendor" || name == "third_party" || name == "build" || name == "node_modules" || name == ".test-artifacts" {
				return filepath.SkipDir
			}
			return nil
		}
		if len(files) >= 500 {
			return filepath.SkipAll
		}
		if !exts[strings.ToLower(filepath.Ext(d.Name()))] {
			return nil
		}
		if rel, rErr := filepath.Rel(repoRoot, path); rErr == nil {
			rel = filepath.ToSlash(rel)
			if !seen[rel] {
				seen[rel] = true
				files = append(files, rel)
			}
		}
		return nil
	})
	return files
}

func attachErrorCodeDefinitions(bundle *ContextBundle, site extract.LogSite, repoRoot, targetEvID string, symIdx *RepoSymbolIndex) {
	exts := map[string]bool{".h": true, ".hpp": true, ".hh": true, ".go": true, ".rs": true, ".c": true, ".cpp": true}
	relFiles := collectCandidateFiles(repoRoot, filepath.Dir(site.Path), exts, symIdx)
	if len(relFiles) == 0 {
		return
	}
	codePatterns := make(map[string]*regexp.Regexp, len(site.ErrorCodes))
	for _, code := range site.ErrorCodes {
		pat := fmt.Sprintf(`(?m)^.*(?:\b%s\s*=|#\s*define\s+%s\b|\bvar\s+%s\b).*$`,
			regexp.QuoteMeta(code), regexp.QuoteMeta(code), regexp.QuoteMeta(code))
		if re, err := regexp.Compile(pat); err == nil {
			codePatterns[code] = re
		}
	}
	if len(codePatterns) == 0 {
		return
	}

	found := make(map[string]bool)
	for _, relFile := range relFiles {
		if len(found) == len(codePatterns) {
			break
		}
		p := filepath.Join(repoRoot, filepath.FromSlash(relFile))
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		fileLines := strings.Split(string(data), "\n")
		for code, re := range codePatterns {
			if found[code] {
				continue
			}
			for li, l := range fileLines {
				if re.MatchString(l) {
					found[code] = true
					snip := strings.TrimSpace(l)
					h := sha256.Sum256([]byte(snip))
					evID := fmt.Sprintf("ev-errcode-%s-%d", code, li+1)
					bundle.Evidence = append(bundle.Evidence, card.EvidenceItem{
						EvidenceID:   evID,
						RepoID:       site.RepoID,
						Commit:       site.Commit,
						Path:         relFile,
						Symbol:       code,
						LineStart:    li + 1,
						LineEnd:      li + 1,
						Snippet:      snip,
						SnippetSHA:   hex.EncodeToString(h[:]),
						EvidenceType: "error_code_definition",
					})
					bundle.Edges = append(bundle.Edges, card.PropagationEdge{
						FromEvidenceID: evID,
						ToEvidenceID:   targetEvID,
						RelationType:   "uses_constant",
						Description:    fmt.Sprintf("Uses error code %s defined in %s:%d", code, relFile, li+1),
					})
					break
				}
			}
		}
	}
}

var reNonGoCallIdent = regexp.MustCompile(`\b([A-Za-z_][A-Za-z0-9_]*)\s*\(`)

func attachNonGoCalleeFunctions(bundle *ContextBundle, site extract.LogSite, siteLines []string, fnStart int, repoRoot, targetEvID string, symIdx *RepoSymbolIndex) {
	if fnStart < 1 {
		fnStart = 1
	}
	end := site.StartLine - 1
	if end >= len(siteLines) {
		end = len(siteLines) - 1
	}
	if end < fnStart-1 {
		return
	}

	skip := map[string]bool{
		"if": true, "for": true, "while": true, "switch": true, "catch": true,
		"return": true, "sizeof": true, site.MacroName: true, site.Symbol: true,
	}
	callees := make(map[string]bool)
	for i := fnStart - 1; i <= end; i++ {
		for _, m := range reNonGoCallIdent.FindAllStringSubmatch(siteLines[i], -1) {
			name := m[1]
			if !skip[name] && len(name) >= 3 {
				callees[name] = true
			}
		}
	}
	if len(callees) == 0 {
		return
	}

	exts := map[string]bool{".cpp": true, ".cc": true, ".c": true, ".h": true, ".hpp": true, ".rs": true, ".java": true, ".py": true}
	relFiles := collectCandidateFiles(repoRoot, filepath.Dir(site.Path), exts, symIdx)
	attached := 0
	for _, relFile := range relFiles {
		if attached >= 3 || len(callees) == 0 {
			break
		}
		p := filepath.Join(repoRoot, filepath.FromSlash(relFile))
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		fLines := strings.Split(string(data), "\n")
		for callee := range callees {
			if attached >= 3 {
				break
			}
			pat := regexp.MustCompile(`^\s*(?:[A-Za-z0-9_:<>&*\[\]]+\s+)+` + regexp.QuoteMeta(callee) + `\s*\([^;]*\)\s*(?:const|noexcept|override)?\s*\{`)
			for li, l := range fLines {
				if pat.MatchString(l) {
					_, endL, ok := findBraceFuncBounds(fLines, li+1)
					if !ok || endL <= li {
						endL = li + 10
						if endL > len(fLines) {
							endL = len(fLines)
						}
					}
					snip := strings.Join(fLines[li:endL], "\n")
					if len(snip) > card.MaxSnippetBytes {
						snip = snip[:card.MaxSnippetBytes]
					}
					h := sha256.Sum256([]byte(snip))
					evID := fmt.Sprintf("ev-callee-%s-%d", callee, li+1)
					bundle.Evidence = append(bundle.Evidence, card.EvidenceItem{
						EvidenceID:   evID,
						RepoID:       site.RepoID,
						Commit:       site.Commit,
						Path:         relFile,
						Symbol:       callee,
						LineStart:    li + 1,
						LineEnd:      endL,
						Snippet:      snip,
						SnippetSHA:   hex.EncodeToString(h[:]),
						EvidenceType: "callee_function",
					})
					bundle.Edges = append(bundle.Edges, card.PropagationEdge{
						FromEvidenceID: evID,
						ToEvidenceID:   targetEvID,
						RelationType:   "calls",
						Description:    fmt.Sprintf("Callee [%s] in %s:%d invoked before log site", callee, relFile, li+1),
					})
					delete(callees, callee)
					attached++
					break
				}
			}
		}
	}
}
