package logdata

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// LogDirection represents the chronological ordering of a log file.
type LogDirection int

const (
	DirUnknown LogDirection = iota
	DirAscending
	DirDescending
)

const indexMagic = "LIDX0001"

type sparseLineIndex struct {
	Step        uint32
	TotalLines  int64
	Offsets     []int64
	FileSize    int64
	ModTimeNano int64
}

func loadSparseIndex(idxPath string, expectedSize, expectedModTimeNano int64) (*sparseLineIndex, error) {
	f, err := os.Open(idxPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	header := make([]byte, 36)
	if _, err := io.ReadFull(f, header); err != nil {
		return nil, err
	}
	if string(header[0:8]) != indexMagic {
		return nil, os.ErrInvalid
	}

	step := binary.LittleEndian.Uint32(header[8:12])
	totalLines := int64(binary.LittleEndian.Uint64(header[12:20]))
	fileSize := int64(binary.LittleEndian.Uint64(header[20:28]))
	modTimeNano := int64(binary.LittleEndian.Uint64(header[28:36]))

	if expectedSize > 0 && fileSize != expectedSize {
		return nil, os.ErrInvalid
	}
	if expectedModTimeNano > 0 && modTimeNano != expectedModTimeNano {
		return nil, os.ErrInvalid
	}
	if step == 0 || totalLines <= 0 {
		return nil, os.ErrInvalid
	}

	expectedEntries := (totalLines + int64(step) - 1) / int64(step)
	buf := make([]byte, expectedEntries*8)
	if _, err := io.ReadFull(f, buf); err != nil {
		return nil, err
	}

	offsets := make([]int64, expectedEntries)
	for i := int64(0); i < expectedEntries; i++ {
		offsets[i] = int64(binary.LittleEndian.Uint64(buf[i*8 : (i+1)*8]))
	}

	return &sparseLineIndex{
		Step:        step,
		TotalLines:  totalLines,
		Offsets:     offsets,
		FileSize:    fileSize,
		ModTimeNano: modTimeNano,
	}, nil
}

func probeDirection(f *os.File, fileSize int64, loc *time.Location) LogDirection {
	if fileSize < 512 {
		return DirUnknown
	}

	extractTimes := func(offset int64, length int) []time.Time {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return nil
		}
		buf := make([]byte, length)
		n, err := f.Read(buf)
		if err != nil && err != io.EOF {
			return nil
		}
		buf = buf[:n]

		var times []time.Time
		scanner := bufio.NewScanner(bytes.NewReader(buf))
		for scanner.Scan() && len(times) < 5 {
			line := scanner.Text()
			if t, ok := ParseTimestamp(line, loc); ok && !t.IsZero() {
				times = append(times, t)
			}
		}
		return times
	}

	headBufSize := 64 * 1024
	if fileSize <= int64(headBufSize) {
		// Small file: extract all timestamps from head buffer
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return DirUnknown
		}
		buf := make([]byte, fileSize)
		n, _ := io.ReadFull(f, buf)
		var times []time.Time
		scanner := bufio.NewScanner(bytes.NewReader(buf[:n]))
		for scanner.Scan() {
			line := scanner.Text()
			if t, ok := ParseTimestamp(line, loc); ok && !t.IsZero() {
				times = append(times, t)
			}
		}
		if len(times) < 2 {
			return DirUnknown
		}
		first := times[0]
		last := times[len(times)-1]
		if last.Sub(first) > 2*time.Second {
			return DirAscending
		}
		if first.Sub(last) > 2*time.Second {
			return DirDescending
		}
		return DirUnknown
	}

	headTimes := extractTimes(0, headBufSize)
	if len(headTimes) == 0 {
		return DirUnknown
	}

	tailOffset := fileSize - int64(headBufSize)
	tailTimes := extractTimes(tailOffset, headBufSize)
	if len(tailTimes) == 0 {
		return DirUnknown
	}

	medianTime := func(ts []time.Time) time.Time {
		sorted := make([]time.Time, len(ts))
		copy(sorted, ts)
		sort.Slice(sorted, func(i, j int) bool { return sorted[i].Before(sorted[j]) })
		return sorted[len(sorted)/2]
	}

	headMedian := medianTime(headTimes)
	tailMedian := medianTime(tailTimes)

	diff := tailMedian.Sub(headMedian)
	if diff > 2*time.Second {
		return DirAscending
	}
	if -diff > 2*time.Second {
		return DirDescending
	}

	return DirUnknown
}

