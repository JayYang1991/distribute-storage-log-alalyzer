package worker

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/bzip2"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"dist-log-analyzer/internal/model"

	"github.com/bodgit/sevenzip"
	"github.com/klauspost/compress/zstd"
	"github.com/klauspost/pgzip"
	"github.com/nwaples/rardecode/v2"
	"github.com/pierrec/lz4/v4"
	"github.com/ulikunitz/xz"
)

var extractBufPool = sync.Pool{
	New: func() interface{} {
		b := make([]byte, 4*1024*1024) // 4MB 高性能大缓冲区，充分释放大内存与 NVMe SSD 写入吞吐
		return &b
	},
}

// 动态自适应写缓冲区对象池，避免为数千个小文件重复分配 4MB 堆内存
var smallWriterPool = sync.Pool{
	New: func() interface{} {
		return bufio.NewWriterSize(nil, 64*1024) // 64KB 适配中小型日志
	},
}

var largeWriterPool = sync.Pool{
	New: func() interface{} {
		return bufio.NewWriterSize(nil, 4*1024*1024) // 4MB 适配超大日志文件
	},
}

// determineExtractConcurrency 自适应探测并计算解压工作池并发度
// 支持通过环境变量 EXTRACT_WORKERS 显式覆盖 (如生产服务器 48 核时调度 46 个并发 Worker)
func determineExtractConcurrency() int {
	if envVal := os.Getenv("EXTRACT_WORKERS"); envVal != "" {
		if n, err := strconv.Atoi(envVal); err == nil && n > 0 {
			if n > 128 {
				return 128
			}
			return n
		}
	}
	cpus := runtime.GOMAXPROCS(0)
	if cpus <= 4 {
		return cpus
	}
	// 48 核时调度 46 个 Worker，64 核时调度 60 个 Worker，预留 2 个核心维持操作系统与 Web 交互流畅
	workers := cpus - 2
	if workers > 64 {
		workers = 64
	}
	return workers
}

type concurrentLineMap struct {
	mu sync.Mutex
	m  map[string]int64
}

func newConcurrentLineMap(init map[string]int64) *concurrentLineMap {
	c := &concurrentLineMap{m: make(map[string]int64)}
	if init != nil {
		for k, v := range init {
			c.m[k] = v
		}
	}
	return c
}

func (c *concurrentLineMap) Set(k string, v int64) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.m[k] = v
	c.mu.Unlock()
}

func (c *concurrentLineMap) Delete(k string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	delete(c.m, k)
	c.mu.Unlock()
}

func (c *concurrentLineMap) Get(k string) (int64, bool) {
	if c == nil {
		return 0, false
	}
	c.mu.Lock()
	v, ok := c.m[k]
	c.mu.Unlock()
	return v, ok
}

func (c *concurrentLineMap) Merge(other map[string]int64) {
	if c == nil || other == nil {
		return
	}
	c.mu.Lock()
	for k, v := range other {
		c.m[k] = v
	}
	c.mu.Unlock()
}

func (c *concurrentLineMap) CopyTo(dst map[string]int64) {
	if c == nil || dst == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, v := range c.m {
		dst[k] = v
	}
}

func (c *concurrentLineMap) Snapshot() map[string]int64 {
	if c == nil {
		return make(map[string]int64)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	res := make(map[string]int64, len(c.m))
	for k, v := range c.m {
		res[k] = v
	}
	return res
}

type concurrentVisitedMap struct {
	mu sync.RWMutex
	m  map[string]bool
}

func newConcurrentVisitedMap() *concurrentVisitedMap {
	return &concurrentVisitedMap{m: make(map[string]bool)}
}

func (c *concurrentVisitedMap) Add(k string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.m[k] = true
	c.mu.Unlock()
}

func (c *concurrentVisitedMap) Has(k string) bool {
	if c == nil {
		return false
	}
	c.mu.RLock()
	val := c.m[k]
	c.mu.RUnlock()
	return val
}

type dirMutexMap struct {
	mu    sync.Mutex
	locks map[string]*sync.Mutex
}

func newDirMutexMap() *dirMutexMap {
	return &dirMutexMap{locks: make(map[string]*sync.Mutex)}
}

func (m *dirMutexMap) get(dir string) *sync.Mutex {
	m.mu.Lock()
	defer m.mu.Unlock()
	lock, ok := m.locks[dir]
	if !ok {
		lock = &sync.Mutex{}
		m.locks[dir] = lock
	}
	return lock
}

func getBufioWriter(w io.Writer, approxSize int64) (*bufio.Writer, func()) {
	if approxSize > 0 && approxSize < 256*1024 {
		bw := smallWriterPool.Get().(*bufio.Writer)
		bw.Reset(w)
		return bw, func() {
			_ = bw.Flush()
			bw.Reset(nil)
			smallWriterPool.Put(bw)
		}
	}
	bw := largeWriterPool.Get().(*bufio.Writer)
	bw.Reset(w)
	return bw, func() {
		_ = bw.Flush()
		bw.Reset(nil)
		largeWriterPool.Put(bw)
	}
}

// lineCountingWriter 包装 io.Writer，在数据写入磁盘的同时统计换行符数量，实现零二次磁盘 I/O
type lineCountingWriter struct {
	w     io.Writer
	lines int64
}

func (lw *lineCountingWriter) Write(p []byte) (n int, err error) {
	n, err = lw.w.Write(p)
	if n > 0 {
		lw.lines += int64(bytes.Count(p[:n], []byte{'\n'}))
	}
	return n, err
}

type archiveType int

const (
	archNone archiveType = iota
	// 复合 Tar 归档
	archTarGz
	archTarBz2
	archTarXz
	archTarZst
	archTarLz4
	archTar
	// 归档容器
	archZip
	arch7z
	archRar
	// 单文件压缩流
	archSingleGz
	archSingleBz2
	archSingleXz
	archSingleZst
	archSingleLz4
)

// isSingleFileArchive 判断该压缩类型是否属于单文件压缩流
func isSingleFileArchive(aType archiveType) bool {
	switch aType {
	case archSingleGz, archSingleBz2, archSingleXz, archSingleZst, archSingleLz4:
		return true
	default:
		return false
	}
}

func (a archiveType) String() string {
	switch a {
	case archTarGz:
		return "tar.gz"
	case archTarBz2:
		return "tar.bz2"
	case archTarXz:
		return "tar.xz"
	case archTarZst:
		return "tar.zst"
	case archTarLz4:
		return "tar.lz4"
	case archTar:
		return "tar"
	case archZip:
		return "zip"
	case arch7z:
		return "7z"
	case archRar:
		return "rar"
	case archSingleGz:
		return "gz"
	case archSingleBz2:
		return "bz2"
	case archSingleXz:
		return "xz"
	case archSingleZst:
		return "zst"
	case archSingleLz4:
		return "lz4"
	default:
		return "unknown"
	}
}

// detectArchiveTypeByMagic 读取文件前导字节特征魔数，支持在文件扩展名缺失或重命名场景下准确识别压缩包类型
func detectArchiveTypeByMagic(filePath string) archiveType {
	f, err := os.Open(filePath)
	if err != nil {
		return archNone
	}
	defer f.Close()

	var buf [512]byte
	n, _ := io.ReadFull(f, buf[:])
	if n < 4 {
		return archNone
	}

	// 1. POSIX / GNU TAR: 偏移 257..262 包含 "ustar"
	if n >= 262 && (bytes.Equal(buf[257:262], []byte("ustar")) || bytes.Equal(buf[257:262], []byte("USTAR"))) {
		return archTar
	}
	// 2. RAR 4.x: 52 61 72 21 1A 07 00 ("Rar!\x1a\x07\x00")
	if n >= 7 && bytes.Equal(buf[:7], []byte{0x52, 0x61, 0x72, 0x21, 0x1A, 0x07, 0x00}) {
		return archRar
	}
	// 3. RAR 5.x: 52 61 72 21 1A 07 01 00 ("Rar!\x1a\x07\x01\x00")
	if n >= 8 && bytes.Equal(buf[:8], []byte{0x52, 0x61, 0x72, 0x21, 0x1A, 0x07, 0x01, 0x00}) {
		return archRar
	}
	// 4. 7-Zip: 37 7A BC AF 27 1C ('7z' ...)
	if n >= 6 && bytes.Equal(buf[:6], []byte{0x37, 0x7A, 0xBC, 0xAF, 0x27, 0x1C}) {
		return arch7z
	}
	// 5. ZIP: 50 4B 03 04, 50 4B 05 06, 50 4B 07 08 ('PK' ...)
	if bytes.Equal(buf[:4], []byte{0x50, 0x4B, 0x03, 0x04}) ||
		bytes.Equal(buf[:4], []byte{0x50, 0x4B, 0x05, 0x06}) ||
		bytes.Equal(buf[:4], []byte{0x50, 0x4B, 0x07, 0x08}) {
		return archZip
	}
	// 6. XZ: FD 37 7A 58 5A 00 ("\xfd7zXZ\x00")
	if n >= 6 && bytes.Equal(buf[:6], []byte{0xFD, 0x37, 0x7A, 0x58, 0x5A, 0x00}) {
		return archSingleXz
	}
	// 7. Zstandard (zstd): 28 B5 2F FD
	if bytes.Equal(buf[:4], []byte{0x28, 0xB5, 0x2F, 0xFD}) {
		return archSingleZst
	}
	// 8. LZ4: 04 22 4D 18
	if bytes.Equal(buf[:4], []byte{0x04, 0x22, 0x4D, 0x18}) {
		return archSingleLz4
	}
	// 9. GZIP: 1F 8B
	if n >= 2 && bytes.Equal(buf[:2], []byte{0x1F, 0x8B}) {
		if isTarInsideGzip(filePath) {
			return archTarGz
		}
		return archSingleGz
	}
	// 10. BZIP2: 42 5A ('BZ')
	if n >= 2 && bytes.Equal(buf[:2], []byte{0x42, 0x5A}) {
		return archSingleBz2
	}
	return archNone
}

// isTarInsideGzip 探测 gzip 流解压出的前导数据是否为标准 tar 归档
func isTarInsideGzip(filePath string) bool {
	f, err := os.Open(filePath)
	if err != nil {
		return false
	}
	defer f.Close()

	zr, err := gzip.NewReader(f)
	if err != nil {
		return false
	}
	defer zr.Close()

	var tarHeader [512]byte
	n, _ := io.ReadFull(zr, tarHeader[:])
	if n >= 262 && (bytes.Equal(tarHeader[257:262], []byte("ustar")) || bytes.Equal(tarHeader[257:262], []byte("USTAR"))) {
		return true
	}
	return false
}

// sanitizeArchivePath 规范化压缩包内的相对路径：
// 1. 统一反斜杠为正斜杠（兼容 Windows 打包工具）
// 2. 剥离 Windows 盘符（如 C: 或 D:）
// 3. 通过 path.Clean("/" + s) 中和所有的 ../ 与 ./，防止 ZipSlip 路径逃逸
// 4. 清除前导斜杠，转换为纯净安全的相对路径
func sanitizeArchivePath(name string) string {
	if name == "" {
		return ""
	}
	s := strings.ReplaceAll(name, "\\", "/")
	// 剥离驱动器盘符 (e.g. C: 或 c:)
	if len(s) >= 2 && s[1] == ':' && ((s[0] >= 'a' && s[0] <= 'z') || (s[0] >= 'A' && s[0] <= 'Z')) {
		s = s[2:]
	}
	// 中和所有可能导致路径穿越的 .. 序列
	cleaned := path.Clean("/" + s)
	cleaned = strings.TrimPrefix(cleaned, "/")
	if cleaned == "." {
		return ""
	}
	return cleaned
}

// isTolerableArchiveReadError 判断遇到读取错误时是否属于截断或尾部轻微损坏，
// 若此前已成功解压出有效文件，可启动容错抢救模式保留已解出内容。
func isTolerableArchiveReadError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrClosedPipe) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unexpected eof") ||
		strings.Contains(msg, "checksum") ||
		strings.Contains(msg, "corrupt") ||
		strings.Contains(msg, "invalid tar header") ||
		strings.Contains(msg, "header truncated")
}

func getArchiveType(filePath string) archiveType {
	lower := strings.ToLower(filePath)
	switch {
	case strings.HasSuffix(lower, ".tar.gz") || strings.HasSuffix(lower, ".tgz"):
		return archTarGz
	case strings.HasSuffix(lower, ".tar.bz2") || strings.HasSuffix(lower, ".tbz2"):
		return archTarBz2
	case strings.HasSuffix(lower, ".tar.xz") || strings.HasSuffix(lower, ".txz"):
		return archTarXz
	case strings.HasSuffix(lower, ".tar.zst") || strings.HasSuffix(lower, ".tzst"):
		return archTarZst
	case strings.HasSuffix(lower, ".tar.lz4") || strings.HasSuffix(lower, ".tlz4"):
		return archTarLz4
	case strings.HasSuffix(lower, ".tar"):
		return archTar
	case strings.HasSuffix(lower, ".zip"):
		return archZip
	case strings.HasSuffix(lower, ".7z"):
		return arch7z
	case strings.HasSuffix(lower, ".rar"):
		return archRar
	case strings.HasSuffix(lower, ".gz"):
		return archSingleGz
	case strings.HasSuffix(lower, ".bz2"):
		return archSingleBz2
	case strings.HasSuffix(lower, ".xz"):
		return archSingleXz
	case strings.HasSuffix(lower, ".zst"):
		return archSingleZst
	case strings.HasSuffix(lower, ".lz4"):
		return archSingleLz4
	default:
		// 当扩展名未命中时，自动探测文件头特征魔数
		return detectArchiveTypeByMagic(filePath)
	}
}

