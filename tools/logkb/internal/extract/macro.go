package extract

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// MacroDef represents a parsed C/C++ #define log macro definition.
type MacroDef struct {
	Name           string   `json:"name"`
	Params         []string `json:"params,omitempty"`
	Variadic       bool     `json:"variadic,omitempty"`
	Body           string   `json:"body"`
	File           string   `json:"file"`
	StartLine      int      `json:"start_line"`
	EndLine        int      `json:"end_line"`
	PrefixFormat   string   `json:"prefix_format,omitempty"`
	SuffixFormat   string   `json:"suffix_format,omitempty"`
	InjectedFields []string `json:"injected_fields,omitempty"`
	InferredLevel  string   `json:"inferred_level,omitempty"`
}

// MacroRegistry stores parsed C/C++ log macro definitions and string constants across a repository.
type MacroRegistry struct {
	Macros       map[string]*MacroDef
	StringConsts map[string]string
}

// NewMacroRegistry creates an empty MacroRegistry.
func NewMacroRegistry() *MacroRegistry {
	return &MacroRegistry{
		Macros:       make(map[string]*MacroDef),
		StringConsts: make(map[string]string),
	}
}

var (
	reDefineMacro   = regexp.MustCompile(`^\s*#\s*define\s+([A-Za-z_][A-Za-z0-9_]*)\(([^)]*)\)\s*(.*)$`)
	reDefineStrCost = regexp.MustCompile(`^\s*#\s*define\s+([A-Za-z_][A-Za-z0-9_]*)\s+"((?:[^"\\]|\\.)*)"\s*$`)
	reCppStrConst   = regexp.MustCompile(`(?:static\s+)?(?:constexpr|const)\s+(?:const\s+)?(?:char\s*\*|char\s+[A-Za-z_][A-Za-z0-9_]*\[\]|std::string)\s+([A-Za-z_][A-Za-z0-9_]*)\s*(?:\[\])?\s*=\s*"((?:[^"\\]|\\.)*)"\s*;`)
	reStrLitToken   = regexp.MustCompile(`"((?:[^"\\]|\\.)*)"`)
)

// ScanFile reads a C/C++ source/header file and indexes log-like macro definitions.
func (r *MacroRegistry) ScanFile(relPath, fullPath string) error {
	data, err := os.ReadFile(fullPath)
	if err != nil {
		return err
	}
	r.ScanContent(relPath, string(data))
	return nil
}

// ScanContent parses #define function-like macros and string constants from file content.
func (r *MacroRegistry) ScanContent(relPath, content string) {
	for _, cm := range reCppStrConst.FindAllStringSubmatch(content, -1) {
		if len(cm) >= 3 {
			r.StringConsts[cm[1]] = cm[2]
		}
	}

	lines := strings.Split(content, "\n")
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "#") {
			continue
		}

		if sm := reDefineStrCost.FindStringSubmatch(trimmed); len(sm) >= 3 {
			r.StringConsts[sm[1]] = sm[2]
			continue
		}

		startLine := i + 1
		var full strings.Builder
		cur := line
		endLine := startLine
		for strings.HasSuffix(strings.TrimRight(cur, " \t\r"), "\\") && i+1 < len(lines) {
			noSlash := strings.TrimSuffix(strings.TrimRight(cur, " \t\r"), "\\")
			full.WriteString(noSlash)
			full.WriteByte(' ')
			i++
			endLine = i + 1
			cur = lines[i]
		}
		full.WriteString(cur)

		m := reDefineMacro.FindStringSubmatch(full.String())
		if len(m) < 4 {
			continue
		}
		name := m[1]
		rawParams := strings.TrimSpace(m[2])
		body := strings.TrimSpace(m[3])

		if !isLikelyLogMacro(name, body) {
			continue
		}

		var params []string
		variadic := false
		if rawParams != "" {
			for _, p := range strings.Split(rawParams, ",") {
				p = strings.TrimSpace(p)
				if p == "..." {
					variadic = true
					continue
				}
				if strings.HasSuffix(p, "...") {
					variadic = true
					p = strings.TrimSuffix(p, "...")
				}
				if p != "" {
					params = append(params, p)
				}
			}
		}

		prefixFmt, suffixFmt, injected := analyzeMacroBody(body, params)
		level := inferMacroLevel(name, body)

		newDef := &MacroDef{
			Name:           name,
			Params:         params,
			Variadic:       variadic,
			Body:           body,
			File:           relPath,
			StartLine:      startLine,
			EndLine:        endLine,
			PrefixFormat:   prefixFmt,
			SuffixFormat:   suffixFmt,
			InjectedFields: injected,
			InferredLevel:  level,
		}
		if existing, ok := r.Macros[name]; ok {
			// Preserve richer #ifdef variant if existing already has prefix/injected fields
			if existing.PrefixFormat != "" && newDef.PrefixFormat == "" {
				continue
			}
		}
		r.Macros[name] = newDef
	}
	r.ResolveNestedMacros()
}

