package logdata

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCompleteDenseMatchesKeepTailAndCounterEvidence(t *testing.T) {
	root := t.TempDir()
	input := filepath.Join(root, "input.log")
	f, _ := os.Create(input)
	w := bufio.NewWriter(f)
	for i := 0; i < 60001; i++ {
		fmt.Fprintf(w, "2026-10-25 10:00:00 [ERROR] timeout request_id=%d\n", i)
	}
	fmt.Fprintln(w, "2026-10-25 10:00:01 [INFO] recovery counter-evidence")
	w.Flush()
	f.Close()
	resultPath := filepath.Join(root, "matches.jsonl")
	r, e := RunScan(context.Background(), input, resultPath, ScanOptions{})
	if e != nil || !r.ScanComplete || !r.MatchCountExact || !r.ResultSetComplete || r.MatchCount != 60002 || !r.PreviewTruncated {
		t.Fatalf("incomplete result: %+v %v", r, e)
	}
	if !strings.Contains(r.Preview[len(r.Preview)-1].Content, "counter-evidence") {
		t.Fatal("tail absent from preview")
	}
	out, _ := os.Open(resultPath)
	defer out.Close()
	dec := json.NewDecoder(out)
	var last LogMatch
	count := 0
	for dec.More() {
		if e = dec.Decode(&last); e != nil {
			t.Fatal(e)
		}
		count++
	}
	if count != 60002 || last.Line != 60002 {
		t.Fatal("full result lost dense matches", count, last.Line)
	}
}
func TestTimeScopeAndUnparsedRecordsAreExplicit(t *testing.T) {
	root := t.TempDir()
	input := filepath.Join(root, "input.log")
	_ = os.WriteFile(input, []byte("unknown line\n2026-10-25 10:00:00 [ERROR] first\n  stack continuation\n2026-10-25 10:00:02 [INFO] later\n"+strings.Repeat("x", MaxLineBytes+1)+"\n2026-10-25 10:00:01 [WARN] late unordered\n"), 0600)
	r, e := RunScan(context.Background(), input, filepath.Join(root, "results"), ScanOptions{StartTime: "2026-10-25 10:00:00", EndTime: "2026-10-25 10:00:01"})
	if e != nil || !r.ScanComplete || r.MatchCountExact || r.ResultSetComplete || r.UnparsedRecords != 1 || r.ExcludedNoTimestamp != 1 || r.InheritedTimestampLines != 1 || r.MatchCount != 3 {
		t.Fatalf("wrong coverage: %+v %v", r, e)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r, e = RunScan(ctx, input, filepath.Join(root, "cancel"), ScanOptions{})
	if e == nil || r.ScanComplete || r.Status != "failed" {
		t.Fatal("cancelled scan claimed completion")
	}
	if _, e = os.Stat(filepath.Join(root, "cancel")); !os.IsNotExist(e) {
		t.Fatal("published incomplete result")
	}
}

func TestTimeMaterializationMapsUnorderedSourceLines(t *testing.T) {
	root := t.TempDir()
	input := filepath.Join(root, "source")
	_ = os.WriteFile(input, []byte("2026-10-25 10:00:01 [ERROR] one\n2026-10-25 11:00:00 [INFO] omitted\n2026-10-25 10:00:02 [ERROR] two\n"), 0600)
	output := filepath.Join(root, "window")
	r, hash, size, e := MaterializeTimeWindow(context.Background(), input, output+".jsonl", output, ScanOptions{StartTime: "2026-10-25 10:00:00", EndTime: "2026-10-25 10:00:03"})
	if e != nil || r.MatchCount != 2 || size == 0 || hash == "" {
		t.Fatal(r, e)
	}
	mapFile, _ := os.Open(output + ".map")
	defer mapFile.Close()
	var first, last int64
	_ = binary.Read(mapFile, binary.LittleEndian, &first)
	_ = binary.Read(mapFile, binary.LittleEndian, &last)
	if first != 1 || last != 3 {
		t.Fatal("wrong physical mapping", first, last)
	}
	f, _ := os.Open(output)
	data, _ := io.ReadAll(f)
	f.Close()
	if strings.Contains(string(data), "omitted") {
		t.Fatal("window contains excluded line")
	}
}
func TestBoundOptionsCannotExpandWindowViaTimezone(t *testing.T) {
	_, e := BoundOptions(ScanOptions{StartTime: "2026-10-25 10:00:00", Timezone: "Asia/Shanghai"}, "2026-10-25 10:00:00", "")
	if e == nil {
		t.Fatal("timezone expanded scope")
	}
	opts, e := BoundOptions(ScanOptions{Timezone: "Asia/Shanghai"}, "2026-10-25 10:00:00", "2026-10-25 11:00:00")
	if e != nil || opts.StartTime != "2026-10-25T10:00:00Z" {
		t.Fatal(opts, e)
	}
}

func TestLiteralFastPathRetainsUnicodeFoldSemantics(t *testing.T) {
	root := t.TempDir()
	input := filepath.Join(root, "input")
	_ = os.WriteFile(input, []byte("2026-10-25 10:00:00 [INFO] S\n2026-10-25 10:00:01 [INFO] ſ\n"), 0600)
	for n, query := range []string{"ſ", "s"} {
		r, e := RunScan(context.Background(), input, filepath.Join(root, fmt.Sprint(n)), ScanOptions{Query: query})
		if e != nil || r.MatchCount != 2 {
			t.Fatal("unicode fold mismatch", query, r.MatchCount, e)
		}
	}
}
