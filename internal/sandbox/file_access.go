package sandbox

import (
	"regexp"
	"strings"

	"dist-log-analyzer/internal/model"
)

func compileGlob(pattern string) (*regexp.Regexp, bool) {
	p := strings.TrimSpace(strings.ReplaceAll(pattern, "\\", "/"))
	if p == "" || strings.HasPrefix(p, "/") {
		return nil, false
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." || seg == "." || seg == "" {
			return nil, false
		}
	}
	var b strings.Builder
	b.WriteByte('^')
	segs := strings.Split(p, "/")
	for i, seg := range segs {
		if seg == "**" {
			if i == len(segs)-1 {
				b.WriteString(".*")
			} else {
				b.WriteString("(?:.+/)?")
			}
			continue
		}
		if i > 0 && segs[i-1] != "**" {
			b.WriteByte('/')
		}
		for _, r := range seg {
			switch r {
			case '*':
				b.WriteString("[^/]*")
			case '?':
				b.WriteString("[^/]")
			default:
				b.WriteString(regexp.QuoteMeta(string(r)))
			}
		}
	}
	b.WriteByte('$')
	re, err := regexp.Compile(b.String())
	if err != nil {
		return nil, false
	}
	return re, true
}

func IsFileAllowed(fa *model.ComponentFileAccess, relPath string) bool {
	return isFileAllowedByAccess(fa, relPath)
}

func isFileAllowedByAccess(fa *model.ComponentFileAccess, relPath string) bool {
	if fa == nil {
		return true
	}
	clean := strings.TrimPrefix(strings.ReplaceAll(relPath, "\\", "/"), "./")
	for _, ex := range fa.Exclude {
		if re, ok := compileGlob(ex); ok && re.MatchString(clean) {
			return false
		}
	}
	if len(fa.Include) == 0 {
		return true
	}
	for _, inc := range fa.Include {
		if re, ok := compileGlob(inc); ok && re.MatchString(clean) {
			return true
		}
	}
	return false
}
