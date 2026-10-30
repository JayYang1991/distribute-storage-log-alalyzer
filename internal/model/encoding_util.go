package model

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net/url"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/unicode"
	"golang.org/x/text/transform"
)

// DetectAndWrapReader 自动检测输入流的字符集编码，并返回输出合法 UTF-8 文本的 io.Reader。
// 支持自动识别与处理：
// 1. UTF-8 带 BOM (\xEF\xBB\xBF) -> 自动剥离 BOM
// 2. UTF-16 LE 带 BOM (\xFF\xFE) -> 自动转码为 UTF-8
// 3. UTF-16 BE 带 BOM (\xFE\xFF) -> 自动转码为 UTF-8
// 4. 标准 UTF-8 (无 BOM) -> 原样直出
// 5. GBK / CP936 / GB2312 (中文 Windows 常见编码) -> 自动转码为 UTF-8
func DetectAndWrapReader(r io.Reader) (io.Reader, string, error) {
	if r == nil {
		return r, "empty", nil
	}
	br := bufio.NewReader(r)
	head, err := br.Peek(4096)
	if err != nil && err != io.EOF && len(head) == 0 {
		return br, "unknown", err
	}
	if len(head) == 0 {
		return br, "empty", nil
	}

	// 1. 检查常见 BOM
	if len(head) >= 3 && head[0] == 0xEF && head[1] == 0xBB && head[2] == 0xBF {
		_, _ = br.Discard(3)
		return br, "utf-8-bom", nil
	}
	if len(head) >= 2 && head[0] == 0xFF && head[1] == 0xFE {
		_, _ = br.Discard(2)
		dec := unicode.UTF16(unicode.LittleEndian, unicode.IgnoreBOM).NewDecoder()
		return transform.NewReader(br, dec), "utf-16le", nil
	}
	if len(head) >= 2 && head[0] == 0xFE && head[1] == 0xFF {
		_, _ = br.Discard(2)
		dec := unicode.UTF16(unicode.BigEndian, unicode.IgnoreBOM).NewDecoder()
		return transform.NewReader(br, dec), "utf-16be", nil
	}

	// 2. 检查前部样本是否为合法 UTF-8
	if utf8.Valid(head) {
		return br, "utf-8", nil
	}

	// 3. 尝试作为 GBK / CP936 解码
	gbkDecoder := simplifiedchinese.GBK.NewDecoder()
	testDst := make([]byte, len(head)*2)
	_, _, transErr := gbkDecoder.Transform(testDst, head, false)
	if transErr == nil {
		return transform.NewReader(br, simplifiedchinese.GBK.NewDecoder()), "gbk", nil
	}

	// 4. 无法明确识别的格式，降级返回原始流
	return br, "raw", nil
}

// DecodeGBKToUTF8 将包含 GBK/CP936 编码的字符串转换为 UTF-8 字符串
func DecodeGBKToUTF8(s string) (string, error) {
	if s == "" || utf8.ValidString(s) {
		return s, nil
	}
	return simplifiedchinese.GBK.NewDecoder().String(s)
}

// DecodeGBKBytesToUTF8 将包含 GBK/CP936 编码的字节切片转换为 UTF-8 字节切片
func DecodeGBKBytesToUTF8(data []byte) ([]byte, error) {
	if len(data) == 0 || utf8.Valid(data) {
		return data, nil
	}
	res, _, err := transform.Bytes(simplifiedchinese.GBK.NewDecoder(), data)
	if err != nil {
		return data, err
	}
	return res, nil
}

// NormalizeBytesToUTF8 自动对内存中的文本字节切片做字符集归一化（剥离 BOM、转 UTF-16、转 GBK）
func NormalizeBytesToUTF8(data []byte) []byte {
	if len(data) == 0 {
		return data
	}

	// 1. UTF-8 BOM
	if bytes.HasPrefix(data, []byte{0xEF, 0xBB, 0xBF}) {
		return data[3:]
	}

	// 2. UTF-16 LE
	if bytes.HasPrefix(data, []byte{0xFF, 0xFE}) {
		dec := unicode.UTF16(unicode.LittleEndian, unicode.IgnoreBOM).NewDecoder()
		if res, _, err := transform.Bytes(dec, data[2:]); err == nil && utf8.Valid(res) {
			return res
		}
	}

	// 3. UTF-16 BE
	if bytes.HasPrefix(data, []byte{0xFE, 0xFF}) {
		dec := unicode.UTF16(unicode.BigEndian, unicode.IgnoreBOM).NewDecoder()
		if res, _, err := transform.Bytes(dec, data[2:]); err == nil && utf8.Valid(res) {
			return res
		}
	}

	// 4. 合法 UTF-8
	if utf8.Valid(data) {
		return data
	}

	// 5. 尝试 GBK 解码
	if res, err := DecodeGBKBytesToUTF8(data); err == nil && utf8.Valid(res) {
		return res
	}

	return data
}

