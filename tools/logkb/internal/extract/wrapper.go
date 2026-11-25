package extract

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"regexp"
	"strconv"
	"strings"
)

// WrapperDef represents a logging helper/wrapper function that assembles prefixes or context fields.
type WrapperDef struct {
	Name           string   `json:"name"`
	Language       string   `json:"language"`
	File           string   `json:"file"`
	StartLine      int      `json:"start_line"`
	EndLine        int      `json:"end_line"`
	Body           string   `json:"body"`
	PrefixFormat   string   `json:"prefix_format,omitempty"`
	SuffixFormat   string   `json:"suffix_format,omitempty"`
	InjectedFields []string `json:"injected_fields,omitempty"`
}

// WrapperRegistry indexes logging wrapper functions across Go and C/C++ files.
type WrapperRegistry struct {
	Wrappers map[string]*WrapperDef
}

// NewWrapperRegistry creates an empty WrapperRegistry.
func NewWrapperRegistry() *WrapperRegistry {
	return &WrapperRegistry{
		Wrappers: make(map[string]*WrapperDef),
	}
}

var (
	reWrapperPrintf = regexp.MustCompile(`\b(?:v?snprintf|v?fprintf|printf|fmt\.Sprintf)\s*\(([^;]+)`)
	reContextField  = []struct {
		field string
		re    *regexp.Regexp
	}{
		{"func", regexp.MustCompile(`\b(__func__|__FUNCTION__|__PRETTY_FUNCTION__|funcName|caller)\b`)},
		{"tid", regexp.MustCompile(`\b(gettid|pthread_self|GetCurrentThreadId|tid|thread_id)\b`)},
		{"trace_id", regexp.MustCompile(`\b(trace_?id|traceID|TraceID)\b`)},
		{"node_id", regexp.MustCompile(`\b(node_?id|nodeID|NodeID)\b`)},
		{"line", regexp.MustCompile(`\b(__LINE__|line)\b`)},
	}
)

// ScanFile scans a Go or C/C++ file for logging wrapper functions.
func (w *WrapperRegistry) ScanFile(relPath, fullPath, lang string) error {
	data, err := os.ReadFile(fullPath)
	if err != nil {
		return err
	}
	w.ScanContent(relPath, lang, string(data))
	return nil
}

// ScanContent extracts logging wrapper definitions from source code.
func (w *WrapperRegistry) ScanContent(relPath, lang, content string) {
	switch strings.ToLower(lang) {
	case "go":
		w.scanGoWrappers(relPath, content)
	case "cpp", "c":
		w.scanCppWrappers(relPath, content)
	}
}

// Lookup finds a WrapperDef by exact or short name.
func (w *WrapperRegistry) Lookup(name string) (*WrapperDef, bool) {
	if w == nil || name == "" {
		return nil, false
	}
	if def, ok := w.Wrappers[name]; ok {
		return def, true
	}
	if idx := strings.LastIndex(name, "."); idx >= 0 {
		if def, ok := w.Wrappers[name[idx+1:]]; ok {
			return def, true
		}
	}
	if idx := strings.LastIndex(name, "::"); idx >= 0 {
		if def, ok := w.Wrappers[name[idx+2:]]; ok {
			return def, true
		}
	}
	return nil, false
}

func (w *WrapperRegistry) scanGoWrappers(relPath, content string) {
	fset := token.NewFileSet()
	node, err := parser.ParseFile(fset, relPath, content, 0)
	if err != nil {
		return
	}
	lines := strings.Split(content, "\n")
	for _, decl := range node.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		name := fn.Name.Name
		if !isLikelyWrapperName(name) {
			continue
		}
		sLine := fset.Position(fn.Pos()).Line
		eLine := fset.Position(fn.End()).Line
		if sLine < 1 || eLine > len(lines) || sLine > eLine {
			continue
		}
		body := strings.Join(lines[sLine-1:eLine], "\n")
		prefix, injected := analyzeWrapperBody(body)
		if prefix == "" && len(injected) == 0 {
			continue
		}
		w.Wrappers[name] = &WrapperDef{
			Name:           name,
			Language:       "go",
			File:           relPath,
			StartLine:      sLine,
			EndLine:        eLine,
			Body:           body,
			PrefixFormat:   prefix,
			InjectedFields: injected,
		}
	}
}

func (w *WrapperRegistry) scanCppWrappers(relPath, content string) {
	lines := strings.Split(content, "\n")
	tracker := &cppScopeTracker{}
	funcStart := make(map[string]int)

	for i, line := range lines {
		prevFunc := tracker.CurrentFunction()
		tracker.FeedLine(line)
		curFunc := tracker.CurrentFunction()

		if curFunc != "" && prevFunc == "" {
			start := i + 1
			for back := 1; back <= 3 && start > 1; back++ {
				prev := strings.TrimSpace(lines[start-2])
				if prev == "" || strings.HasSuffix(prev, ";") || strings.HasSuffix(prev, "}") || strings.HasPrefix(prev, "#") {
					break
				}
				start--
			}
			funcStart[curFunc] = start
		}
		if prevFunc != "" && curFunc == "" {
			sLine := funcStart[prevFunc]
			eLine := i + 1
			if sLine >= 1 && eLine <= len(lines) && sLine <= eLine {
				body := strings.Join(lines[sLine-1:eLine], "\n")
				if isLikelyWrapperName(prevFunc) || strings.Contains(body, "va_list") || strings.Contains(body, "vsnprintf") {
					prefix, injected := analyzeWrapperBody(body)
					if prefix != "" || len(injected) > 0 {
						w.Wrappers[prevFunc] = &WrapperDef{
							Name:           prevFunc,
							Language:       "cpp",
							File:           relPath,
							StartLine:      sLine,
							EndLine:        eLine,
							Body:           body,
							PrefixFormat:   prefix,
							InjectedFields: injected,
						}
					}
				}
			}
		}
	}
}

func isLikelyWrapperName(name string) bool {
	u := strings.ToUpper(name)
	return strings.Contains(u, "LOG") || strings.Contains(u, "TRACE") || strings.Contains(u, "DIAG")
}

func analyzeWrapperBody(body string) (prefixFmt string, injected []string) {
	seen := make(map[string]bool)
	for _, cf := range reContextField {
		if cf.re.MatchString(body) && !seen[cf.field] {
			seen[cf.field] = true
			injected = append(injected, cf.field)
		}
	}

	// Look for formatting calls like snprintf(buf, sizeof(buf), "[%s][tid:%ld] ", ...) or fmt.Sprintf("[node=%s] %s", ...)
	for _, m := range reWrapperPrintf.FindAllStringSubmatch(body, -1) {
		if len(m) < 2 {
			continue
		}
		args := splitTopLevelArgs(m[1])
		for _, a := range args {
			a = strings.TrimSpace(a)
			if strings.HasPrefix(a, `"`) {
				if uq, err := strconv.Unquote(a); err == nil && uq != "" {
					// If it ends with %s or space, it's a prefix template
					if strings.Contains(uq, "[") || strings.Contains(uq, "tid") || strings.Contains(uq, "node") || strings.Contains(uq, "trace") {
						prefixFmt = strings.TrimSuffix(uq, "%s")
						break
					}
				}
			}
		}
		if prefixFmt != "" {
			break
		}
	}
	return prefixFmt, injected
}
