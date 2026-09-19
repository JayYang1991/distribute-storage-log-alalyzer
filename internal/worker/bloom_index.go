package worker

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"io"
	"os"
	"sync"

	lru "github.com/hashicorp/golang-lru/v2"
)

const (
	bloomFilterBytes          = 2048            // 每个分块布隆过滤器扩展至 2048 字节 (16384 bits) 以极低误报容纳 Trigram
	bloomChunkLines           = 15000           // 每个分块约 15000 行
	bloomMagic                = "BIDX0003"      // 8 字节文件魔数 (版本 3: 3-gram Trigram 架构)
	minFileSizeBytesForBloom  = 1 * 1024 * 1024 // 1MB 以上的文件开启布隆索引
)

// BloomFilter 16384-bit 高效 Trigram 布隆过滤器
type BloomFilter [bloomFilterBytes]byte

func toLowerByte(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		return b + ('a' - 'A')
	}
	return b
}

func hashTrigram(tri uint32) (uint32, uint32) {
	// MurmurHash3 / Avalanche 式高效雪崩散列 (针对 24-bit trigram)
	h1 := tri * 0xcc9e2d51
	h1 = (h1 << 15) | (h1 >> 17)
	h1 *= 0x1b873593

	h2 := (h1 ^ (h1 >> 13)) * 0x85ebca6b
	if h2 == 0 {
		h2 = 0x5bd1e995
	}
	return h1, h2
}

// AddTrigrams 将单行文本中的所有 3 字节滑动窗口 (小写归一化) 写入布隆过滤器
func (b *BloomFilter) AddTrigrams(line []byte) {
	if len(line) < 3 {
		return
	}
	const numBits = uint32(bloomFilterBytes * 8)

	b0 := toLowerByte(line[0])
	b1 := toLowerByte(line[1])
	tri := (uint32(b0) << 8) | uint32(b1)

	for i := 2; i < len(line); i++ {
		b2 := toLowerByte(line[i])
		tri = ((tri << 8) | uint32(b2)) & 0xFFFFFF

		h1, h2 := hashTrigram(tri)
		p0 := h1 % numBits
		p1 := (h1 + h2) % numBits
		p2 := (h1 + 2*h2) % numBits

		b[p0/8] |= 1 << (p0 % 8)
		b[p1/8] |= 1 << (p1 % 8)
		b[p2/8] |= 1 << (p2 % 8)
	}
}

// Add 向后兼容包装
func (b *BloomFilter) Add(word []byte) {
	b.AddTrigrams(word)
}

// MayContain 判断目标文本是否可能存在于该布隆过滤器中 (向后兼容包装)
func (b *BloomFilter) MayContain(word []byte) bool {
	return b.MayContainSearchKeyword(word)
}

// MayContainSearchKeyword 依据 Trigram 布隆位图判定分块是否可能包含搜索关键字
// 若 keyword 长度 >= 3，只要其中任意一个 3-gram 在位图中缺失，即百分之百判定不存在 (Zero False Negative)
// 若 keyword 长度 < 3，Trigram 无法断定，安全返回 true (不跳过)
func (b *BloomFilter) MayContainSearchKeyword(kw []byte) bool {
	cleanKw := bytes.TrimSpace(kw)
	if len(cleanKw) < 3 {
		return true // 长度小于 3 时无法通过 trigram 排除，保守返回 true 杜绝漏检
	}

	const numBits = uint32(bloomFilterBytes * 8)

	b0 := toLowerByte(cleanKw[0])
	b1 := toLowerByte(cleanKw[1])
	tri := (uint32(b0) << 8) | uint32(b1)

	for i := 2; i < len(cleanKw); i++ {
		b2 := toLowerByte(cleanKw[i])
		tri = ((tri << 8) | uint32(b2)) & 0xFFFFFF

		h1, h2 := hashTrigram(tri)
		p0 := h1 % numBits
		if (b[p0/8] & (1 << (p0 % 8))) == 0 {
			return false
		}
		p1 := (h1 + h2) % numBits
		if (b[p1/8] & (1 << (p1 % 8))) == 0 {
			return false
		}
		p2 := (h1 + 2*h2) % numBits
		if (b[p2/8] & (1 << (p2 % 8))) == 0 {
			return false
		}
	}

	return true
}