func countNewlines(f *os.File, from, to int64) (int64, error) {
	if from >= to {
		return 0, nil
	}
	if _, err := f.Seek(from, io.SeekStart); err != nil {
		return 0, err
	}
	remain := to - from
	buf := make([]byte, 1024*1024)
	count := int64(0)
	for remain > 0 {
		readSize := len(buf)
		if int64(readSize) > remain {
			readSize = int(remain)
		}
		n, err := f.Read(buf[:readSize])
		if n > 0 {
			count += int64(bytes.Count(buf[:n], []byte{'\n'}))
			remain -= int64(n)
		}
		if err != nil {
			if err == io.EOF {
				break
			}
			return count, err
		}
	}
	return count, nil
}

// IsStaticSnapshotFile returns true if the filename represents a point-in-time system snapshot,
// hardware state, or command dump rather than a sequential time-series log stream.
func IsStaticSnapshotFile(filePath string) bool {
	base := strings.ToLower(filepath.Base(filePath))
	patterns := []string{
		"buddyinfo",
		"meminfo",
		"slabinfo",
		"interrupts",
		"ipcs",
		"ibdiagnet",
		"iblinkinfo",
		"rdma_sysinfo",
		"logrotate.status",
		"cpu-usage",
		"cpu-stack",
		"cpu-stat",
		"iostat",
		"net-stat",
		"netstat",
		"sar-date",
		"top-data",
		"vmstat",
		"xnet-collect",
		"zoneinfo",
	}
	for _, p := range patterns {
		if strings.Contains(base, p) {
			return true
		}
	}
	return false
}

func streamSnapshotDirect(ctx context.Context, f *os.File, fileSize int64, output string, opts ScanOptions) (ScanResult, string, int64, error) {
	started := time.Now()
	res := ScanResult{
		Version:      ScannerVersion,
		Status:       "running",
		Options:      opts,
		TotalBytes:   fileSize,
		LinesScanned: 0,
		Levels:       map[string]int64{},
		Histogram:    map[string]int64{},
		Traces:       map[string]int64{},
		Errors:       []string{},
		Clusters:     []LogCluster{},
		Preview:      []LogMatch{},
	}

	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return res, "", 0, err
	}

	outPart := output + ".part"
	mapPart := output + ".map.part"
	out, err := os.OpenFile(outPart, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return res, "", 0, err
	}
	mapping, err := os.OpenFile(mapPart, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		out.Close()
		return res, "", 0, err
	}

	h := sha256.New()
	writer := bufio.NewWriter(io.MultiWriter(out, h))
	mapWriter := bufio.NewWriter(mapping)

	reader := bufio.NewReaderSize(f, 64*1024)
	var curLine int64 = 1
	var outSize int64 = 0
	var procErr error

	for {
		if e := ctx.Err(); e != nil {
			procErr = e
			break
		}
		line, n, _, readErr := boundedLine(ctx, reader)
		if n == 0 && readErr == io.EOF {
			break
		}
		if readErr != nil && readErr != io.EOF {
			procErr = readErr
			break
		}
		res.LinesScanned++
		thisLine := curLine
		curLine++

		text := strings.TrimSuffix(strings.TrimSuffix(string(line), "\n"), "\r")
		written, err := writer.WriteString(text + "\n")
		if err != nil {
			procErr = err
			break
		}
		outSize += int64(written)
		if err := binary.Write(mapWriter, binary.LittleEndian, thisLine); err != nil {
			procErr = err
			break
		}
		if readErr == io.EOF {
			break
		}
	}

	if wErr := writer.Flush(); procErr == nil {
		procErr = wErr
	}
	if mErr := mapWriter.Flush(); procErr == nil {
		procErr = mErr
	}
	_ = out.Close()
	_ = mapping.Close()

	if procErr != nil {
		_ = os.Remove(outPart)
		_ = os.Remove(mapPart)
		res.Status = "failed"
		res.DurationMS = time.Since(started).Milliseconds()
		return res, "", 0, procErr
	}

	if err := os.Rename(mapPart, output+".map"); err != nil {
		_ = os.Remove(outPart)
		_ = os.Remove(mapPart)
		return res, "", 0, err
	}
	if err := os.Rename(outPart, output); err != nil {
		_ = os.Remove(output + ".map")
		_ = os.Remove(outPart)
		return res, "", 0, err
	}

	res.MatchCount = res.LinesScanned
	res.MatchCountExact = true
	res.ScanComplete = true
	res.ResultSetComplete = true
	res.Status = "completed"
	res.ResultBytes = outSize
	res.ResultSHA256 = hex.EncodeToString(h.Sum(nil))
	res.DurationMS = time.Since(started).Milliseconds()
	if opts.ExpectedSourceSHA256 != "" {
		res.SourceSHA256 = opts.ExpectedSourceSHA256
	} else {
		res.SourceSHA256 = res.ResultSHA256
	}
	return res, res.ResultSHA256, outSize, nil
}

