package model

import "testing"

func TestIsInternalIndexFile(t *testing.T) {
	cases := []struct {
		path     string
		expected bool
	}{
		{"syslog.log", false},
		{"var/log/audit.log", false},
		{"var/log/audit.txt", false},
		{"var/log/kernel.trace", false},
		{"syslog.log.lidx", true},
		{"syslog.log.bidx", true},
		{"var/log/kernel.trace.lidx", true},
		{"var/log/kernel.trace.bidx", true},
		{"var/log/kernel.trace.lidx.tmp", true},
		{"var/log/kernel.trace.bidx.tmp", true},
		{"SYSLOG.LOG.LIDX", true},
		{"SYSLOG.LOG.BIDX", true},
		{"", false},
		{"lidx", false},
		{"bidx", false},
	}

	for _, c := range cases {
		got := IsInternalIndexFile(c.path)
		if got != c.expected {
			t.Errorf("IsInternalIndexFile(%q) = %v, expected %v", c.path, got, c.expected)
		}
	}
}

func TestIsChatContextMedia(t *testing.T) {
	cases := []struct {
		path     string
		expected bool
	}{
		{"_chat_context/images/img_001_20261231150412.png", true},
		{"./_chat_context/images/img_002.JPG", true},
		{"/_chat_context/images/sub/a.webp", true},
		{"_chat_context\\images\\img_003.bmp", true},
		{"_chat_context/media_manifest.json", false},
		{"./_chat_context/media_manifest.json", false},
		{"logs/_chat_context/images/foo.png", true},
		{"var/log/storage.log", false},
		{"var/log/chart.png", false},
		{"", false},
	}
	for _, c := range cases {
		got := IsChatContextMedia(c.path)
		if got != c.expected {
			t.Errorf("IsChatContextMedia(%q) = %v, expected %v", c.path, got, c.expected)
		}
	}
	if !IsChatContextManifest("_chat_context/media_manifest.json") {
		t.Errorf("expected IsChatContextManifest to match manifest")
	}
	if IsChatContextManifest("_chat_context/images/img_001.png") {
		t.Errorf("expected IsChatContextManifest to reject image")
	}
	if !IsChatContextPath("_chat_context") || !IsChatContextPath("_chat_context/media_manifest.json") || !IsChatContextPath("_chat_context/images/a.png") {
		t.Errorf("expected IsChatContextPath to match _chat_context namespace")
	}
}

func TestIsSafeSubpath(t *testing.T) {
	cases := []struct {
		base     string
		target   string
		expected bool
	}{
		{"/data/logs", "/data/logs", true},
		{"/data/logs", "/data/logs/syslog.log", true},
		{"/data/logs", "/data/logs/sub/dir/app.log", true},
		// 恶意攻击场景 1: 前缀截断绕过 (/data/logs-evil)
		{"/data/logs", "/data/logs-evil", false},
		{"/data/logs", "/data/logs-evil/hack.sh", false},
		// 恶意攻击场景 2: 向上穿越
		{"/data/logs", "/data/logs/../../etc/passwd", false},
		{"/data/logs", "/etc/shadow", false},
		{"/data/logs", "/data", false},
		// 相对路径测试
		{"data/logs", "data/logs/sys.log", true},
		{"data/logs", "data/logs_fake/sys.log", false},
		{"data/logs", "data/logs/../logs/sys.log", true},
		{"data/logs", "data/logs/../../outside", false},
	}

	for _, c := range cases {
		got := IsSafeSubpath(c.base, c.target)
		if got != c.expected {
			t.Errorf("IsSafeSubpath(%q, %q) = %v, expected %v", c.base, c.target, got, c.expected)
		}
	}
}

