package model

import (
	"bytes"
	"io"
	"strings"
	"testing"
	"unicode/utf8"

	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/unicode"
	"golang.org/x/text/transform"
)

func TestDetectAndWrapReader(t *testing.T) {
	// 1. GBK reader
	gbkText, _, err := transform.Bytes(simplifiedchinese.GBK.NewEncoder(), []byte("序号,姓名,日志级别\n1,张三,ERROR\n"))
	if err != nil {
		t.Fatalf("GBK 编码生成失败: %v", err)
	}
	r1, enc1, err := DetectAndWrapReader(bytes.NewReader(gbkText))
	if err != nil {
		t.Fatalf("DetectAndWrapReader 失败: %v", err)
	}
	if enc1 != "gbk" {
		t.Errorf("预期编码为 gbk，实际: %s", enc1)
	}
	res1, _ := io.ReadAll(r1)
	if !utf8.Valid(res1) {
		t.Errorf("解码后必须为合法 UTF-8")
	}
	if !strings.Contains(string(res1), "张三") {
		t.Errorf("解码内容缺少 '张三': %s", string(res1))
	}

	// 2. UTF-8 BOM
	utf8Bom := append([]byte{0xEF, 0xBB, 0xBF}, []byte("ID,Name\n1,Test\n")...)
	r2, enc2, err := DetectAndWrapReader(bytes.NewReader(utf8Bom))
	if err != nil || enc2 != "utf-8-bom" {
		t.Errorf("UTF-8 BOM 检测失败: enc=%s, err=%v", enc2, err)
	}
	res2, _ := io.ReadAll(r2)
	if strings.HasPrefix(string(res2), "\ufeff") {
		t.Errorf("UTF-8 BOM 未被成功剥离")
	}

	// 3. UTF-16 LE
	utf16le, _, _ := transform.Bytes(unicode.UTF16(unicode.LittleEndian, unicode.UseBOM).NewEncoder(), []byte("ID,内容\n100,成功\n"))
	r3, enc3, err := DetectAndWrapReader(bytes.NewReader(utf16le))
	if err != nil || enc3 != "utf-16le" {
		t.Errorf("UTF-16 LE 检测失败: enc=%s, err=%v", enc3, err)
	}
	res3, _ := io.ReadAll(r3)
	if !strings.Contains(string(res3), "成功") {
		t.Errorf("UTF-16 LE 转换内容不匹配: %s", string(res3))
	}

	// 4. 标准 UTF-8
	stdText := []byte("标准UTF8文本内容\n第二行\n")
	r4, enc4, _ := DetectAndWrapReader(bytes.NewReader(stdText))
	if enc4 != "utf-8" {
		t.Errorf("标准 UTF-8 误判为: %s", enc4)
	}
	res4, _ := io.ReadAll(r4)
	if string(res4) != string(stdText) {
		t.Errorf("标准 UTF-8 内容不应被改变")
	}
}

func TestNormalizeFilename(t *testing.T) {
	// 1. URL encoded
	urlName := "%E6%B5%8B%E8%AF%95%E6%97%A5%E5%BF%97%E5%8C%85.tar.gz"
	if got := NormalizeFilename(urlName); got != "测试日志包.tar.gz" {
		t.Errorf("URL 编码还原失败，得到: %s", got)
	}

	// 2. GBK raw bytes
	gbkBytes, _, _ := transform.Bytes(simplifiedchinese.GBK.NewEncoder(), []byte("故障排查_节点1.zip"))
	if got := NormalizeFilename(string(gbkBytes)); got != "故障排查_节点1.zip" {
		t.Errorf("GBK 文件名转码失败，得到: %s", got)
	}

	// 3. Latin-1 Mojibake
	orig := "中文归档.zip"
	var latin1Runes []rune
	for _, b := range []byte(orig) {
		latin1Runes = append(latin1Runes, rune(b))
	}
	mojibake := string(latin1Runes)
	if got := NormalizeFilename(mojibake); got != orig {
		t.Errorf("Latin-1 Mojibake 修复失败，得到: %s", got)
	}

	// 4. 路径穿越与普通文件名
	if got := NormalizeFilename("/tmp/evil/path/app.log"); got != "app.log" {
		t.Errorf("Base 提取失败: %s", got)
	}
}

func TestNormalizeBytesToUTF8(t *testing.T) {
	// 1. GBK bytes
	gbkData, _, _ := transform.Bytes(simplifiedchinese.GBK.NewEncoder(), []byte("规则名称,严重级别,建议\n超时,CRITICAL,重试\n"))
	norm := NormalizeBytesToUTF8(gbkData)
	if !utf8.Valid(norm) || !strings.Contains(string(norm), "规则名称") {
		t.Errorf("NormalizeBytesToUTF8 GBK 转换失败: %s", string(norm))
	}

	// 2. UTF-8 BOM bytes
	bomData := append([]byte{0xEF, 0xBB, 0xBF}, []byte("header1,header2")...)
	normBom := NormalizeBytesToUTF8(bomData)
	if bytes.HasPrefix(normBom, []byte{0xEF, 0xBB, 0xBF}) {
		t.Errorf("NormalizeBytesToUTF8 未能剥离 BOM")
	}
}

func TestFormatContentDisposition(t *testing.T) {
	cd := FormatContentDisposition("测试报告_2026.csv")
	if !strings.Contains(cd, `attachment; filename=`) {
		t.Errorf("Content-Disposition 格式不合规: %s", cd)
	}
	if !strings.Contains(cd, `filename*=UTF-8''`) {
		t.Errorf("缺少 RFC 5987 编码段: %s", cd)
	}
	if strings.Contains(cd, "测试报告") {
		// filename="..." 必须为 ASCII 安全名，非 ASCII 必须走 UTF-8''
		idx := strings.Index(cd, `filename="`)
		endQuote := strings.Index(cd[idx+10:], `"`)
		asciiPart := cd[idx+10 : idx+10+endQuote]
		for _, r := range asciiPart {
			if r > 127 {
				t.Errorf("filename 回退名包含非 ASCII 字符: %s", asciiPart)
			}
		}
	}
}