// MaterializeTimeWindow extracts log lines within the specified time window.
// It uses directional probing and binary search with checkpoint jumping for fast slicing.
func MaterializeTimeWindow(ctx context.Context, input, matches, output string, opts ScanOptions) (ScanResult, string, int64, error) {
	// If query terms, regex, or specific log level filtering are requested, fallback to RunScan
	if len(opts.Terms) > 0 || opts.Query != "" || (opts.Level != "" && strings.ToUpper(opts.Level) != "ALL") || opts.Regex {
		return fallbackMaterializeViaScan(ctx, input, matches, output, opts)
	}

	f, err := os.Open(input)
	if err != nil {
		return ScanResult{}, "", 0, err
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil {
		return ScanResult{}, "", 0, err
	}
	fileSize := fi.Size()

	if IsStaticSnapshotFile(input) || (opts.SourceFile != "" && IsStaticSnapshotFile(opts.SourceFile)) {
		// Fast-path for point-in-time system snapshots: snapshots do not have individual line timestamps.
		// Slicing them by timestamp empties them to 0 bytes and wastes minutes of CPU regex scanning.
		// Preserve full snapshot content with 1:1 line map.
		return streamSnapshotDirect(ctx, f, fileSize, output, opts)
	}

	loc := time.UTC
	if opts.Timezone != "" {
		var locErr error
		loc, locErr = time.LoadLocation(opts.Timezone)
		if locErr != nil {
			return ScanResult{}, "", 0, locErr
		}
	}

	var lower, upper time.Time
	if opts.StartTime != "" {
		var ok bool
		lower, ok = ParseTimestamp(opts.StartTime, loc)
		if !ok {
			return ScanResult{}, "", 0, errors.New("invalid start_time")
		}
	}
	if opts.EndTime != "" {
		var ok bool
		upper, ok = ParseTimestamp(opts.EndTime, loc)
		if !ok {
			return ScanResult{}, "", 0, errors.New("invalid end_time")
		}
	}
	if !lower.IsZero() && !upper.IsZero() && lower.After(upper) {
		return ScanResult{}, "", 0, errors.New("reversed time window")
	}

	direction := probeDirection(f, fileSize, loc)
	if direction == DirUnknown {
		// Safe fallback: sequential direct stream write (no intermediate JSON file)
		return streamMaterializeDirect(ctx, f, fileSize, fi.ModTime().UnixNano(), input, output, opts, lower, upper, loc, DirUnknown, 0, 1)
	}

	// Try loading sparse line index (.lidx) if available
	idxPath := input + ".lidx"
	sIdx, _ := loadSparseIndex(idxPath, fileSize, fi.ModTime().UnixNano())

	var startOffset int64
	var startLine int64 = 1

	if direction == DirAscending {
		if !lower.IsZero() {
			if sIdx != nil && len(sIdx.Offsets) > 1 {
				// Binary search across checkpoint offsets
				low := 0
				high := len(sIdx.Offsets) - 1
				for low < high {
					mid := (low + high + 1) / 2
					t := readLineTimestampAtOffset(f, sIdx.Offsets[mid], loc)
					if t.IsZero() || t.Before(lower) {
						low = mid
					} else {
						high = mid - 1
					}
				}
				// Safety margin: rewind 2 checkpoints (up to 10000 lines)
				targetCheckpoint := low - 2
				if targetCheckpoint < 0 {
					targetCheckpoint = 0
				}
				startOffset = sIdx.Offsets[targetCheckpoint]
				startLine = 1 + int64(targetCheckpoint)*int64(sIdx.Step)
			} else if fileSize > 1024*1024 {
				// Binary seek on file byte offsets
				targetOffset := binarySeekOffset(f, fileSize, lower, loc, true)
				// Safety margin: rewind 64KB
				safetyOffset := targetOffset - 64*1024
				if safetyOffset < 0 {
					safetyOffset = 0
				}
				if safetyOffset > 0 {
					// Align to line boundary
					safetyOffset = alignToNextLine(f, safetyOffset)
				}
				startOffset = safetyOffset
				newlines, _ := countNewlines(f, 0, startOffset)
				startLine = 1 + newlines
			}
		}
	} else if direction == DirDescending {
		if !upper.IsZero() {
			if sIdx != nil && len(sIdx.Offsets) > 1 {
				// In descending files, timestamps decrease as offset increases.
				// Find first checkpoint where timestamp <= upper.
				low := 0
				high := len(sIdx.Offsets) - 1
				for low < high {
					mid := (low + high + 1) / 2
					t := readLineTimestampAtOffset(f, sIdx.Offsets[mid], loc)
					if t.IsZero() || t.After(upper) {
						low = mid
					} else {
						high = mid - 1
					}
				}
				targetCheckpoint := low - 2
				if targetCheckpoint < 0 {
					targetCheckpoint = 0
				}
				startOffset = sIdx.Offsets[targetCheckpoint]
				startLine = 1 + int64(targetCheckpoint)*int64(sIdx.Step)
			} else if fileSize > 1024*1024 {
				targetOffset := binarySeekOffset(f, fileSize, upper, loc, false)
				safetyOffset := targetOffset - 64*1024
				if safetyOffset < 0 {
					safetyOffset = 0
				}
				if safetyOffset > 0 {
					safetyOffset = alignToNextLine(f, safetyOffset)
				}
				startOffset = safetyOffset
				newlines, _ := countNewlines(f, 0, startOffset)
				startLine = 1 + newlines
			}
		}
	}

	return streamMaterializeDirect(ctx, f, fileSize, fi.ModTime().UnixNano(), input, output, opts, lower, upper, loc, direction, startOffset, startLine)
}

func readLineTimestampAtOffset(f *os.File, offset int64, loc *time.Location) time.Time {
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return time.Time{}
	}
	r := bufio.NewReaderSize(f, 4096)
	line, err := r.ReadString('\n')
	if err != nil && len(line) == 0 {
		return time.Time{}
	}
	t, ok := ParseTimestamp(line, loc)
	if ok {
		return t
	}
	// Try next line if current line didn't contain timestamp
	line2, err2 := r.ReadString('\n')
	if err2 != nil && len(line2) == 0 {
		return time.Time{}
	}
	t2, _ := ParseTimestamp(line2, loc)
	return t2
}

