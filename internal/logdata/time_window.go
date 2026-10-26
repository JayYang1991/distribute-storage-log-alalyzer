package logdata

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
)

// MaterializeTimeWindow preserves a physical-line map even for unordered clocks.
// Records without a parseable clock and overlong lines are explicitly reported.
func MaterializeTimeWindow(ctx context.Context, input, matches, output string, opts ScanOptions) (ScanResult, string, int64, error) {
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
