package embeddingruntime

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestParseCPUFlagsAndMem(t *testing.T) {
	cpuinfo := `processor	: 0
model name	: Intel(R) Xeon(R) Gold
flags		: fpu vme de pse tsc msr pae mce cx8 apic sep mtrr avx avx2 fma avx512f
`
	flags := ParseCPUFlags(cpuinfo)
	if !flags["avx2"] || !flags["avx512f"] || !flags["fma"] {
		t.Fatalf("expected avx2/avx512f/fma flags, got %+v", flags)
	}

	meminfo := `MemTotal:       16384000 kB
MemFree:         2048000 kB
MemAvailable:    8192000 kB
`
	if got := ParseMemAvailableMB(meminfo); got != 8000 {
		t.Fatalf("expected 8000 MB available, got %d", got)
	}
}

func TestInspectAndValidateModelDir_AndZipSlipGuard(t *testing.T) {
	tmp := t.TempDir()
	modelDir := filepath.Join(tmp, "bge-small-zh-v1.5")
	if err := os.MkdirAll(modelDir, 0755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(modelDir, "config.json"), []byte(`{"hidden_size": 512, "max_position_embeddings": 512, "model_type": "bert"}`), 0644)
	_ = os.WriteFile(filepath.Join(modelDir, "tokenizer.json"), []byte(`{}`), 0644)
	_ = os.WriteFile(filepath.Join(modelDir, "model.safetensors"), []byte(`dummy-weights`), 0644)

	info, err := InspectAndValidateModelDir(modelDir)
	if err != nil {
		t.Fatalf("expected valid model dir, got: %v", err)
	}
	if info.Dimensions != 512 || info.MaxSequenceLength != 512 || info.ModelType != "bert" {
		t.Errorf("unexpected model inspect result: %+v", info)
	}
	if info.RecommendedQueryPrefix == "" {
		t.Errorf("expected non-empty recommended query prefix for bge-small-zh-v1.5")
	}

	// Test PackModelDirTarGz -> ExtractModelArchive roundtrip
	tarPath := filepath.Join(tmp, "packed.tar.gz")
	f, err := os.Create(tarPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := PackModelDirTarGz(modelDir, f); err != nil {
		_ = f.Close()
		t.Fatalf("pack tar.gz failed: %v", err)
	}
	_ = f.Close()

	extractDir := filepath.Join(tmp, "extracted")
	if err := ExtractModelArchive(tarPath, extractDir); err != nil {
		t.Fatalf("extract tar.gz failed: %v", err)
	}
	if _, err := InspectAndValidateModelDir(extractDir); err != nil {
		t.Fatalf("re-inspect extracted dir failed: %v", err)
	}

	// Test ZipSlip defense
	badZip := filepath.Join(tmp, "evil.zip")
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("../../evil.txt")
	_, _ = w.Write([]byte("pwned"))
	_ = zw.Close()
	_ = os.WriteFile(badZip, buf.Bytes(), 0644)

	if err := ExtractModelArchive(badZip, filepath.Join(tmp, "evil_out")); err == nil {
		t.Fatalf("expected ZipSlip error, got nil")
	}
}

func TestTestEndpoint_DimensionValidation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/embeddings" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"data": []map[string]interface{}{
				{"embedding": []float32{0.1, 0.2, 0.3, 0.4}, "index": 0},
			},
		})
	}))
	defer srv.Close()

	okRes := TestEndpoint(context.Background(), srv.URL, 4)
	if !okRes.OK || !okRes.DimensionOK || okRes.Dimensions != 4 {
		t.Fatalf("expected OK dimension=4, got %+v", okRes)
	}

	badRes := TestEndpoint(context.Background(), srv.URL, 512)
	if !badRes.OK || badRes.DimensionOK {
		t.Fatalf("expected DimensionOK=false on mismatch, got %+v", badRes)
	}
}
