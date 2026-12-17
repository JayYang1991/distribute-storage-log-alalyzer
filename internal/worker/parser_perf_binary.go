package worker

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"sort"
	"strings"

	"dist-log-analyzer/internal/model"
)

// errPerfBinaryFallback 指示二进制 perf.data 需要安全回退至受沙箱隔离的外部 perf script
// （例如测试中的短桩文件、pipe 模式 data.size==0、或启用了 zstd/LZ4 压缩段）。
var errPerfBinaryFallback = errors.New("fallback to perf cli")

const (
	perfHeaderMinSize         = 104
	perfEventAttrMinSize      = 24
	perfMaxAttrCount          = 4096
	perfMaxRecordBytes        = 16 * 1024 * 1024
	perfMaxCallchainLen       = 4096
	perfHeaderFeatEventDesc   = 12
	perfHeaderFeatCompressed  = 27
	perfAttrFlagSampleIDAll   = 1 << 18
	perfSampleBitIP           = 1 << 0
	perfSampleBitTID          = 1 << 1
	perfSampleBitTime         = 1 << 2
	perfSampleBitAddr         = 1 << 3
	perfSampleBitRead         = 1 << 4
	perfSampleBitCallchain    = 1 << 5
	perfSampleBitID           = 1 << 6
	perfSampleBitCPU          = 1 << 7
	perfSampleBitPeriod       = 1 << 8
	perfSampleBitStreamID     = 1 << 9
	perfSampleBitIdentifier   = 1 << 16
	perfFormatTotalEnabled    = 1 << 0
	perfFormatTotalRunning    = 1 << 1
	perfFormatID              = 1 << 2
	perfFormatGroup           = 1 << 3
	perfFormatLost            = 1 << 4
	perfRecordMmap            = 1
	perfRecordComm            = 3
	perfRecordFork            = 7
	perfRecordSample          = 9
	perfRecordMmap2           = 10
	perfRecordCompressed      = 81
	perfMiscCPUModeMask       = 7
	perfMiscCPUModeKernel     = 1
	perfMiscCPUModeUser       = 2
	perfMiscCPUModeHypervisor = 3
	perfMiscCPUModeGuestKern  = 4
	perfMiscCPUModeGuestUser  = 5
	perfContextHV             = ^uint64(31)
	perfContextKernel         = ^uint64(127)
	perfContextUser           = ^uint64(511)
	perfContextUserDeferred   = ^uint64(639)
	perfContextGuest          = ^uint64(2047)
	perfContextGuestKernel    = ^uint64(2175)
	perfContextGuestUser      = ^uint64(2559)
	perfContextMax            = ^uint64(4094)
)

const crossEnvBinaryNotice = "跨环境无符号安全模式：已直接从手机端 perf.data 解析进程与内存映射，完全屏蔽宿主机符号表，彻底避免符号错乱。"

type perfFileSection struct {
	offset uint64
	size   uint64
}

type perfParsedAttr struct {
	eventType   uint32
	config      uint64
	sampleType  uint64
	readFormat  uint64
	sampleIDAll bool
	name        string
	ids         []uint64
}

type perfMmapEntry struct {
	start    uint64
	end      uint64
	filename string
}

type perfMmapTable struct {
	entries []perfMmapEntry
}

func (t *perfMmapTable) insert(addr, length uint64, filename string) {
	if length == 0 || filename == "" {
		return
	}
	end := addr + length
	if end <= addr {
		end = math.MaxUint64
	}
	// 移除或裁剪与新映射完全重叠的旧映射，保证区间有序且最新映射生效
	filtered := t.entries[:0]
	for _, e := range t.entries {
		if e.end <= addr || e.start >= end {
			filtered = append(filtered, e)
			continue
		}
		// 若旧映射在左侧或右侧有非重叠部分，可裁剪保留；完全被覆盖则直接丢弃
		if e.start < addr {
			left := e
			left.end = addr
			filtered = append(filtered, left)
		}
		if e.end > end {
			right := e
			right.start = end
			filtered = append(filtered, right)
		}
	}
	t.entries = append(filtered, perfMmapEntry{
		start:    addr,
		end:      end,
		filename: filename,
	})
	sort.Slice(t.entries, func(i, j int) bool {
		if t.entries[i].start != t.entries[j].start {
			return t.entries[i].start < t.entries[j].start
		}
		return t.entries[i].end < t.entries[j].end
	})
}