// BloomChunkMeta 单个分块的元数据及布隆位图
type BloomChunkMeta struct {
	ChunkIndex  int32
	StartLine   int64
	LineCount   int32
	StartOffset int64
	EndOffset   int64
	Filter      BloomFilter
}

// ChunkBloomIndex 整个文件的分块布隆索引
type ChunkBloomIndex struct {
	FileSize    int64
	ModTimeNano int64
	TotalLines  int64
	Chunks      []BloomChunkMeta
}

const numBloomStripes = 64

type bloomStripeLock struct {
	locks [numBloomStripes]sync.Mutex
}

func (s *bloomStripeLock) getLock(key string) *sync.Mutex {
	var h uint32
	for i := 0; i < len(key); i++ {
		h = 31*h + uint32(key[i])
	}
	return &s.locks[h%numBloomStripes]
}

var (
	bloomStripes  bloomStripeLock
	bloomLRUCache *lru.Cache[string, *ChunkBloomIndex]
	bloomLRUOnce  sync.Once
)

func getBloomLRUCache() *lru.Cache[string, *ChunkBloomIndex] {
	bloomLRUOnce.Do(func() {
		cache, err := lru.New[string, *ChunkBloomIndex](1000)
		if err == nil {
			bloomLRUCache = cache
		}
	})
	return bloomLRUCache
}

var bloomBuildSem = make(chan struct{}, 2) // 全局最多允许 2 个大文件同时在后台构建布隆索引，防 I/O 争抢

// GetExistingBloomIndex 仅尝试从内存 LRU 缓存或磁盘持久化文件快速获取布隆索引。
// 若未构建或已过期，绝不阻塞当前在线请求，而是返回 nil 并触发后台受控异步构建。
func GetExistingBloomIndex(filePath string) (*ChunkBloomIndex, error) {
	fi, err := os.Stat(filePath)
	if err != nil {
		return nil, err
	}

	if fi.Size() < minFileSizeBytesForBloom {
		return nil, nil // 小于阈值无需布隆索引
	}

	cache := getBloomLRUCache()

	// 1. 检查内存 LRU 缓存
	if cache != nil {
		if idx, ok := cache.Get(filePath); ok && idx != nil && idx.FileSize == fi.Size() && idx.ModTimeNano == fi.ModTime().UnixNano() {
			return idx, nil
		}
	}

	// 2. 检查磁盘持久化文件 (.bidx)
	bidxPath := filePath + ".bidx"
	if idx, err := loadBloomIndexFromDisk(bidxPath, fi.Size(), fi.ModTime().UnixNano()); err == nil && idx != nil {
		if cache != nil {
			cache.Add(filePath, idx)
		}
		return idx, nil
	}

	// 3. 未就绪，触发受限后台异步构建，避免在线检索同步等待
	TriggerAsyncBloomBuild(filePath)
	return nil, nil
}

// TriggerAsyncBloomBuild 触发受限异步后台构建布隆索引，避免并发爆盘
func TriggerAsyncBloomBuild(filePath string) {
	go func() {
		select {
		case bloomBuildSem <- struct{}{}:
			defer func() { <-bloomBuildSem }()
			_, _ = GetOrBuildBloomIndex(filePath)
		default:
			// 信号量已满，避免后台协程无限积压
		}
	}()
}

