package logdata

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestProbeDirection(t *testing.T) {
	root := t.TempDir()

	// 1. Ascending log file
	ascPath := filepath.Join(root, "asc.log")
	var ascBuf bytes.Buffer
	for i := 0; i < 50; i++ {
		ascBuf.WriteString(fmt.Sprintf("2026-10-25 10:%02d:00 [INFO] line %d\n", i, i))
	}
	_ = os.WriteFile(ascPath, ascBuf.Bytes(), 0600)
	ascFile, _ := os.Open(ascPath)
	ascInfo, _ := ascFile.Stat()
	dirAsc := probeDirection(ascFile, ascInfo.Size(), time.UTC)
	ascFile.Close()
	if dirAsc != DirAscending {
		t.Fatalf("expected DirAscending, got %v", dirAsc)
	}

	// 2. Descending log file (e.g. event CSV)
	descPath := filepath.Join(root, "desc.csv")
	var descBuf bytes.Buffer
	for i := 50; i >= 0; i-- {
		descBuf.WriteString(fmt.Sprintf("2026-10-25 10:%02d:00,EVENT,line %d\n", i, i))
	}
	_ = os.WriteFile(descPath, descBuf.Bytes(), 0600)
	descFile, _ := os.Open(descPath)
	descInfo, _ := descFile.Stat()
	dirDesc := probeDirection(descFile, descInfo.Size(), time.UTC)
	descFile.Close()
	if dirDesc != DirDescending {
		t.Fatalf("expected DirDescending, got %v", dirDesc)
	}

	// 3. Unordered / small file
	unorderPath := filepath.Join(root, "unorder.log")
	_ = os.WriteFile(unorderPath, []byte("short content\n"), 0600)
	unorderFile, _ := os.Open(unorderPath)
	unorderInfo, _ := unorderFile.Stat()
	dirUnorder := probeDirection(unorderFile, unorderInfo.Size(), time.UTC)
	unorderFile.Close()
	if dirUnorder != DirUnknown {
		t.Fatalf("expected DirUnknown, got %v", dirUnorder)
	}
}

