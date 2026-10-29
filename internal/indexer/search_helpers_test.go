package indexer

import "testing"

func TestBytesSearchHelpers(t *testing.T) {
	// BytesContainsFoldASCII
	if !BytesContainsFoldASCII([]byte("HeLLo World"), []byte("hello")) {
		t.Error("忽略大小写 ASCII 匹配失败")
	}
	if !BytesContainsFoldASCII([]byte("x"), []byte("")) {
		t.Error("空查找串应恒真")
	}
	if BytesContainsFoldASCII([]byte("short"), []byte("shorter")) {
		t.Error("查找串长于源串应返回 false")
	}

	// BytesContainsWholeWord
	cases := []struct {
		name          string
		s             string
		sub           string
		caseSensitive bool
		want          bool
	}{
		{"整词命中", "mount sda1 on /data ok", "mount", false, true},
		{"部分词不算命中", "remounted", "mount", false, false},
		{"点号算词边界", "osd.0 failed", "osd", true, true},
		{"前边界拦截", "nosd log", "osd", false, false},
		{"后边界拦截", "osdx", "osd", true, false},
		{"忽略大小写整词", "OSD marked down", "osd", false, true},
		{"大小写敏感不匹配", "OSD marked down", "osd", true, false},
		{"下划线不是边界", "osd_worker", "osd", false, false},
		{"数字不是边界", "osd0", "osd", false, false},
		{"跳过部分词后命中", "osdx OSD", "osd", false, true},
		{"空查找串", "anything", "", false, true},
		{"查找串比源串长", "ab", "abcdef", false, false},
	}
	for _, c := range cases {
		if got := BytesContainsWholeWord([]byte(c.s), []byte(c.sub), c.caseSensitive); got != c.want {
			t.Errorf("[%s] BytesContainsWholeWord(%q,%q,%v) = %v, 预期 %v", c.name, c.s, c.sub, c.caseSensitive, got, c.want)
		}
	}
}

func TestSearchWordBytes(t *testing.T) {
	for b := 0; b < 256; b++ {
		want := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
		if got := isWordByte(byte(b)); got != want {
			t.Errorf("isWordByte(%d) = %v, want %v", b, got, want)
		}
	}
}
