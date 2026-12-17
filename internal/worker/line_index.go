package worker

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"io"
	"os"
	"strings"
	"sync"
	"unicode/utf8"

	"dist-log-analyzer/internal/model"

	lru "github.com/hashicorp/golang-lru/v2"
)

const (
	indexStep                = 5000            // 每 5000 行记录一个文件字节偏移量
	indexMagic               = "LIDX0001"      // 8 字节文件魔数
	minFileSizeBytesForIndex = 4 * 1024 * 1024 // 4MB 以上的文件开启稀疏行号索引
)

type SparseLineIndex struct {
	Step        uint32
	TotalLines  int64
	Offsets     []int64 // Offsets[k] 对应行号 (1 + k * Step) 的字节偏移
	FileSize    int64
	ModTimeNano int64
}

const numIndexStripes = 64

type indexStripeLock struct {
	locks [numIndexStripes]sync.Mutex
}

func (s *indexStripeLock) getLock(key string) *sync.Mutex {
	var h uint32
	for i := 0; i < len(key); i++ {
		h = 31*h + uint32(key[i])
	}
	return &s.locks[h%numIndexStripes]
}

var (
	indexStripes  indexStripeLock
	indexLRUCache *lru.Cache[string, *SparseLineIndex]
	indexLRUOnce  sync.Once
)

func getIndexLRUCache() *lru.Cache[string, *SparseLineIndex] {
	indexLRUOnce.Do(func() {
		cache, err := lru.New[string, *SparseLineIndex](1000)
		if err == nil {
			indexLRUCache = cache
		}
	})
	return indexLRUCache
}

// GetExistingLineIndex 仅查询内存 LRU 与已落盘的 .lidx 索引，绝不触发全文件同步扫描
func GetExistingLineIndex(filePath string) (*SparseLineIndex, bool) {
	fi, err := os.Stat(filePath)
	if err != nil || fi.Size() < minFileSizeBytesForIndex {
		return nil, false
	}

	cache := getIndexLRUCache()
	if cache != nil {
		if idx, ok := cache.Get(filePath); ok && idx != nil && idx.FileSize == fi.Size() && idx.ModTimeNano == fi.ModTime().UnixNano() {
			return idx, true
		}
	}

	idxPath := filePath + ".lidx"
	if idx, err := loadLineIndexFromDisk(idxPath, fi.Size(), fi.ModTime().UnixNano()); err == nil && idx != nil {
		if cache != nil {
			cache.Add(filePath, idx)
		}
		return idx, true
	}
	return nil, false
}

// GetOrBuildLineIndex 获取或构建指定文件的稀疏行号索引 (支持多文件并发构建，带 LRU 容量上限)
func GetOrBuildLineIndex(filePath string) (*SparseLineIndex, error) {
	fi, err := os.Stat(filePath)
	if err != nil {
		return nil, err
	}

	if fi.Size() < minFileSizeBytesForIndex {
		return nil, nil // 小于阈值无需构建索引
	}

	cache := getIndexLRUCache()

	// 1. 检查内存 LRU 缓存
	if cache != nil {
		if idx, ok := cache.Get(filePath); ok && idx != nil && idx.FileSize == fi.Size() && idx.ModTimeNano == fi.ModTime().UnixNano() {
			return idx, nil
		}
	}

	// 2. 检查磁盘索引文件 (.lidx)
	idxPath := filePath + ".lidx"
	if idx, err := loadLineIndexFromDisk(idxPath, fi.Size(), fi.ModTime().UnixNano()); err == nil && idx != nil {
		if cache != nil {
			cache.Add(filePath, idx)
		}
		return idx, nil
	}

	// 3. 条带化细粒度单飞构建，允许不同文件并行构建，同文件并发防重
	lock := indexStripes.getLock(filePath)
	lock.Lock()
	defer lock.Unlock()

	// 双重检查
	if cache != nil {
		if idx, ok := cache.Get(filePath); ok && idx != nil && idx.FileSize == fi.Size() && idx.ModTimeNano == fi.ModTime().UnixNano() {
			return idx, nil
		}
	}

	idx, err := buildSparseLineIndex(filePath, fi.Size(), fi.ModTime().UnixNano())
	if err != nil {
		return nil, err
	}

	// 持久化到磁盘 (索引体积极小，同步写入以避免异步协程与外部目录清理引发竞态冲突)
	_ = saveLineIndexToDisk(idxPath, idx)

	if cache != nil {
		cache.Add(filePath, idx)
	}

	return idx, nil
}