func TestMaterializeTimeWindow_AscendingWithEarlyStop(t *testing.T) {
	root := t.TempDir()
	input := filepath.Join(root, "storage.log")

	// Generate 3000 lines: each second has 1 line
	// From 2026-10-25 10:00:00 to 10:49:59
	baseTime, _ := time.Parse("2006-01-02 15:04:05", "2026-10-25 10:00:00")
	f, err := os.OpenFile(input, os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3000; i++ {
		cur := baseTime.Add(time.Duration(i) * time.Second)
		_, _ = f.WriteString(fmt.Sprintf("%s [INFO] msg index %d\n", cur.Format("2006-01-02 15:04:05"), i+1))
	}
	_ = f.Close()

	output := filepath.Join(root, "slice")
	// Target window: 10:10:00 (i=600, line=601) to 10:10:30 (i=630, line=631) -> 31 lines
	opts := ScanOptions{
		StartTime: "2026-10-25 10:10:00",
		EndTime:   "2026-10-25 10:10:30",
	}

	res, hash, size, err := MaterializeTimeWindow(context.Background(), input, output+".matches", output, opts)
	if err != nil {
		t.Fatalf("MaterializeTimeWindow failed: %v", err)
	}
	if res.MatchCount != 31 {
		t.Fatalf("expected 31 matches, got %d", res.MatchCount)
	}
	if size <= 0 || hash == "" {
		t.Fatalf("invalid size=%d hash=%s", size, hash)
	}

	// Verify physical line mapping in .map file
	mapFile, err := os.Open(output + ".map")
	if err != nil {
		t.Fatalf("failed to open map file: %v", err)
	}
	defer mapFile.Close()

	var mappedLines []int64
	for {
		var lineNum int64
		if err := binary.Read(mapFile, binary.LittleEndian, &lineNum); err != nil {
			if err == io.EOF {
				break
			}
			t.Fatal(err)
		}
		mappedLines = append(mappedLines, lineNum)
	}

	if len(mappedLines) != 31 {
		t.Fatalf("expected 31 mapped lines, got %d", len(mappedLines))
	}
	if mappedLines[0] != 601 {
		t.Fatalf("expected first line 601, got %d", mappedLines[0])
	}
	if mappedLines[len(mappedLines)-1] != 631 {
		t.Fatalf("expected last line 631, got %d", mappedLines[len(mappedLines)-1])
	}
}

func TestMaterializeTimeWindow_DescendingCSV(t *testing.T) {
	root := t.TempDir()
	input := filepath.Join(root, "events.csv")

	// Generate 1000 lines descending: from 2026-10-25 12:00:00 down to 11:43:21
	baseTime, _ := time.Parse("2006-01-02 15:04:05", "2026-10-25 12:00:00")
	f, err := os.OpenFile(input, os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 1000; i++ {
		cur := baseTime.Add(-time.Duration(i) * time.Second)
		_, _ = f.WriteString(fmt.Sprintf("%s,ALERT,id=%d\n", cur.Format("2006-01-02 15:04:05"), i+1))
	}
	_ = f.Close()

	output := filepath.Join(root, "desc_slice")
	// Target window: 11:58:20 (i=100) to 11:59:00 (i=60) -> 41 lines
	opts := ScanOptions{
		StartTime: "2026-10-25 11:58:20",
		EndTime:   "2026-10-25 11:59:00",
	}

	res, hash, size, err := MaterializeTimeWindow(context.Background(), input, output+".matches", output, opts)
	if err != nil {
		t.Fatalf("MaterializeTimeWindow failed: %v", err)
	}
	if res.MatchCount != 41 {
		t.Fatalf("expected 41 matches, got %d", res.MatchCount)
	}
	if size <= 0 || hash == "" {
		t.Fatalf("invalid size=%d hash=%s", size, hash)
	}

	// Verify mapped lines
	mapFile, err := os.Open(output + ".map")
	if err != nil {
		t.Fatal(err)
	}
	defer mapFile.Close()

	var mappedLines []int64
	for {
		var lineNum int64
		if err := binary.Read(mapFile, binary.LittleEndian, &lineNum); err != nil {
			break
		}
		mappedLines = append(mappedLines, lineNum)
	}

	if len(mappedLines) != 41 {
		t.Fatalf("expected 41 mapped lines, got %d", len(mappedLines))
	}
	// Line 1 is i=0 (12:00:00). Line 61 is i=60 (11:59:00). Line 101 is i=100 (11:58:20).
	if mappedLines[0] != 61 {
		t.Fatalf("expected first line 61, got %d", mappedLines[0])
	}
	if mappedLines[len(mappedLines)-1] != 101 {
		t.Fatalf("expected last line 101, got %d", mappedLines[len(mappedLines)-1])
	}
}

func TestMaterializeTimeWindow_WithSparseIndex(t *testing.T) {
	root := t.TempDir()
	input := filepath.Join(root, "indexed.log")

	// Generate 12000 lines
	baseTime, _ := time.Parse("2006-01-02 15:04:05", "2026-10-25 00:00:00")
	f, _ := os.OpenFile(input, os.O_CREATE|os.O_WRONLY, 0600)
	offsets := []int64{0}
	currentOffset := int64(0)
	step := uint32(5000)

	for i := 0; i < 12000; i++ {
		cur := baseTime.Add(time.Duration(i) * time.Second)
		line := fmt.Sprintf("%s [INFO] line %d\n", cur.Format("2006-01-02 15:04:05"), i+1)
		n, _ := f.WriteString(line)
		currentOffset += int64(n)
		if (i+1)%int(step) == 0 && i+1 < 12000 {
			offsets = append(offsets, currentOffset)
		}
	}
	fi, _ := f.Stat()
	_ = f.Close()

	// Write mock .lidx file
	idxPath := input + ".lidx"
	idxFile, _ := os.OpenFile(idxPath, os.O_CREATE|os.O_WRONLY, 0600)
	_ = binary.Write(idxFile, binary.LittleEndian, []byte("LIDX0001"))
	_ = binary.Write(idxFile, binary.LittleEndian, step)
	_ = binary.Write(idxFile, binary.LittleEndian, uint64(12000))
	_ = binary.Write(idxFile, binary.LittleEndian, uint64(fi.Size()))
	_ = binary.Write(idxFile, binary.LittleEndian, uint64(fi.ModTime().UnixNano()))
	for _, off := range offsets {
		_ = binary.Write(idxFile, binary.LittleEndian, uint64(off))
	}
	_ = idxFile.Close()

	output := filepath.Join(root, "indexed_slice")
	// Target window around checkpoint 2 (lines 10001~10020)
	// line 10001 -> 10000 seconds -> 02:46:40
	opts := ScanOptions{
		StartTime: "2026-10-25 02:46:40",
		EndTime:   "2026-10-25 02:47:00",
	}

	res, hash, size, err := MaterializeTimeWindow(context.Background(), input, output+".matches", output, opts)
	if err != nil {
		t.Fatalf("MaterializeTimeWindow with index failed: %v", err)
	}
	if res.MatchCount != 21 {
		t.Fatalf("expected 21 matches, got %d", res.MatchCount)
	}
	if size <= 0 || hash == "" {
		t.Fatalf("invalid size=%d hash=%s", size, hash)
	}

	mapFile, _ := os.Open(output + ".map")
	defer mapFile.Close()
	var first, last int64
	_ = binary.Read(mapFile, binary.LittleEndian, &first)
	for {
		var l int64
		if err := binary.Read(mapFile, binary.LittleEndian, &l); err != nil {
			break
		}
		last = l
	}
	if first != 10001 || last != 10021 {
		t.Fatalf("expected lines 10001..10021, got %d..%d", first, last)
	}
}

func TestMaterializeTimeWindow_StaticSnapshotPreservesContent(t *testing.T) {
	root := t.TempDir()

	// Simulate /proc/buddyinfo snapshot dump without timestamps
	input := filepath.Join(root, "sys-buddyinfo.log")
	var content bytes.Buffer
	for i := 0; i < 200; i++ {
		content.WriteString(fmt.Sprintf("Node 0, zone      DMA      1      0      1      0      2      1      1      0      1      1      %d\n", i))
		content.WriteString(fmt.Sprintf("Node 0, zone   Normal    100     50     25     12      6      3      1      0      0      0      %d\n", i))
	}
	if err := os.WriteFile(input, content.Bytes(), 0600); err != nil {
		t.Fatalf("failed to write input: %v", err)
	}

	output := filepath.Join(root, "buddyinfo_slice")
	opts := ScanOptions{
		StartTime:  "2026-11-09 10:00:00",
		EndTime:    "2026-11-09 10:05:00",
		SourceFile: "10.8.79.206/collect_log/sys_data/sys-buddyinfo.log",
	}

	res, hash, size, err := MaterializeTimeWindow(context.Background(), input, output+".matches", output, opts)
	if err != nil {
		t.Fatalf("MaterializeTimeWindow failed for static snapshot: %v", err)
	}

	if size != int64(content.Len()) {
		t.Fatalf("expected size %d to be preserved, got %d (must not be emptied to 0 bytes)", content.Len(), size)
	}
	if hash == "" || hash == "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855" {
		t.Fatalf("expected valid non-empty hash, got %s", hash)
	}
	if res.MatchCount != 400 {
		t.Fatalf("expected 400 lines preserved, got %d", res.MatchCount)
	}

	// Verify output file content matches original
	outBytes, err := os.ReadFile(output)
	if err != nil {
		t.Fatalf("failed to read output: %v", err)
	}
	if !bytes.Equal(outBytes, content.Bytes()) {
		t.Fatalf("output content does not match original snapshot content")
	}

	// Verify line map is 1:1
	mapBytes, err := os.ReadFile(output + ".map")
	if err != nil {
		t.Fatalf("failed to read map: %v", err)
	}
	if len(mapBytes) != 400*8 {
		t.Fatalf("expected map size %d (400 * 8 bytes), got %d", 400*8, len(mapBytes))
	}
}
