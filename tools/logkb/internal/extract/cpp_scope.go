package extract

import (
	"regexp"
	"strings"
)

type scopeEntry struct {
	kind  string // "namespace", "class", "function", "block"
	name  string
	depth int
}

var (
	reNamespaceDecl = regexp.MustCompile(`^(?:inline\s+)?namespace(?:\s+([A-Za-z_][A-Za-z0-9_:]*))?\s*$`)
	reClassDecl     = regexp.MustCompile(`^(?:template\s*<[^>]*>\s*)?(?:class|struct|union)\s+(?:[A-Za-z_][A-Za-z0-9_]*\s+)*([A-Za-z_][A-Za-z0-9_]*)(?:\s*:\s*.*)?$`)
	reControlKw     = regexp.MustCompile(`^(?:if|else|for|while|switch|catch|do|try|return|throw|sizeof|alignof|decltype)\b`)
	reFuncNameTail  = regexp.MustCompile(`([A-Za-z_~][A-Za-z0-9_:~]*(?:\s*::\s*(?:operator\s*[^\s(]+|[A-Za-z_~][A-Za-z0-9_~]*))?|operator\s*[^\s(]+)\s*$`)
)

// DeriveSymbolAliases generates normalized short aliases for a qualified symbol
// so runtime __func__ / method names can match qualified C++/Go/Rust/Python symbols.
func DeriveSymbolAliases(symbol string) []string {
	symbol = strings.TrimSpace(symbol)
	if symbol == "" {
		return nil
	}
	seen := make(map[string]bool)
	var out []string
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}

	add(symbol)
	noPtr := strings.TrimPrefix(symbol, "*")
	add(noPtr)

	if strings.Contains(noPtr, "::") {
		parts := strings.Split(noPtr, "::")
		for i := 1; i < len(parts); i++ {
			add(strings.Join(parts[i:], "::"))
		}
	}
	if strings.Contains(noPtr, ".") {
		parts := strings.Split(noPtr, ".")
		add(parts[len(parts)-1])
	}
	return out
}

// cppScopeTracker tracks C/C++ lexical state, brace scopes, and enclosing function names.
type cppScopeTracker struct {
	inBlockComment bool
	inPreprocessor bool
	deadIfStack    []bool
	braceDepth     int
	parenDepth     int
	scopes         []scopeEntry
	headerBuf      strings.Builder
}

func (t *cppScopeTracker) IsDeadCode() bool {
	for _, d := range t.deadIfStack {
		if d {
			return true
		}
	}
	return false
}

func (t *cppScopeTracker) CurrentFunction() string {
	for i := len(t.scopes) - 1; i >= 0; i-- {
		if t.scopes[i].kind == "function" && t.scopes[i].name != "" {
			return t.scopes[i].name
		}
	}
	return ""
}

func (t *cppScopeTracker) FeedLine(line string) {
	trimmed := strings.TrimSpace(line)

	// Handle preprocessor directive lines and their '\' continuations.
	if t.inPreprocessor {
		t.inPreprocessor = strings.HasSuffix(trimmed, "\\")
		return
	}
	if !t.inBlockComment && strings.HasPrefix(trimmed, "#") {
		t.inPreprocessor = strings.HasSuffix(trimmed, "\\")
		t.headerBuf.Reset()
		// Track #if 0 ... #else / #endif dead-code blocks
		pp := strings.TrimSpace(strings.TrimPrefix(trimmed, "#"))
		switch {
		case strings.HasPrefix(pp, "if 0") || strings.HasPrefix(pp, "if (0)"):
			t.deadIfStack = append(t.deadIfStack, true)
		case strings.HasPrefix(pp, "if ") || strings.HasPrefix(pp, "ifdef ") || strings.HasPrefix(pp, "ifndef "):
			t.deadIfStack = append(t.deadIfStack, false)
		case strings.HasPrefix(pp, "else"):
			if len(t.deadIfStack) > 0 {
				t.deadIfStack[len(t.deadIfStack)-1] = !t.deadIfStack[len(t.deadIfStack)-1]
			}
		case strings.HasPrefix(pp, "endif"):
			if len(t.deadIfStack) > 0 {
				t.deadIfStack = t.deadIfStack[:len(t.deadIfStack)-1]
			}
		}
		return
	}
	if t.IsDeadCode() {
		return
	}

	inString := byte(0)
	escaped := false

	for i := 0; i < len(line); i++ {
		ch := line[i]

		if t.inBlockComment {
			if ch == '*' && i+1 < len(line) && line[i+1] == '/' {
				t.inBlockComment = false
				i++
			}
			continue
		}

		if inString != 0 {
			if escaped {
				escaped = false
				continue
			}
			if ch == '\\' {
				escaped = true
				continue
			}
			if ch == inString {
				inString = 0
			}
			continue
		}

		// Line comment
		if ch == '/' && i+1 < len(line) && line[i+1] == '/' {
			break
		}
		// Block comment start
		if ch == '/' && i+1 < len(line) && line[i+1] == '*' {
			t.inBlockComment = true
			i++
			continue
		}
		// String/char literal start
		if ch == '"' || ch == '\'' {
			inString = ch
			if t.parenDepth == 0 {
				t.headerBuf.WriteByte(' ')
			}
			continue
		}

		switch ch {
		case '(':
			t.parenDepth++
			t.headerBuf.WriteByte(ch)
		case ')':
			if t.parenDepth > 0 {
				t.parenDepth--
			}
			t.headerBuf.WriteByte(ch)
		case ';':
			t.headerBuf.WriteByte(ch)
			if t.parenDepth == 0 {
				t.headerBuf.Reset()
			}
		case '{':
			header := strings.TrimSpace(t.headerBuf.String())
			t.headerBuf.Reset()
			t.parenDepth = 0
			t.pushScopeFromHeader(header)
			t.braceDepth++
		case '}':
			t.headerBuf.Reset()
			t.parenDepth = 0
			if t.braceDepth > 0 {
				t.braceDepth--
			}
			for len(t.scopes) > 0 && t.scopes[len(t.scopes)-1].depth >= t.braceDepth {
				t.scopes = t.scopes[:len(t.scopes)-1]
			}
		default:
			t.headerBuf.WriteByte(ch)
		}
	}
	t.headerBuf.WriteByte(' ')
}