// buildSparseLineIndex 极速扫描文件并建立稀疏索引
func buildSparseLineIndex(filePath string, fileSize, modTimeNano int64) (*SparseLineIndex, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	adviseSequential(f)

	idx := &SparseLineIndex{
		Step:        indexStep,
		FileSize:    fileSize,
		ModTimeNano: modTimeNano,
		Offsets:     []int64{0}, // 第 1 行偏移始终为 0
	}

	buf := make([]byte, 1024*1024)
	var currentFileOffset int64 = 0
	var lineCount int64 = 0

	for {
		n, rerr := f.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			pos := 0
			for {
				newlineIdx := bytes.IndexByte(chunk[pos:], '\n')
				if newlineIdx == -1 {
					break
				}
				lineCount++
				absNewlineOffset := currentFileOffset + int64(pos+newlineIdx)
				if lineCount%int64(idx.Step) == 0 {
					// 记录下一个字符（即下一行的起始位置）作为偏移
					idx.Offsets = append(idx.Offsets, absNewlineOffset+1)
				}
				pos += newlineIdx + 1
			}
			currentFileOffset += int64(n)
		}
		if rerr != nil {
			if rerr == io.EOF {
				break
			}
			return nil, rerr
		}
	}

	idx.TotalLines = lineCount
	return idx, nil
}

func loadLineIndexFromDisk(idxPath string, expectedSize, expectedModTimeNano int64) (*SparseLineIndex, error) {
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

	if fileSize != expectedSize || modTimeNano != expectedModTimeNano {
		return nil, os.ErrInvalid
	}

	fi, _ := f.Stat()
	payloadSize := fi.Size() - 36
	if payloadSize%8 != 0 {
		return nil, os.ErrInvalid
	}

	count := payloadSize / 8
	offsets := make([]int64, count)
	if err := binary.Read(f, binary.LittleEndian, &offsets); err != nil {
		return nil, err
	}

	return &SparseLineIndex{
		Step:        step,
		TotalLines:  totalLines,
		Offsets:     offsets,
		FileSize:    fileSize,
		ModTimeNano: modTimeNano,
	}, nil
}

func saveLineIndexToDisk(idxPath string, idx *SparseLineIndex) error {
	tmpPath := idxPath + ".tmp"
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		return err
	}
	defer f.Close()

	bw := bufio.NewWriterSize(f, 64*1024)

	header := make([]byte, 36)
	copy(header[0:8], indexMagic)
	binary.LittleEndian.PutUint32(header[8:12], idx.Step)
	binary.LittleEndian.PutUint64(header[12:20], uint64(idx.TotalLines))
	binary.LittleEndian.PutUint64(header[20:28], uint64(idx.FileSize))
	binary.LittleEndian.PutUint64(header[28:36], uint64(idx.ModTimeNano))

	if _, err := bw.Write(header); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}

	if err := binary.Write(bw, binary.LittleEndian, idx.Offsets); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}

	if err := bw.Flush(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}

	_ = f.Close()
	return os.Rename(tmpPath, idxPath)
}