func getCleanArchiveBase(fileName string, aType archiveType) string {
	lower := strings.ToLower(fileName)
	switch aType {
	case archTarGz:
		if strings.HasSuffix(lower, ".tar.gz") {
			return fileName[:len(fileName)-7]
		}
		return strings.TrimSuffix(fileName, ".tgz")
	case archTarBz2:
		if strings.HasSuffix(lower, ".tar.bz2") {
			return fileName[:len(fileName)-8]
		}
		return strings.TrimSuffix(fileName, ".tbz2")
	case archTarXz:
		if strings.HasSuffix(lower, ".tar.xz") {
			return fileName[:len(fileName)-7]
		}
		return strings.TrimSuffix(fileName, ".txz")
	case archTarZst:
		if strings.HasSuffix(lower, ".tar.zst") {
			return fileName[:len(fileName)-8]
		}
		return strings.TrimSuffix(fileName, ".tzst")
	case archTarLz4:
		if strings.HasSuffix(lower, ".tar.lz4") {
			return fileName[:len(fileName)-8]
		}
		return strings.TrimSuffix(fileName, ".tlz4")
	case archTar:
		return strings.TrimSuffix(fileName, ".tar")
	case archZip:
		return strings.TrimSuffix(fileName, ".zip")
	case arch7z:
		return strings.TrimSuffix(fileName, ".7z")
	case archRar:
		return strings.TrimSuffix(fileName, ".rar")
	case archSingleGz:
		return strings.TrimSuffix(fileName, ".gz")
	case archSingleBz2:
		return strings.TrimSuffix(fileName, ".bz2")
	case archSingleXz:
		return strings.TrimSuffix(fileName, ".xz")
	case archSingleZst:
		return strings.TrimSuffix(fileName, ".zst")
	case archSingleLz4:
		return strings.TrimSuffix(fileName, ".lz4")
	default:
		if aType == archNone {
			return fileName
		}
		// 支持常见非标扩展名自动剔除
		for _, ext := range []string{".tar.zst", ".tzst", ".zst", ".tar.xz", ".txz", ".xz", ".tar.lz4", ".tlz4", ".lz4", ".rar", ".pkg", ".dmp"} {
			if strings.HasSuffix(lower, ext) {
				return fileName[:len(fileName)-len(ext)]
			}
		}
		if ext := filepath.Ext(fileName); ext != "" {
			return strings.TrimSuffix(fileName, ext)
		}
		return fileName
	}
}

func getCleanArchiveBaseWithRule(fileName string, aType archiveType, rule *model.ExtractScriptRule) string {
	if rule != nil {
		lower := strings.ToLower(fileName)
		for _, ext := range []string{".tar.zst", ".tzst", ".zst", ".tar.xz", ".txz", ".xz", ".tar.lz4", ".tlz4", ".lz4", ".tar.gz", ".tgz", ".tar.bz2", ".tbz2", ".tar", ".zip", ".7z", ".rar", ".pkg", ".dmp", ".custom"} {
			if strings.HasSuffix(lower, ext) {
				return fileName[:len(fileName)-len(ext)]
			}
		}
		if ext := filepath.Ext(fileName); ext != "" {
			return strings.TrimSuffix(fileName, ext)
		}
	}
	return getCleanArchiveBase(fileName, aType)
}

// ExtractOneArchive 对指定归档文件仅执行 1 层单次解包（不递归展开内部嵌套压缩包）
func ExtractOneArchive(src, dest string) error {
	aType := getArchiveType(src)
	return extractOneArchive(aType, src, dest, nil)
}

func extractOneArchive(aType archiveType, src, dest string, lineMap map[string]int64) error {
	switch aType {
	case archTarGz:
		return extractTarGz(src, dest, lineMap)
	case archZip:
		return extractZip(src, dest, lineMap)
	case arch7z:
		return extract7z(src, dest, lineMap)
	case archRar:
		return extractRar(src, dest, lineMap)
	case archTarBz2:
		return extractTarBz2(src, dest, lineMap)
	case archTarXz:
		return extractTarXz(src, dest, lineMap)
	case archTarZst:
		return extractTarZst(src, dest, lineMap)
	case archTarLz4:
		return extractTarLz4(src, dest, lineMap)
	case archTar:
		return extractTar(src, dest, lineMap)
	case archSingleGz:
		return extractSingleGz(src, dest, lineMap)
	case archSingleBz2:
		return extractSingleBz2(src, dest, lineMap)
	case archSingleXz:
		return extractSingleXz(src, dest, lineMap)
	case archSingleZst:
		return extractSingleZst(src, dest, lineMap)
	case archSingleLz4:
		return extractSingleLz4(src, dest, lineMap)
	default:
		destFile := filepath.Join(dest, filepath.Base(src))
		return copyFile(src, destFile, lineMap)
	}
}

func moveDirContents(srcDir, dstDir string) error {
	if err := os.MkdirAll(dstDir, 0755); err != nil {
		return err
	}
	entries, err := os.ReadDir(srcDir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		s := filepath.Join(srcDir, entry.Name())
		d := filepath.Join(dstDir, entry.Name())
		if entry.IsDir() {
			if err := moveDirContents(s, d); err != nil {
				return err
			}
			_ = os.Remove(s)
		} else {
			_ = os.Remove(d) // 覆盖已有同名文件
			if err := os.Rename(s, d); err != nil {
				if copyErr := copyFile(s, d, nil); copyErr != nil {
					return copyErr
				}
				_ = os.Remove(s)
			}
		}
	}
	return nil
}

var (
	reDmesgUptime         = regexp.MustCompile(`^\[\s*(\d+(?:\.\d+)?)\]`)
	reBracketDateTime     = regexp.MustCompile(`^\[\s*(\d{4})[-/](\d{1,2})[-/](\d{1,2})[ T\s]+(\d{1,2}):(\d{2})(?::(\d{2}))?(?:\.(\d+))?\s*\]`)
	reBracketMonthDayTime = regexp.MustCompile(`^\[\s*(\d{1,2})[-/](\d{1,2})[ T\s]+(\d{1,2}):(\d{2})(?::(\d{2}))?(?:\.(\d+))?\s*\]`)
	reIsoTime             = regexp.MustCompile(`(\d{4}[-/]\d{2}[-/]\d{2}[ T]\d{2}:\d{2}(?::\d{2})?(?:\.\d+)?)`)
	reMonthDayTime        = regexp.MustCompile(`^(\d{1,2})[-/](\d{1,2})[ T\s]+(\d{1,2}):(\d{2})(?::(\d{2}))?(?:\.(\d+))?`)
	reSyslogTime          = regexp.MustCompile(`^(?:<\d+>)?([A-Z][a-z]{2}\s+\d+\s+\d{2}:\d{2}:\d{2})`)
	reIPv4Leading         = regexp.MustCompile(`^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})(?:[^0-9]|$)`)
)

var syslogMonthMap = map[string]int{
	"Jan": 1, "Feb": 2, "Mar": 3, "Apr": 4, "May": 5, "Jun": 6,
	"Jul": 7, "Aug": 8, "Sep": 9, "Oct": 10, "Nov": 11, "Dec": 12,
}

// startsWithIPv4 检查字符串是否以 IPv4 地址格式开头 (如 10.191.2.153XXXX -> 10.191.2.153)
func startsWithIPv4(s string) bool {
	if strings.HasPrefix(s, "[") {
		if closeIdx := strings.Index(s, "]"); closeIdx > 1 {
			if ip := net.ParseIP(s[1:closeIdx]); ip != nil && ip.To4() != nil {
				return true
			}
		}
	}
	sub := reIPv4Leading.FindStringSubmatch(s)
	if len(sub) < 5 {
		return false
	}
	for i := 1; i <= 4; i++ {
		val, err := strconv.Atoi(sub[i])
		if err != nil || val < 0 || val > 255 {
			return false
		}
	}
	return true
}

// startsWithIPv6 检查字符串是否以 IPv6 地址格式开头 (如 fe80::1XXXX, 2001:db8::1_log, [2001:db8::1])
func startsWithIPv6(s string) bool {
	if strings.HasPrefix(s, "[") {
		if closeIdx := strings.Index(s, "]"); closeIdx > 1 {
			if ip := net.ParseIP(s[1:closeIdx]); ip != nil && ip.To4() == nil {
				return true
			}
		}
	}
	if !strings.Contains(s, ":") {
		return false
	}
	end := 0
	for end < len(s) {
		c := s[end]
		if (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F') || c == ':' || c == '.' {
			end++
		} else {
			break
		}
	}
	candidate := strings.TrimRight(s[:end], ".")
	if strings.Contains(candidate, ":") {
		if ip := net.ParseIP(candidate); ip != nil && ip.To4() == nil {
			return true
		}
		for len(candidate) > 2 {
			idx := strings.LastIndex(candidate, ":")
			if idx <= 0 {
				break
			}
			candidate = candidate[:idx]
			if strings.Contains(candidate, ":") {
				if ip := net.ParseIP(candidate); ip != nil && ip.To4() == nil {
					return true
				}
			}
		}
	}
	return false
}

// startsWithIP 检查文件名是否以 IP 格式（IPv4 或 IPv6）开头
func startsWithIP(s string) bool {
	return startsWithIPv4(s) || startsWithIPv6(s)
}

// getLogPrefixBeforeDot 获取文件名第一个 . 之前的前缀 (如 dmesg.1.gz -> dmesg, syslog.2 -> syslog)
// 注意：如果文件名以 IP 格式 (IPv4 / IPv6) 开头，严禁将 IP 的第一段 (如 "10") 误识别为前缀，直接返回空
func getLogPrefixBeforeDot(fileName string) string {
	if startsWithIP(fileName) {
		return ""
	}
	if idx := strings.Index(fileName, "."); idx != -1 {
		return fileName[:idx]
	}
	return fileName
}

func parseLogFirstLineTime(line string) (float64, bool) {
	clean := strings.TrimSpace(line)
	if clean == "" {
		return 0, false
	}

	// 1. 内核/dmesg 开机秒数: [    0.000000] 或 [ 1234.567890]
	if m := reDmesgUptime.FindStringSubmatch(clean); len(m) > 1 {
		if sec, err := strconv.ParseFloat(m[1], 64); err == nil {
			return sec, true
		}
	}

	// 2. 带方括号的年月日时间: [2026-06-04 10:18], [2026-06-04 10:18:25] 等
	if m := reBracketDateTime.FindStringSubmatch(clean); len(m) > 5 {
		year, _ := strconv.Atoi(m[1])
		month, _ := strconv.Atoi(m[2])
		day, _ := strconv.Atoi(m[3])
		hour, _ := strconv.Atoi(m[4])
		min, _ := strconv.Atoi(m[5])
		sec := 0
		if len(m) > 6 && m[6] != "" {
			sec, _ = strconv.Atoi(m[6])
		}
		nsec := 0
		if len(m) > 7 && m[7] != "" {
			subStr := m[7]
			if len(subStr) > 9 {
				subStr = subStr[:9]
			} else {
				subStr = subStr + strings.Repeat("0", 9-len(subStr))
			}
			nsec, _ = strconv.Atoi(subStr)
		}
		if month >= 1 && month <= 12 && day >= 1 && day <= 31 && hour >= 0 && hour <= 23 && min >= 0 && min <= 59 && sec >= 0 && sec <= 59 {
			t := time.Date(year, time.Month(month), day, hour, min, sec, nsec, time.UTC)
			return float64(t.UnixNano()) / 1e9, true
		}
	}

	// 3. 带方括号的月日时间: 如 [06-04 10:18], [06-04 10:18:25], [06/04 10:18:25.123] 等
	if m := reBracketMonthDayTime.FindStringSubmatch(clean); len(m) > 4 {
		month, _ := strconv.Atoi(m[1])
		day, _ := strconv.Atoi(m[2])
		hour, _ := strconv.Atoi(m[3])
		min, _ := strconv.Atoi(m[4])
		sec := 0
		if len(m) > 5 && m[5] != "" {
			sec, _ = strconv.Atoi(m[5])
		}
		nsec := 0
		if len(m) > 6 && m[6] != "" {
			subStr := m[6]
			if len(subStr) > 9 {
				subStr = subStr[:9]
			} else {
				subStr = subStr + strings.Repeat("0", 9-len(subStr))
			}
			nsec, _ = strconv.Atoi(subStr)
		}
		if month >= 1 && month <= 12 && day >= 1 && day <= 31 && hour >= 0 && hour <= 23 && min >= 0 && min <= 59 && sec >= 0 && sec <= 59 {
			t := time.Date(2026, time.Month(month), day, hour, min, sec, nsec, time.UTC)
			return float64(t.UnixNano()) / 1e9, true
		}
	}

	// 4. ISO 8601 / RFC3339: 2026-09-13 01:08:09 或 2026-09-13T01:08:09 或 2026-09-13 01:08
	if m := reIsoTime.FindStringSubmatch(clean); len(m) > 1 {
		timeStr := strings.Replace(m[1], "/", "-", -1)
		timeStr = strings.Replace(timeStr, "T", " ", -1)
		formats := []string{
			"2006-01-02 15:04:05.999999999",
			"2006-01-02 15:04:05.999",
			"2006-01-02 15:04:05",
			"2006-01-02 15:04",
		}
		for _, layout := range formats {
			if t, err := time.Parse(layout, timeStr); err == nil {
				return float64(t.UnixNano()) / 1e9, true
			}
		}
	}

	// 5. 无括号的月日时间: 如 06-04 10:18:25 或 06-04 10:18
	if m := reMonthDayTime.FindStringSubmatch(clean); len(m) > 4 {
		month, _ := strconv.Atoi(m[1])
		day, _ := strconv.Atoi(m[2])
		hour, _ := strconv.Atoi(m[3])
		min, _ := strconv.Atoi(m[4])
		sec := 0
		if len(m) > 5 && m[5] != "" {
			sec, _ = strconv.Atoi(m[5])
		}
		nsec := 0
		if len(m) > 6 && m[6] != "" {
			subStr := m[6]
			if len(subStr) > 9 {
				subStr = subStr[:9]
			} else {
				subStr = subStr + strings.Repeat("0", 9-len(subStr))
			}
			nsec, _ = strconv.Atoi(subStr)
		}
		if month >= 1 && month <= 12 && day >= 1 && day <= 31 && hour >= 0 && hour <= 23 && min >= 0 && min <= 59 && sec >= 0 && sec <= 59 {
			t := time.Date(2026, time.Month(month), day, hour, min, sec, nsec, time.UTC)
			return float64(t.UnixNano()) / 1e9, true
		}
	}

	// 6. 传统 Syslog: Sep 13 01:08:09 或 <34>Sep 13 01:08:09
	if m := reSyslogTime.FindStringSubmatch(clean); len(m) > 1 {
		parts := strings.Fields(m[1])
		if len(parts) >= 3 {
			monthStr := parts[0]
			dayStr := parts[1]
			hmsStr := parts[2]
			if month, ok := syslogMonthMap[monthStr]; ok {
				day, _ := strconv.Atoi(dayStr)
				hmsParts := strings.Split(hmsStr, ":")
				if len(hmsParts) == 3 {
					h, _ := strconv.Atoi(hmsParts[0])
					min, _ := strconv.Atoi(hmsParts[1])
					sec, _ := strconv.Atoi(hmsParts[2])
					totalSeconds := float64(month)*31*86400 + float64(day)*86400 + float64(h)*3600 + float64(min)*60 + float64(sec)
					return totalSeconds, true
				}
			}
		}
	}

	return 0, false
}