func (t *cppScopeTracker) pushScopeFromHeader(header string) {
	// Keep only the part after the last ';' if any leaked in.
	if idx := strings.LastIndexByte(header, ';'); idx >= 0 {
		header = strings.TrimSpace(header[idx+1:])
	}
	// Strip access specifiers like "public:" / "private:" / "protected:"
	header = strings.TrimSpace(header)
	for _, acc := range []string{"public:", "private:", "protected:"} {
		if strings.HasPrefix(header, acc) {
			header = strings.TrimSpace(strings.TrimPrefix(header, acc))
		}
	}

	if header == "" || t.CurrentFunction() != "" {
		// Inside a function body, nested braces are blocks/lambdas.
		t.scopes = append(t.scopes, scopeEntry{kind: "block", depth: t.braceDepth})
		return
	}

	if m := reNamespaceDecl.FindStringSubmatch(header); len(m) > 0 {
		ns := m[1]
		if ns == "" {
			ns = "(anonymous)"
		}
		t.scopes = append(t.scopes, scopeEntry{kind: "namespace", name: ns, depth: t.braceDepth})
		return
	}

	if !strings.Contains(header, "(") && !strings.Contains(header, "=") {
		if m := reClassDecl.FindStringSubmatch(header); len(m) > 1 {
			t.scopes = append(t.scopes, scopeEntry{kind: "class", name: m[1], depth: t.braceDepth})
			return
		}
	}

	if fnName := extractCppFuncName(header); fnName != "" {
		qualified := t.qualifyName(fnName)
		t.scopes = append(t.scopes, scopeEntry{kind: "function", name: qualified, depth: t.braceDepth})
		return
	}

	t.scopes = append(t.scopes, scopeEntry{kind: "block", depth: t.braceDepth})
}

func (t *cppScopeTracker) qualifyName(fnName string) string {
	var prefix []string
	for _, sc := range t.scopes {
		if (sc.kind == "namespace" || sc.kind == "class") && sc.name != "" && sc.name != "(anonymous)" {
			prefix = append(prefix, sc.name)
		}
	}
	if len(prefix) == 0 {
		return fnName
	}
	// Avoid duplicating enclosing class/namespace if out-of-line definition already includes it.
	if strings.Contains(fnName, "::") {
		lastPrefix := prefix[len(prefix)-1]
		if strings.HasPrefix(fnName, lastPrefix+"::") || strings.HasPrefix(fnName, strings.Join(prefix, "::")+"::") {
			// If namespace is missing from fnName (e.g. inside namespace storage { int Engine::WriteBlock(...) }), prepend namespaces only.
			var nsOnly []string
			for _, sc := range t.scopes {
				if sc.kind == "namespace" && sc.name != "" && sc.name != "(anonymous)" {
					nsOnly = append(nsOnly, sc.name)
				}
			}
			if len(nsOnly) > 0 && !strings.HasPrefix(fnName, nsOnly[0]+"::") {
				return strings.Join(nsOnly, "::") + "::" + fnName
			}
			return fnName
		}
	}
	return strings.Join(prefix, "::") + "::" + fnName
}

func extractCppFuncName(header string) string {
	header = strings.TrimSpace(header)
	if header == "" || reControlKw.MatchString(header) {
		return ""
	}
	// Find the parameter list '(' that belongs to the function signature (ignore '=' before '(' such as lambdas/struct init).
	openIdx := strings.IndexByte(header, '(')
	if openIdx <= 0 {
		return ""
	}
	eqIdx := strings.IndexByte(header, '=')
	if eqIdx >= 0 && eqIdx < openIdx {
		return ""
	}

	beforeParen := strings.TrimSpace(header[:openIdx])
	// Reject macro-like all-caps invocations or return statements
	m := reFuncNameTail.FindStringSubmatch(beforeParen)
	if len(m) < 2 {
		return ""
	}
	name := strings.ReplaceAll(strings.TrimSpace(m[1]), " ", "")
	if name == "" || reControlKw.MatchString(name) {
		return ""
	}
	// Handle macro-generated function definitions like DEFINE_HANDLER(WriteChunk) { ... }
	if strings.ToUpper(name) == name && strings.Contains(name, "_") {
		closeIdx := strings.LastIndexByte(header, ')')
		if closeIdx > openIdx {
			inner := strings.TrimSpace(header[openIdx+1 : closeIdx])
			parts := strings.Split(inner, ",")
			if len(parts) == 1 {
				if id := strings.TrimSpace(parts[0]); id != "" && !strings.ContainsAny(id, " \"'") {
					return id
				}
			} else if len(parts) >= 2 {
				cls := strings.TrimSpace(parts[0])
				fn := strings.TrimSpace(parts[1])
				if cls != "" && fn != "" && !strings.ContainsAny(cls+fn, " \"'") {
					return cls + "::" + fn
				}
			}
		}
	}
	return name
}