func alignToNextLine(f *os.File, offset int64) int64 {
	if offset <= 0 {
		return 0
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return offset
	}
	r := bufio.NewReaderSize(f, 4096)
	skipped := int64(0)
	for {
		b, err := r.ReadByte()
		if err != nil {
			return offset
		}
		skipped++
		if b == '\n' {
			return offset + skipped
		}
	}
}

func binarySeekOffset(f *os.File, fileSize int64, target time.Time, loc *time.Location, ascending bool) int64 {
	low := int64(0)
	high := fileSize
	for high-low > 64*1024 {
		mid := (low + high) / 2
		aligned := alignToNextLine(f, mid)
		if aligned >= high {
			break
		}
		t := readLineTimestampAtOffset(f, aligned, loc)
		if t.IsZero() {
			low = aligned + 1
			continue
		}
		if ascending {
			if t.Before(target) {
				low = aligned
			} else {
				high = aligned
			}
		} else {
			if t.After(target) {
				low = aligned
			} else {
				high = aligned
			}
		}
	}
	return low
}

func streamMaterializeDirect(ctx context.Context, f *os.File, fileSize, modTimeNano int64, input, output string, opts ScanOptions, lower, upper time.Time, loc *time.Location, direction LogDirection, startOffset, startLine int64) (ScanResult, string, int64, error) {
	started := time.Now()
	res := ScanResult{
		Version:      ScannerVersion,
		Status:       "running",
		Options:      opts,
		TotalBytes:   fileSize,
		LinesScanned: 0,
		Levels:       map[string]int64{},
		Histogram:    map[string]int64{},
		Traces:       map[string]int64{},
		Errors:       []string{},
		Clusters:     []LogCluster{},
		Preview:      []LogMatch{},
	}

	if _, err := f.Seek(startOffset, io.SeekStart); err != nil {
		return res, "", 0, err
	}

	outPart := output + ".part"
	mapPart := output + ".map.part"
	out, err := os.OpenFile(outPart, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return res, "", 0, err
	}
	mapping, err := os.OpenFile(mapPart, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		out.Close()
		return res, "", 0, err
	}

	h := sha256.New()
	writer := bufio.NewWriter(io.MultiWriter(out, h))
	mapWriter := bufio.NewWriter(mapping)

	var lastTime time.Time
	consecutiveBeyondLimit := 0
	curPhysicalLine := startLine
	matchCount := int64(0)
	outSize := int64(0)

	reader := bufio.NewReaderSize(f, 64*1024)

	var procErr error
	for {
		if e := ctx.Err(); e != nil {
			procErr = e
			break
		}

		line, n, large, readErr := boundedLine(ctx, reader)
		if n == 0 && readErr == io.EOF {
			break
		}
		if readErr != nil && readErr != io.EOF {
			procErr = readErr
			break
		}

		res.LinesScanned++
		thisLineNumber := curPhysicalLine
		curPhysicalLine++

		if large {
			res.UnparsedRecords++
			if readErr == io.EOF {
				break
			}
			continue
		}

		text := strings.TrimSuffix(strings.TrimSuffix(string(line), "\n"), "\r")
		timestamp, ok := ParseTimestamp(text, loc)
		if ok {
			lastTime = timestamp
		} else if len(text) > 0 && (text[0] == ' ' || text[0] == '\t') && !lastTime.IsZero() {
			timestamp = lastTime
			res.InheritedTimestampLines++
		}

		selected := true
		if !lower.IsZero() || !upper.IsZero() {
			if timestamp.IsZero() {
				res.ExcludedNoTimestamp++
				selected = false
			} else if !lower.IsZero() && timestamp.Before(lower) {
				selected = false
				if direction == DirDescending && !timestamp.IsZero() {
					consecutiveBeyondLimit++
					if consecutiveBeyondLimit >= 100 {
						// Early stop: descending log has passed below lower bound
						break
					}
				}
			} else if !upper.IsZero() && timestamp.After(upper) {
				selected = false
				if direction == DirAscending && !timestamp.IsZero() {
					consecutiveBeyondLimit++
					if consecutiveBeyondLimit >= 100 {
						// Early stop: ascending log has passed above upper bound
						break
					}
				}
			} else {
				consecutiveBeyondLimit = 0
			}
		}

		if selected {
			written, err := writer.WriteString(text + "\n")
			if err != nil {
				procErr = err
				break
			}
			outSize += int64(written)
			if err := binary.Write(mapWriter, binary.LittleEndian, thisLineNumber); err != nil {
				procErr = err
				break
			}
			matchCount++
		}

		if readErr == io.EOF {
			break
		}
	}

	if wErr := writer.Flush(); procErr == nil {
		procErr = wErr
	}
	if mErr := mapWriter.Flush(); procErr == nil {
		procErr = mErr
	}
	_ = out.Close()
	_ = mapping.Close()

	if procErr != nil {
		_ = os.Remove(outPart)
		_ = os.Remove(mapPart)
		res.Status = "failed"
		res.DurationMS = time.Since(started).Milliseconds()
		return res, "", 0, procErr
	}

	if err := os.Rename(mapPart, output+".map"); err != nil {
		_ = os.Remove(outPart)
		_ = os.Remove(mapPart)
		return res, "", 0, err
	}
	if err := os.Rename(outPart, output); err != nil {
		_ = os.Remove(output + ".map")
		_ = os.Remove(outPart)
		return res, "", 0, err
	}

	res.MatchCount = matchCount
	res.MatchCountExact = true
	res.ScanComplete = true
	res.ResultSetComplete = true
	res.Status = "completed"
	res.ResultBytes = outSize
	res.ResultSHA256 = hex.EncodeToString(h.Sum(nil))
	res.DurationMS = time.Since(started).Milliseconds()

	if opts.ExpectedSourceSHA256 != "" {
		res.SourceSHA256 = opts.ExpectedSourceSHA256
	} else {
		// If input is under 20MB or expected is not provided, quickly calculate input SHA256
		if _, err := f.Seek(0, io.SeekStart); err == nil {
			ih := sha256.New()
			_, _ = io.Copy(ih, f)
			res.SourceSHA256 = hex.EncodeToString(ih.Sum(nil))
		}
	}

	return res, res.ResultSHA256, outSize, nil
}