func countFileLinesFast(filePath string) int64 {
	f, err := os.Open(filePath)
	if err != nil {
		return 0
	}
	defer f.Close()
	var count int64
	buf := make([]byte, 64*1024)
	lastByte := byte('\n')
	for {
		n, err := f.Read(buf)
		if n > 0 {
			count += int64(bytes.Count(buf[:n], []byte{'\n'}))
			lastByte = buf[n-1]
		}
		if err != nil {
			break
		}
	}
	if lastByte != '\n' {
		count++
	}
	return count
}

// ReadFileLinesWithIndex 结合稀疏行号索引，实现任意行号秒级直达读取
func ReadFileLinesWithIndex(filePath string, startLine, limit int) (lines []string, hasMore bool, totalLines int64, err error) {
	lines, hasMore, _, totalLines, err = ReadFileLinesWithIndexAndStart(filePath, startLine, limit)
	return lines, hasMore, totalLines, err
}

// ReadFileLinesWithIndexAndStart 结合稀疏行号索引读取行，并返回实际计算后的绝对起始行号 (支持负数尾部倒读)
func ReadFileLinesWithIndexAndStart(filePath string, startLine, limit int) (lines []string, hasMore bool, actualStart int, totalLines int64, err error) {
	// limit <= 0 表示读取全量（单次上限 100,000 行），支持完整加载数万行表格
	if limit <= 0 {
		limit = 100000
	} else if limit > 100000 {
		limit = 100000
	}
	if startLine < 0 {
		idx, _ := GetOrBuildLineIndex(filePath)
		if idx != nil && idx.TotalLines > 0 {
			totalLines = idx.TotalLines
		} else {
			totalLines = countFileLinesFast(filePath)
		}
		actual := int(totalLines) + startLine + 1
		if actual < 1 {
			actual = 1
		}
		startLine = actual
	} else if startLine == 0 {
		startLine = 1
	}
	actualStart = startLine

	f, err := os.Open(filePath)
	if err != nil {
		return nil, false, 0, 0, err
	}
	defer f.Close()

	var seekOffset int64 = 0
	currentLine := 0

	// 嗅探并自适应包装文件流编码 (支持 UTF-8/BOM/UTF-16/GBK)
	wrappedReader, enc, _ := model.DetectAndWrapReader(f)

	// 仅在纯 UTF-8 且无状态流解码场景下使用稀疏字节索引跳转，避免破坏 GBK / UTF-16 字节边界
	if enc == "utf-8" || enc == "utf-8-bom" {
		// startLine <= 1（从文件头打开）时只读已有索引，避免同步全盘扫描阻塞首屏读取
		var idx *SparseLineIndex
		if startLine <= 1 {
			idx, _ = GetExistingLineIndex(filePath)
		} else {
			idx, _ = GetOrBuildLineIndex(filePath)
		}
		if idx != nil {
			totalLines = idx.TotalLines
			if startLine > 1 && len(idx.Offsets) > 0 {
				bucket := (startLine - 1) / int(idx.Step)
				if bucket >= len(idx.Offsets) {
					bucket = len(idx.Offsets) - 1
				}
				if bucket >= 0 {
					seekOffset = idx.Offsets[bucket]
					currentLine = bucket * int(idx.Step)
				}
			}
		}

		if seekOffset > 0 {
			if _, err := f.Seek(seekOffset, io.SeekStart); err != nil {
				_, _ = f.Seek(0, io.SeekStart)
				currentLine = 0
			} else {
				// seek 成功后，以当前位置作为读取器
				wrappedReader = f
			}
		}
	}

	scanner := bufio.NewScanner(wrappedReader)
	bufPtr := searchBufPool.Get().(*[]byte)
	defer searchBufPool.Put(bufPtr)
	scanner.Buffer(*bufPtr, 10*1024*1024)

	lines = make([]string, 0, limit)
	for scanner.Scan() {
		currentLine++
		if currentLine < startLine {
			continue
		}
		txt := scanner.Text()
		if !utf8.ValidString(txt) {
			txt = model.NormalizeString(txt)
		}
		if currentLine == 1 {
			txt = strings.TrimPrefix(txt, "\ufeff")
		}
		lines = append(lines, txt)
		if len(lines) >= limit {
			break
		}
	}

	if len(lines) >= limit && scanner.Scan() {
		hasMore = true
	}

	return lines, hasMore, actualStart, totalLines, nil
}