var (
	reDateTimeInName = regexp.MustCompile(`(\d{4})[-_]?(\d{2})[-_]?(\d{2})[-_T ]+(\d{2})[-_:]?(\d{2})(?:[-_:]?(\d{2}))?`)
	reDateInName     = regexp.MustCompile(`(\d{4}[-_]?\d{2}[-_]?\d{2})`)
)

var genericPlaceholderTypes = map[string]string{
	"int":          `\d+`,
	"integer":      `\d+`,
	"digit":        `\d+`,
	"digits":       `\d+`,
	"num":          `\d+`,
	"d":            `\d+`,
	"d+":           `\d+`,
	"\\d+":         `\d+`,
	"\\d":          `\d+`,
	"[0-9]+":       `\d+`,
	"[0-9]":        `\d+`,
	"pid":          `\d+`,
	"word":         `[a-zA-Z0-9_-]+`,
	"str":          `[a-zA-Z0-9_-]+`,
	"string":       `[a-zA-Z0-9_-]+`,
	"w":            `[a-zA-Z0-9_-]+`,
	"alnum":        `[a-zA-Z0-9]+`,
	"alphanumeric": `[a-zA-Z0-9]+`,
	"hex":          `[a-fA-F0-9]+`,
	"uuid":         `[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`,
	"ip":           `\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3}`,
	"*":            `[^._]+`,
	"":             `[^._]+`,
}

var (
	rePlaceholder     = regexp.MustCompile(`\{([^{}]+)\}`)
	rePidAndTimestamp = regexp.MustCompile(`^([a-zA-Z0-9]+)[._-]+(?:(?:19|20)\d{6,12}|\d{8,14}|(?:19|20)\d{2}[-_]\d{2}[-_]\d{2}.*)$`)
	reYearDatePrefix  = regexp.MustCompile(`^(?:19|20)\d{2}`)
)

type customRuleCompiled struct {
	ruleIndex      int    // 规则序号 (从 1 开始)
	rawRule        string // 完整原始规则文本
	rawPattern     string // 前缀匹配模式部分
	regex          *regexp.Regexp
	hasVars        bool
	targetTemplate string
}

// splitRulePatternAndTarget 拆分自定义规则中的源匹配模式与目标命名模板
// 强力兼容各种中英文箭头形式：->, =>, →, ⇒, —>, –, －>, ＝>, －＞, ＝＞ 等
func splitRulePatternAndTarget(trimmed string) (string, string) {
	arrows := []string{
		"->", "=>", "→", "⇒",
		"—>", "–>", "－>", "＝>",
		"－＞", "＝＞",
	}
	for _, arr := range arrows {
		if idx := strings.Index(trimmed, arr); idx != -1 {
			patternPart := strings.TrimSpace(trimmed[:idx])
			targetTemplate := strings.TrimSpace(trimmed[idx+len(arr):])
			return patternPart, targetTemplate
		}
	}
	return trimmed, ""
}

func compileCustomRule(raw string) *customRuleCompiled {
	trimmed := strings.TrimSpace(raw)
	trimmed = strings.Trim(trimmed, "\"'`“”‘’")
	if trimmed == "" {
		return nil
	}

	patternPart, targetTemplate := splitRulePatternAndTarget(trimmed)
	patternPart = strings.Trim(patternPart, "\"'`“”‘’")
	targetTemplate = strings.Trim(targetTemplate, "\"'`“”‘’")

	if patternPart == "" {
		return nil
	}

	// 统一规范化全角标点符号至 ASCII (防止中文输入法误输入 ｛｝： 等导致正则或变量解析失败)
	normalizeFullWidth := func(s string) string {
		r := strings.NewReplacer(
			"｛", "{", "｝", "}",
			"：", ":",
			"（", "(", "）", ")",
			"＼", "\\",
		)
		return r.Replace(s)
	}
	patternPart = normalizeFullWidth(patternPart)
	targetTemplate = normalizeFullWidth(targetTemplate)

	normalized := patternPart
	// 统一处理通配符 * (支持 * 与 {*} 互通)
	if strings.Contains(normalized, "*") {
		normalized = strings.ReplaceAll(normalized, "{*}", "__GENERIC_STAR__")
		normalized = strings.ReplaceAll(normalized, "*", "{*}")
		normalized = strings.ReplaceAll(normalized, "__GENERIC_STAR__", "{*}")
	}

	if !strings.Contains(normalized, "{") {
		return &customRuleCompiled{
			rawRule:        raw,
			rawPattern:     patternPart,
			hasVars:        false,
			targetTemplate: targetTemplate,
		}
	}

	var regexBuilder strings.Builder
	regexBuilder.WriteString("^(?i)")

	lastIdx := 0
	matches := rePlaceholder.FindAllStringSubmatchIndex(normalized, -1)
	for _, m := range matches {
		prefixText := normalized[lastIdx:m[0]]
		regexBuilder.WriteString(regexp.QuoteMeta(prefixText))

		innerContent := normalized[m[2]:m[3]]
		format := strings.TrimSpace(innerContent)
		var varName string
		if idx := strings.Index(format, ":"); idx != -1 {
			varName = strings.TrimSpace(format[:idx])
			format = strings.TrimSpace(format[idx+1:])
		} else {
			lower := strings.ToLower(format)
			if lower == "pid" || lower == "int" || lower == "instance" || lower == "node" || lower == "host" || lower == "word" {
				varName = lower
			}
		}

		lowerFmt := strings.ToLower(format)
		var pattern string
		if p, ok := genericPlaceholderTypes[lowerFmt]; ok {
			pattern = p
		} else {
			if _, err := regexp.Compile(format); err == nil {
				pattern = format
			} else {
				pattern = `[^._]+`
			}
		}

		if varName != "" {
			regexBuilder.WriteString("(?P<")
			regexBuilder.WriteString(varName)
			regexBuilder.WriteString(">")
			regexBuilder.WriteString(pattern)
			regexBuilder.WriteString(")")
		} else {
			regexBuilder.WriteString("(")
			regexBuilder.WriteString(pattern)
			regexBuilder.WriteString(")")
		}
		lastIdx = m[1]
	}

	if lastIdx < len(normalized) {
		regexBuilder.WriteString(regexp.QuoteMeta(normalized[lastIdx:]))
	}

	re, err := regexp.Compile(regexBuilder.String())
	if err != nil {
		return &customRuleCompiled{
			rawRule:        raw,
			rawPattern:     patternPart,
			hasVars:        false,
			targetTemplate: targetTemplate,
		}
	}

	return &customRuleCompiled{
		rawRule:        raw,
		rawPattern:     patternPart,
		regex:          re,
		hasVars:        true,
		targetTemplate: targetTemplate,
	}
}

// renderTargetFileName 根据命中的自定义规则及提取的变量，渲染最终合并文件名
func renderTargetFileName(prefix, targetExt string, rule *customRuleCompiled, vars map[string]string) string {
	if rule == nil || strings.TrimSpace(rule.targetTemplate) == "" {
		finalFileName := prefix
		if targetExt != "" && !strings.HasSuffix(strings.ToLower(prefix), strings.ToLower(targetExt)) {
			if strings.HasSuffix(prefix, ".") {
				finalFileName = prefix + strings.TrimPrefix(targetExt, ".")
			} else {
				finalFileName = prefix + targetExt
			}
		}
		return finalFileName
	}

	tpl := strings.TrimSpace(rule.targetTemplate)

	// 1. 替换主体前缀占位符
	if strings.Contains(tpl, "{prefix}") {
		tpl = strings.ReplaceAll(tpl, "{prefix}", prefix)
	} else if strings.Contains(tpl, "{matched}") {
		tpl = strings.ReplaceAll(tpl, "{matched}", prefix)
	} else if strings.Contains(tpl, "{0}") {
		tpl = strings.ReplaceAll(tpl, "{0}", prefix)
	} else if strings.Contains(tpl, "{") {
		// 模板包含其他自定义变量占位符 (如 {pid})，保持模板原样待后续变量替换
	} else {
		// 快捷后缀形式 (如 _show.ios, .show.ios, show.ios)
		if strings.HasPrefix(tpl, "_") || strings.HasPrefix(tpl, ".") || strings.HasPrefix(tpl, "-") {
			tpl = prefix + tpl
		} else {
			if strings.HasSuffix(prefix, ".") || strings.HasSuffix(prefix, "_") || strings.HasSuffix(prefix, "-") {
				tpl = prefix + tpl
			} else {
				tpl = prefix + "." + tpl
			}
		}
	}

	// 2. 替换原文件扩展名占位符 {ext}
	if strings.Contains(tpl, "{ext}") {
		tpl = strings.ReplaceAll(tpl, "{ext}", targetExt)
	}

	// 3. 替换命名捕获变量 (如 {pid})
	for k, v := range vars {
		if k != "" && v != "" {
			tpl = strings.ReplaceAll(tpl, "{"+k+"}", v)
		}
	}

	// 4. 若模板中完全没有指定扩展名（未含 .），且原文件有有效扩展名，自动追加扩展名
	if !strings.Contains(rule.targetTemplate, ".") && targetExt != "" {
		if !strings.HasSuffix(strings.ToLower(tpl), strings.ToLower(targetExt)) {
			if strings.HasSuffix(tpl, ".") {
				tpl = tpl + strings.TrimPrefix(targetExt, ".")
			} else {
				tpl = tpl + targetExt
			}
		}
	}

	return tpl
}

// compileCustomRules 一次性批量预编译自定义前缀规则，避免对数万个小文件重复编译
func compileCustomRules(cleanCustomPrefixes []string) []*customRuleCompiled {
	if len(cleanCustomPrefixes) == 0 {
		return nil
	}
	var compiled []*customRuleCompiled
	for i, rawRule := range cleanCustomPrefixes {
		if cr := compileCustomRule(rawRule); cr != nil {
			cr.ruleIndex = i + 1
			cr.rawRule = rawRule
			compiled = append(compiled, cr)
		}
	}
	return compiled
}