func fallbackMaterializeViaScan(ctx context.Context, input, matches, output string, opts ScanOptions) (ScanResult, string, int64, error) {
	result, e := RunScan(ctx, input, matches, opts)
	if e != nil {
		return result, "", 0, e
	}
	defer os.Remove(matches)
	in, e := os.Open(matches)
	if e != nil {
		return result, "", 0, e
	}
	defer in.Close()
	out, e := os.OpenFile(output+".part", os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if e != nil {
		return result, "", 0, e
	}
	mapping, e := os.OpenFile(output+".map.part", os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if e != nil {
		out.Close()
		return result, "", 0, e
	}
	h := sha256.New()
	writer := bufio.NewWriter(io.MultiWriter(out, h))
	mapWriter := bufio.NewWriter(mapping)
	decoder := json.NewDecoder(in)
	size := int64(0)
	for decoder.More() {
		if e = ctx.Err(); e != nil {
			break
		}
		var m LogMatch
		if e = decoder.Decode(&m); e != nil {
			break
		}
		n, er := writer.WriteString(m.Content + "\n")
		size += int64(n)
		if er != nil {
			e = er
			break
		}
		if e = binary.Write(mapWriter, binary.LittleEndian, m.Line); e != nil {
			break
		}
	}
	if er := writer.Flush(); e == nil {
		e = er
	}
	if er := mapWriter.Flush(); e == nil {
		e = er
	}
	if er := out.Close(); e == nil {
		e = er
	}
	if er := mapping.Close(); e == nil {
		e = er
	}
	if e == nil {
		e = os.Rename(output+".map.part", output+".map")
	}
	if e == nil {
		e = os.Rename(output+".part", output)
	}
	if e != nil {
		_ = os.Remove(output + ".part")
		_ = os.Remove(output + ".map.part")
		return result, "", 0, e
	}
	return result, hex.EncodeToString(h.Sum(nil)), size, nil
}
