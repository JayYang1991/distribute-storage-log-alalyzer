package worker

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"
)

// Chunk boundaries alone do not carry the most recent column layout or date.
// Scan metadata in parallel, retain only changes, and compose them in file order.
// Numeric metrics are not decoded in this pass.
type chartChunkState struct {
	date   string
	hour   int
	header []string
}
type chartChunkStateKey struct{}
type chartContextEvent struct {
	date   string
	hour   int
	header []string
}
type chartChunkMetadata struct {
	events                  []chartContextEvent
	firstEvent, lastEvent   int
	firstSecond, lastSecond int
	err                     error
}

func chartHeader(line []byte, engine string) ([]string, string) {
	switch engine {
	case "iostat":
		if !BytesHasPrefixFold(line, []byte("device")) && !bytes.HasPrefix(line, []byte("设备")) {
			return nil, ""
		}
	case "mpstat":
		if !bytes.Contains(line, []byte("CPU")) && !bytes.Contains(line, []byte("cpu")) {
			return nil, ""
		}
	case "sar_dev":
		if !bytes.Contains(line, []byte("IFACE")) && !bytes.Contains(line, []byte("iface")) {
			return nil, ""
		}
	case "interrupts":
		if !BytesHasPrefixFold(line, []byte("cpu")) {
			return nil, ""
		}
		fields := strings.Fields(string(line))
		if ok, _ := parseInterruptsHeaderLine(fields); ok {
			return fields, strings.Join(fields, " ")
		}
		return nil, ""
	case "meminfo":
		if line[0] >= '0' && line[0] <= '9' {
			return nil, ""
		}
		if cols, ok := tryParseMeminfoHeader(string(line)); ok {
			return cols, strings.Join(cols, " ")
		}
		return nil, ""
	}
	fields := strings.Fields(string(line))
	for i, f := range fields {
		if (engine == "mpstat" && strings.EqualFold(f, "cpu")) || (engine == "sar_dev" && strings.EqualFold(f, "iface")) || engine == "iostat" {
			return fields, fmt.Sprint(i) + ":" + strings.Join(fields[i:], " ")
		}
	}
	return nil, ""
}

// Recognize the common clock forms without allocating per metric record.
// Less common meminfo formats use its existing validated timestamp parser.
func chartClock(line []byte, engine string) (date []byte, second int, ok bool) {
	raw := line
	if bytes.HasPrefix(line, []byte("Time:")) || bytes.HasPrefix(line, []byte("time:")) {
		line = bytes.TrimSpace(line[5:])
	}
	if len(line) > 0 && line[0] == '[' {
		line = line[1:]
	}
	if len(line) >= 19 && line[4] == '-' && line[7] == '-' && (line[10] == ' ' || line[10] == 'T') {
		date = line[:10]
		line = line[11:]
	}
	if len(line) >= 8 && line[2] == ':' && line[5] == ':' {
		for _, i := range []int{0, 1, 3, 4, 6, 7} {
			if line[i] < '0' || line[i] > '9' {
				return nil, 0, false
			}
		}
		h := int(line[0]-'0')*10 + int(line[1]-'0')
		m := int(line[3]-'0')*10 + int(line[4]-'0')
		s := int(line[6]-'0')*10 + int(line[7]-'0')
		if m > 59 || s > 59 {
			return nil, 0, false
		}
		if len(line) >= 11 && (bytes.EqualFold(line[9:11], []byte("am")) || bytes.EqualFold(line[9:11], []byte("pm"))) {
			if h < 1 || h > 12 {
				return nil, 0, false
			}
			h %= 12
			if line[9] == 'P' || line[9] == 'p' {
				h += 12
			}
		} else if h > 23 {
			return nil, 0, false
		}
		if date != nil {
			y := int(date[0]-'0')*1000 + int(date[1]-'0')*100 + int(date[2]-'0')*10 + int(date[3]-'0')
			mon := int(date[5]-'0')*10 + int(date[6]-'0')
			d := int(date[8]-'0')*10 + int(date[9]-'0')
			if !isValidDate(y, mon, d) {
				return nil, 0, false
			}
		}
		return date, h*3600 + m*60 + s, true
	}
	if engine == "meminfo" {
		// Compact timestamps and epochs occupy one leading token.
		end := bytes.IndexAny(raw, " \t")
		if end < 0 {
			end = len(raw)
		}
		token := raw[:end]
		if len(token) == 10 || len(token) == 12 || len(token) == 13 || len(token) == 14 || len(token) == 17 {
			d := "2000-01-01"
			hour := -1
			ts := parseMeminfoTimestampExtended(string(token), d, &d, &hour, nil)
			if len(ts) == 19 {
				return []byte(ts[:10]), hour*3600 + int(ts[14]-'0')*600 + int(ts[15]-'0')*60 + int(ts[17]-'0')*10 + int(ts[18]-'0'), true
			}
		}
	}
	// Explicit slash dates / natural date prefixes. Plain metric rows are excluded.
	if bytes.IndexByte(raw, ':') >= 0 && len(raw) > 0 && ((raw[0] >= '0' && raw[0] <= '9') || raw[0] == '[' || raw[0] == 'T' || raw[0] == 't') {
		d := "2000-01-01"
		h := -1
		if ts, valid := FastExtractTimestampBytes(raw, &d, &h, nil); valid && len(ts) == 19 {
			return []byte(ts[:10]), h*3600 + int(ts[14]-'0')*600 + int(ts[15]-'0')*60 + int(ts[17]-'0')*10 + int(ts[18]-'0'), true
		}
	}
	return nil, 0, false
}