// matchCustomPrefixKeyCompiledDetailed 检查文件名是否命中已预编译的用户自定义规则列表，并返回命中前缀、对应规则与捕获变量
func matchCustomPrefixKeyCompiledDetailed(fileName string, compiledRules []*customRuleCompiled) (string, *customRuleCompiled, map[string]string, bool) {
	if len(compiledRules) == 0 {
		return "", nil, nil, false
	}

	targetExt := extractFileExtension(fileName)
	baseWithoutExt := fileName
	if targetExt != "" && strings.HasSuffix(fileName, targetExt) {
		baseWithoutExt = fileName[:len(fileName)-len(targetExt)]
	}

	for _, cr := range compiledRules {
		if cr == nil {
			continue
		}

		if cr.hasVars && cr.regex != nil {
			loc := cr.regex.FindStringSubmatchIndex(baseWithoutExt)
			if len(loc) >= 2 && loc[0] == 0 {
				matchEnd := loc[1]
				matchedPrefix := baseWithoutExt[:matchEnd]
				rest := baseWithoutExt[matchEnd:]
				if rest == "" || strings.HasPrefix(rest, "_") || strings.HasPrefix(rest, ".") || strings.HasPrefix(rest, "-") {
					vars := make(map[string]string)
					subnames := cr.regex.SubexpNames()
					submatches := cr.regex.FindStringSubmatch(baseWithoutExt)
					for i, name := range subnames {
						if i > 0 && i < len(submatches) && name != "" {
							vars[name] = submatches[i]
						}
					}
					return matchedPrefix, cr, vars, true
				}
			}
		} else {
			// 普通静态前缀
			if strings.HasPrefix(baseWithoutExt, cr.rawPattern) {
				rest := strings.TrimPrefix(baseWithoutExt, cr.rawPattern)
				vars := make(map[string]string)
				// 检查 rest 是否符合 <动态PID>_<时间戳> 结构 (如 12345_20260602233500)
				if m := rePidAndTimestamp.FindStringSubmatch(rest); len(m) > 1 {
					pid := m[1]
					// 排除 19xx/20xx 开头的纯年份，避免将纯日期误判为 PID
					if !reYearDatePrefix.MatchString(pid) {
						vars["pid"] = pid
						return cr.rawPattern + pid, cr, vars, true
					}
				}
				return cr.rawPattern, cr, vars, true
			}
		}
	}

	return "", nil, nil, false
}

// matchCustomPrefixKeyCompiled 检查文件名是否命中已预编译的用户自定义规则列表 (向下兼容零动态正则编译开销入口)
func matchCustomPrefixKeyCompiled(fileName string, compiledRules []*customRuleCompiled) (string, bool) {
	key, _, _, ok := matchCustomPrefixKeyCompiledDetailed(fileName, compiledRules)
	return key, ok
}

// matchCustomPrefixKey 检查文件名是否命中用户自定义规则列表 (向下兼容入口)
func matchCustomPrefixKey(fileName string, cleanCustomPrefixes []string) (string, bool) {
	if len(cleanCustomPrefixes) == 0 {
		return "", false
	}
	compiled := compileCustomRules(cleanCustomPrefixes)
	return matchCustomPrefixKeyCompiled(fileName, compiled)
}

// cleanPrefixList 规范化用户传入的自定义前缀列表：去除空白、过滤空值、去重并按长度降序排序（优先长前缀匹配）
func cleanPrefixList(rawPrefixes []string) []string {
	var result []string
	for _, raw := range rawPrefixes {
		for _, part := range strings.FieldsFunc(raw, func(r rune) bool {
			return r == ',' || r == '，' || r == ';' || r == '；'
		}) {
			trimmed := strings.TrimSpace(part)
			trimmed = strings.Trim(trimmed, "\"'`“”‘’")
			if trimmed != "" {
				result = append(result, trimmed)
			}
		}
	}
	unique := make(map[string]bool)
	var finalPrefixes []string
	for _, p := range result {
		if !unique[p] {
			unique[p] = true
			finalPrefixes = append(finalPrefixes, p)
		}
	}
	sort.SliceStable(finalPrefixes, func(i, j int) bool {
		return len(finalPrefixes[i]) > len(finalPrefixes[j])
	})
	return finalPrefixes
}

// extractFileExtension 提取文件的有效类型后缀名（如 .log, .csv, .txt 等）
// 若尾缀是纯数字轮转序号（如 .1, .2）、日期轮转（如 .2026-09-01）或备份后缀 (.bak, .old)，会向前查找真实扩展名
func extractFileExtension(fileName string) string {
	ext := filepath.Ext(fileName)
	if ext == "" {
		return ""
	}

	trimmedExt := strings.TrimPrefix(ext, ".")
	// 判断是否为轮转标记（纯数字、日期、或常见备份后缀）
	isRotationOrBak := func(s string) bool {
		if s == "bak" || s == "old" || s == "tmp" {
			return true
		}
		// 纯数字 (如 .1, .2, .20260901)
		allDigits := true
		for _, ch := range s {
			if ch < '0' || ch > '9' {
				allDigits = false
				break
			}
		}
		if allDigits {
			return true
		}
		// 日期格式 (如 2026-09-01, 2026_09_01, 2026-09-01-12)
		if len(s) >= 8 && (s[0] >= '0' && s[0] <= '9') && (strings.Contains(s, "-") || strings.Contains(s, "_")) {
			return true
		}
		return false
	}

	if isRotationOrBak(trimmedExt) {
		baseWithoutExt := fileName[:len(fileName)-len(ext)]
		prevExt := filepath.Ext(baseWithoutExt)
		if prevExt != "" {
			prevTrimmed := strings.TrimPrefix(prevExt, ".")
			if !isRotationOrBak(prevTrimmed) {
				return prevExt
			}
		}
		return ""
	}

	return ext
}

func fallbackLogScore(filePath string) float64 {
	base := filepath.Base(filePath)
	// 1. 优先检查文件名中是否包含精确年月日时分秒 (如 2026-06-01_10-00, 20260601_100025 等)
	if m := reDateTimeInName.FindStringSubmatch(base); len(m) > 5 {
		year, _ := strconv.Atoi(m[1])
		month, _ := strconv.Atoi(m[2])
		day, _ := strconv.Atoi(m[3])
		hour, _ := strconv.Atoi(m[4])
		min, _ := strconv.Atoi(m[5])
		sec := 0
		if len(m) > 6 && m[6] != "" {
			sec, _ = strconv.Atoi(m[6])
		}
		if month >= 1 && month <= 12 && day >= 1 && day <= 31 && hour >= 0 && hour <= 23 && min >= 0 && min <= 59 && sec >= 0 && sec <= 59 {
			t := time.Date(year, time.Month(month), day, hour, min, sec, 0, time.UTC)
			return float64(t.Unix())
		}
	}

	// 2. 检查文件名中是否包含日期标记 (如 2026-09-14, 20260914 等)
	if m := reDateInName.FindStringSubmatch(base); len(m) > 1 {
		dateClean := strings.ReplaceAll(m[1], "_", "")
		dateClean = strings.ReplaceAll(dateClean, "-", "")
		if t, err := time.Parse("20060102", dateClean); err == nil {
			return float64(t.Unix())
		}
	}

	// 3. logrotate 规范中：数字越大代表轮转越早，数值越小排序越靠前
	ext := filepath.Ext(base)
	if ext != "" && len(ext) > 1 {
		numStr := ext[1:]
		if num, err := strconv.Atoi(numStr); err == nil {
			return -float64(num)
		}
	}

	// 4. 文件修改时间 ModTime 兜底
	if fi, err := os.Stat(filePath); err == nil {
		return float64(fi.ModTime().UnixNano()) / 1e9
	}

	// 没有时间信息，默认排在最后
	return 1000000000.0
}

func extractLogStartTime(filePath string) float64 {
	base := filepath.Base(filePath)
	// 1. 优先检查文件名中是否包含精确年月日时分秒 (免除磁盘 I/O)
	if m := reDateTimeInName.FindStringSubmatch(base); len(m) > 5 {
		year, _ := strconv.Atoi(m[1])
		month, _ := strconv.Atoi(m[2])
		day, _ := strconv.Atoi(m[3])
		hour, _ := strconv.Atoi(m[4])
		min, _ := strconv.Atoi(m[5])
		sec := 0
		if len(m) > 6 && m[6] != "" {
			sec, _ = strconv.Atoi(m[6])
		}
		if month >= 1 && month <= 12 && day >= 1 && day <= 31 && hour >= 0 && hour <= 23 && min >= 0 && min <= 59 && sec >= 0 && sec <= 59 {
			t := time.Date(year, time.Month(month), day, hour, min, sec, 0, time.UTC)
			return float64(t.Unix())
		}
	}

	// 2. 文件内容前 5 行探测时间戳
	f, err := os.Open(filePath)
	if err == nil {
		scanner := bufio.NewScanner(f)
		linesRead := 0
		for scanner.Scan() && linesRead < 5 {
			line := scanner.Text()
			linesRead++
			if score, ok := parseLogFirstLineTime(line); ok {
				_ = f.Close()
				return score
			}
		}
		_ = f.Close()
	}

	return fallbackLogScore(filePath)
}

func mergeLogFilesIntoOne(targetFile string, srcFiles []string, lineMap interface{}) error {
	tmpFile := targetFile + fmt.Sprintf(".tmp_merge_%d_%d", time.Now().UnixNano(), os.Getpid())
	out, err := os.Create(tmpFile)
	if err != nil {
		return err
	}

	bw := bufio.NewWriterSize(out, 4*1024*1024)
	bufPtr := extractBufPool.Get().(*[]byte)
	defer extractBufPool.Put(bufPtr)
	buf := *bufPtr
	var totalLines int64
	var lastByte byte = '\n'

	for _, src := range srcFiles {
		in, err := os.Open(src)
		if err != nil {
			log.Printf("[Extractor] 打开待合并文件失败 %s: %v", src, err)
			continue
		}

		// 若前一个文件末尾缺少换行符，自动补齐换行，防止首尾行粘连
		if lastByte != '\n' {
			_ = bw.WriteByte('\n')
			totalLines++
			lastByte = '\n'
		}

		for {
			n, rErr := in.Read(buf)
			if n > 0 {
				_, _ = bw.Write(buf[:n])
				totalLines += int64(bytes.Count(buf[:n], []byte{'\n'}))
				lastByte = buf[n-1]
			}
			if rErr != nil {
				break
			}
		}
		_ = in.Close()
	}

	if lastByte != '\n' {
		_ = bw.WriteByte('\n')
		totalLines++
	}

	_ = bw.Flush()
	_ = out.Close()

	// 原子替换目标文件
	_ = os.Remove(targetFile)
	if err := os.Rename(tmpFile, targetFile); err != nil {
		_ = os.Remove(tmpFile)
		return err
	}

	// 安全删除参与合并的原始碎片文件
	for _, src := range srcFiles {
		if src != targetFile {
			_ = os.Remove(src)
			if lineMap != nil {
				if clm, ok := lineMap.(*concurrentLineMap); ok {
					clm.Delete(src)
				} else if m, ok := lineMap.(map[string]int64); ok {
					delete(m, src)
				}
			}
		}
	}

	if lineMap != nil {
		if clm, ok := lineMap.(*concurrentLineMap); ok {
			clm.Set(targetFile, totalLines)
		} else if m, ok := lineMap.(map[string]int64); ok {
			m[targetFile] = totalLines
		}
	}
	return nil
}

// unpackNestedArchives 使用工作队列递归解压目录中所有嵌套的子压缩包
// 规则 1：当同一个子目录下有多个同前缀（支持客户自定义前缀优先，否则为“点”之前的字符串）的子压缩包时，合并解压到以前缀命名的文件夹中。
// 规则 2：所有同前缀压缩包解压完成后，需要按照时间先后顺序逐级合并同前缀的文件。
func unpackNestedArchives(targetDir string, lineMap map[string]int64, customPrefixes ...string) {
	unpackNestedArchivesWithRules(targetDir, lineMap, nil, customPrefixes...)
}

func unpackNestedArchivesWithRules(targetDir string, lineMap map[string]int64, extractRules []*model.ExtractScriptRule, customPrefixes ...string) {
	unpackNestedArchivesWithRulesAndLogger(targetDir, lineMap, extractRules, nil, customPrefixes...)
}