// ComputeChunkStartLines 毫秒级预计算各分块在原始文件中的绝对起始行号 (1-indexed)
// 每个切片分块在 startOffset 处如果被截断，会 discard 到第一个换行符 \n，本函数与该行为严格对齐
func ComputeChunkStartLines(filePath string, chunkOffsets []int64) []int {
	n := len(chunkOffsets)
	if n == 0 {
		return []int{}
	}
	startLines := make([]int, n)
	startLines[0] = 1
	if n == 1 {
		return startLines
	}

	fi, err := os.Stat(filePath)
	if err != nil {
		return startLines
	}
	fileSize := fi.Size()

	file, err := os.Open(filePath)
	if err != nil {
		return startLines
	}
	defer file.Close()

	// 计算每个分块经丢弃未对齐残行后，实际开始解析的物理字节偏移
	effectiveOffsets := make([]int64, n)
	effectiveOffsets[0] = 0

	for i := 1; i < n; i++ {
		rawOffset := chunkOffsets[i]
		if rawOffset <= 0 {
			effectiveOffsets[i] = 0
			continue
		}
		if rawOffset >= fileSize {
			effectiveOffsets[i] = fileSize
			continue
		}

		// 检查 rawOffset 前一个字节是否为换行符 '\n'
		var prevByte [1]byte
		if _, pErr := file.Seek(rawOffset-1, io.SeekStart); pErr == nil {
			if nr, _ := file.Read(prevByte[:]); nr == 1 && prevByte[0] == '\n' {
				// 恰好对齐行首，无需 discard
				effectiveOffsets[i] = rawOffset
				continue
			}
		}

		// 落在行中间，扫描丢弃残行直至遇到 '\n'
		if _, sErr := file.Seek(rawOffset, io.SeekStart); sErr != nil {
			effectiveOffsets[i] = rawOffset
			continue
		}

		reader := bufio.NewReaderSize(file, 64*1024)
		discarded, _ := reader.ReadBytes('\n')
		alignedOffset := rawOffset + int64(len(discarded))
		if alignedOffset > fileSize {
			alignedOffset = fileSize
		}
		effectiveOffsets[i] = alignedOffset
	}

	// 确保 effectiveOffsets 单调不减
	for i := 1; i < n; i++ {
		if effectiveOffsets[i] < effectiveOffsets[i-1] {
			effectiveOffsets[i] = effectiveOffsets[i-1]
		}
	}

	counts := make([]int, n)
	var wg sync.WaitGroup
	for i := 0; i < n-1; i++ {
		s := effectiveOffsets[i]
		e := effectiveOffsets[i+1]
		if e <= s {
			continue
		}
		wg.Add(1)
		go func(idx int, start, end int64) {
			defer wg.Done()
			f, err := os.Open(filePath)
			if err != nil {
				return
			}
			defer f.Close()
			if _, err := f.Seek(start, io.SeekStart); err != nil {
				return
			}
			buf := make([]byte, 256*1024)
			cur := start
			c := 0
			for cur < end {
				toRead := int64(len(buf))
				if end-cur < toRead {
					toRead = end - cur
				}
				nr, rErr := f.Read(buf[:toRead])
				if nr > 0 {
					c += bytes.Count(buf[:nr], []byte{'\n'})
					cur += int64(nr)
				}
				if rErr != nil {
					break
				}
			}
			counts[idx] = c
		}(i, s, e)
	}
	wg.Wait()

	for i := 1; i < n; i++ {
		startLines[i] = startLines[i-1] + counts[i-1]
	}
	return startLines
}