func scanChartChunkStates(ctx context.Context, path string, chunks []FileChunkRange, engine, baseDate string) ([]chartChunkState, int64, int64, error) {
	infos := make([]chartChunkMetadata, len(chunks))
	var wg sync.WaitGroup
	for i, chunk := range chunks {
		wg.Add(1)
		go func(i int, chunk FileChunkRange) {
			defer wg.Done()
			info := &infos[i]
			info.firstEvent = -1
			info.lastEvent = -1
			f, err := os.Open(path)
			if err != nil {
				info.err = err
				return
			}
			defer f.Close()
			reader := bufio.NewReaderSize(io.NewSectionReader(f, chunk.StartOffset, chunk.EndOffset-chunk.StartOffset), 256*1024)
			var buffer []byte
			lastHeader := ""
			lastDate := ""
			lastHour := -1
			for n := 0; ; n++ {
				if n&2047 == 0 && ctx != nil && ctx.Err() != nil {
					info.err = ctx.Err()
					return
				}
				line, _, err := ReadPhysicalLine(reader, buffer)
				if err != nil && err != io.EOF {
					info.err = err
					return
				}
				line = bytes.TrimSpace(line)
				if len(line) > 0 {
					if len(info.events) > 65536 {
						info.err = ErrResourceBudgetExceeded
						return
					}
					if header, key := chartHeader(line, engine); header != nil {
						if key != lastHeader {
							info.events = append(info.events, chartContextEvent{hour: -2, header: header})
							lastHeader = key
						}
						if err == io.EOF {
							return
						}
						continue
					}
					if engine == "interrupts" {
						if err == io.EOF {
							return
						}
						continue
					}
					if BytesHasPrefixFold(line, []byte("linux")) {
						date := ""
						if FastExtractLinuxDateBytes(line, &date) {
							info.events = append(info.events, chartContextEvent{date: date, hour: -1})
							lastDate = date
							lastHour = -1
						}
					} else if date, second, ok := chartClock(line, engine); ok {
						hour := second / 3600
						if hour != lastHour || (date != nil && string(date) != lastDate) || info.firstEvent < 0 {
							e := chartContextEvent{hour: hour}
							if date != nil {
								e.date = string(date)
								lastDate = e.date
							}
							info.events = append(info.events, e)
							lastHour = hour
						}
						if info.firstEvent < 0 {
							info.firstEvent = len(info.events) - 1
							info.firstSecond = second
						}
						info.lastEvent = len(info.events) - 1
						info.lastSecond = second
					}
				}
				if err == io.EOF {
					return
				}
			}
		}(i, chunk)
	}
	wg.Wait()
	states := make([]chartChunkState, len(chunks))
	carry := chartChunkState{date: baseDate, hour: -1}
	var start, end int64
	for i, info := range infos {
		if info.err != nil {
			return nil, 0, 0, info.err
		}
		states[i] = carry
		for j, event := range info.events {
			if event.header != nil {
				carry.header = event.header
			}
			if event.date != "" {
				carry.date = event.date
				carry.hour = -1
			}
			if event.hour >= 0 {
				if carry.hour >= 0 && carry.hour-event.hour >= 12 {
					if d, err := time.Parse("2006-01-02", carry.date); err == nil {
						carry.date = d.AddDate(0, 0, 1).Format("2006-01-02")
					}
				}
				carry.hour = event.hour
			}
			if j == info.firstEvent && start == 0 {
				if d, err := time.Parse("2006-01-02", carry.date); err == nil {
					start = d.Unix() + int64(info.firstSecond)
				}
			}
			if j == info.lastEvent {
				if d, err := time.Parse("2006-01-02", carry.date); err == nil {
					end = d.Unix() + int64(info.lastSecond)
				}
			}
		}
	}
	return states, start, end, nil
}

func chartStateFromContext(ctx context.Context) *chartChunkState {
	if ctx == nil {
		return nil
	}
	s, _ := ctx.Value(chartChunkStateKey{}).(*chartChunkState)
	return s
}