func unpackNestedArchivesWithRulesAndLogger(targetDir string, lineMap map[string]int64, extractRules []*model.ExtractScriptRule, logger *ExtractProcessLogger, customPrefixes ...string) {
	cleanCustomPrefixes := cleanPrefixList(customPrefixes)
	compiledCustomRules := compileCustomRules(cleanCustomPrefixes)
	const maxDepth = 15
	depth := 0

	// visitedArchives 记录整个解压生命周期中已经处理过的压缩包路径，
	// 彻底杜绝因“转换器”脚本保留原始源包或清理失败而导致的递归重复执行/死循环
	visitedArchives := newConcurrentVisitedMap()
	safeLineMap := newConcurrentLineMap(lineMap)
	dirLocks := newDirMutexMap()

	for depth < maxDepth {
		depth++

		// 1. 扫描当前目录下存在的直接包含压缩包的目录 (包含内置格式及命中自定义规则的非标压缩包)
		dirArchivesMap := make(map[string][]string)
		_ = filepath.WalkDir(targetDir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				if d.Name() == model.ChatContextDir {
					return filepath.SkipDir
				}
				return nil
			}
			if model.IsInternalIndexFile(d.Name()) {
				return nil
			}
			// 若该文件此前已被处理过（例如作为转换源文件被保留），直接跳过防重
			if visitedArchives.Has(path) {
				return nil
			}
			aType := getArchiveType(path)
			matchedRule := FindMatchingExtractRule(d.Name(), extractRules)
			if aType != archNone || matchedRule != nil {
				pDir := filepath.Dir(path)
				dirArchivesMap[pDir] = append(dirArchivesMap[pDir], path)
			}
			return nil
		})

		if len(dirArchivesMap) == 0 {
			break
		}

		type nestedExtractTask struct {
			dir       string
			prefix    string
			archPath  string
			destDir   string
			isMulti   bool
			cleanName string
			cleanBase string
			rule      *model.ExtractScriptRule
			aType     archiveType
		}

		var tasks []nestedExtractTask

		for dir, archList := range dirArchivesMap {
			// 按前缀分组 (排除以 IP 格式开头的压缩包，以 IP 开头的压缩包作为独立单包处理，杜绝合并成 "10" 等错误目录)
			prefixArchives := make(map[string][]string)
			for _, archPath := range archList {
				fileName := filepath.Base(archPath)
				if startsWithIP(fileName) {
					prefixArchives[fmt.Sprintf("__standalone_ip_%s", archPath)] = []string{archPath}
					continue
				}
				if matchedKey, ok := matchCustomPrefixKeyCompiled(fileName, compiledCustomRules); ok {
					prefixArchives[matchedKey] = append(prefixArchives[matchedKey], archPath)
				} else {
					prefix := getLogPrefixBeforeDot(fileName)
					if prefix != "" {
						prefixArchives[prefix] = append(prefixArchives[prefix], archPath)
					} else {
						prefixArchives[fmt.Sprintf("__standalone_%s", archPath)] = []string{archPath}
					}
				}
			}

			// 检查同目录下各前缀的普通日志文件数 (同样排除以 IP 格式开头的文件)
			curEntries, _ := os.ReadDir(dir)
			prefixPlainFiles := make(map[string][]string)
			for _, e := range curEntries {
				if e.IsDir() || strings.HasPrefix(e.Name(), ".") || model.IsInternalIndexFile(e.Name()) {
					continue
				}
				if startsWithIP(e.Name()) {
					continue
				}
				fullSrc := filepath.Join(dir, e.Name())
				if getArchiveType(fullSrc) == archNone && FindMatchingExtractRule(e.Name(), extractRules) == nil {
					if matchedKey, ok := matchCustomPrefixKeyCompiled(e.Name(), compiledCustomRules); ok {
						prefixPlainFiles[matchedKey] = append(prefixPlainFiles[matchedKey], fullSrc)
					} else {
						p := getLogPrefixBeforeDot(e.Name())
						if p != "" {
							prefixPlainFiles[p] = append(prefixPlainFiles[p], fullSrc)
						}
					}
				}
			}

			for prefix, archPaths := range prefixArchives {
				plainFiles := prefixPlainFiles[prefix]
				totalPrefixItems := len(archPaths) + len(plainFiles)

				if len(archPaths) >= 2 || (len(archPaths) >= 1 && totalPrefixItems >= 2) {
					destDir := filepath.Join(dir, prefix)

					// 规避同名文件冲突：若当前已存在名为 prefix 的普通文件，先暂存并移入 destDir
					var origFileTempPath string
					if fi, statErr := os.Lstat(destDir); statErr == nil && !fi.IsDir() {
						origFileTempPath = filepath.Join(dir, fmt.Sprintf(".tmp_orig_%s_%d", prefix, time.Now().UnixNano()))
						_ = os.Rename(destDir, origFileTempPath)
					}

					_ = os.MkdirAll(destDir, 0755)
					if origFileTempPath != "" {
						destOrig := filepath.Join(destDir, prefix)
						_ = os.Rename(origFileTempPath, destOrig)
						if l, ok := safeLineMap.Get(destDir); ok {
							safeLineMap.Set(destOrig, l)
							safeLineMap.Delete(destDir)
						}
					}

					// 将父目录下所有属于该前缀的未压缩普通文件一并移入 destDir (排除 destDir 自身)
					for _, src := range plainFiles {
						if src == destDir {
							continue
						}
						destFile := filepath.Join(destDir, filepath.Base(src))
						if err := os.Rename(src, destFile); err != nil {
							_ = copyFile(src, destFile, nil)
							_ = os.Remove(src)
						}
						if l, ok := safeLineMap.Get(src); ok {
							safeLineMap.Set(destFile, l)
							safeLineMap.Delete(src)
						}
					}

					for _, archPath := range archPaths {
						matchedRule := FindMatchingExtractRule(filepath.Base(archPath), extractRules)
						aType := getArchiveType(archPath)
						cleanName := getCleanArchiveBase(filepath.Base(archPath), aType)
						tasks = append(tasks, nestedExtractTask{
							dir:       dir,
							prefix:    prefix,
							archPath:  archPath,
							destDir:   destDir,
							isMulti:   true,
							cleanName: cleanName,
							rule:      matchedRule,
							aType:     aType,
						})
					}
				} else {
					archPath := archPaths[0]
					matchedRule := FindMatchingExtractRule(filepath.Base(archPath), extractRules)
					aType := getArchiveType(archPath)
					fileName := filepath.Base(archPath)
					cleanName := getCleanArchiveBaseWithRule(fileName, aType, matchedRule)
					cleanBase := getCleanArchiveBase(fileName, aType)
					tasks = append(tasks, nestedExtractTask{
						dir:       dir,
						prefix:    prefix,
						archPath:  archPath,
						destDir:   dir,
						isMulti:   false,
						cleanName: cleanName,
						cleanBase: cleanBase,
						rule:      matchedRule,
						aType:     aType,
					})
				}
			}
		}

		if len(tasks) == 0 {
			break
		}

		workers := determineExtractConcurrency()
		if workers > len(tasks) {
			workers = len(tasks)
		}
		if workers < 1 {
			workers = 1
		}

		if logger != nil {
			logger.Infof("[PARALLEL-POOL] 深度层级 #%d: 发现 %d 个待处理子压缩包，启动 %d 个工作协程并发解包...", depth, len(tasks), workers)
		}

		taskChan := make(chan nestedExtractTask, len(tasks))
		for _, t := range tasks {
			taskChan <- t
		}
		close(taskChan)

		var processedCount int32
		var completedCount int32
		totalTasks := len(tasks)

		var wg sync.WaitGroup
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for task := range taskChan {
					visitedArchives.Add(task.archPath)
					localLineMap := make(map[string]int64)

					if task.isMulti {
						if task.rule == nil && isSingleFileArchive(task.aType) {
							extractErr := extractSingleArchive(task.aType, task.archPath, task.destDir, localLineMap)
							if extractErr == nil {
								if rmErr := os.Remove(task.archPath); rmErr == nil {
									if logger != nil {
										logger.Infof("[CLEANUP] 内置单包解压完成，已清理原始归档: %s", filepath.Base(task.archPath))
									}
								}
								safeLineMap.Delete(task.archPath)
								safeLineMap.Merge(localLineMap)
								atomic.AddInt32(&processedCount, 1)
							}
						} else {
							tmpDir, err := os.MkdirTemp(task.dir, ".tmp_extract_*")
							if err == nil {
								_ = os.Chmod(tmpDir, 0755)
								var extractErr error
								if task.rule != nil {
									if logger != nil {
										logger.Infof("[NESTED] 嵌套子包命中定制脚本 [%s]: %s", task.rule.Name, filepath.Base(task.archPath))
									}
									extractErr = ExecuteCustomExtractScriptWithLogger(context.Background(), task.rule, task.archPath, tmpDir, "nested", logger)
								} else {
									extractErr = extractOneArchive(task.aType, task.archPath, tmpDir, localLineMap)
								}
								entries, _ := os.ReadDir(tmpDir)
								if extractErr == nil || len(entries) > 0 {
									if extractErr != nil && logger != nil {
										logger.Warnf("[PARTIAL-RESCUE] 嵌套子压缩包解压中途遇到异常 (%v)，但已抢救提取 %d 项有效内容: %s", extractErr, len(entries), filepath.Base(task.archPath))
									}
									var sameNameDirEntry os.DirEntry
									for _, entry := range entries {
										if entry.IsDir() && (entry.Name() == task.cleanName || strings.EqualFold(entry.Name(), task.cleanName) || entry.Name() == task.prefix || strings.EqualFold(entry.Name(), task.prefix)) {
											sameNameDirEntry = entry
											break
										}
									}

									destLock := dirLocks.get(task.destDir)
									destLock.Lock()
									if sameNameDirEntry != nil {
										innerSrc := filepath.Join(tmpDir, sameNameDirEntry.Name())
										_ = moveDirContents(innerSrc, task.destDir)
										_ = os.RemoveAll(innerSrc)
									}
									_ = moveDirContents(tmpDir, task.destDir)
									destLock.Unlock()

									if rmErr := os.Remove(task.archPath); rmErr == nil {
										if logger != nil {
											if task.rule != nil {
												logger.Infof("[CLEANUP] 定制脚本处理完成，已自动清理原始子压缩包: %s", filepath.Base(task.archPath))
											} else {
												logger.Infof("[CLEANUP] 内置解包完成，已自动清理原始子压缩包: %s", filepath.Base(task.archPath))
											}
										}
									} else {
										if logger != nil {
											logger.Infof("[KEEP] 原始子压缩包未删除或由脚本保留: %s", filepath.Base(task.archPath))
										}
										visitedArchives.Add(task.archPath)
									}
									if newCopiedArchive := filepath.Join(task.destDir, filepath.Base(task.archPath)); newCopiedArchive != task.archPath {
										visitedArchives.Add(newCopiedArchive)
									}
									safeLineMap.Delete(task.archPath)
									safeLineMap.Merge(localLineMap)
									atomic.AddInt32(&processedCount, 1)
								} else {
									if logger != nil {
										logger.Errorf("[NESTED-ERROR] 嵌套子压缩包解压失败: %s (格式: %s), 错误: %v, 将保留为原文件", filepath.Base(task.archPath), task.aType, extractErr)
									}
								}
								_ = os.RemoveAll(tmpDir)
							}
						}
					} else {
						// Single archive
						if task.rule == nil && isSingleFileArchive(task.aType) {
							targetFile := filepath.Join(task.dir, task.cleanBase)
							if targetFile == task.archPath {
								targetFile = targetFile + ".out"
							}
							extractErr := extractSingleArchive(task.aType, task.archPath, task.dir, localLineMap)
							if extractErr == nil {
								if rmErr := os.Remove(task.archPath); rmErr == nil {
									if logger != nil {
										logger.Infof("[CLEANUP] 内置单包解压完成，已清理原始归档: %s", filepath.Base(task.archPath))
									}
								}
								safeLineMap.Delete(task.archPath)
								safeLineMap.Merge(localLineMap)
								atomic.AddInt32(&processedCount, 1)
							}
						} else {
							tmpDir, err := os.MkdirTemp(task.dir, ".tmp_extract_*")
							if err == nil {
								_ = os.Chmod(tmpDir, 0755)
								var extractErr error
								if task.rule != nil {
									if logger != nil {
										logger.Infof("[NESTED] 嵌套子包命中定制脚本 [%s]: %s", task.rule.Name, filepath.Base(task.archPath))
									}
									extractErr = ExecuteCustomExtractScriptWithLogger(context.Background(), task.rule, task.archPath, tmpDir, "nested", logger)
								} else {
									extractErr = extractOneArchive(task.aType, task.archPath, tmpDir, localLineMap)
								}
								entries, _ := os.ReadDir(tmpDir)
								if extractErr == nil || len(entries) > 0 {
									if extractErr != nil && logger != nil {
										logger.Warnf("[PARTIAL-RESCUE] 嵌套子压缩包解压中途遇到异常 (%v)，但已抢救提取 %d 项有效内容: %s", extractErr, len(entries), filepath.Base(task.archPath))
									}
									var sameNameDirEntry os.DirEntry
									for _, entry := range entries {
										if entry.IsDir() && (entry.Name() == task.cleanName || strings.EqualFold(entry.Name(), task.cleanName)) {
											sameNameDirEntry = entry
											break
										}
									}

									var finalDest string
									if sameNameDirEntry != nil {
										innerDirName := sameNameDirEntry.Name()
										finalDest = filepath.Join(task.dir, innerDirName)
										destLock := dirLocks.get(finalDest)
										destLock.Lock()
										innerSrc := filepath.Join(tmpDir, innerDirName)
										if _, destErr := os.Stat(finalDest); os.IsNotExist(destErr) {
											_ = os.Rename(innerSrc, finalDest)
										} else {
											_ = moveDirContents(innerSrc, finalDest)
										}
										_ = os.RemoveAll(innerSrc)
										if len(entries) > 1 {
											_ = moveDirContents(tmpDir, finalDest)
										}
										destLock.Unlock()
									} else {
										finalDest = filepath.Join(task.dir, task.cleanName)
										destLock := dirLocks.get(finalDest)
										destLock.Lock()
										if fi, statErr := os.Stat(finalDest); statErr == nil && !fi.IsDir() {
											finalDest = filepath.Join(task.dir, task.cleanName+"_extracted")
										}
										if _, destErr := os.Stat(finalDest); os.IsNotExist(destErr) {
											if renameErr := os.Rename(tmpDir, finalDest); renameErr == nil {
												_ = os.Chmod(finalDest, 0755)
											}
										} else {
											_ = moveDirContents(tmpDir, finalDest)
										}
										destLock.Unlock()
									}

									if rmErr := os.Remove(task.archPath); rmErr == nil {
										if logger != nil {
											if task.rule != nil {
												logger.Infof("[CLEANUP] 定制脚本处理完成，已自动清理原始子压缩包: %s", filepath.Base(task.archPath))
											} else {
												logger.Infof("[CLEANUP] 内置解包完成，已自动清理原始子压缩包: %s", filepath.Base(task.archPath))
											}
										}
									} else {
										if logger != nil {
											logger.Infof("[KEEP] 原始子压缩包未删除或由脚本保留: %s", filepath.Base(task.archPath))
										}
										visitedArchives.Add(task.archPath)
									}
									if newCopiedArchive := filepath.Join(finalDest, filepath.Base(task.archPath)); newCopiedArchive != task.archPath {
										visitedArchives.Add(newCopiedArchive)
									}
									safeLineMap.Delete(task.archPath)
									safeLineMap.Merge(localLineMap)
									atomic.AddInt32(&processedCount, 1)
								} else {
									if logger != nil {
										logger.Errorf("[NESTED-ERROR] 嵌套子压缩包解压失败: %s (格式: %s), 错误: %v, 将保留为原文件", filepath.Base(task.archPath), task.aType, extractErr)
									}
								}
								_ = os.RemoveAll(tmpDir)
							}
						}
					}

					done := atomic.AddInt32(&completedCount, 1)
					if done%10 == 0 || int(done) == totalTasks {
						if logger != nil {
							logger.Infof("[PROGRESS] 子压缩包并发解压进度: %d/%d (%.1f%%)", done, totalTasks, float64(done)/float64(totalTasks)*100)
						}
					}
				}
			}()
		}
		wg.Wait()

		if processedCount == 0 {
			break
		}
	}

	safeLineMap.CopyTo(lineMap)

	// 规则 2：所有同前缀压缩包解压完成后，需要按照时间先后顺序逐级合并同前缀的文件
	consolidateRotatedLogsRecursivelyWithLogger(targetDir, lineMap, logger, cleanCustomPrefixes...)
}

