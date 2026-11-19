package bundle_test

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/bundle"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/card"
)

func TestBundleRoundTrip(t *testing.T) {
	tmpDir := t.TempDir()
	bundlePath := filepath.Join(tmpDir, "test_kb.tar.gz")

	sampleCardPath := filepath.Join("..", "..", "testdata", "sample_card.json")
	cardData, err := os.ReadFile(sampleCardPath)
	if err != nil {
		t.Fatalf("failed to read sample_card.json: %v", err)
	}

	var c card.KnowledgeCard
	if err := json.Unmarshal(cardData, &c); err != nil {
		t.Fatalf("failed to unmarshal sample card: %v", err)
	}

	manifest := &bundle.Manifest{
		FormatVersion:               bundle.BundleFormatVersion,
		SchemaVersion:               card.CardSchemaVersion,
		ToolVersion:                 "1.0.0",
		GenerationID:                "gen-001",
		CreatedAt:                   time.Now().UTC().Format(time.RFC3339),
		Sources:                     []bundle.SourceRef{{RepoID: "storage-engine", Commit: "1234567890abcdef1234567890abcdef12345678"}},
		EmbeddingProfileFingerprint: "p-123456",
		NormalizationVersion:        "1.0.0",
		VectorNames:                 []string{"log_dense", "cause_dense"},
		Dimensions:                  2,
		Distance:                    "Cosine",
		CardCount:                   1,
		PointCount:                  1,
		SelectedSiteCount:           1,
		ExcludedSiteCount:           0,
		FailedSiteCount:             0,
		Partial:                     false,
		PayloadProjectionVersion:    "1.0.0",
		RequiredCapabilities:        []string{},
		Files:                       []bundle.BundleFile{},
	}

	points := []bundle.VectorPoint{
		{
			PointID: "12345678-1234-5678-1234-567812345678",
			CardID:  c.CardID,
			Vectors: map[string][]float32{
				"log_dense":   {0.1, 0.2},
				"cause_dense": {0.3, 0.4},
			},
		},
	}

	err = bundle.CreateBundle(bundlePath, manifest, []card.KnowledgeCard{c}, points)
	if err != nil {
		t.Fatalf("failed to create bundle: %v", err)
	}

	verifiedManifest, err := bundle.VerifyBundle(bundlePath)
	if err != nil {
		t.Fatalf("failed to verify bundle: %v", err)
	}

	if verifiedManifest.CardCount != 1 {
		t.Errorf("expected 1 card in verified manifest, got %d", verifiedManifest.CardCount)
	}
}

func TestBundleVerification_MissingManifest(t *testing.T) {
	tmpDir := t.TempDir()
	corruptBundle := filepath.Join(tmpDir, "empty.tar.gz")

	// Create an empty tar.gz
	f, _ := os.Create(corruptBundle)
	gw := gzip.NewWriter(f)
	tw := tar.NewWriter(gw)
	_ = tw.Close()
	_ = gw.Close()
	_ = f.Close()

	_, err := bundle.VerifyBundle(corruptBundle)
	if err == nil {
		t.Fatal("expected error on missing manifest.json, got nil")
	}
}

func TestBundleVerification_PathTraversalSecurity(t *testing.T) {
	tmpDir := t.TempDir()
	maliciousBundle := filepath.Join(tmpDir, "traversal.tar.gz")

	f, _ := os.Create(maliciousBundle)
	gw := gzip.NewWriter(f)
	tw := tar.NewWriter(gw)

	// Inject ../evil.txt into tar
	hdr := &tar.Header{
		Name:     "../evil.txt",
		Mode:     0644,
		Size:     4,
		Typeflag: tar.TypeReg,
	}
	_ = tw.WriteHeader(hdr)
	_, _ = tw.Write([]byte("evil"))

	_ = tw.Close()
	_ = gw.Close()
	_ = f.Close()

	_, err := bundle.VerifyBundle(maliciousBundle)
	if err == nil {
		t.Fatal("expected security error on path traversal in tar, got nil")
	}
}

