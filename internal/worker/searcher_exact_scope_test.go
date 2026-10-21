package worker

import (
	"context"
	"dist-log-analyzer/internal/model"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSearchExactFilesIsolatesLegacyCacheAndTotals(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"storage.log", "storage.log.secret", "STORAGE.LOG"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("ERROR disk timeout\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	q := model.SearchQuery{FilePaths: []string{"storage.log"}, Keyword: "timeout", PageSize: 20}
	legacy, err := SearchLogsContext(context.Background(), root, &q)
	if err != nil || legacy.TotalHits != 3 {
		t.Fatal("fixture did not exercise legacy matching", legacy, err)
	}
	q.ExactFilePaths = true
	exact, err := SearchLogsContext(context.Background(), root, &q)
	if err != nil || !exact.ExactFilePaths || exact.TotalHits != 1 || len(exact.Hits) != 1 || exact.Hits[0].FilePath != "storage.log" {
		t.Fatal("exact scope or cache leaked unauthorized file", exact, err)
	}
}

func TestSearchCachedPagePreservesTruncation(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "storage.log"), []byte(strings.Repeat("ERROR timeout\n", 50001)), 0600); err != nil {
		t.Fatal(err)
	}
	q := model.SearchQuery{FilePaths: []string{"storage.log"}, ExactFilePaths: true, Keyword: "timeout", PageSize: 1}
	first, err := SearchLogsContext(context.Background(), root, &q)
	if err != nil || !first.Truncated {
		t.Fatal("fixture did not reach truncation", first, err)
	}
	q.Page = 2
	second, err := SearchLogsContext(context.Background(), root, &q)
	if err != nil || !second.Truncated || second.TotalHits != first.TotalHits {
		t.Fatal("cached page erased coverage limit", second, err)
	}
}