// consolidateRotatedLogsRecursively 自底向上逐级合并同前缀日志文件 (向后兼容无 logger 调用)
func consolidateRotatedLogsRecursively(targetDir string, lineMap map[string]int64, customPrefixes ...string) {
	consolidateRotatedLogsRecursivelyWithLogger(targetDir, lineMap, nil, customPrefixes...)
}

// consolidateRotatedLogsRecursivelyWithLogger 自底向上逐级合并同前缀日志文件，并输出终端审计日志
func consolidateRotatedLogsRecursivelyWithLogger(targetDir string, lineMap map[string]int64, logger *ExtractProcessLogger, customPrefixes ...string) {
	cleanCustomPrefixes := cleanPrefixList(customPrefixes)
	compiledCustomRules := compileCustomRules(cleanCustomPrefixes)

	if logger != nil {
		if len(compiledCustomRules) > 0 {
			logger.Infof("[PREFIX-RULES] 当前加载的自定义合并规则 (共 %d 条):", len(compiledCustomRules))
			for _, cr := range compiledCustomRules {
				var targetDesc string
				if cr.targetTemplate != "" {
					targetDesc = fmt.Sprintf(" -> 目标命名模板: \"%s\"", cr.targetTemplate)
				}
				if cr.hasVars && cr.regex != nil {
					logger.Infof("  ▶ 规则 #%d: 源匹配模式: \"%s\"%s [底层正则: %s]", cr.ruleIndex, cr.rawPattern, targetDesc, cr.regex.String())
				} else {
					logger.Infof("  ▶ 规则 #%d: 静态前缀: \"%s\"%s", cr.ruleIndex, cr.rawPattern, targetDesc)
				}
			}
		} else {
			logger.Infof("[PREFIX-RULES] 未配置自定义合并规则，将采用系统默认点号前缀规则 (如 file.1.ios -> file.ios)")
		}
	}

	// 1. 收集 targetDir 及其所有子目录
	var allDirs []string
	_ = filepath.WalkDir(targetDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if model.IsInternalIndexFile(d.Name()) || d.Name() == model.ChatContextDir {
				return filepath.SkipDir
			}
			allDirs = append(allDirs, path)
		}
		return nil
	})

	// 2. 按照路径深度降序排序（从最底层子目录自底向上逐级处理）
	sort.SliceStable(allDirs, func(i, j int) bool {
		depthI := strings.Count(allDirs[i], string(filepath.Separator))
		depthJ := strings.Count(allDirs[j], string(filepath.Separator))
		if depthI != depthJ {
			return depthI > depthJ
		}
		return allDirs[i] > allDirs[j]
	})

	safeLineMap := newConcurrentLineMap(lineMap)

	type mergeTask struct {
		curDir string
		prefix string
		files  []string
		rule   *customRuleCompiled
		vars   map[string]string
	}
	var mergeTasks []mergeTask

	// 3. 逐级处理每个目录下的普通文件
	for _, curDir := range allDirs {
		entries, err := os.ReadDir(curDir)
		if err != nil {
			continue
		}

		// 按前缀分组 (优先匹配客户自定义前缀，否则为“点”之前的字符串，排除以 IP 格式开头的文件)
		prefixFiles := make(map[string][]string)
		prefixRules := make(map[string]*customRuleCompiled)
		prefixVars := make(map[string]map[string]string)

		for _, e := range entries {
			if e.IsDir() || strings.HasPrefix(e.Name(), ".") || model.IsInternalIndexFile(e.Name()) {
				continue
			}
			if startsWithIP(e.Name()) {
				continue
			}
			if matchedKey, rule, vars, ok := matchCustomPrefixKeyCompiledDetailed(e.Name(), compiledCustomRules); ok {
				prefixFiles[matchedKey] = append(prefixFiles[matchedKey], filepath.Join(curDir, e.Name()))
				if prefixRules[matchedKey] == nil {
					prefixRules[matchedKey] = rule
					prefixVars[matchedKey] = vars
				}
				if logger != nil && rule != nil {
					logger.Infof("[RULE-MATCH] 文件 \"%s\" 命中规则 #%d [%s -> %s] (提取变量: %v, 归组前缀: %s)",
						e.Name(), rule.ruleIndex, rule.rawPattern, rule.targetTemplate, vars, matchedKey)
				}
			} else {
				prefix := getLogPrefixBeforeDot(e.Name())
				if prefix != "" {
					prefixFiles[prefix] = append(prefixFiles[prefix], filepath.Join(curDir, e.Name()))
				}
				if logger != nil && len(compiledCustomRules) > 0 {
					logger.Infof("[RULE-FALLBACK] 文件 \"%s\" 未命中任何自定义前缀规则，回退采用默认点号前缀: \"%s\"", e.Name(), prefix)
				}
			}
		}

		for prefix, files := range prefixFiles {
			rule := prefixRules[prefix]
			vars := prefixVars[prefix]

			if len(files) < 2 {
				// 单个文件：
				// 情况 A: 若当前目录名正好等于 prefix，且文件名不等于 targetName，规范化保留后缀
				// 情况 B: 若命中带目标命名模板的自定义规则 (如 {prefix}_show.ios)，无论所在目录，自动规范化重命名
				if len(files) == 1 {
					targetExt := extractFileExtension(filepath.Base(files[0]))
					targetName := renderTargetFileName(prefix, targetExt, rule, vars)
					if (rule != nil && strings.TrimSpace(rule.targetTemplate) != "") || filepath.Base(curDir) == prefix {
						finalFile := filepath.Join(curDir, targetName)
						if files[0] != finalFile {
							_ = os.Rename(files[0], finalFile)
							if safeLineMap != nil {
								if l, ok := safeLineMap.Get(files[0]); ok {
									safeLineMap.Set(finalFile, l)
									safeLineMap.Delete(files[0])
								}
							}
							if logger != nil {
								if rule != nil {
									logger.Infof("[RENAME-EXEC] 单文件命中规则 #%d [%s -> %s]: 原文件 \"%s\" -> 成功重命名为目标文件: \"%s\"",
										rule.ruleIndex, rule.rawPattern, rule.targetTemplate, filepath.Base(files[0]), targetName)
								} else {
									logger.Infof("[RENAME-DEFAULT] 单文件规范化保留后缀: 原文件 \"%s\" -> 目标文件: \"%s\"",
										filepath.Base(files[0]), targetName)
								}
							}
						}
					}
				}
				continue
			}

			// 多个同前缀文件：收集为待合并任务
			mergeTasks = append(mergeTasks, mergeTask{
				curDir: curDir,
				prefix: prefix,
				files:  files,
				rule:   rule,
				vars:   vars,
			})
		}
	}

	if len(mergeTasks) > 0 {
		workers := determineExtractConcurrency()
		if workers > len(mergeTasks) {
			workers = len(mergeTasks)
		}
		if workers < 1 {
			workers = 1
		}

		if logger != nil {
			logger.Infof("[PARALLEL-MERGE] 全局发现 %d 组待时序合并日志，启动 %d 个工作协程并发合并...", len(mergeTasks), workers)
		}

		taskChan := make(chan mergeTask, len(mergeTasks))
		for _, mt := range mergeTasks {
			taskChan <- mt
		}
		close(taskChan)

		var completedCount int32
		totalMergeTasks := len(mergeTasks)
		var wg sync.WaitGroup

		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for task := range taskChan {
					type fileScore struct {
						path  string
						score float64
					}
					var scoreList []fileScore
					for _, f := range task.files {
						score := extractLogStartTime(f)
						scoreList = append(scoreList, fileScore{path: f, score: score})
					}

					// 按时间先后顺序升序排序 (时间最早的排最前，活跃/最晚的排最后)
					sort.SliceStable(scoreList, func(i, j int) bool {
						return scoreList[i].score < scoreList[j].score
					})

					var sortedPaths []string
					for _, item := range scoreList {
						sortedPaths = append(sortedPaths, item.path)
					}

					// 合并同前缀的文件为单一文件，保留有效后缀名
					var targetExt string
					for i := len(sortedPaths) - 1; i >= 0; i-- {
						ext := extractFileExtension(filepath.Base(sortedPaths[i]))
						if ext != "" {
							targetExt = ext
							break
						}
					}

					finalFileName := renderTargetFileName(task.prefix, targetExt, task.rule, task.vars)
					finalFile := filepath.Join(task.curDir, finalFileName)

					if logger != nil {
						if task.rule != nil {
							logger.Infof("[MERGE-EXEC] 依据规则 #%d [%s -> %s] 执行时序合并: 归组前缀=\"%s\", 参与合并源文件 (%d个) -> 成功生成目标文件: \"%s\"",
								task.rule.ruleIndex, task.rule.rawPattern, task.rule.targetTemplate, task.prefix, len(sortedPaths), finalFileName)
						} else {
							logger.Infof("[MERGE-DEFAULT] 未命中自定义规则，按系统默认同前缀规则执行合并: 点号前缀=\"%s\", 参与合并源文件 (%d个) -> 生成目标文件: \"%s\"",
								task.prefix, len(sortedPaths), finalFileName)
						}
					}

					if err := mergeLogFilesIntoOne(finalFile, sortedPaths, safeLineMap); err != nil {
						log.Printf("[Extractor] 逐级合并同前缀日志失败 %s: %v", finalFile, err)
						if logger != nil {
							logger.Errorf("[MERGE-FAIL] 合并同前缀日志失败 %s: %v", finalFile, err)
						}
					}

					done := atomic.AddInt32(&completedCount, 1)
					if done%10 == 0 || int(done) == totalMergeTasks {
						if logger != nil {
							logger.Infof("[MERGE-PROGRESS] 全局日志时序合并进度: %d/%d (%.1f%%)", done, totalMergeTasks, float64(done)/float64(totalMergeTasks)*100)
						}
					}
				}
			}()
		}
		wg.Wait()
	}

	safeLineMap.CopyTo(lineMap)
}

// scanExtractedFiles 遍历解压目录生成文件树列表及统计物理总行数
func scanExtractedFiles(targetDir string, lineMap map[string]int64) ([]*model.LogFileItem, int64) {
	var fileList []*model.LogFileItem
	var totalLines int64

	_ = filepath.Walk(targetDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(targetDir, path)
		if rel == "." {
			return nil
		}
		cleanRel := filepath.ToSlash(rel)
		// 隐藏系统内部生成的索引文件及跳过群聊二进制图片（避免按文本计数行数）
		if model.IsInternalIndexFile(cleanRel) || model.IsInternalIndexFile(info.Name()) || model.IsChatContextMedia(cleanRel) {
			return nil
		}

		item := &model.LogFileItem{
			RelativePath: cleanRel,
			Size:         info.Size(),
			ModTime:      info.ModTime(),
			IsDirectory:  info.IsDir(),
		}

		if !info.IsDir() {
			lines, ok := lineMap[path]
			if !ok {
				// 容错降级：若有漏统文件则单独计算
				lines = countFileLines(path)
			}
			item.LineCount = lines
			totalLines += lines
		}

		fileList = append(fileList, item)
		return nil
	})

	return fileList, totalLines
}

// ExtractArchiveWithCustomRules 根据压缩包后缀自动选择解压格式并解压至 targetDir (保持原有签名向后兼容)
func ExtractArchiveWithCustomRules(archivePath, targetDir string, extractRules []*model.ExtractScriptRule, customPrefixes ...string) ([]*model.LogFileItem, int64, *model.ExtractScriptRule, error) {
	return ExtractArchiveWithCustomRulesAndLogger(archivePath, targetDir, extractRules, nil, customPrefixes...)
}