func (t *perfMmapTable) clone() *perfMmapTable {
	if t == nil {
		return &perfMmapTable{}
	}
	cp := make([]perfMmapEntry, len(t.entries))
	copy(cp, t.entries)
	return &perfMmapTable{entries: cp}
}

func (t *perfMmapTable) lookup(ip uint64) (string, bool) {
	if t == nil || len(t.entries) == 0 {
		return "", false
	}
	idx := sort.Search(len(t.entries), func(i int) bool {
		return t.entries[i].start > ip
	}) - 1
	if idx < 0 {
		return "", false
	}
	e := t.entries[idx]
	if ip >= e.start && ip < e.end {
		return e.filename, true
	}
	return "", false
}

// parsePerfBinaryFile 纯 Go 直解 Linux perf.data (PERFILE2)，不读取宿主机任何符号表或调试信息。
func parsePerfBinaryFile(ctx context.Context, filePath string) (*model.ChartDataResponse, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	f, err := os.Open(filePath)
	if err != nil {
		return nil, fmt.Errorf("无法打开 perf.data 文件: %w", err)
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("获取 perf.data 文件信息失败: %w", err)
	}
	fileSize := uint64(fi.Size())
	if fileSize < perfHeaderMinSize {
		return nil, errPerfBinaryFallback
	}

	var hdrBuf [perfHeaderMinSize]byte
	if _, err := io.ReadFull(io.NewSectionReader(f, 0, perfHeaderMinSize), hdrBuf[:]); err != nil {
		return nil, errPerfBinaryFallback
	}

	var order binary.ByteOrder
	switch string(hdrBuf[:8]) {
	case "PERFILE2":
		order = binary.LittleEndian
	case "2ELIFREP":
		order = binary.BigEndian
	default:
		return nil, errPerfBinaryFallback
	}

	hdrSize := order.Uint64(hdrBuf[8:16])
	attrEntrySize := order.Uint64(hdrBuf[16:24])
	attrsSec := perfFileSection{
		offset: order.Uint64(hdrBuf[24:32]),
		size:   order.Uint64(hdrBuf[32:40]),
	}
	dataSec := perfFileSection{
		offset: order.Uint64(hdrBuf[40:48]),
		size:   order.Uint64(hdrBuf[48:56]),
	}
	var addsFeatures [4]uint64
	for i := 0; i < 4; i++ {
		addsFeatures[i] = order.Uint64(hdrBuf[72+i*8 : 80+i*8])
	}

	if hdrSize < perfHeaderMinSize || dataSec.size == 0 || attrEntrySize < perfEventAttrMinSize {
		return nil, errPerfBinaryFallback
	}
	// 若启用了文件级压缩段，回退到支持解压的 perf CLI（若存在）
	if addsFeatures[0]&(1<<perfHeaderFeatCompressed) != 0 {
		return nil, errPerfBinaryFallback
	}
	if !sectionInBounds(attrsSec, fileSize) || !sectionInBounds(dataSec, fileSize) {
		return nil, fmt.Errorf("perf.data 头部分段偏移越界")
	}

	attrs, idToAttr, err := readPerfFileAttrs(f, order, attrsSec, attrEntrySize, fileSize)
	if err != nil {
		return nil, err
	}
	if len(attrs) == 0 {
		return nil, errPerfBinaryFallback
	}

	// 可选解析 HEADER_EVENT_DESC 以获取更准确的事件名 (如 cpu-clock, cycles:u 等)
	if addsFeatures[0]&(1<<perfHeaderFeatEventDesc) != 0 {
		readPerfEventDescFeature(f, order, addsFeatures, dataSec.offset+dataSec.size, fileSize, attrs, idToAttr)
	}

	// Pass 1: 预收集兜底 COMM 与内核 MMAP，避免样本早于 COMM/MMAP 出现时丢失进程名或内核归属
	fallbackComm := make(map[uint32]string)
	kernelMMAPs := &perfMmapTable{}
	if err := scanPerfDataRecords(ctx, f, order, dataSec, func(recType uint32, misc uint16, payload []byte) error {
		if recType == perfRecordCompressed {
			return errPerfBinaryFallback
		}
		switch recType {
		case perfRecordComm:
			if len(payload) >= 9 {
				pid := order.Uint32(payload[0:4])
				comm := readCString(payload[8:])
				if comm != "" {
					if _, exists := fallbackComm[pid]; !exists {
						fallbackComm[pid] = comm
					}
				}
			}
		case perfRecordMmap:
			if len(payload) >= 33 {
				pid := order.Uint32(payload[0:4])
				addr := order.Uint64(payload[8:16])
				length := order.Uint64(payload[16:24])
				filename := readCString(payload[32:])
				if isKernelMmapRecord(pid, misc) && !isKernelSymbolStubName(filename) {
					kernelMMAPs.insert(addr, length, filename)
				}
			}
		case perfRecordMmap2:
			if len(payload) >= 65 {
				pid := order.Uint32(payload[0:4])
				addr := order.Uint64(payload[8:16])
				length := order.Uint64(payload[16:24])
				filename := readCString(payload[64:])
				if isKernelMmapRecord(pid, misc) && !isKernelSymbolStubName(filename) {
					kernelMMAPs.insert(addr, length, filename)
				}
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}

	// Pass 2: 顺序回放 COMM / FORK / MMAP / MMAP2 与 SAMPLE
	liveComm := make(map[uint32]string)
	userMMAPs := make(map[uint32]*perfMmapTable)
	acc := newPerfAccumulator(2000000)
	primaryEvent := ""
	ignoredEvents := make(map[string]int)

	if err := scanPerfDataRecords(ctx, f, order, dataSec, func(recType uint32, misc uint16, payload []byte) error {
		switch recType {
		case perfRecordComm:
			if len(payload) >= 9 {
				pid := order.Uint32(payload[0:4])
				comm := readCString(payload[8:])
				if comm != "" {
					liveComm[pid] = comm
				}
			}
		case perfRecordFork:
			if len(payload) >= 16 {
				pid := order.Uint32(payload[0:4])
				ppid := order.Uint32(payload[4:8])
				if pid != ppid {
					if parentMap, ok := userMMAPs[ppid]; ok {
						userMMAPs[pid] = parentMap.clone()
					}
					if _, hasName := liveComm[pid]; !hasName {
						if pName, ok := liveComm[ppid]; ok {
							liveComm[pid] = pName
						}
					}
				}
			}
		case perfRecordMmap:
			if len(payload) >= 33 {
				pid := order.Uint32(payload[0:4])
				addr := order.Uint64(payload[8:16])
				length := order.Uint64(payload[16:24])
				filename := readCString(payload[32:])
				if isKernelMmapRecord(pid, misc) {
					if !isKernelSymbolStubName(filename) {
						kernelMMAPs.insert(addr, length, filename)
					}
				} else if filename != "" {
					tbl := userMMAPs[pid]
					if tbl == nil {
						tbl = &perfMmapTable{}
						userMMAPs[pid] = tbl
					}
					tbl.insert(addr, length, filename)
				}
			}
		case perfRecordMmap2:
			if len(payload) >= 65 {
				pid := order.Uint32(payload[0:4])
				addr := order.Uint64(payload[8:16])
				length := order.Uint64(payload[16:24])
				filename := readCString(payload[64:])
				if isKernelMmapRecord(pid, misc) {
					if !isKernelSymbolStubName(filename) {
						kernelMMAPs.insert(addr, length, filename)
					}
				} else if filename != "" {
					tbl := userMMAPs[pid]
					if tbl == nil {
						tbl = &perfMmapTable{}
						userMMAPs[pid] = tbl
					}
					tbl.insert(addr, length, filename)
				}
			}
		case perfRecordSample:
			attr, ok := resolveSampleAttr(attrs, idToAttr, order, payload)
			if !ok {
				return nil
			}
			evName := attr.name
			if primaryEvent == "" {
				primaryEvent = evName
			} else if evName != primaryEvent {
				ignoredEvents[evName]++
				return nil
			}
			sample, ok := decodePerfSample(order, payload, attr)
			if !ok {
				return nil
			}
			comm := liveComm[sample.pid]
			if comm == "" {
				comm = fallbackComm[sample.pid]
			}
			if comm == "" {
				if sample.pid == 0 {
					comm = "swapper"
				} else {
					comm = fmt.Sprintf("pid-%d", sample.pid)
				}
			}
			frames := buildBinarySampleFrames(comm, misc, sample, kernelMMAPs, userMMAPs[sample.pid], acc)
			if len(frames) > 1 {
				if err := acc.AddSample(frames, 1); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}

	if acc.totalSamples == 0 {
		return nil, errPerfBinaryFallback
	}
	return acc.ToResponseWithMeta(primaryEvent, ignoredEvents, "dso_only", crossEnvBinaryNotice)
}

func sectionInBounds(sec perfFileSection, fileSize uint64) bool {
	if sec.size == 0 {
		return true
	}
	if sec.offset > fileSize {
		return false
	}
	return sec.size <= fileSize-sec.offset
}

func readPerfFileAttrs(f *os.File, order binary.ByteOrder, attrsSec perfFileSection, entrySize, fileSize uint64) ([]perfParsedAttr, map[uint64]int, error) {
	if attrsSec.size == 0 {
		return nil, nil, nil
	}
	count := attrsSec.size / entrySize
	if count == 0 || count > perfMaxAttrCount {
		return nil, nil, errPerfBinaryFallback
	}
	buf := make([]byte, attrsSec.size)
	if _, err := io.ReadFull(io.NewSectionReader(f, int64(attrsSec.offset), int64(attrsSec.size)), buf); err != nil {
		return nil, nil, fmt.Errorf("读取 perf_file_attr 失败: %w", err)
	}
	attrs := make([]perfParsedAttr, 0, count)
	idToAttr := make(map[uint64]int)
	for i := uint64(0); i < count; i++ {
		entry := buf[i*entrySize : (i+1)*entrySize]
		attrLen := entrySize
		if entrySize >= 40 {
			attrLen = entrySize - 16
		}
		parsed := decodePerfEventAttr(order, entry[:attrLen])
		if entrySize >= 40 {
			idsSec := perfFileSection{
				offset: order.Uint64(entry[entrySize-16 : entrySize-8]),
				size:   order.Uint64(entry[entrySize-8 : entrySize]),
			}
			if idsSec.size >= 8 && idsSec.size <= 1024*1024 && sectionInBounds(idsSec, fileSize) {
				idsBuf := make([]byte, idsSec.size)
				if _, err := io.ReadFull(io.NewSectionReader(f, int64(idsSec.offset), int64(idsSec.size)), idsBuf); err == nil {
					for off := 0; off+8 <= len(idsBuf); off += 8 {
						id := order.Uint64(idsBuf[off : off+8])
						parsed.ids = append(parsed.ids, id)
						idToAttr[id] = len(attrs)
					}
				}
			}
		}
		attrs = append(attrs, parsed)
	}
	return attrs, idToAttr, nil
}

func decodePerfEventAttr(order binary.ByteOrder, b []byte) perfParsedAttr {
	var a perfParsedAttr
	if len(b) >= 4 {
		a.eventType = order.Uint32(b[0:4])
	}
	if len(b) >= 16 {
		a.config = order.Uint64(b[8:16])
	}
	if len(b) >= 32 {
		a.sampleType = order.Uint64(b[24:32])
	}
	if len(b) >= 40 {
		a.readFormat = order.Uint64(b[32:40])
	}
	if len(b) >= 48 {
		flags := order.Uint64(b[40:48])
		if order == binary.LittleEndian {
			a.sampleIDAll = (flags & perfAttrFlagSampleIDAll) != 0
		} else {
			a.sampleIDAll = (flags & (uint64(1) << (63 - 18))) != 0
		}
	}
	a.name = defaultPerfEventName(a.eventType, a.config)
	return a
}

func defaultPerfEventName(evType uint32, config uint64) string {
	switch evType {
	case 0: // PERF_TYPE_HARDWARE
		switch config {
		case 0:
			return "cycles"
		case 1:
			return "instructions"
		case 2:
			return "cache-references"
		case 3:
			return "cache-misses"
		case 4:
			return "branch-instructions"
		case 5:
			return "branch-misses"
		case 6:
			return "bus-cycles"
		}
	case 1: // PERF_TYPE_SOFTWARE
		switch config {
		case 0:
			return "cpu-clock"
		case 1:
			return "task-clock"
		case 2:
			return "page-faults"
		case 3:
			return "context-switches"
		case 4:
			return "cpu-migrations"
		}
	}
	return fmt.Sprintf("event-%d-%d", evType, config)
}

func readPerfEventDescFeature(f *os.File, order binary.ByteOrder, addsFeatures [4]uint64, featTableOffset, fileSize uint64, attrs []perfParsedAttr, idToAttr map[uint64]int) {
	if featTableOffset >= fileSize {
		return
	}
	featIdx := 0
	found := false
	featPos := 0
	for bit := 0; bit < 256; bit++ {
		if (addsFeatures[bit/64] & (uint64(1) << uint(bit%64))) != 0 {
			if bit == perfHeaderFeatEventDesc {
				found = true
				featPos = featIdx
				break
			}
			featIdx++
		}
	}
	if !found {
		return
	}
	secOff := featTableOffset + uint64(featPos)*16
	if secOff+16 > fileSize {
		return
	}
	var secBuf [16]byte
	if _, err := io.ReadFull(io.NewSectionReader(f, int64(secOff), 16), secBuf[:]); err != nil {
		return
	}
	sec := perfFileSection{
		offset: order.Uint64(secBuf[0:8]),
		size:   order.Uint64(secBuf[8:16]),
	}
	if sec.size < 8 || sec.size > 8*1024*1024 || !sectionInBounds(sec, fileSize) {
		return
	}
	buf := make([]byte, sec.size)
	if _, err := io.ReadFull(io.NewSectionReader(f, int64(sec.offset), int64(sec.size)), buf); err != nil {
		return
	}
	nr := order.Uint32(buf[0:4])
	attrSz := order.Uint32(buf[4:8])
	pos := uint64(8)
	for i := uint32(0); i < nr; i++ {
		if pos+uint64(attrSz)+8 > sec.size {
			return
		}
		pos += uint64(attrSz)
		nrIDs := order.Uint32(buf[pos : pos+4])
		strLen := order.Uint32(buf[pos+4 : pos+8])
		pos += 8
		if pos+uint64(strLen) > sec.size {
			return
		}
		evName := readCString(buf[pos : pos+uint64(strLen)])
		pos += uint64(strLen)
		if pos+uint64(nrIDs)*8 > sec.size {
			return
		}
		matchedIdx := -1
		for j := uint32(0); j < nrIDs; j++ {
			id := order.Uint64(buf[pos : pos+8])
			pos += 8
			if idx, ok := idToAttr[id]; ok {
				matchedIdx = idx
			}
		}
		if matchedIdx < 0 && int(i) < len(attrs) && len(attrs) == int(nr) {
			matchedIdx = int(i)
		}
		if matchedIdx >= 0 && evName != "" {
			attrs[matchedIdx].name = evName
		}
	}
}

func scanPerfDataRecords(ctx context.Context, f *os.File, order binary.ByteOrder, dataSec perfFileSection, handle func(recType uint32, misc uint16, payload []byte) error) error {
	sr := io.NewSectionReader(f, int64(dataSec.offset), int64(dataSec.size))
	var hdr [8]byte
	var offset uint64
	for offset < dataSec.size {
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		if dataSec.size-offset < 8 {
			break
		}
		if _, err := io.ReadFull(sr, hdr[:]); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				break
			}
			return err
		}
		recType := order.Uint32(hdr[0:4])
		misc := order.Uint16(hdr[4:6])
		recSize := order.Uint16(hdr[6:8])
		if recSize < 8 || uint64(recSize) > dataSec.size-offset {
			break
		}
		if uint32(recSize) > perfMaxRecordBytes {
			return errPerfBinaryFallback
		}
		payloadLen := int(recSize) - 8
		var payload []byte
		if payloadLen > 0 {
			payload = make([]byte, payloadLen)
			if _, err := io.ReadFull(sr, payload); err != nil {
				if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
					break
				}
				return err
			}
		}
		if err := handle(recType, misc, payload); err != nil {
			return err
		}
		offset += uint64(recSize)
	}
	return nil
}

func isKernelMmapRecord(pid uint32, misc uint16) bool {
	if pid == 0xffffffff {
		return true
	}
	cpumode := misc & perfMiscCPUModeMask
	return cpumode == perfMiscCPUModeKernel || cpumode == perfMiscCPUModeGuestKern
}

func isKernelSymbolStubName(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	return lower == "" || strings.HasPrefix(lower, "[kernel.kallsyms]") || lower == "[kernel]" || lower == "vmlinux"
}

func readCString(b []byte) string {
	for i, c := range b {
		if c == 0 {
			return strings.TrimSpace(string(b[:i]))
		}
	}
	return strings.TrimSpace(string(b))
}

func resolveSampleAttr(attrs []perfParsedAttr, idToAttr map[uint64]int, order binary.ByteOrder, payload []byte) (perfParsedAttr, bool) {
	if len(attrs) == 1 {
		return attrs[0], true
	}
	if len(attrs) == 0 {
		return perfParsedAttr{}, false
	}
	// 当所有/任意 attr 启用 PERF_SAMPLE_IDENTIFIER 时，sample ID 固定位于 payload 首个 u64
	if (attrs[0].sampleType&perfSampleBitIdentifier != 0) && len(payload) >= 8 {
		id := order.Uint64(payload[0:8])
		if idx, ok := idToAttr[id]; ok {
			return attrs[idx], true
		}
	}
	// 若首 attr 使用 PERF_SAMPLE_ID，按固定前缀偏移尝试提取 ID
	if (attrs[0].sampleType&perfSampleBitID != 0) && len(idToAttr) > 0 {
		off := 0
		if attrs[0].sampleType&perfSampleBitIdentifier != 0 {
			off += 8
		}
		if attrs[0].sampleType&perfSampleBitIP != 0 {
			off += 8
		}
		if attrs[0].sampleType&perfSampleBitTID != 0 {
			off += 8
		}
		if attrs[0].sampleType&perfSampleBitTime != 0 {
			off += 8
		}
		if attrs[0].sampleType&perfSampleBitAddr != 0 {
			off += 8
		}
		if off+8 <= len(payload) {
			id := order.Uint64(payload[off : off+8])
			if idx, ok := idToAttr[id]; ok {
				return attrs[idx], true
			}
		}
	}
	return attrs[0], true
}

type perfDecodedSample struct {
	ip        uint64
	hasIP     bool
	pid       uint32
	tid       uint32
	callchain []uint64
}

func decodePerfSample(order binary.ByteOrder, payload []byte, attr perfParsedAttr) (perfDecodedSample, bool) {
	var s perfDecodedSample
	off := 0
	st := attr.sampleType
	if st&perfSampleBitIdentifier != 0 {
		if off+8 > len(payload) {
			return s, false
		}
		off += 8
	}
	if st&perfSampleBitIP != 0 {
		if off+8 > len(payload) {
			return s, false
		}
		s.ip = order.Uint64(payload[off : off+8])
		s.hasIP = true
		off += 8
	}
	if st&perfSampleBitTID != 0 {
		if off+8 > len(payload) {
			return s, false
		}
		s.pid = order.Uint32(payload[off : off+4])
		s.tid = order.Uint32(payload[off+4 : off+8])
		off += 8
	}
	if st&perfSampleBitTime != 0 {
		if off+8 > len(payload) {
			return s, false
		}
		off += 8
	}
	if st&perfSampleBitAddr != 0 {
		if off+8 > len(payload) {
			return s, false
		}
		off += 8
	}
	if st&perfSampleBitID != 0 {
		if off+8 > len(payload) {
			return s, false
		}
		off += 8
	}
	if st&perfSampleBitStreamID != 0 {
		if off+8 > len(payload) {
			return s, false
		}
		off += 8
	}
	if st&perfSampleBitCPU != 0 {
		if off+8 > len(payload) {
			return s, false
		}
		off += 8
	}
	if st&perfSampleBitPeriod != 0 {
		if off+8 > len(payload) {
			return s, false
		}
		off += 8
	}
	if st&perfSampleBitRead != 0 {
		rf := attr.readFormat
		if rf&perfFormatGroup != 0 {
			if off+8 > len(payload) {
				return s, false
			}
			nr := order.Uint64(payload[off : off+8])
			off += 8
			if rf&perfFormatTotalEnabled != 0 {
				off += 8
			}
			if rf&perfFormatTotalRunning != 0 {
				off += 8
			}
			perItem := uint64(8)
			if rf&perfFormatID != 0 {
				perItem += 8
			}
			if rf&perfFormatLost != 0 {
				perItem += 8
			}
			if nr > 4096 || uint64(off)+nr*perItem > uint64(len(payload)) {
				return s, false
			}
			off += int(nr * perItem)
		} else {
			skip := 8
			if rf&perfFormatTotalEnabled != 0 {
				skip += 8
			}
			if rf&perfFormatTotalRunning != 0 {
				skip += 8
			}
			if rf&perfFormatID != 0 {
				skip += 8
			}
			if rf&perfFormatLost != 0 {
				skip += 8
			}
			if off+skip > len(payload) {
				return s, false
			}
			off += skip
		}
	}
	if st&perfSampleBitCallchain != 0 {
		if off+8 > len(payload) {
			return s, false
		}
		nr := order.Uint64(payload[off : off+8])
		off += 8
		if nr > perfMaxCallchainLen || uint64(off)+nr*8 > uint64(len(payload)) {
			return s, false
		}
		if nr > 0 {
			s.callchain = make([]uint64, nr)
			for i := uint64(0); i < nr; i++ {
				s.callchain[i] = order.Uint64(payload[off : off+8])
				off += 8
			}
		}
	}
	return s, s.hasIP || len(s.callchain) > 0
}

func buildBinarySampleFrames(comm string, misc uint16, sample perfDecodedSample, kernelMMAPs, userMMAPs *perfMmapTable, acc *perfAccumulator) []frameItem {
	cpumode := misc & perfMiscCPUModeMask
	leafFirst := make([]frameItem, 0, len(sample.callchain)+1)

	mapIP := func(ip uint64, mode uint16) frameItem {
		isKernel := mode == perfMiscCPUModeKernel || mode == perfMiscCPUModeHypervisor || mode == perfMiscCPUModeGuestKern
		if isKernel {
			if mod, ok := kernelMMAPs.lookup(ip); ok && mod != "" {
				return normalizePerfFrame(frameItem{
					name:   "[unknown]",
					module: acc.intern(mod),
				}, true)
			}
			return normalizePerfFrame(frameItem{
				name:   "[unknown]",
				module: "[kernel.kallsyms]",
			}, true)
		}
		if mod, ok := userMMAPs.lookup(ip); ok && mod != "" {
			return normalizePerfFrame(frameItem{
				name:   "[unknown]",
				module: acc.intern(mod),
			}, true)
		}
		return normalizePerfFrame(frameItem{
			name:   "[unknown]",
			module: "[unknown]",
		}, true)
	}

	if len(sample.callchain) > 0 {
		currMode := cpumode
		for _, ip := range sample.callchain {
			if ip >= perfContextMax {
				switch ip {
				case perfContextKernel:
					currMode = perfMiscCPUModeKernel
				case perfContextUser, perfContextUserDeferred:
					currMode = perfMiscCPUModeUser
				case perfContextHV:
					currMode = perfMiscCPUModeHypervisor
				case perfContextGuestKernel:
					currMode = perfMiscCPUModeGuestKern
				case perfContextGuest, perfContextGuestUser:
					currMode = perfMiscCPUModeGuestUser
				}
				continue
			}
			if ip == 0 {
				continue
			}
			leafFirst = append(leafFirst, mapIP(ip, currMode))
		}
	}
	if len(leafFirst) == 0 && sample.hasIP && sample.ip != 0 && sample.ip < perfContextMax {
		leafFirst = append(leafFirst, mapIP(sample.ip, cpumode))
	}
	if len(leafFirst) == 0 {
		return nil
	}

	// perf callchain 为 leaf-first，逆序转换为 root-to-leaf 并折叠连续同模块无符号帧
	procFrame := frameItem{name: acc.intern(comm), module: "process"}
	return foldNormalizedPerfFrames(procFrame, leafFirst, acc)
}
