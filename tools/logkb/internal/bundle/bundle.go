package bundle

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash"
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
	streamBufferBytes   = 64 * 1024               // 64 KiB
)

// MaxShardBytes controls the maximum uncompressed byte size of each JSONL shard inside a bundle.
var MaxShardBytes int64 = 256 * 1024 * 1024 // 256 MiB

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

type stagedShard struct {
	tarPath       string
	localTempPath string
	bytesWritten  int64
	sha256Hex     string
}

type shardWriter struct {
	tmpDir      string
	dirName     string
	filePrefix  string
	shardNum    int
	currentFile *os.File
	bufWriter   *bufio.Writer
	hasher      hash.Hash
	currentSize int64
	shards      []stagedShard
}

func newShardWriter(tmpDir, dirName, filePrefix string) (*shardWriter, error) {
	sw := &shardWriter{
		tmpDir:     tmpDir,
		dirName:    dirName,
		filePrefix: filePrefix,
	}
	if err := sw.openNextShard(); err != nil {
		return nil, err
	}
	return sw, nil
}

func (sw *shardWriter) openNextShard() error {
	sw.shardNum++
	name := fmt.Sprintf("%s-%06d.jsonl", sw.filePrefix, sw.shardNum)
	localPath := filepath.Join(sw.tmpDir, name)
	f, err := os.Create(localPath)
	if err != nil {
		return err
	}
	sw.currentFile = f
	sw.bufWriter = bufio.NewWriterSize(f, streamBufferBytes)
	sw.hasher = sha256.New()
	sw.currentSize = 0
	sw.shards = append(sw.shards, stagedShard{
		tarPath:       sw.dirName + "/" + name,
		localTempPath: localPath,
	})
	return nil
}

func (sw *shardWriter) closeCurrentShard() error {
	if sw.currentFile == nil {
		return nil
	}
	if err := sw.bufWriter.Flush(); err != nil {
		_ = sw.currentFile.Close()
		sw.currentFile = nil
		return err
	}
	if err := sw.currentFile.Close(); err != nil {
		sw.currentFile = nil
		return err
	}
	idx := len(sw.shards) - 1
	sw.shards[idx].bytesWritten = sw.currentSize
	sw.shards[idx].sha256Hex = hex.EncodeToString(sw.hasher.Sum(nil))
	sw.currentFile = nil
	sw.bufWriter = nil
	sw.hasher = nil
	return nil
}

func (sw *shardWriter) writeLine(line []byte) error {
	limit := MaxShardBytes
	if limit <= 0 {
		limit = 256 * 1024 * 1024
	}
	if sw.currentSize > 0 && sw.currentSize+int64(len(line)) > limit {
		if err := sw.closeCurrentShard(); err != nil {
			return err
		}
		if err := sw.openNextShard(); err != nil {
			return err
		}
	}
	if _, err := sw.bufWriter.Write(line); err != nil {
		return err
	}
	_, _ = sw.hasher.Write(line)
	sw.currentSize += int64(len(line))
	return nil
}

// CreateBundle builds a valid logkb.bundle/v1 tar.gz archive from in-memory slices.
func CreateBundle(outputPath string, manifest *Manifest, cards []card.KnowledgeCard, points []VectorPoint) error {
	return createBundleWithEmitters(outputPath, manifest, func(emitCard func(card.KnowledgeCard) error, emitPoint func(VectorPoint) error) error {
		for _, c := range cards {
			if err := emitCard(c); err != nil {
				return err
			}
		}
		for _, p := range points {
			if err := emitPoint(p); err != nil {
				return err
			}
		}
		return nil
	})
}

// CreateBundleStream builds a sharded logkb.bundle/v1 tar.gz archive by streaming cards and vector points
// through temporary JSONL shards without retaining all serialized payloads in memory.
func CreateBundleStream(outputPath string, manifest *Manifest, iterate func(emit func(card.KnowledgeCard, VectorPoint) error) error) error {
	return createBundleWithEmitters(outputPath, manifest, func(emitCard func(card.KnowledgeCard) error, emitPoint func(VectorPoint) error) error {
		return iterate(func(c card.KnowledgeCard, pt VectorPoint) error {
			if err := emitCard(c); err != nil {
				return err
			}
			return emitPoint(pt)
		})
	})
}

