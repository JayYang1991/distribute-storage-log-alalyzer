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
type GoASTExtractor struct{}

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

	ast.Inspect(node, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}

		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}

		pkgIdent, ok := sel.X.(*ast.Ident)
		if !ok {
			return true
		}

		pkgName := pkgIdent.Name
		fnName := sel.Sel.Name

		isLog := false
		level := "INFO"

		if pkgName == "log" || pkgName == "slog" {
			isLog = true
			switch strings.ToUpper(fnName) {
			case "ERROR", "ERRORF":
				level = "ERROR"
			case "WARN", "WARNF":
				level = "WARN"
			case "DEBUG", "DEBUGF":
				level = "DEBUG"
			default:
				level = "INFO"
			}
		}

		if !isLog {
			return true
		}

		startPos := fset.Position(call.Pos())
		endPos := fset.Position(call.End())

		rawFmt := ""
		var templateParts []card.TemplatePart
		var params []string
		fields := make(map[string]string)

		if len(call.Args) > 0 {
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

		sites = append(sites, LogSite{
			RepoID:           repoID,
			Commit:           commit,
			Path:             relPath,
			Language:         "go",
			Symbol:           fnName,
			StartLine:        startPos.Line,
			EndLine:          endPos.Line,
			ByteStart:        startPos.Offset,
			ByteEnd:          endPos.Offset,
			Level:            level,
			RawFormat:        rawFmt,
			TemplateParts:    templateParts,
			Parameters:       params,
			StructuredFields: fields,
			ParseQuality:     "full_ast",
			EnclosingSnippet: snippet,
		})

		return true
	})

	return sites, nil
}

// CppExtractor handles C/C++ log extraction using pattern parsing with fallback.
type CppExtractor struct{}

var (
	cppMacroRegex  = regexp.MustCompile(`(STORAGE_LOG|LOG)\s*\(\s*([A-Za-z0-9_]+)\s*,\s*"([^"]+)"`)
	cppStreamRegex = regexp.MustCompile(`LOG_STREAM\s*\(\s*([A-Za-z0-9_]+)\s*\)\s*<<\s*"([^"]+)"`)
)

func (c *CppExtractor) ExtractFile(repoID, commit, relPath, fullPath string) ([]LogSite, error) {
	content, err := os.ReadFile(fullPath)
	if err != nil {
		return nil, err
	}

	lines := strings.Split(string(content), "\n")
	var sites []LogSite

	for idx, line := range lines {
		lineNum := idx + 1

		if matches := cppMacroRegex.FindStringSubmatch(line); len(matches) > 3 {
			level := strings.ToUpper(matches[2])
			rawFmt := matches[3]
			parts := parsePrintfTemplate(rawFmt)

			sites = append(sites, LogSite{
				RepoID:           repoID,
				Commit:           commit,
				Path:             relPath,
				Language:         "cpp",
				Symbol:           "STORAGE_LOG",
				StartLine:        lineNum,
				EndLine:          lineNum,
				Level:            level,
				RawFormat:        rawFmt,
				TemplateParts:    parts,
				ParseQuality:     "partial_ast",
				EnclosingSnippet: line,
			})
		} else if matches := cppStreamRegex.FindStringSubmatch(line); len(matches) > 2 {
			level := strings.ToUpper(matches[1])
			rawFmt := matches[2]
			parts := []card.TemplatePart{{Type: "literal", Value: rawFmt}}

			sites = append(sites, LogSite{
				RepoID:           repoID,
				Commit:           commit,
				Path:             relPath,
				Language:         "cpp",
				Symbol:           "LOG_STREAM",
				StartLine:        lineNum,
				EndLine:          lineNum,
				Level:            level,
				RawFormat:        rawFmt,
				TemplateParts:    parts,
				ParseQuality:     "lexical_only",
				EnclosingSnippet: line,
			})
		}
	}

	return sites, nil
}

// GetExtractor returns an Extractor suitable for the given file extension.
func GetExtractor(filePath string) Extractor {
	ext := strings.ToLower(filepath.Ext(filePath))
	switch ext {
	case ".go":
		return &GoASTExtractor{}
	case ".cpp", ".cc", ".c", ".h", ".hpp":
		return &CppExtractor{}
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
