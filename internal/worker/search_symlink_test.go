package worker

import (
	"context"
	"dist-log-analyzer/internal/model"
	"os"
	"path/filepath"
	"testing"
)

func TestSearchSkipsSymlinkOutsideArchive(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "private.log")
	if err := os.WriteFile(outside, []byte("ERROR confidential outside archive\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "storage.log")); err != nil {
		t.Skip("symlinks unavailable")
	}
	result, err := SearchLogsContext(context.Background(), root, &model.SearchQuery{Keyword: "confidential", Page: 1, PageSize: 20})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Hits) != 0 {
		t.Fatal("search followed symlink outside archive")
	}
}