func TestBundleStream_MultiShardAndStreamingVerify(t *testing.T) {
	origMaxShard := bundle.MaxShardBytes
	bundle.MaxShardBytes = 512
	defer func() { bundle.MaxShardBytes = origMaxShard }()

	tmpDir := t.TempDir()
	bundlePath := filepath.Join(tmpDir, "sharded.tar.gz")

	sampleCardPath := filepath.Join("..", "..", "testdata", "sample_card.json")
	cardData, err := os.ReadFile(sampleCardPath)
	if err != nil {
		t.Fatalf("failed to read sample_card.json: %v", err)
	}
	var baseCard card.KnowledgeCard
	if err := json.Unmarshal(cardData, &baseCard); err != nil {
		t.Fatalf("failed to unmarshal sample card: %v", err)
	}

	manifest := &bundle.Manifest{
		FormatVersion:               bundle.BundleFormatVersion,
		SchemaVersion:               card.CardSchemaVersion,
		ToolVersion:                 "1.0.0",
		GenerationID:                "gen-shard",
		CreatedAt:                   time.Now().UTC().Format(time.RFC3339),
		Sources:                     []bundle.SourceRef{{RepoID: "storage-engine", Commit: "1234567890abcdef1234567890abcdef12345678"}},
		EmbeddingProfileFingerprint: "p-shard",
		NormalizationVersion:        "1.0.0",
		VectorNames:                 []string{"log_dense", "cause_dense"},
		Dimensions:                  4,
		Distance:                    "Cosine",
		PayloadProjectionVersion:    "1.0.0",
		RequiredCapabilities:        []string{},
		Files:                       []bundle.BundleFile{},
	}

	const totalItems = 10
	err = bundle.CreateBundleStream(bundlePath, manifest, func(emit func(card.KnowledgeCard, bundle.VectorPoint) error) error {
		for i := 0; i < totalItems; i++ {
			c := baseCard
			c.CardID = fmt.Sprintf("card-%03d", i)
			pt := bundle.VectorPoint{
				PointID: fmt.Sprintf("%08x-0000-0000-0000-000000000000", i+1),
				CardID:  c.CardID,
				Vectors: map[string][]float32{
					"log_dense":   {0.1, 0.2, 0.3, float32(i)},
					"cause_dense": {0.4, 0.5, 0.6, float32(i)},
				},
			}
			if err := emit(c, pt); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("CreateBundleStream failed: %v", err)
	}

	verified, err := bundle.VerifyBundle(bundlePath)
	if err != nil {
		t.Fatalf("VerifyBundle failed: %v", err)
	}
	if verified.CardCount != totalItems || verified.PointCount != totalItems {
		t.Fatalf("expected %d cards/points, got %d/%d", totalItems, verified.CardCount, verified.PointCount)
	}

	cardShards := 0
	vectorShards := 0
	for _, bf := range verified.Files {
		if strings.HasPrefix(bf.Path, "cards/cards-") {
			cardShards++
		} else if strings.HasPrefix(bf.Path, "vectors/vectors-") {
			vectorShards++
		}
	}
	if cardShards < 2 || vectorShards < 2 {
		t.Fatalf("expected multiple shards with MaxShardBytes=512, got cards=%d vectors=%d (%+v)", cardShards, vectorShards, verified.Files)
	}

	// Tamper with one shard inside a copy and assert VerifyBundle rejects it.
	tamperedPath := filepath.Join(tmpDir, "tampered.tar.gz")
	inF, _ := os.Open(bundlePath)
	gr, _ := gzip.NewReader(inF)
	tr := tar.NewReader(gr)
	outF, _ := os.Create(tamperedPath)
	gw := gzip.NewWriter(outF)
	tw := tar.NewWriter(gw)
	tampered := false
	for {
		hdr, tErr := tr.Next()
		if tErr == io.EOF {
			break
		}
		if tErr != nil {
			t.Fatal(tErr)
		}
		data, _ := io.ReadAll(tr)
		if !tampered && strings.HasPrefix(hdr.Name, "vectors/vectors-") && len(data) > 0 {
			data[len(data)-1] = 'X'
			tampered = true
		}
		newHdr := *hdr
		newHdr.Size = int64(len(data))
		_ = tw.WriteHeader(&newHdr)
		_, _ = tw.Write(data)
	}
	_ = tw.Close()
	_ = gw.Close()
	_ = outF.Close()
	_ = gr.Close()
	_ = inF.Close()

	if _, err := bundle.VerifyBundle(tamperedPath); err == nil {
		t.Fatal("expected VerifyBundle to reject tampered vector shard")
	}
}
