package extract

import (
	"go/ast"
	"go/token"
	"regexp"
	"strconv"
	"strings"

	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/card"
)

var (
	reErrorCodeIdent = regexp.MustCompile(`\b(ERR_[A-Z0-9_]+|EIO|ENOSPC|ETIMEDOUT|EACCES|ENOENT|EAGAIN|ECONNREFUSED|Err[A-Z][A-Za-z0-9_]+)\b`)
)

// ExtractErrorCodes extracts symbolic error code identifiers from parameters and nearby source lines.
func ExtractErrorCodes(params []string, nearbyLines []string) []string {
	seen := make(map[string]bool)
	var codes []string
	addFrom := func(text string) {
		for _, m := range reErrorCodeIdent.FindAllString(text, -1) {
			if !seen[m] {
				seen[m] = true
				codes = append(codes, m)
			}
		}
	}
	for _, p := range params {
		addFrom(p)
	}
	for _, l := range nearbyLines {
		addFrom(l)
	}
	return codes
}

// ExtractAnchorPhrases returns non-trivial literal phrases from template parts for retrieval indexing.
func ExtractAnchorPhrases(parts []card.TemplatePart) []string {
	seen := make(map[string]bool)
	var anchors []string
	for _, p := range parts {
		if p.Type != "literal" {
			continue
		}
		trimmed := strings.TrimSpace(p.Value)
		if len(trimmed) < 3 {
			continue
		}
		if !seen[trimmed] {
			seen[trimmed] = true
			anchors = append(anchors, trimmed)
		}
	}
	return anchors
}

// ResolveDynamicTextExpr resolves concatenated string expressions (e.g. `"err: " + msg`) or macro constants
// into structured TemplateParts and parameters so dynamic log sites are preserved rather than discarded.
func ResolveDynamicTextExpr(expr string, macros *MacroRegistry) (rawFmt string, parts []card.TemplatePart, params []string, isLiteral bool) {
	s := strings.TrimSpace(expr)
	if s == "" {
		return "", nil, nil, false
	}
	if macros != nil {
		if resolved, ok := macros.ResolveStringArg(s); ok {
			return resolved, parseTemplateByStyle(resolved, "auto"), nil, true
		}
	} else if lit, ok := extractArgStringLiteral(s); ok {
		return lit, parseTemplateByStyle(lit, "auto"), nil, true
	}

	// Handle C/C++ ternary expressions: cond ? "branchA" : "branchB"
	if qParts := splitOutsideQuotes(s, '?'); len(qParts) == 2 {
		if cParts := splitOutsideQuotes(qParts[1], ':'); len(cParts) == 2 {
			f1, p1, pm1, _ := ResolveDynamicTextExpr(cParts[0], macros)
			f2, p2, pm2, _ := ResolveDynamicTextExpr(cParts[1], macros)
			if f1 != "" && f2 != "" {
				mergedParts := append(p1, card.TemplatePart{Type: "literal", Value: " | "})
				mergedParts = append(mergedParts, p2...)
				mergedParams := append(pm1, pm2...)
				return f1 + " | " + f2, mergedParts, mergedParams, false
			}
		}
	}

	// Split by '+' outside quotes for dynamic concatenation (Go/C++/Python/Java)
	segs := splitOutsideQuotes(s, '+')
	if len(segs) <= 1 {
		return "<dynamic:" + s + ">", []card.TemplatePart{{Type: "literal", Value: s}}, nil, false
	}

	var fmtBuilder strings.Builder
	hasLiteral := false
	for _, seg := range segs {
		seg = strings.TrimSpace(seg)
		if seg == "" {
			continue
		}
		if macros != nil {
			if resolved, ok := macros.ResolveStringArg(seg); ok {
				hasLiteral = true
				fmtBuilder.WriteString(resolved)
				parts = append(parts, parseTemplateByStyle(resolved, "auto")...)
				continue
			}
		} else if lit, ok := extractArgStringLiteral(seg); ok {
			hasLiteral = true
			fmtBuilder.WriteString(lit)
			parts = append(parts, parseTemplateByStyle(lit, "auto")...)
			continue
		}
		fmtBuilder.WriteString("%s")
		parts = append(parts, card.TemplatePart{Type: "placeholder", Value: "%s", Specifier: "%s"})
		params = append(params, seg)
	}
	if !hasLiteral {
		return "<dynamic:" + s + ">", []card.TemplatePart{{Type: "literal", Value: s}}, nil, false
	}
	return fmtBuilder.String(), parts, params, false
}

func splitOutsideQuotes(s string, sep byte) []string {
	var out []string
	inQuote := byte(0)
	escaped := false
	paren := 0
	start := 0
	for i := 0; i < len(s); i++ {
		ch := s[i]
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
		if ch == '"' || ch == '\'' || ch == '`' {
			inQuote = ch
			continue
		}
		switch ch {
		case '(':
			paren++
		case ')':
			if paren > 0 {
				paren--
			}
		default:
			if ch == sep && paren == 0 {
				out = append(out, s[start:i])
				start = i + 1
			}
		}
	}
	out = append(out, s[start:])
	return out
}