// ExtractArchiveWithCustomRulesAndLogger 支持传入 ExtractProcessLogger 记录流水线与定制脚本审计
func ExtractArchiveWithCustomRulesAndLogger(archivePath, targetDir string, extractRules []*model.ExtractScriptRule, logger *ExtractProcessLogger, customPrefixes ...string) ([]*model.LogFileItem, int64, *model.ExtractScriptRule, error) {
	if logger != nil {
		logger.Infof("[START] 开始解压日志归档包: %s -> %s", filepath.Base(archivePath), targetDir)
	}

	cleanCustomPrefixes := cleanPrefixList(customPrefixes)
	compiledCustomRules := compileCustomRules(cleanCustomPrefixes)

	if err := os.MkdirAll(targetDir, 0755); err != nil {
		if logger != nil {
			logger.Errorf("[FAILED] 创建解压目标目录失败: %v", err)
		}
		return nil, 0, nil, err
	}

	lineMap := make(map[string]int64)

	// 1. 优先检查主压缩包是否命中定制解压脚本规则
	topRule := FindMatchingExtractRule(filepath.Base(archivePath), extractRules)
	if topRule != nil {
		if logger != nil {
			logger.Infof("[MATCH] 命中定制解压脚本规则: [%s] (ID: %s, 优先级: %d)", topRule.Name, topRule.ID, topRule.Priority)
		}
		err := ExecuteCustomExtractScriptWithLogger(context.Background(), topRule, archivePath, targetDir, filepath.Base(archivePath), logger)
		if err != nil {
			if logger != nil {
				logger.Errorf("[FAILED] 定制解压脚本执行失败: %v", err)
			}
			_ = os.RemoveAll(targetDir)
			return nil, 0, topRule, fmt.Errorf("定制解压脚本执行失败: %w", err)
		}

		// 自动递归解压多层嵌套压缩包并逐级合并 (透传 extractRules)
		if topRule.AutoUnpackNested {
			if logger != nil {
				logger.Infof("[NESTED] 开启自动嵌套解压，开始扫描解压产物中的内层压缩包...")
			}
			unpackNestedArchivesWithRulesAndLogger(targetDir, lineMap, extractRules, logger, cleanCustomPrefixes...)
		}

		fileList, totalLines := scanExtractedFiles(targetDir, lineMap)
		if logger != nil {
			logger.Successf("[SUMMARY] 定制解压完成！共计解压提取 %d 个文件，总行数 %d 行", len(fileList), totalLines)
		}
		return fileList, totalLines, topRule, nil
	}

	// 2. 未命中定制脚本，走系统内置标准解压
	lower := strings.ToLower(archivePath)
	var err error
	var formatName string

	if strings.HasSuffix(lower, ".tar.gz") || strings.HasSuffix(lower, ".tgz") {
		formatName = "tar.gz/tgz"
		if logger != nil {
			logger.Infof("[FORMAT] 识别为标准 tar.gz / tgz 压缩归档")
		}
		err = extractTarGz(archivePath, targetDir, lineMap)
	} else if strings.HasSuffix(lower, ".zip") {
		formatName = "zip"
		if logger != nil {
			logger.Infof("[FORMAT] 识别为标准 zip 压缩归档")
		}
		err = extractZip(archivePath, targetDir, lineMap)
	} else if strings.HasSuffix(lower, ".7z") {
		formatName = "7z"
		if logger != nil {
			logger.Infof("[FORMAT] 识别为标准 7z 高压缩比归档")
		}
		err = extract7z(archivePath, targetDir, lineMap)
	} else if strings.HasSuffix(lower, ".rar") {
		formatName = "rar"
		if logger != nil {
			logger.Infof("[FORMAT] 识别为标准 RAR 压缩归档")
		}
		err = extractRar(archivePath, targetDir, lineMap)
	} else if strings.HasSuffix(lower, ".tar.xz") || strings.HasSuffix(lower, ".txz") {
		formatName = "tar.xz/txz"
		if logger != nil {
			logger.Infof("[FORMAT] 识别为标准 tar.xz / txz 压缩归档")
		}
		err = extractTarXz(archivePath, targetDir, lineMap)
	} else if strings.HasSuffix(lower, ".tar.zst") || strings.HasSuffix(lower, ".tzst") {
		formatName = "tar.zst/tzst"
		if logger != nil {
			logger.Infof("[FORMAT] 识别为标准 tar.zst / tzst 压缩归档")
		}
		err = extractTarZst(archivePath, targetDir, lineMap)
	} else if strings.HasSuffix(lower, ".tar.lz4") || strings.HasSuffix(lower, ".tlz4") {
		formatName = "tar.lz4"
		if logger != nil {
			logger.Infof("[FORMAT] 识别为标准 tar.lz4 压缩归档")
		}
		err = extractTarLz4(archivePath, targetDir, lineMap)
	} else if strings.HasSuffix(lower, ".tar.bz2") || strings.HasSuffix(lower, ".tbz2") {
		formatName = "tar.bz2/tbz2"
		if logger != nil {
			logger.Infof("[FORMAT] 识别为标准 tar.bz2 / tbz2 压缩归档")
		}
		err = extractTarBz2(archivePath, targetDir, lineMap)
	} else if strings.HasSuffix(lower, ".tar") {
		formatName = "tar"
		if logger != nil {
			logger.Infof("[FORMAT] 识别为标准 tar 打包归档")
		}
		err = extractTar(archivePath, targetDir, lineMap)
	} else if strings.HasSuffix(lower, ".gz") || strings.HasSuffix(lower, ".bz2") || strings.HasSuffix(lower, ".xz") || strings.HasSuffix(lower, ".zst") || strings.HasSuffix(lower, ".lz4") {
		fileName := filepath.Base(archivePath)
		var aType archiveType
		switch {
		case strings.HasSuffix(lower, ".gz"):
			aType = archSingleGz
			formatName = "single-gz"
		case strings.HasSuffix(lower, ".bz2"):
			aType = archSingleBz2
			formatName = "single-bz2"
		case strings.HasSuffix(lower, ".xz"):
			aType = archSingleXz
			formatName = "single-xz"
		case strings.HasSuffix(lower, ".zst"):
			aType = archSingleZst
			formatName = "single-zst"
		case strings.HasSuffix(lower, ".lz4"):
			aType = archSingleLz4
			formatName = "single-lz4"
		}
		if logger != nil {
			logger.Infof("[FORMAT] 识别为单个文件压缩流 (%s)", formatName)
		}
		cleanBase := getCleanArchiveBase(fileName, aType)
		var destDir string
		var finalFileName string
		if startsWithIP(fileName) {
			destDir = filepath.Join(targetDir, cleanBase)
			finalFileName = cleanBase
		} else {
			var prefix string
			var rule *customRuleCompiled
			var vars map[string]string
			if matchedKey, r, v, ok := matchCustomPrefixKeyCompiledDetailed(fileName, compiledCustomRules); ok {
				prefix = matchedKey
				rule = r
				vars = v
			} else {
				prefix = getLogPrefixBeforeDot(fileName)
				if prefix == "" {
					prefix = cleanBase
				}
			}
			targetExt := extractFileExtension(cleanBase)
			finalFileName = renderTargetFileName(prefix, targetExt, rule, vars)
			destDir = filepath.Join(targetDir, prefix)
		}
		_ = os.MkdirAll(destDir, 0755)
		err = extractSingleArchive(aType, archivePath, destDir, lineMap)
		if err == nil {
			extractedFile := filepath.Join(destDir, cleanBase)
			finalFile := filepath.Join(destDir, finalFileName)
			if extractedFile != finalFile {
				_ = os.Rename(extractedFile, finalFile)
				if lineMap != nil {
					lineMap[finalFile] = lineMap[extractedFile]
					delete(lineMap, extractedFile)
				}
			}
		}
	} else if magicType := detectArchiveTypeByMagic(archivePath); magicType != archNone {
		switch magicType {
		case archTar:
			formatName = "tar (magic)"
			if logger != nil {
				logger.Infof("[FORMAT] 基于文件头特征魔数识别为 TAR 归档")
			}
			err = extractTar(archivePath, targetDir, lineMap)
		case archRar:
			formatName = "rar (magic)"
			if logger != nil {
				logger.Infof("[FORMAT] 基于文件头特征魔数识别为 RAR 压缩归档")
			}
			err = extractRar(archivePath, targetDir, lineMap)
		case archZip:
			formatName = "zip (magic)"
			if logger != nil {
				logger.Infof("[FORMAT] 基于文件头特征魔数识别为 ZIP 压缩归档")
			}
			err = extractZip(archivePath, targetDir, lineMap)
		case arch7z:
			formatName = "7z (magic)"
			if logger != nil {
				logger.Infof("[FORMAT] 基于文件头特征魔数识别为 7z 压缩归档")
			}
			err = extract7z(archivePath, targetDir, lineMap)
		case archSingleXz:
			formatName = "xz (magic)"
			if logger != nil {
				logger.Infof("[FORMAT] 基于文件头特征魔数识别为 XZ 压缩流 (自动嗅探 Tar/单文件)")
			}
			err = extractSingleXz(archivePath, targetDir, lineMap)
		case archSingleZst:
			formatName = "zstd (magic)"
			if logger != nil {
				logger.Infof("[FORMAT] 基于文件头特征魔数识别为 Zstandard 压缩流 (自动嗅探 Tar/单文件)")
			}
			err = extractSingleZst(archivePath, targetDir, lineMap)
		case archSingleLz4:
			formatName = "lz4 (magic)"
			if logger != nil {
				logger.Infof("[FORMAT] 基于文件头特征魔数识别为 LZ4 压缩流 (自动嗅探 Tar/单文件)")
			}
			err = extractSingleLz4(archivePath, targetDir, lineMap)
		case archSingleGz:
			formatName = "gz (magic)"
			if logger != nil {
				logger.Infof("[FORMAT] 基于文件头特征魔数识别为 GZIP 压缩流 (自动嗅探 Tar/单文件)")
			}
			err = extractSingleGz(archivePath, targetDir, lineMap)
		case archSingleBz2:
			formatName = "bz2 (magic)"
			if logger != nil {
				logger.Infof("[FORMAT] 基于文件头特征魔数识别为 BZIP2 压缩流 (自动嗅探 Tar/单文件)")
			}
			err = extractSingleBz2(archivePath, targetDir, lineMap)
		default:
			formatName = "plain-file"
			if logger != nil {
				logger.Infof("[FORMAT] 单个纯文本日志文件或未压缩包，直接同步拷贝")
			}
			dest := filepath.Join(targetDir, filepath.Base(archivePath))
			err = copyFile(archivePath, dest, lineMap)
		}
	} else {
		formatName = "plain-file"
		if logger != nil {
			logger.Infof("[FORMAT] 单个纯文本日志文件或未压缩包，直接同步拷贝")
		}
		dest := filepath.Join(targetDir, filepath.Base(archivePath))
		err = copyFile(archivePath, dest, lineMap)
	}

	if err != nil {
		if logger != nil {
			logger.Errorf("[FAILED] 内置解压引擎 (%s) 解压失败: %v", formatName, err)
		}
		_ = os.RemoveAll(targetDir)
		return nil, 0, nil, fmt.Errorf("解压缩失败: %w", err)
	}

	// 自动递归解压多层嵌套压缩包并逐级合并 (透传 extractRules)
	if logger != nil {
		logger.Infof("[NESTED] 开始扫描并递归解包多层嵌套子压缩包...")
	}
	unpackNestedArchivesWithRulesAndLogger(targetDir, lineMap, extractRules, logger, cleanCustomPrefixes...)

	fileList, totalLines := scanExtractedFiles(targetDir, lineMap)
	if logger != nil {
		logger.Successf("[SUMMARY] 解压完成！共计解压提取 %d 个文件，扫描总行数 %d 行", len(fileList), totalLines)
	}
	return fileList, totalLines, nil, nil
}

// ExtractArchive 默认解包函数，向后兼容原有调用
func ExtractArchive(archivePath, targetDir string, customPrefixes ...string) ([]*model.LogFileItem, int64, error) {
	files, totalLines, _, err := ExtractArchiveWithCustomRules(archivePath, targetDir, nil, customPrefixes...)
	return files, totalLines, err
}

func extractTarGz(src, dest string, lineMap map[string]int64) error {
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()

	gzr, err := pgzip.NewReader(f)
	if err == nil {
		untarErr := untar(gzr, dest, lineMap)
		_ = gzr.Close()
		if untarErr == nil {
			return nil
		}
		// 如果 pgzip untar 失败，尝试回退标准 gzip
		if _, seekErr := f.Seek(0, io.SeekStart); seekErr == nil {
			if stdGzr, stdErr := gzip.NewReader(f); stdErr == nil {
				stdUntarErr := untar(stdGzr, dest, lineMap)
				_ = stdGzr.Close()
				if stdUntarErr == nil {
					return nil
				}
			}
		}
		return untarErr
	}

	// 回退 1: 标准 compress/gzip
	if _, seekErr := f.Seek(0, io.SeekStart); seekErr == nil {
		if stdGzr, stdErr := gzip.NewReader(f); stdErr == nil {
			defer stdGzr.Close()
			return untar(stdGzr, dest, lineMap)
		}
	}

	// 回退 2: 伪装/误命名的未压缩 Tar (用户以 tar -cf 生成但误命名为 .tar.gz)
	if _, seekErr := f.Seek(0, io.SeekStart); seekErr == nil {
		if rawTarErr := untar(f, dest, lineMap); rawTarErr == nil {
			return nil
		}
	}

	return err
}