// GetOrBuildBloomIndex 获取或构建指定大文件的分块布隆索引 (支持多文件并发构建，带 LRU 容量上限)
func GetOrBuildBloomIndex(filePath string) (*ChunkBloomIndex, error) {
	fi, err := os.Stat(filePath)
	if err != nil {
		return nil, err
	}

	if fi.Size() < minFileSizeBytesForBloom {
		return nil, nil // 小于阈值无需构建布隆索引
	}

	cache := getBloomLRUCache()

	// 1. 检查内存 LRU 缓存
	if cache != nil {
		if idx, ok := cache.Get(filePath); ok && idx != nil && idx.FileSize == fi.Size() && idx.ModTimeNano == fi.ModTime().UnixNano() {
			return idx, nil
		}
	}

	// 2. 检查磁盘持久化文件 (.bidx)
	bidxPath := filePath + ".bidx"
	if idx, err := loadBloomIndexFromDisk(bidxPath, fi.Size(), fi.ModTime().UnixNano()); err == nil && idx != nil {
		if cache != nil {
			cache.Add(filePath, idx)
		}
		return idx, nil
	}

	// 3. 条带化细粒度单飞构建，允许不同文件并行构建，同文件并发防重
	lock := bloomStripes.getLock(filePath)
	lock.Lock()
	defer lock.Unlock()

	// 双重检查
	if cache != nil {
		if idx, ok := cache.Get(filePath); ok && idx != nil && idx.FileSize == fi.Size() && idx.ModTimeNano == fi.ModTime().UnixNano() {
			return idx, nil
		}
	}

	idx, err := buildChunkBloomIndex(filePath, fi.Size(), fi.ModTime().UnixNano())
	if err != nil {
		return nil, err
	}

	// 异步固化到磁盘
	go func(p string, data *ChunkBloomIndex) {
		_ = saveBloomIndexToDisk(p, data)
	}(bidxPath, idx)

	if cache != nil {
		cache.Add(filePath, idx)
	}

	return idx, nil
}

