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
	"strings"

	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/card"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/extract"
)

// ContextBundle gathers all relevant surrounding code evidence for a LogSite.
type ContextBundle struct {
	Site            extract.LogSite     `json:"site"`
	Evidence        []card.EvidenceItem `json:"evidence"`
	Edges           []card.PropagationEdge `json:"edges"`
	OmittedEvidence []string            `json:"omitted_evidence"`
	EstimatedTokens int                 `json:"estimated_tokens"`
}

type BuilderOptions struct {
	MaxCallDepth int
	MaxSymbols   int
	MaxTokens    int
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

	// 1. Enclosing function evidence
	fnStart := site.StartLine - 10
	if fnStart < 1 {
		fnStart = 1
	}
	fnEnd := site.EndLine + 10
	if fnEnd > len(lines) {
		fnEnd = len(lines)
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

	// 2. Branch condition evidence (for Go AST)
	if site.Language == "go" {
		fset := token.NewFileSet()
		node, pErr := parser.ParseFile(fset, fullPath, content, parser.ParseComments)
		if pErr == nil {
			ast.Inspect(node, func(n ast.Node) bool {
				if ifStmt, ok := n.(*ast.IfStmt); ok {
					ifPos := fset.Position(ifStmt.Pos())
					ifEnd := fset.Position(ifStmt.End())
					// Check if log site is inside this if-statement
					if site.StartLine >= ifPos.Line && site.EndLine <= ifEnd.Line {
						condPos := fset.Position(ifStmt.Cond.Pos())
						condEnd := fset.Position(ifStmt.Cond.End())
						condSnippet := string(content[condPos.Offset:condEnd.Offset])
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
		}
	}

	// Token estimation: approx 1 token per 4 chars
	totalChars := 0
	for _, ev := range bundle.Evidence {
		totalChars += len(ev.Snippet)
	}
	bundle.EstimatedTokens = totalChars / 4

	return bundle, nil
}
