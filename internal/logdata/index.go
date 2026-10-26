package logdata

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const indexStride int64 = 1024

var indexMu sync.Mutex

type LineContext struct {
	Lines         []LogMatch `json:"lines"`
	TotalLines    int64      `json:"total_lines"`
	SourceSHA256  string     `json:"source_sha256"`
	IndexCacheHit bool       `json:"index_cache_hit"`
	Truncated     bool       `json:"truncated"`
}
type lineIndexMeta struct {
	Size, Modified, Lines int64
	SHA256                string
}

// ReadIndexedContext builds a sparse physical-line index once, then seeks to a
// bounded block. Identity must include the caller's authorization domain.
func ReadIndexedContext(ctx context.Context, input, dir, identity string, start int64, count int) (LineContext, error) {
	var result LineContext
	if start < 1 || start > (1<<63-1)-100 || count < 1 || count > 100 {
		return result, fmt.Errorf("context requires positive line and 1..100 records")
	}
	indexMu.Lock()
	defer indexMu.Unlock()
	source, e := os.Open(input)
	if e != nil {
		return result, e
	}
	defer source.Close()
	info, e := source.Stat()
	if e != nil {
		return result, e
	}
	key := sha256.Sum256([]byte(fmt.Sprintf("line-index/1:%s:%d:%d", identity, info.Size(), info.ModTime().UnixNano())))
	path := filepath.Join(dir, hex.EncodeToString(key[:])+".idx")
	var meta lineIndexMeta
	data, err := os.ReadFile(path + ".json")
	valid := err == nil && json.Unmarshal(data, &meta) == nil && meta.Lines >= 0 && meta.Lines <= info.Size() && meta.Size == info.Size() && meta.Modified == info.ModTime().UnixNano()
	if valid {
		stat, er := os.Stat(path)
		valid = er == nil && stat.Size() == ((meta.Lines+indexStride-1)/indexStride)*8
	}
	if !valid {
		meta = lineIndexMeta{}
		// At most one offset per 1024 physical lines; reserve conservatively without
		// allocating an offset slice proportional to input length.
		estimate := info.Size()/indexStride*8 + 8
		if e = Reserve(dir, estimate); e != nil {
			return result, e
		}
		output, er := os.OpenFile(path+".part", os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
		if er != nil {
			return result, er
		}
		defer os.Remove(path + ".part")
		writer := bufio.NewWriter(BudgetWriter(output, dir, estimate))
		h := sha256.New()
		reader := bufio.NewReaderSize(io.TeeReader(ContextReader{Ctx: ctx, Reader: source}, h), 64<<10)
		var offset int64
		for {
			_, n, _, readErr := boundedLine(ctx, reader)
			if n > 0 {
				if meta.Lines%indexStride == 0 {
					if e = binary.Write(writer, binary.LittleEndian, offset); e != nil {
						break
					}
				}
				meta.Lines++
				offset += n
			}
			if readErr == io.EOF {
				break
			}
			if readErr != nil {
				e = readErr
				break
			}
		}
		if er = writer.Flush(); e == nil {
			e = er
		}
		if er = output.Close(); e == nil {
			e = er
		}
		after, er := source.Stat()
		if e == nil && (er != nil || after.Size() != info.Size() || !after.ModTime().Equal(info.ModTime())) {
			e = fmt.Errorf("source changed while indexing")
		}
		if e != nil {
			return result, e
		}
		meta.Size = info.Size()
		meta.Modified = info.ModTime().UnixNano()
		meta.SHA256 = hex.EncodeToString(h.Sum(nil))
		if e = os.Rename(path+".part", path); e != nil {
			return result, e
		}
		data, _ = json.Marshal(meta)
		if e = os.WriteFile(path+".json", data, 0600); e != nil {
			return result, e
		}
	}
	result.IndexCacheHit = valid
	result.TotalLines = meta.Lines
	result.SourceSHA256 = meta.SHA256
	Touch(path)
	Touch(path + ".json")
	if start > meta.Lines {
		return result, nil
	}
	index, e := os.Open(path)
	if e != nil {
		return result, e
	}
	defer index.Close()
	block := (start - 1) / indexStride
	var offset int64
	if _, e = index.Seek(block*8, io.SeekStart); e != nil {
		return result, e
	}
	if e = binary.Read(index, binary.LittleEndian, &offset); e != nil {
		return result, e
	}
	if _, e = source.Seek(offset, io.SeekStart); e != nil {
		return result, e
	}
	reader := bufio.NewReaderSize(source, 64<<10)
	remaining := 64 << 10
	for line := block*indexStride + 1; line < start+int64(count); line++ {
		raw, n, large, er := boundedLine(ctx, reader)
		if line >= start && n > 0 {
			if large {
				return result, fmt.Errorf("physical line %d exceeds supported record size; context incomplete", line)
			}
			content := strings.TrimRight(string(raw), "\r\n")
			truncated := len(content) > remaining
			if truncated {
				content = content[:remaining]
				result.Truncated = true
			}
			result.Lines = append(result.Lines, LogMatch{Line: line, Offset: offset, Content: content, ContentTruncated: truncated})
			remaining -= len(content)
			if remaining == 0 {
				result.Truncated = result.Truncated || line < start+int64(count)-1
				break
			}
		}
		offset += n
		if er == io.EOF {
			break
		}
		if er != nil {
			return result, er
		}
	}
	return result, nil
}