func TestParseValueMapping(t *testing.T) {
	// 1. JSON 格式
	m1 := ParseValueMapping(`{"0x15":"SCSI链路超时","0x20":"坏道"}`)
	if len(m1) != 2 || m1["0x15"] != "SCSI链路超时" || m1["0x20"] != "坏道" {
		t.Errorf("JSON mapping parse failed: %+v", m1)
	}

	// 2. 分号分隔键值对 (=>, ->, :, =)
	m2 := ParseValueMapping("0x01=>介质错误; 0x02->超时断开; 0x03:控制器挂死; 0x04=重试超限")
	if len(m2) != 4 || m2["0x01"] != "介质错误" || m2["0x02"] != "超时断开" || m2["0x03"] != "控制器挂死" || m2["0x04"] != "重试超限" {
		t.Errorf("Key-value mapping parse failed: %+v", m2)
	}

	// 3. 换行符分隔带箭头 ➔
	m3 := ParseValueMapping("peering_wait ➔ 等待协商对齐\npeering_clean ➔ 正常同步")
	if len(m3) != 2 || m3["peering_wait"] != "等待协商对齐" || m3["peering_clean"] != "正常同步" {
		t.Errorf("Arrow newline mapping parse failed: %+v", m3)
	}

	// 4. 支持嵌套分组 JSON
	mNested := ParseValueMapping(`{
		"code": {"0x15": "SCSI链路超时", "0x20": "坏道ECC"},
		"status": {"0": "正常运行", "1": "异常脱机"},
		"0x99": "未知错误"
	}`)
	if mNested["[code]0x15"] != "SCSI链路超时" || mNested["[status]1"] != "异常脱机" || mNested["0x99"] != "未知错误" {
		t.Errorf("Nested group JSON mapping parse failed: %+v", mNested)
	}

	// 5. 支持带分组标签的文本键值对
	mGroupText := ParseValueMapping("[code] 0x15 => SCSI链路超时; [status] 1 => 异常脱机; 0x99 => 未知错误")
	if mGroupText["[code]0x15"] != "SCSI链路超时" || mGroupText["[status]1"] != "异常脱机" || mGroupText["0x99"] != "未知错误" {
		t.Errorf("Group text mapping parse failed: %+v", mGroupText)
	}

	// 6. 空字符串与无效内容
	if m4 := ParseValueMapping(""); m4 != nil {
		t.Errorf("Expected nil for empty string, got: %+v", m4)
	}
	if m5 := ParseValueMapping("{}"); m5 != nil {
		t.Errorf("Expected nil for empty object, got: %+v", m5)
	}
}

func TestLookupValueMapping(t *testing.T) {
	mapping := map[string]string{
		"[code]0x15": "SCSI底层响应超时重置",
		"[code]0x20": "物理介质坏道ECC错误",
		"[1]sda":     "系统引导盘",
		"[1]sdb":     "业务数据盘",
		"[status]0":  "健康运行",
		"[status]1":  "离线异常",
		"[errno]0":   "成功无错误",
		"[errno]1":   "操作未允许权限被拒",
		"0x99":       "通用全局错误码",
	}

	// 1. 测试按分组名称精准匹配
	v1, ok1 := LookupValueMapping(mapping, "code", 2, "0x15")
	if !ok1 || v1 != "SCSI底层响应超时重置" {
		t.Errorf("Expected code:0x15 -> SCSI底层响应超时重置, got: %s (ok=%v)", v1, ok1)
	}

	// 2. 测试不同分组相同原始值互不干扰独立匹配 (status:0 vs errno:0, status:1 vs errno:1)
	vStatus0, _ := LookupValueMapping(mapping, "status", 3, "0")
	vErrno0, _ := LookupValueMapping(mapping, "errno", 4, "0")
	if vStatus0 != "健康运行" || vErrno0 != "成功无错误" {
		t.Errorf("Different groups mapping mismatch: status:0=%q, errno:0=%q", vStatus0, vErrno0)
	}

	vStatus1, _ := LookupValueMapping(mapping, "status", 3, "1")
	vErrno1, _ := LookupValueMapping(mapping, "errno", 4, "1")
	if vStatus1 != "离线异常" || vErrno1 != "操作未允许权限被拒" {
		t.Errorf("Different groups mapping mismatch for 1: status:1=%q, errno:1=%q", vStatus1, vErrno1)
	}

	// 3. 测试按分组数字编号精确匹配 (如 groupIdx 1 -> [1]sda)
	vIdx, okIdx := LookupValueMapping(mapping, "", 1, "sda")
	if !okIdx || vIdx != "系统引导盘" {
		t.Errorf("Expected groupIdx 1 -> 系统引导盘, got: %s (ok=%v)", vIdx, okIdx)
	}

	// 4. 测试全局兜底匹配 (未按分组命中时 fallback 到全局 0x99)
	vGlobal, okGlobal := LookupValueMapping(mapping, "unknown_group", 5, "0x99")
	if !okGlobal || vGlobal != "通用全局错误码" {
		t.Errorf("Expected global fallback -> 通用全局错误码, got: %s (ok=%v)", vGlobal, okGlobal)
	}

	// 5. 测试无匹配返回原值
	vRaw, okRaw := LookupValueMapping(mapping, "code", 2, "0x999")
	if okRaw || vRaw != "0x999" {
		t.Errorf("Expected unmapped to return raw 0x999, got: %s (ok=%v)", vRaw, okRaw)
	}
}