// buildChunkBloomIndex 扫描文件并构建分块布隆稀疏位图
func buildChunkBloomIndex(filePath string, fileSize, modTimeNano int64) (*ChunkBloomIndex, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	adviseSequential(f)

	idx := &ChunkBloomIndex{
		FileSize:    fileSize,
		ModTimeNano: modTimeNano,
		Chunks:      make([]BloomChunkMeta, 0, fileSize/(bloomChunkLines*100)+16),
	}

	buf := make([]byte, 1024*1024)
	var currentFileOffset int64 = 0
	var lineCount int64 = 0

	var currentChunk BloomChunkMeta
	currentChunk.ChunkIndex = 0
	currentChunk.StartLine = 1
	currentChunk.StartOffset = 0

	var chunkLineCount int32 = 0

	for {
		n, rerr := f.Read(buf)
		if n > 0 {
			chunkBytes := buf[:n]
			pos := 0
			for {
				newlineIdx := bytes.IndexByte(chunkBytes[pos:], '\n')
				if newlineIdx == -1 {
					// 行未结束，将本段内容写入当前 chunk 的 Trigram 布隆过滤器
					currentChunk.Filter.AddTrigrams(chunkBytes[pos:])
					break
				}

				lineSlice := chunkBytes[pos : pos+newlineIdx]
				currentChunk.Filter.AddTrigrams(lineSlice)

				lineCount++
				chunkLineCount++
				absNewlineOffset := currentFileOffset + int64(pos+newlineIdx)

				if chunkLineCount >= bloomChunkLines {
					currentChunk.LineCount = chunkLineCount
					currentChunk.EndOffset = absNewlineOffset + 1
					idx.Chunks = append(idx.Chunks, currentChunk)

					// 开启下一个 Chunk
					currentChunk = BloomChunkMeta{
						ChunkIndex:  int32(len(idx.Chunks)),
						StartLine:   lineCount + 1,
						StartOffset: absNewlineOffset + 1,
					}
					chunkLineCount = 0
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

	// 收尾最后一个 Chunk
	if chunkLineCount > 0 || len(idx.Chunks) == 0 {
		currentChunk.LineCount = chunkLineCount
		currentChunk.EndOffset = fileSize
		idx.Chunks = append(idx.Chunks, currentChunk)
	}

	idx.TotalLines = lineCount
	return idx, nil
}

// 磁盘持久化格式:
// Header (36 字节):
// [0..8]   Magic: "BIDX0001"
// [8..12]  ChunkCount (uint32)
// [12..20] TotalLines (int64)
// [20..28] FileSize (int64)
// [28..36] ModTimeNano (int64)
// 每个 Chunk (544 字节):
// ChunkIndex (int32 - 4)
// StartLine (int64 - 8)
// LineCount (int32 - 4)
// StartOffset (int64 - 8)
// EndOffset (int64 - 8)
// Filter ([512]byte)

func loadBloomIndexFromDisk(bidxPath string, expectedSize, expectedModTimeNano int64) (*ChunkBloomIndex, error) {
	f, err := os.Open(bidxPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	header := make([]byte, 36)
	if _, err := io.ReadFull(f, header); err != nil {
		return nil, err
	}

	if string(header[0:8]) != bloomMagic {
		return nil, os.ErrInvalid
	}

	chunkCount := binary.LittleEndian.Uint32(header[8:12])
	totalLines := int64(binary.LittleEndian.Uint64(header[12:20]))
	fileSize := int64(binary.LittleEndian.Uint64(header[20:28]))
	modTimeNano := int64(binary.LittleEndian.Uint64(header[28:36]))

	if fileSize != expectedSize || modTimeNano != expectedModTimeNano {
		return nil, os.ErrInvalid
	}

	idx := &ChunkBloomIndex{
		FileSize:    fileSize,
		ModTimeNano: modTimeNano,
		TotalLines:  totalLines,
		Chunks:      make([]BloomChunkMeta, chunkCount),
	}

	chunkRecordBuf := make([]byte, 32+bloomFilterBytes)
	for i := uint32(0); i < chunkCount; i++ {
		if _, err := io.ReadFull(f, chunkRecordBuf); err != nil {
			return nil, err
		}
		c := &idx.Chunks[i]
		c.ChunkIndex = int32(binary.LittleEndian.Uint32(chunkRecordBuf[0:4]))
		c.StartLine = int64(binary.LittleEndian.Uint64(chunkRecordBuf[4:12]))
		c.LineCount = int32(binary.LittleEndian.Uint32(chunkRecordBuf[12:16]))
		c.StartOffset = int64(binary.LittleEndian.Uint64(chunkRecordBuf[16:24]))
		c.EndOffset = int64(binary.LittleEndian.Uint64(chunkRecordBuf[24:32]))
		copy(c.Filter[:], chunkRecordBuf[32:32+bloomFilterBytes])
	}

	return idx, nil
}

func saveBloomIndexToDisk(bidxPath string, idx *ChunkBloomIndex) error {
	tmpPath := bidxPath + ".tmp"
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		return err
	}
	defer f.Close()

	bw := bufio.NewWriterSize(f, 64*1024)

	header := make([]byte, 36)
	copy(header[0:8], bloomMagic)
	binary.LittleEndian.PutUint32(header[8:12], uint32(len(idx.Chunks)))
	binary.LittleEndian.PutUint64(header[12:20], uint64(idx.TotalLines))
	binary.LittleEndian.PutUint64(header[20:28], uint64(idx.FileSize))
	binary.LittleEndian.PutUint64(header[28:36], uint64(idx.ModTimeNano))

	if _, err := bw.Write(header); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}

	recordBuf := make([]byte, 32+bloomFilterBytes)
	for i := range idx.Chunks {
		c := &idx.Chunks[i]
		binary.LittleEndian.PutUint32(recordBuf[0:4], uint32(c.ChunkIndex))
		binary.LittleEndian.PutUint64(recordBuf[4:12], uint64(c.StartLine))
		binary.LittleEndian.PutUint32(recordBuf[12:16], uint32(c.LineCount))
		binary.LittleEndian.PutUint64(recordBuf[16:24], uint64(c.StartOffset))
		binary.LittleEndian.PutUint64(recordBuf[24:32], uint64(c.EndOffset))
		copy(recordBuf[32:32+bloomFilterBytes], c.Filter[:])

		if _, err := bw.Write(recordBuf); err != nil {
			_ = os.Remove(tmpPath)
			return err
		}
	}

	if err := bw.Flush(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}

	_ = f.Close()
	return os.Rename(tmpPath, bidxPath)
}