// ResolveGoFormatExpr resolves Go log format arguments including literals, `+` concatenation,
// `fmt.Sprintf(...)`, and local variable assignments within the enclosing function.
func ResolveGoFormatExpr(expr ast.Expr, fnBody *ast.BlockStmt, fset *token.FileSet, content []byte, line int) (rawFmt string, parts []card.TemplatePart, params []string, isLiteral bool) {
	switch e := expr.(type) {
	case *ast.BasicLit:
		if e.Kind == token.STRING {
			strVal, _ := strconv.Unquote(e.Value)
			return strVal, parsePrintfTemplate(strVal), nil, true
		}
	case *ast.BinaryExpr:
		if e.Op == token.ADD {
			lFmt, lParts, lParams, lLit := ResolveGoFormatExpr(e.X, fnBody, fset, content, line)
			rFmt, rParts, rParams, rLit := ResolveGoFormatExpr(e.Y, fnBody, fset, content, line)
			if lFmt == "" && rFmt == "" {
				return "", nil, nil, false
			}
			if lFmt == "" {
				lFmt = "%s"
				lParts = []card.TemplatePart{{Type: "placeholder", Value: "%s", Specifier: "%s"}}
				lParams = []string{nodeText(e.X, fset, content)}
			}
			if rFmt == "" {
				rFmt = "%s"
				rParts = []card.TemplatePart{{Type: "placeholder", Value: "%s", Specifier: "%s"}}
				rParams = []string{nodeText(e.Y, fset, content)}
			}
			combinedParts := append(lParts, rParts...)
			combinedParams := append(lParams, rParams...)
			return lFmt + rFmt, combinedParts, combinedParams, lLit && rLit
		}
	case *ast.CallExpr:
		if sel, ok := e.Fun.(*ast.SelectorExpr); ok {
			if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "fmt" && sel.Sel.Name == "Sprintf" && len(e.Args) > 0 {
				if lit, ok := e.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
					strVal, _ := strconv.Unquote(lit.Value)
					var p []string
					for _, a := range e.Args[1:] {
						p = append(p, nodeText(a, fset, content))
					}
					return strVal, parsePrintfTemplate(strVal), p, false
				}
			}
		}
	case *ast.Ident:
		if fnBody != nil {
			if assigned := findLastGoAssignment(e.Name, fnBody, fset, line); assigned != nil {
				return ResolveGoFormatExpr(assigned, fnBody, fset, content, line)
			}
		}
	}
	return "", nil, nil, false
}

func findLastGoAssignment(varName string, fnBody *ast.BlockStmt, fset *token.FileSet, beforeLine int) ast.Expr {
	var found ast.Expr
	ast.Inspect(fnBody, func(n ast.Node) bool {
		assign, ok := n.(*ast.AssignStmt)
		if !ok {
			return true
		}
		if fset.Position(assign.Pos()).Line >= beforeLine {
			return false
		}
		for i, lhs := range assign.Lhs {
			if ident, ok := lhs.(*ast.Ident); ok && ident.Name == varName && i < len(assign.Rhs) {
				found = assign.Rhs[i]
			}
		}
		return true
	})
	return found
}

func nodeText(n ast.Node, fset *token.FileSet, content []byte) string {
	s := fset.Position(n.Pos()).Offset
	e := fset.Position(n.End()).Offset
	if s >= 0 && e <= len(content) && s < e {
		return string(content[s:e])
	}
	return ""
}

// ExtractGoStructuredFields extracts key-value pairs from zap/slog structured logging arguments.
func ExtractGoStructuredFields(args []ast.Expr, fset *token.FileSet, content []byte) map[string]string {
	fields := make(map[string]string)
	for i := 0; i < len(args); i++ {
		if call, ok := args[i].(*ast.CallExpr); ok {
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
				if pkg, ok := sel.X.(*ast.Ident); ok && (pkg.Name == "zap" || pkg.Name == "slog") {
					if sel.Sel.Name == "Error" && len(call.Args) >= 1 {
						fields["error"] = nodeText(call.Args[0], fset, content)
						continue
					}
					if len(call.Args) >= 2 {
						if kLit, ok := call.Args[0].(*ast.BasicLit); ok && kLit.Kind == token.STRING {
							key, _ := strconv.Unquote(kLit.Value)
							if key != "" {
								fields[key] = nodeText(call.Args[1], fset, content)
							}
						}
					}
				}
			}
			continue
		}
		// Handle alternating "key", val pairs (slog style)
		if kLit, ok := args[i].(*ast.BasicLit); ok && kLit.Kind == token.STRING && i+1 < len(args) {
			key, _ := strconv.Unquote(kLit.Value)
			if key != "" && !strings.Contains(key, "%") && !strings.Contains(key, " ") {
				fields[key] = nodeText(args[i+1], fset, content)
				i++
			}
		}
	}
	return fields
}