func createBundleWithEmitters(outputPath string, manifest *Manifest, run func(emitCard func(card.KnowledgeCard) error, emitPoint func(VectorPoint) error) error) error {
	tmpDir, err := os.MkdirTemp("", "logkb-bundle-*")
	if err != nil {
		return fmt.Errorf("failed to create staging dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	cardWriter, err := newShardWriter(tmpDir, "cards", "cards")
	if err != nil {
		return err
	}
	defer func() { _ = cardWriter.closeCurrentShard() }()

	vectorWriter, err := newShardWriter(tmpDir, "vectors", "vectors")
	if err != nil {
		return err
	}
	defer func() { _ = vectorWriter.closeCurrentShard() }()

	cardCount := 0
	pointCount := 0

	emitCard := func(c card.KnowledgeCard) error {
		raw, mErr := json.Marshal(c)
		if mErr != nil {
			return mErr
		}
		raw = append(raw, '\n')
		if wErr := cardWriter.writeLine(raw); wErr != nil {
			return wErr
		}
		cardCount++
		return nil
	}

	emitPoint := func(pt VectorPoint) error {
		raw, mErr := json.Marshal(pt)
		if mErr != nil {
			return mErr
		}
		raw = append(raw, '\n')
		if wErr := vectorWriter.writeLine(raw); wErr != nil {
			return wErr
		}
		pointCount++
		return nil
	}

	if err := run(emitCard, emitPoint); err != nil {
		return err
	}

	if err := cardWriter.closeCurrentShard(); err != nil {
		return err
	}
	if err := vectorWriter.closeCurrentShard(); err != nil {
		return err
	}

	manifest.CardCount = cardCount
	manifest.PointCount = pointCount
	for _, s := range cardWriter.shards {
		manifest.Files = append(manifest.Files, BundleFile{
			Path:   s.tarPath,
			Bytes:  s.bytesWritten,
			SHA256: s.sha256Hex,
		})
	}
	for _, s := range vectorWriter.shards {
		manifest.Files = append(manifest.Files, BundleFile{
			Path:   s.tarPath,
			Bytes:  s.bytesWritten,
			SHA256: s.sha256Hex,
		})
	}

	manifestJSON, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	manifestSHA := sha256.Sum256(manifestJSON)

	var checksumsBuf bytes.Buffer
	checksumsBuf.WriteString(fmt.Sprintf("%s  manifest.json\n", hex.EncodeToString(manifestSHA[:])))
	for _, bf := range manifest.Files {
		checksumsBuf.WriteString(fmt.Sprintf("%s  %s\n", bf.SHA256, bf.Path))
	}

	f, err := os.Create(outputPath)
	if err != nil {
		return err
	}

	gw := gzip.NewWriter(f)
	tw := tar.NewWriter(gw)
	cleanupOnErr := func() {
		_ = tw.Close()
		_ = gw.Close()
		_ = f.Close()
	}

	writeBytesToTar := func(name string, content []byte) error {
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

	copyBuf := make([]byte, streamBufferBytes)
	writeShardToTar := func(s stagedShard) error {
		hdr := &tar.Header{
			Name:     s.tarPath,
			Mode:     0644,
			Size:     s.bytesWritten,
			ModTime:  time.Now().UTC(),
			Typeflag: tar.TypeReg,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		sf, err := os.Open(s.localTempPath)
		if err != nil {
			return err
		}
		defer sf.Close()
		_, err = io.CopyBuffer(tw, sf, copyBuf)
		return err
	}

	if err := writeBytesToTar("manifest.json", manifestJSON); err != nil {
		cleanupOnErr()
		return err
	}
	for _, s := range cardWriter.shards {
		if err := writeShardToTar(s); err != nil {
			cleanupOnErr()
			return err
		}
	}
	for _, s := range vectorWriter.shards {
		if err := writeShardToTar(s); err != nil {
			cleanupOnErr()
			return err
		}
	}
	if err := writeBytesToTar("checksums.sha256", checksumsBuf.Bytes()); err != nil {
		cleanupOnErr()
		return err
	}

	if err := tw.Close(); err != nil {
		_ = gw.Close()
		_ = f.Close()
		return err
	}
	if err := gw.Close(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// VerifyBundle reads and strictly verifies a tar.gz bundle offline using streaming SHA256 hashing.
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
	var manifestData []byte
	fileHashes := make(map[string]string)
	var totalBytes int64
	copyBuf := make([]byte, streamBufferBytes)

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

		if cleanName == "manifest.json" {
			data, rErr := io.ReadAll(io.LimitReader(tr, MaxFileBytes+1))
			if rErr != nil {
				return nil, fmt.Errorf("failed to read entry %q: %w", hdr.Name, rErr)
			}
			if int64(len(data)) > MaxFileBytes {
				return nil, fmt.Errorf("file %q exceeds max allowed size of %d bytes", hdr.Name, MaxFileBytes)
			}
			totalBytes += int64(len(data))
			if totalBytes > MaxArchiveBytes {
				return nil, fmt.Errorf("bundle extracted size exceeds %d bytes", MaxArchiveBytes)
			}
			manifestData = data
			continue
		}

		h := sha256.New()
		n, cErr := io.CopyBuffer(h, io.LimitReader(tr, MaxFileBytes+1), copyBuf)
		if cErr != nil {
			return nil, fmt.Errorf("failed to hash entry %q: %w", hdr.Name, cErr)
		}
		if n > MaxFileBytes {
			return nil, fmt.Errorf("file %q exceeds max allowed size of %d bytes", hdr.Name, MaxFileBytes)
		}
		totalBytes += n
		if totalBytes > MaxArchiveBytes {
			return nil, fmt.Errorf("bundle extracted size exceeds %d bytes", MaxArchiveBytes)
		}
		fileHashes[hdr.Name] = hex.EncodeToString(h.Sum(nil))
	}

	if len(manifestData) == 0 {
		return nil, fmt.Errorf("missing manifest.json in bundle")
	}

	var manifest Manifest
	if err := json.Unmarshal(manifestData, &manifest); err != nil {
		return nil, fmt.Errorf("failed to decode manifest.json: %w", err)
	}

	if manifest.FormatVersion != BundleFormatVersion {
		return nil, fmt.Errorf("unsupported bundle format_version %q, expected %q", manifest.FormatVersion, BundleFormatVersion)
	}

	for _, bf := range manifest.Files {
		actualHex, exists := fileHashes[bf.Path]
		if !exists {
			return nil, fmt.Errorf("declared file %q missing from bundle", bf.Path)
		}
		if actualHex != bf.SHA256 {
			return nil, fmt.Errorf("checksum mismatch for %q: declared %s, computed %s", bf.Path, bf.SHA256, actualHex)
		}
	}

	return &manifest, nil
}
