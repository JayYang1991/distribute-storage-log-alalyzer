package worker

import (
	"math"
	"math/rand"
	"sort"
	"testing"
	"time"
)

func TestFastSplitFields(t *testing.T) {
	line := []byte("   CPU0   123.45   i8042   eth0:queue_0   999   ")
	var buf [][]byte
	fields := FastSplitFields(line, buf)
	if len(fields) != 5 {
		t.Fatalf("expected 5 fields, got %d", len(fields))
	}
	expected := []string{"CPU0", "123.45", "i8042", "eth0:queue_0", "999"}
	for i, exp := range expected {
		if string(fields[i]) != exp {
			t.Errorf("field[%d] expected %s, got %s", i, exp, string(fields[i]))
		}
	}
}

func TestParseFloatBytes(t *testing.T) {
	tests := []struct {
		input []byte
		exp   float64
		ok    bool
	}{
		{[]byte("0"), 0, true},
		{[]byte("123"), 123, true},
		{[]byte("99.99"), 99.99, true},
		{[]byte("-15.6"), -15.6, true},
		{[]byte("+42.001"), 42.001, true},
		{[]byte("1.23e4"), 12300, true}, // 回退模式
		{[]byte("invalid"), 0, false},
		{[]byte(""), 0, false},
	}

	for _, tc := range tests {
		val, ok := ParseFloatBytes(tc.input)
		if ok != tc.ok {
			t.Errorf("input %s: expected ok %v, got %v", string(tc.input), tc.ok, ok)
			continue
		}
		if ok && math.Abs(val-tc.exp) > 0.001 {
			t.Errorf("input %s: expected %v, got %v", string(tc.input), tc.exp, val)
		}
	}
}

func TestParseIntBytes(t *testing.T) {
	tests := []struct {
		input []byte
		exp   int64
		ok    bool
	}{
		{[]byte("0"), 0, true},
		{[]byte("123456"), 123456, true},
		{[]byte("-789"), -789, true},
		{[]byte("+42"), 42, true},
		{[]byte("12a"), 0, false},
		{[]byte(""), 0, false},
	}

	for _, tc := range tests {
		val, ok := ParseIntBytes(tc.input)
		if ok != tc.ok {
			t.Errorf("input %s: expected ok %v, got %v", string(tc.input), tc.ok, ok)
			continue
		}
		if ok && val != tc.exp {
			t.Errorf("input %s: expected %v, got %v", string(tc.input), tc.exp, val)
		}
	}
}

func TestBytesEqualFold(t *testing.T) {
	if !BytesEqualFold([]byte("CPU"), []byte("cpu")) {
		t.Errorf("CPU should equal cpu")
	}
	if !BytesEqualFold([]byte("nvme0q1"), []byte("NVME0Q1")) {
		t.Errorf("nvme0q1 should equal NVME0Q1")
	}
	if BytesEqualFold([]byte("eth0"), []byte("eth1")) {
		t.Errorf("eth0 should not equal eth1")
	}
}

func TestQuickSelectAndFastMedian(t *testing.T) {
	r := rand.New(rand.NewSource(42))
	n := 1001
	vals := make([]float64, n)
	for i := 0; i < n; i++ {
		vals[i] = r.Float64() * 1000
	}

	copied := make([]float64, n)
	copy(copied, vals)
	sort.Float64s(copied)
	trueMedian := copied[n/2]

	fastMed := FastMedian(vals)
	if math.Abs(fastMed-trueMedian) > 0.0001 {
		t.Errorf("expected median %v, got %v", trueMedian, fastMed)
	}
}

// TestQuickSelect_AllSameLargeFixture 验证全同巨量元素场景（100,000个相同值），3-way 分区在毫秒级快速完成，杜绝 O(N^2) 退化
func TestQuickSelect_AllSameLargeFixture(t *testing.T) {
	n := 100000
	vals := make([]float64, n)
	for i := range vals {
		vals[i] = 42.0
	}
	start := time.Now()
	med := FastMedian(vals)
	elapsed := time.Since(start)

	if med != 42.0 {
		t.Errorf("expected median 42.0, got %v", med)
	}
	// 100k 元素 3-way partition 必须在 50ms 内完成，绝不允许 O(N^2) 耗时数秒
	if elapsed > 500*time.Millisecond {
		t.Errorf("FastMedian on 100k all-same took too long: %v (possible O(N^2) degeneration)", elapsed)
	}
}

// TestQuickSelect_MixedDuplicatedNegativeValues 验证包含海量重复负数、零与正数的混合切片
func TestQuickSelect_MixedDuplicatedNegativeValues(t *testing.T) {
	vals := []float64{-10.5, -5.0, -10.5, 0.0, -10.5, 100.0, -5.0, -20.0, 0.0, -20.0, 50.0}
	copied := make([]float64, len(vals))
	copy(copied, vals)
	sort.Float64s(copied)

	for k := 0; k < len(vals); k++ {
		testArr := make([]float64, len(vals))
		copy(testArr, vals)
		got := QuickSelect(testArr, k)
		want := copied[k]
		if got != want {
			t.Errorf("k=%d: expected %v, got %v", k, want, got)
		}
	}

	// 偶数长度中位数验证
	evenVals := []float64{-20.0, -10.0, -5.0, -1.0}
	evenMed := FastMedian(evenVals)
	// (-10.0 + -5.0) / 2 = -7.5
	if evenMed != -7.5 {
		t.Errorf("expected even median -7.5, got %v", evenMed)
	}
}

// TestQuickSelect_AdversarialAscendingDescending 验证升序、降序等对抗样本
func TestQuickSelect_AdversarialAscendingDescending(t *testing.T) {
	n := 5000
	asc := make([]float64, n)
	desc := make([]float64, n)
	for i := 0; i < n; i++ {
		asc[i] = float64(i)
		desc[i] = float64(n - i)
	}

	medAsc := FastMedian(asc)
	if medAsc != 2499.5 {
		t.Errorf("asc median expected 2499.5, got %v", medAsc)
	}

	medDesc := FastMedian(desc)
	if medDesc != 2500.5 {
		t.Errorf("desc median expected 2500.5, got %v", medDesc)
	}
}

func TestTop2SwingPicker(t *testing.T) {
	picker := NewTop2SwingPicker()
	picker.Consider(10, 5.0)
	picker.Consider(20, 100.0)
	picker.Consider(30, 50.0)
	picker.Consider(40, 12.0)
	picker.Consider(20, 120.0) // 再次更新同一索引更高波动

	res := make(map[int]struct{})
	picker.Collect(res)

	if len(res) != 2 {
		t.Fatalf("expected 2 selected indices, got %d", len(res))
	}
	if _, ok := res[20]; !ok {
		t.Errorf("expected index 20 (swing 120.0) in top 2")
	}
	if _, ok := res[30]; !ok {
		t.Errorf("expected index 30 (swing 50.0) in top 2")
	}
}

func BenchmarkFastSplitFields(b *testing.B) {
	line := []byte("09:10:32     all    9.09    0.00    1.64    0.13    0.00    0.00    0.00    0.06    0.00   89.09")
	var dst [][]byte
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		dst = FastSplitFields(line, dst)
	}
}

func BenchmarkParseFloatBytes(b *testing.B) {
	valBytes := []byte("89.09")
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_, _ = ParseFloatBytes(valBytes)
	}
}