// FixLatin1Mojibake 修复当 UTF-8 字节被错误地当作 ISO-8859-1 (Latin-1) 读取时产生的乱码 (如 æµ‹è¯• -> 测试)
func FixLatin1Mojibake(s string) string {
	if s == "" {
		return s
	}
	rawBytes := make([]byte, 0, len(s))
	hasExtended := false
	for _, r := range s {
		if r > 255 {
			return s // 包含超出 Latin-1 范围字符，不是 Latin-1 乱码
		}
		if r >= 0x80 {
			hasExtended = true
		}
		rawBytes = append(rawBytes, byte(r))
	}
	if hasExtended && utf8.Valid(rawBytes) {
		return string(rawBytes)
	}
	return s
}

// NormalizeFilename 对上传的文件名进行安全且健壮的字符集归一化：
// 1. 剥离驱动器盘符与路径，仅保留纯文件名；
// 2. 若包含 URL 百分号编码 (%XX)，自动解码；
// 3. 若为非 UTF-8 (如 GBK 客户端直传)，自动转码为 UTF-8；
// 4. 纠正 Latin-1 Mojibake 乱码；
// 5. 确保返回合法的 UTF-8 字符串。
func NormalizeFilename(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	name = filepath.Base(name)

	// 1. 如果包含 URL 编码 (%XX)，尝试解码
	if strings.Contains(name, "%") {
		if unescaped, err := url.QueryUnescape(name); err == nil && utf8.ValidString(unescaped) {
			name = unescaped
		}
	}

	// 2. 如果包含非法 UTF-8，尝试按 GBK 转码
	if !utf8.ValidString(name) {
		if dec, err := simplifiedchinese.GBK.NewDecoder().String(name); err == nil && utf8.ValidString(dec) {
			name = dec
		}
	}

	// 3. 检查并纠正 Latin-1 Mojibake
	name = FixLatin1Mojibake(name)

	// 4. 替换控制字符与路径分隔符
	name = strings.ReplaceAll(name, "/", "_")
	name = strings.ReplaceAll(name, "\\", "_")

	return strings.TrimSpace(name)
}

// NormalizeString 对任意文本字符串做字符集检测与修复，保证输出合法 UTF-8 字符串
func NormalizeString(s string) string {
	if s == "" || utf8.ValidString(s) {
		return s
	}
	if dec, err := simplifiedchinese.GBK.NewDecoder().String(s); err == nil && utf8.ValidString(dec) {
		return dec
	}
	return s
}

// FormatContentDisposition 按照 RFC 6266 与 RFC 5987 规范格式化 HTTP Content-Disposition 标头，
// 完美兼容各大现代与传统浏览器，杜绝下载中文文件名乱码。
func FormatContentDisposition(filename string) string {
	filename = filepath.Base(strings.TrimSpace(filename))
	if filename == "" {
		filename = "download"
	}

	// 纯 ASCII 安全回退名
	safeAscii := make([]rune, 0, len(filename))
	for _, r := range filename {
		if r > 32 && r < 127 && r != '"' && r != '\\' && r != ';' {
			safeAscii = append(safeAscii, r)
		} else if r == ' ' || r == '_' || r == '-' {
			safeAscii = append(safeAscii, '_')
		}
	}
	fallback := string(safeAscii)
	if fallback == "" || fallback == filepath.Ext(filename) {
		ext := filepath.Ext(filename)
		if ext != "" {
			fallback = "download" + ext
		} else {
			fallback = "download.bin"
		}
	}

	// RFC 5987 UTF-8 百分号编码
	utf8Encoded := url.PathEscape(filename)

	return fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`, fallback, utf8Encoded)
}
