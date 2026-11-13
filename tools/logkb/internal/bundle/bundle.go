package bundle

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/card"
)

const (
	BundleFormatVersion = "logkb.bundle/v1"
	MaxArchiveBytes     = 20 * 1024 * 1024 * 1024 // 20 GiB
	MaxFileBytes        = 512 * 1024 * 1024       // 512 MiB
)

type Manifest struct {
	FormatVersion               string       `json:"format_version"`
	SchemaVersion               string       `json:"schema_version"`
	ToolVersion                 string       `json:"tool_version"`
	GenerationID                string       `json:"generation_id"`
	CreatedAt                   string       `json:"created_at"`
	Sources                     []SourceRef  `json:"sources"`
	EmbeddingProfileFingerprint string       `json:"embedding_profile_fingerprint"`
	NormalizationVersion        string       `json:"normalization_version"`
	VectorNames                 []string     `json:"vector_names"`
	Dimensions                  int          `json:"dimensions"`
	Distance                    string       `json:"distance"`
	CardCount                   int          `json:"card_count"`
	PointCount                  int          `json:"point_count"`
	SelectedSiteCount           int          `json:"selected_site_count"`
	ExcludedSiteCount           int          `json:"excluded_site_count"`
	FailedSiteCount             int          `json:"failed_site_count"`
	Partial                     bool         `json:"partial"`
	PayloadProjectionVersion    string       `json:"payload_projection_version"`
	RequiredCapabilities        []string     `json:"required_capabilities"`
	Files                       []BundleFile `json:"files"`
}

type SourceRef struct {
	RepoID          string   `json:"repo_id"`
	Commit          string   `json:"commit"`
	ProductVersions []string `json:"product_versions,omitempty"`
}

type BundleFile struct {
	Path   string `json:"path"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

type VectorPoint struct {
	PointID string               `json:"point_id"`
	CardID  string               `json:"card_id"`
	Vectors map[string][]float32 `json:"vectors"`
}

// CreateBundle builds a valid logkb.bundle/v1 tar.gz archive.
func CreateBundle(outputPath string, manifest *Manifest, cards []card.KnowledgeCard, points []VectorPoint) error {
	f, err := os.Create(outputPath)
	if err != nil {
		return err
	}
	defer f.Close()

	gw := gzip.NewWriter(f)
	defer gw.Close()

	tw := tar.NewWriter(gw)
	defer tw.Close()

	// 1. Write cards JSONL
	var cardsBuf bytes.Buffer
	for _, c := range cards {
		raw, err := json.Marshal(c)
		if err != nil {
			return err
		}
		cardsBuf.Write(raw)
		cardsBuf.WriteByte('\n')
	}
	cardsSHA := sha256.Sum256(cardsBuf.Bytes())
	cardsPath := "cards/cards-000001.jsonl"
	manifest.Files = append(manifest.Files, BundleFile{
		Path:   cardsPath,
		Bytes:  int64(cardsBuf.Len()),
		SHA256: hex.EncodeToString(cardsSHA[:]),
	})

	// 2. Write vectors JSONL
	var vectorsBuf bytes.Buffer
	for _, p := range points {
		raw, err := json.Marshal(p)
		if err != nil {
			return err
		}
		vectorsBuf.Write(raw)
		vectorsBuf.WriteByte('\n')
	}
	vectorsSHA := sha256.Sum256(vectorsBuf.Bytes())
	vectorsPath := "vectors/vectors-000001.jsonl"
	manifest.Files = append(manifest.Files, BundleFile{
		Path:   vectorsPath,
		Bytes:  int64(vectorsBuf.Len()),
		SHA256: hex.EncodeToString(vectorsSHA[:]),
	})

	// 3. Write manifest.json
	manifestJSON, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	manifestSHA := sha256.Sum256(manifestJSON)

	// 4. Write checksums.sha256
	var checksumsBuf bytes.Buffer
	checksumsBuf.WriteString(fmt.Sprintf("%s  manifest.json\n", hex.EncodeToString(manifestSHA[:])))
	for _, bf := range manifest.Files {
		checksumsBuf.WriteString(fmt.Sprintf("%s  %s\n", bf.SHA256, bf.Path))
	}

	// Write entries into tar
	writeFileToTar := func(name string, content []byte) error {
		hdr := &tar.Header{
			Name:     name,
			Mode:     0644,
			Size:     int64(len(content)),
			ModTime:  time.Now().UTC(),
			Typeflag: tar.TypeReg,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		_, err := tw.Write(content)
		return err
	}

	if err := writeFileToTar("manifest.json", manifestJSON); err != nil {
		return err
	}
	if err := writeFileToTar(cardsPath, cardsBuf.Bytes()); err != nil {
		return err
	}
	if err := writeFileToTar(vectorsPath, vectorsBuf.Bytes()); err != nil {
		return err
	}
	if err := writeFileToTar("checksums.sha256", checksumsBuf.Bytes()); err != nil {
		return err
	}

	return nil
}

// VerifyBundle reads and strictly verifies a tar.gz bundle offline.
func VerifyBundle(tarGzPath string) (*Manifest, error) {
	f, err := os.Open(tarGzPath)
	if err != nil {
		return nil, fmt.Errorf("failed to open bundle: %w", err)
	}
	defer f.Close()

	gr, err := gzip.NewReader(f)
	if err != nil {
		return nil, fmt.Errorf("invalid gzip stream: %w", err)
	}
	defer gr.Close()

	tr := tar.NewReader(gr)
	fileContents := make(map[string][]byte)
	var totalBytes int64

	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("tar reading error: %w", err)
		}

		// Security: prevent path traversal
		cleanName := filepath.Clean(hdr.Name)
		if strings.HasPrefix(cleanName, "..") || filepath.IsAbs(cleanName) {
			return nil, fmt.Errorf("security violation: path traversal detected in bundle file %q", hdr.Name)
		}

		if hdr.Size > MaxFileBytes {
			return nil, fmt.Errorf("file %q exceeds max allowed size of %d bytes", hdr.Name, MaxFileBytes)
		}

		totalBytes += hdr.Size
		if totalBytes > MaxArchiveBytes {
			return nil, fmt.Errorf("bundle extracted size exceeds %d bytes", MaxArchiveBytes)
		}

		data, err := io.ReadAll(tr)
		if err != nil {
			return nil, fmt.Errorf("failed to read entry %q: %w", hdr.Name, err)
		}
		fileContents[hdr.Name] = data
	}

	// Verify manifest presence
	manifestData, ok := fileContents["manifest.json"]
	if !ok {
		return nil, fmt.Errorf("missing manifest.json in bundle")
	}

	var manifest Manifest
	if err := json.Unmarshal(manifestData, &manifest); err != nil {
		return nil, fmt.Errorf("failed to decode manifest.json: %w", err)
	}

	if manifest.FormatVersion != BundleFormatVersion {
		return nil, fmt.Errorf("unsupported bundle format_version %q, expected %q", manifest.FormatVersion, BundleFormatVersion)
	}

	// Verify checksums
	for _, bf := range manifest.Files {
		content, exists := fileContents[bf.Path]
		if !exists {
			return nil, fmt.Errorf("declared file %q missing from bundle", bf.Path)
		}
		actualSHA := sha256.Sum256(content)
		actualHex := hex.EncodeToString(actualSHA[:])
		if actualHex != bf.SHA256 {
			return nil, fmt.Errorf("checksum mismatch for %q: declared %s, computed %s", bf.Path, bf.SHA256, actualHex)
		}
	}

	return &manifest, nil
}