// ResolveNestedMacros propagates prefix and injected fields through up to 3 levels of nested macros.
func (r *MacroRegistry) ResolveNestedMacros() {
	if r == nil || len(r.Macros) == 0 {
		return
	}
	for depth := 0; depth < 3; depth++ {
		changed := false
		for _, def := range r.Macros {
			locs := reMacroCallIdent.FindAllStringSubmatch(def.Body, -1)
			for _, loc := range locs {
				calleeName := loc[1]
				if calleeName == def.Name {
					continue
				}
				callee, ok := r.Macros[calleeName]
				if !ok {
					continue
				}
				if callee.PrefixFormat != "" && !strings.Contains(def.PrefixFormat, callee.PrefixFormat) {
					def.PrefixFormat = callee.PrefixFormat + def.PrefixFormat
					changed = true
				}
				if callee.SuffixFormat != "" && def.SuffixFormat == "" {
					def.SuffixFormat = callee.SuffixFormat
					changed = true
				}
				if def.InferredLevel == "" && callee.InferredLevel != "" {
					def.InferredLevel = callee.InferredLevel
					changed = true
				}
				if len(callee.InjectedFields) > 0 {
					merged := mergeUniqueStrings(callee.InjectedFields, def.InjectedFields)
					if len(merged) != len(def.InjectedFields) {
						def.InjectedFields = merged
						changed = true
					}
				}
			}
		}
		if !changed {
			break
		}
	}
}

var reMacroCallIdent = regexp.MustCompile(`\b([A-Za-z_][A-Za-z0-9_]*)\s*\(`)

// ResolveStringArg resolves adjacent string literals and known string constants (e.g. ERR_TAG " failed").
func (r *MacroRegistry) ResolveStringArg(arg string) (string, bool) {
	if lit, ok := extractArgStringLiteral(arg); ok {
		return lit, true
	}
	if r == nil || len(r.StringConsts) == 0 {
		return "", false
	}
	s := strings.TrimSpace(arg)
	if s == "" {
		return "", false
	}
	// Tokenize by whitespace outside quotes: each token must be either a string literal or a known StringConst
	var out strings.Builder
	matchedAny := false
	i := 0
	for i < len(s) {
		for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == '\n' || s[i] == '\r') {
			i++
		}
		if i >= len(s) {
			break
		}
		if s[i] == '"' {
			j := i + 1
			esc := false
			for j < len(s) {
				if esc {
					esc = false
					j++
					continue
				}
				if s[j] == '\\' {
					esc = true
					j++
					continue
				}
				if s[j] == '"' {
					break
				}
				j++
			}
			if j >= len(s) {
				return "", false
			}
			out.WriteString(s[i+1 : j])
			matchedAny = true
			i = j + 1
			continue
		}
		// Identifier token
		j := i
		for j < len(s) && (s[j] == '_' || (s[j] >= 'a' && s[j] <= 'z') || (s[j] >= 'A' && s[j] <= 'Z') || (s[j] >= '0' && s[j] <= '9')) {
			j++
		}
		if j == i {
			return "", false
		}
		ident := s[i:j]
		val, ok := r.StringConsts[ident]
		if !ok {
			return "", false
		}
		out.WriteString(val)
		matchedAny = true
		i = j
	}
	return out.String(), matchedAny
}

