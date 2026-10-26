package main

import (
	"bytes"
	"context"
	"dist-log-analyzer/internal/logdata"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestAnalyzeLogCommandProducesFullCachedResult(t *testing.T) {
	root := t.TempDir()
	input := filepath.Join(root, "source.log")
	_ = os.WriteFile(input, []byte("2026-10-25 10:00:00 [INFO] no ERROR\n2026-10-25 10:00:01 [ERROR] real failure\n"), 0600)
	for n := 0; n < 2; n++ {
		var output bytes.Buffer
		e := run(context.Background(), []string{"analyze-log", "--input", input, "--output-dir", filepath.Join(root, "out"), "--level", "ERROR"}, &output)
		if e != nil {
			t.Fatal(e)
		}
		var payload struct {
			Result logdata.ScanResult `json:"result"`
		}
		if e = json.Unmarshal(output.Bytes(), &payload); e != nil || payload.Result.MatchCount != 1 || !payload.Result.MatchCountExact || payload.Result.CacheHit != (n == 1) {
			t.Fatal(output.String(), e)
		}
	}
}
