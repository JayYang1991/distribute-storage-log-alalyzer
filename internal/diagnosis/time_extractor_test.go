package diagnosis

import (
	"testing"
	"time"
)

func TestInferFaultTimeWindow(t *testing.T) {
	anchor := time.Date(2026, 10, 18, 0, 0, 0, 0, time.UTC)

	tests := []struct {
		name       string
		input      string
		wantStart  string
		wantEnd    string
		wantSingle bool
		wantOk     bool
	}{
		{
			name:       "Standard datetime range",
			input:      "请排查 2026-10-18 14:20:00 到 2026-10-18 14:35:00 之间的慢请求",
			wantStart:  "2026-10-18 14:20:00",
			wantEnd:    "2026-10-18 14:35:00",
			wantSingle: false,
			wantOk:     true,
		},
		{
			name:       "Time only range with anchor date",
			input:      "分析 14:20 ~ 14:35 写入卡顿",
			wantStart:  "2026-10-18 14:20:00",
			wantEnd:    "2026-10-18 14:35:00",
			wantSingle: false,
			wantOk:     true,
		},
		{
			name:       "Chinese period range",
			input:      "排查下午两点到三点半服务不可用",
			wantStart:  "2026-10-18 14:00:00",
			wantEnd:    "2026-10-18 15:30:00",
			wantSingle: false,
			wantOk:     true,
		},
		{
			name:       "Chinese quarter and half",
			input:      "分析下午一点半至两点一刻的日志",
			wantStart:  "2026-10-18 13:30:00",
			wantEnd:    "2026-10-18 14:15:00",
			wantSingle: false,
			wantOk:     true,
		},
		{
			name:       "Chinese single point auto-expand",
			input:      "一点半左右发生 OSD 挂死",
			wantStart:  "2026-10-18 01:20:00",
			wantEnd:    "2026-10-18 01:35:00",
			wantSingle: true,
			wantOk:     true,
		},
		{
			name:       "Chinese afternoon single point auto-expand",
			input:      "在下午一点半出现写入超时",
			wantStart:  "2026-10-18 13:20:00",
			wantEnd:    "2026-10-18 13:35:00",
			wantSingle: true,
			wantOk:     true,
		},
		{
			name:       "Standard single point auto-expand",
			input:      "14:25:00 故障发生",
			wantStart:  "2026-10-18 14:15:00",
			wantEnd:    "2026-10-18 14:30:00",
			wantSingle: true,
			wantOk:     true,
		},
		{
			name:       "No time info",
			input:      "检查分布式存储健康状态",
			wantOk:     false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, ok := InferFaultTimeWindow(tt.input, anchor)
			if ok != tt.wantOk {
				t.Fatalf("InferFaultTimeWindow() ok = %v, wantOk = %v", ok, tt.wantOk)
			}
			if !ok {
				return
			}
			if res.StartTime != tt.wantStart {
				t.Errorf("StartTime = %q, want %q", res.StartTime, tt.wantStart)
			}
			if res.EndTime != tt.wantEnd {
				t.Errorf("EndTime = %q, want %q", res.EndTime, tt.wantEnd)
			}
			if res.IsSinglePt != tt.wantSingle {
				t.Errorf("IsSinglePt = %v, want %v", res.IsSinglePt, tt.wantSingle)
			}
		})
	}
}

func TestValidateTimeWindowFormat(t *testing.T) {
	if err := ValidateTimeWindowFormat("", ""); err != nil {
		t.Errorf("empty window should be valid, got: %v", err)
	}
	if err := ValidateTimeWindowFormat("2026-10-18 14:20:00", "2026-10-18 14:30:00"); err != nil {
		t.Errorf("valid window failed: %v", err)
	}
	if err := ValidateTimeWindowFormat("2026-10-18 14:30:00", "2026-10-18 14:20:00"); err == nil {
		t.Errorf("start after end should fail")
	}
	if err := ValidateTimeWindowFormat("bad-time", "2026-10-18 14:30:00"); err == nil {
		t.Errorf("bad format should fail")
	}
}