func mergeUniqueStrings(a, b []string) []string {
	seen := make(map[string]bool, len(a)+len(b))
	var out []string
	for _, s := range a {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	for _, s := range b {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// ExpandWithCompileCommands optionally preprocesses a C/C++ file using clang -E when
// compile_commands.json and clang are available on the host, returning ("", false) otherwise.
func ExpandWithCompileCommands(repoRoot, filePath string) (string, bool) {
	if repoRoot == "" || filePath == "" {
		return "", false
	}
	ccPath := filepath.Join(repoRoot, "compile_commands.json")
	raw, err := os.ReadFile(ccPath)
	if err != nil {
		return "", false
	}
	clangBin, err := exec.LookPath("clang")
	if err != nil {
		return "", false
	}
	var entries []struct {
		Directory string   `json:"directory"`
		File      string   `json:"file"`
		Command   string   `json:"command"`
		Arguments []string `json:"arguments"`
	}
	if err := json.Unmarshal(raw, &entries); err != nil {
		return "", false
	}
	absTarget, _ := filepath.Abs(filePath)
	for _, ent := range entries {
		if ent.File == filePath || ent.File == absTarget || filepath.Base(ent.File) == filepath.Base(filePath) {
			args := []string{"-E"}
			srcArgs := ent.Arguments
			if len(srcArgs) == 0 && ent.Command != "" {
				srcArgs = strings.Fields(ent.Command)
			}
			for _, a := range srcArgs {
				if strings.HasPrefix(a, "-I") || strings.HasPrefix(a, "-D") || strings.HasPrefix(a, "-std=") {
					args = append(args, a)
				}
			}
			args = append(args, filePath)
			cmd := exec.Command(clangBin, args...)
			if ent.Directory != "" {
				cmd.Dir = ent.Directory
			}
			out, err := cmd.Output()
			if err != nil {
				return "", false
			}
			return string(out), true
		}
	}
	return "", false
}

var reClangLineMarker = regexp.MustCompile(`^#\s+(\d+)\s+"([^"]+)"`)

// ParseClangPreprocessedForFile filters `clang -E` output to lines belonging to targetFile
// and builds a 0-indexed lineMap mapping each filtered line back to its original 1-based line number.
func ParseClangPreprocessedForFile(preprocessed, targetFile string) (string, []int) {
	targetBase := filepath.Base(targetFile)
	inTarget := true
	curOrigLine := 1
	var outLines []string
	var lineMap []int

	for _, rawLine := range strings.Split(preprocessed, "\n") {
		if m := reClangLineMarker.FindStringSubmatch(rawLine); len(m) >= 3 {
			ln, err := strconv.Atoi(m[1])
			if err == nil {
				curOrigLine = ln
			}
			file := m[2]
			inTarget = (file == targetFile || filepath.Base(file) == targetBase)
			continue
		}
		if strings.HasPrefix(strings.TrimSpace(rawLine), "#") {
			continue
		}
		if inTarget {
			outLines = append(outLines, rawLine)
			lineMap = append(lineMap, curOrigLine)
			curOrigLine++
		}
	}
	return strings.Join(outLines, "\n"), lineMap
}

// Lookup returns the MacroDef for a macro name if registered.
func (r *MacroRegistry) Lookup(name string) (*MacroDef, bool) {
	if r == nil {
		return nil, false
	}
	def, ok := r.Macros[name]
	return def, ok
}

// ExpandFormat combines a macro's implicit prefix/suffix with the call-site raw format.
func (r *MacroRegistry) ExpandFormat(macroName, rawFmt string) (effectiveFmt string, injected []string, def *MacroDef) {
	def, ok := r.Lookup(macroName)
	if !ok {
		return rawFmt, nil, nil
	}
	return def.PrefixFormat + rawFmt + def.SuffixFormat, append([]string(nil), def.InjectedFields...), def
}

func isLikelyLogMacro(name, body string) bool {
	upperName := strings.ToUpper(name)
	if strings.Contains(upperName, "LOG") || strings.Contains(upperName, "TRACE") ||
		strings.HasPrefix(upperName, "DBG") || strings.HasPrefix(upperName, "ERR_") {
		return true
	}
	upperBody := strings.ToUpper(body)
	return strings.Contains(upperBody, "LOG") || strings.Contains(upperBody, "PRINTF") ||
		strings.Contains(upperBody, "STDERR") || strings.Contains(upperBody, "__VA_ARGS__")
}

func inferMacroLevel(name, body string) string {
	upper := strings.ToUpper(name)
	switch {
	case strings.Contains(upper, "FATAL") || strings.Contains(upper, "CRIT") || strings.Contains(upper, "PANIC"):
		return "FATAL"
	case strings.Contains(upper, "ERR"):
		return "ERROR"
	case strings.Contains(upper, "WARN"):
		return "WARN"
	case strings.Contains(upper, "DBG") || strings.Contains(upper, "DEBUG"):
		return "DEBUG"
	case strings.Contains(upper, "INFO"):
		return "INFO"
	}
	upperBody := strings.ToUpper(body)
	switch {
	case strings.Contains(upperBody, "LOG_ERR") || strings.Contains(upperBody, "LEVEL_ERR"):
		return "ERROR"
	case strings.Contains(upperBody, "LOG_WARN") || strings.Contains(upperBody, "LEVEL_WARN"):
		return "WARN"
	case strings.Contains(upperBody, "LOG_DEBUG") || strings.Contains(upperBody, "LEVEL_DEBUG"):
		return "DEBUG"
	case strings.Contains(upperBody, "LOG_INFO") || strings.Contains(upperBody, "LEVEL_INFO"):
		return "INFO"
	}
	return ""
}

func analyzeMacroBody(body string, params []string) (prefixFmt, suffixFmt string, injected []string) {
	// Detect injected contextual fields in order of appearance.
	type fieldMatcher struct {
		field string
		re    *regexp.Regexp
	}
	matchers := []fieldMatcher{
		{"func", regexp.MustCompile(`\b(__func__|__FUNCTION__|__PRETTY_FUNCTION__)\b`)},
		{"file", regexp.MustCompile(`\b(__FILE__|__FILENAME__)\b`)},
		{"line", regexp.MustCompile(`\b__LINE__\b`)},
		{"tid", regexp.MustCompile(`\b(gettid|pthread_self|GetCurrentThreadId|this_thread::get_id|SYS_gettid)\b`)},
		{"pid", regexp.MustCompile(`\bgetpid\b`)},
	}

	type hit struct {
		pos   int
		field string
	}
	var hits []hit
	for _, fm := range matchers {
		if loc := fm.re.FindStringIndex(body); loc != nil {
			hits = append(hits, hit{pos: loc[0], field: fm.field})
		}
	}
	// Sort hits by position in macro body.
	for i := 0; i < len(hits); i++ {
		for j := i + 1; j < len(hits); j++ {
			if hits[j].pos < hits[i].pos {
				hits[i], hits[j] = hits[j], hits[i]
			}
		}
	}
	seenField := make(map[string]bool)
	for _, h := range hits {
		if !seenField[h.field] {
			seenField[h.field] = true
			injected = append(injected, h.field)
		}
	}

	// Identify the format parameter name (typically "fmt", "format", or last named param).
	fmtParam := ""
	for _, p := range params {
		lp := strings.ToLower(p)
		if lp == "fmt" || lp == "format" || lp == "msg" {
			fmtParam = p
			break
		}
	}
	if fmtParam == "" && len(params) > 0 {
		fmtParam = params[len(params)-1]
	}
	if fmtParam == "" {
		return "", "", injected
	}

	// Find `fmtParam` token in body and collect adjacent string literals before/after it.
	reFmtToken := regexp.MustCompile(`\b` + regexp.QuoteMeta(fmtParam) + `\b`)
	loc := reFmtToken.FindStringIndex(body)
	if loc == nil {
		return "", "", injected
	}

	before := body[:loc[0]]
	after := body[loc[1]:]

	// Collect contiguous string literals immediately preceding fmtParam (e.g. `"[%s:%d] " fmt`).
	// Also handle `#level` stringification before fmtParam like `"[" #level "] " fmt`.
	prefixTokens := reStrLitToken.FindAllStringSubmatch(before, -1)
	if len(prefixTokens) > 0 {
		// Walk backwards from the end of `before` to only take literals in the same expression argument.
		argStart := strings.LastIndexAny(before, "(,")
		segment := before
		if argStart >= 0 {
			segment = before[argStart+1:]
		}
		lits := reStrLitToken.FindAllStringSubmatch(segment, -1)
		var pb strings.Builder
		for _, l := range lits {
			pb.WriteString(l[1])
		}
		prefixFmt = pb.String()
	}

	// Collect contiguous string literals immediately following fmtParam (e.g. `fmt "\n"`).
	argEnd := strings.IndexAny(after, ",)")
	afterSeg := after
	if argEnd >= 0 {
		afterSeg = after[:argEnd]
	}
	if lits := reStrLitToken.FindAllStringSubmatch(afterSeg, -1); len(lits) > 0 {
		var sb strings.Builder
		for _, l := range lits {
			sb.WriteString(l[1])
		}
		suffixFmt = sb.String()
	}

	return prefixFmt, suffixFmt, injected
}