func extractTarBz2(src, dest string, lineMap map[string]int64) error {
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()

	bzr := bzip2.NewReader(f)
	return untar(bzr, dest, lineMap)
}

func extractTar(src, dest string, lineMap map[string]int64) error {
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()

	return untar(f, dest, lineMap)
}

func extractTarXz(src, dest string, lineMap map[string]int64) error {
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()

	r, err := xz.NewReader(f)
	if err != nil {
		return err
	}
	return untar(r, dest, lineMap)
}

func extractTarZst(src, dest string, lineMap map[string]int64) error {
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()

	r, err := zstd.NewReader(f, zstd.WithDecoderConcurrency(determineExtractConcurrency()))
	if err != nil {
		return err
	}
	defer r.Close()

	return untar(r, dest, lineMap)
}

func extractTarLz4(src, dest string, lineMap map[string]int64) error {
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()

	r := lz4.NewReader(f)
	return untar(r, dest, lineMap)
}

func untar(r io.Reader, dest string, lineMap map[string]int64) error {
	tr := tar.NewReader(r)
	bufPtr := extractBufPool.Get().(*[]byte)
	defer extractBufPool.Put(bufPtr)

	var extractedCount int

	for {
		header, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			// 若已解出至少一个有效文件，且遇到的是尾部截断/损坏错误，允许容错抢救退出
			if extractedCount > 0 && isTolerableArchiveReadError(err) {
				break
			}
			return err
		}

		rawName := header.Name
		if !utf8.ValidString(rawName) {
			if dec, err := model.DecodeGBKToUTF8(rawName); err == nil && utf8.ValidString(dec) {
				rawName = dec
			}
		}
		cleanRel := sanitizeArchivePath(rawName)
		if cleanRel == "" {
			continue
		}

		// 防止 Zip Slip 漏洞与前缀截断绕过
		target := filepath.Join(dest, filepath.FromSlash(cleanRel))
		if !model.IsSafeSubpath(dest, target) {
			continue
		}

		switch header.Typeflag {
		case tar.TypeDir:
			_ = os.MkdirAll(target, 0755)
		case tar.TypeReg, tar.TypeRegA:
			_ = os.MkdirAll(filepath.Dir(target), 0755)
			fileMode := readableExtractedFileMode(header.FileInfo().Mode())
			outFile, err := os.OpenFile(target, os.O_CREATE|os.O_RDWR|os.O_TRUNC, fileMode)
			if err != nil {
				continue
			}
			bw, release := getBufioWriter(outFile, header.Size)
			cw := &lineCountingWriter{w: bw}
			_, copyErr := io.CopyBuffer(cw, tr, *bufPtr)
			release()
			outFile.Close()
			_ = os.Chmod(target, fileMode)
			if copyErr != nil && !isTolerableArchiveReadError(copyErr) {
				return copyErr
			}
			if lineMap != nil {
				lineMap[target] = cw.lines
			}
			extractedCount++
		}
	}
	return nil
}

func extractZip(src, dest string, lineMap map[string]int64) error {
	r, err := zip.OpenReader(src)
	if err != nil {
		return err
	}
	defer r.Close()

	safeLineMap := newConcurrentLineMap(lineMap)
	workers := determineExtractConcurrency()
	if workers > len(r.File) {
		workers = len(r.File)
	}
	if workers < 1 {
		workers = 1
	}

	if workers <= 1 {
		bufPtr := extractBufPool.Get().(*[]byte)
		defer extractBufPool.Put(bufPtr)
		for _, f := range r.File {
			extractSingleZipFile(f, dest, safeLineMap, *bufPtr)
		}
	} else {
		fileChan := make(chan *zip.File, len(r.File))
		for _, f := range r.File {
			fileChan <- f
		}
		close(fileChan)

		var wg sync.WaitGroup
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				bufPtr := extractBufPool.Get().(*[]byte)
				defer extractBufPool.Put(bufPtr)
				for f := range fileChan {
					extractSingleZipFile(f, dest, safeLineMap, *bufPtr)
				}
			}()
		}
		wg.Wait()
	}

	safeLineMap.CopyTo(lineMap)
	return nil
}

func extractSingleZipFile(f *zip.File, dest string, lineMap *concurrentLineMap, buf []byte) {
	rawName := f.Name
	if f.NonUTF8 || !utf8.ValidString(rawName) {
		if dec, err := model.DecodeGBKToUTF8(rawName); err == nil && utf8.ValidString(dec) {
			rawName = dec
		}
	}
	cleanRel := sanitizeArchivePath(rawName)
	if cleanRel == "" {
		return
	}
	target := filepath.Join(dest, filepath.FromSlash(cleanRel))
	if !model.IsSafeSubpath(dest, target) {
		return
	}
	if f.FileInfo().IsDir() {
		_ = os.MkdirAll(target, 0755)
		return
	}

	_ = os.MkdirAll(filepath.Dir(target), 0755)
	fileMode := readableExtractedFileMode(f.Mode())
	outFile, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, fileMode)
	if err != nil {
		return
	}
	rc, err := f.Open()
	if err != nil {
		outFile.Close()
		return
	}
	bw, release := getBufioWriter(outFile, f.FileInfo().Size())
	cw := &lineCountingWriter{w: bw}
	_, _ = io.CopyBuffer(cw, rc, buf)
	release()
	outFile.Close()
	_ = os.Chmod(target, fileMode)
	rc.Close()
	if lineMap != nil {
		lineMap.Set(target, cw.lines)
	}
}

// readableExtractedFileMode strips special bits and guarantees at least 0644 so
// non-root sandbox processes (uid=65534) can read extracted log files while
// preserving any execute bits from the archive entry.
func readableExtractedFileMode(mode fs.FileMode) fs.FileMode {
	return mode.Perm() | 0644
}

func extract7z(src, dest string, lineMap map[string]int64) error {
	r, err := sevenzip.OpenReader(src)
	if err != nil {
		return err
	}
	defer r.Close()

	bufPtr := extractBufPool.Get().(*[]byte)
	defer extractBufPool.Put(bufPtr)

	for _, f := range r.File {
		rawName := f.Name
		if !utf8.ValidString(rawName) {
			if dec, err := model.DecodeGBKToUTF8(rawName); err == nil && utf8.ValidString(dec) {
				rawName = dec
			}
		}
		cleanRel := sanitizeArchivePath(rawName)
		if cleanRel == "" {
			continue
		}
		target := filepath.Join(dest, filepath.FromSlash(cleanRel))
		if !model.IsSafeSubpath(dest, target) {
			continue
		}
		if f.FileInfo().IsDir() {
			_ = os.MkdirAll(target, 0755)
			continue
		}

		_ = os.MkdirAll(filepath.Dir(target), 0755)
		mode := f.Mode()
		if mode&0600 != 0600 {
			mode = mode | 0644
		}
		outFile, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
		if err != nil {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			outFile.Close()
			continue
		}
		bw, release := getBufioWriter(outFile, f.FileInfo().Size())
		cw := &lineCountingWriter{w: bw}
		_, _ = io.CopyBuffer(cw, rc, *bufPtr)
		release()
		outFile.Close()
		rc.Close()
		if lineMap != nil {
			lineMap[target] = cw.lines
		}
	}
	return nil
}

func extractRar(src, dest string, lineMap map[string]int64) error {
	r, err := rardecode.OpenReader(src)
	if err != nil {
		return err
	}
	defer r.Close()

	bufPtr := extractBufPool.Get().(*[]byte)
	defer extractBufPool.Put(bufPtr)

	for {
		header, err := r.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}

		rawName := header.Name
		if !utf8.ValidString(rawName) {
			if dec, err := model.DecodeGBKToUTF8(rawName); err == nil && utf8.ValidString(dec) {
				rawName = dec
			}
		}
		cleanRel := sanitizeArchivePath(rawName)
		if cleanRel == "" {
			continue
		}
		target := filepath.Join(dest, filepath.FromSlash(cleanRel))
		if !model.IsSafeSubpath(dest, target) {
			continue
		}

		if header.IsDir {
			_ = os.MkdirAll(target, 0755)
			continue
		}

		_ = os.MkdirAll(filepath.Dir(target), 0755)
		mode := header.Mode()
		if mode&0600 != 0600 {
			mode = mode | 0644
		}
		outFile, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
		if err != nil {
			continue
		}

		bw, release := getBufioWriter(outFile, header.UnPackedSize)
		cw := &lineCountingWriter{w: bw}
		_, _ = io.CopyBuffer(cw, r, *bufPtr)
		release()
		outFile.Close()

		if lineMap != nil {
			lineMap[target] = cw.lines
		}
	}
	return nil
}

func extractSingleStreamReader(r io.Reader, target string, lineMap map[string]int64) error {
	_ = os.MkdirAll(filepath.Dir(target), 0755)
	outFile, err := os.Create(target)
	if err != nil {
		return err
	}
	defer outFile.Close()

	bw, release := getBufioWriter(outFile, 0)
	defer release()

	cw := &lineCountingWriter{w: bw}
	bufPtr := extractBufPool.Get().(*[]byte)
	defer extractBufPool.Put(bufPtr)

	_, err = io.CopyBuffer(cw, r, *bufPtr)
	if lineMap != nil {
		lineMap[target] = cw.lines
	}
	return err
}

type onlyReader struct {
	io.Reader
}

// sniffTarAndExtract 嗅探解压出的数据流是否包含 Tar 头 (偏移 257..262 包含 "ustar")；
// 若为 Tarball 则走 untar 解包所有内含文件，否则作为单个日志文件落盘。
func sniffTarAndExtract(r io.Reader, destDir, singleFallbackName string, lineMap map[string]int64) error {
	safeReader := &onlyReader{r}
	br := bufio.NewReader(safeReader)
	peekBytes, _ := br.Peek(512)
	isTar := len(peekBytes) >= 262 && (bytes.Equal(peekBytes[257:262], []byte("ustar")) || bytes.Equal(peekBytes[257:262], []byte("USTAR")))
	safeBr := &onlyReader{br}
	if isTar {
		return untar(safeBr, destDir, lineMap)
	}
	target := filepath.Join(destDir, singleFallbackName)
	return extractSingleStreamReader(safeBr, target, lineMap)
}

func extractSingleGz(src, dest string, lineMap map[string]int64) error {
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()

	gzr, err := pgzip.NewReader(f)
	if err != nil {
		return err
	}
	defer gzr.Close()

	base := strings.TrimSuffix(filepath.Base(src), ".gz")
	return sniffTarAndExtract(gzr, dest, base, lineMap)
}

func extractSingleBz2(src, dest string, lineMap map[string]int64) error {
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()

	bzr := bzip2.NewReader(f)
	base := strings.TrimSuffix(filepath.Base(src), ".bz2")
	return sniffTarAndExtract(bzr, dest, base, lineMap)
}

func extractSingleXz(src, dest string, lineMap map[string]int64) error {
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()

	r, err := xz.NewReader(f)
	if err != nil {
		return err
	}
	base := strings.TrimSuffix(filepath.Base(src), ".xz")
	return sniffTarAndExtract(r, dest, base, lineMap)
}

func extractSingleZst(src, dest string, lineMap map[string]int64) error {
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()

	r, err := zstd.NewReader(f, zstd.WithDecoderConcurrency(determineExtractConcurrency()))
	if err != nil {
		return err
	}
	defer r.Close()

	base := strings.TrimSuffix(filepath.Base(src), ".zst")
	return sniffTarAndExtract(r, dest, base, lineMap)
}

func extractSingleLz4(src, dest string, lineMap map[string]int64) error {
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()

	r := lz4.NewReader(f)
	base := strings.TrimSuffix(filepath.Base(src), ".lz4")
	return sniffTarAndExtract(r, dest, base, lineMap)
}

func extractSingleArchive(aType archiveType, src, dest string, lineMap map[string]int64) error {
	switch aType {
	case archSingleGz:
		return extractSingleGz(src, dest, lineMap)
	case archSingleBz2:
		return extractSingleBz2(src, dest, lineMap)
	case archSingleXz:
		return extractSingleXz(src, dest, lineMap)
	case archSingleZst:
		return extractSingleZst(src, dest, lineMap)
	case archSingleLz4:
		return extractSingleLz4(src, dest, lineMap)
	default:
		return extractOneArchive(aType, src, dest, lineMap)
	}
}

func copyFile(src, dest string, lineMap map[string]int64) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	fi, _ := in.Stat()
	var fileSize int64
	if fi != nil {
		fileSize = fi.Size()
	}

	out, err := os.Create(dest)
	if err != nil {
		return err
	}
	defer out.Close()

	bw, release := getBufioWriter(out, fileSize)
	defer release()

	cw := &lineCountingWriter{w: bw}
	bufPtr := extractBufPool.Get().(*[]byte)
	defer extractBufPool.Put(bufPtr)

	_, err = io.CopyBuffer(cw, in, *bufPtr)
	if lineMap != nil {
		lineMap[dest] = cw.lines
	}
	return err
}

func countFileLines(filePath string) int64 {
	f, err := os.Open(filePath)
	if err != nil {
		return 0
	}
	defer f.Close()

	var count int64
	buf := make([]byte, 32*1024)
	for {
		c, err := f.Read(buf)
		count += int64(bytes.Count(buf[:c], []byte{'\n'}))
		if err != nil {
			break
		}
	}
	return count
}
