package sandbox

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
)

// ImageArchiveMeta summarizes validated metadata parsed from a docker save archive.
type ImageArchiveMeta struct {
	RepoTag string
	Config  string
	Arch    string
	IsGzip  bool
	IsOCI   bool
}

// NormalizeArch converts Docker/uname architecture strings to Go/OCI canonical names.
func NormalizeArch(arch string) string {
	switch strings.ToLower(strings.TrimSpace(arch)) {
	case "x86_64", "amd64", "x64":
		return "amd64"
	case "aarch64", "arm64":
		return "arm64"
	case "armv7l", "arm":
		return "arm"
	default:
		return strings.ToLower(strings.TrimSpace(arch))
	}
}

func isUnsafeTarPath(name string) bool {
	if name == "" {
		return false
	}
	if strings.HasPrefix(name, "/") || strings.HasPrefix(name, "\\") {
		return true
	}
	clean := strings.ReplaceAll(name, "\\", "/")
	for _, part := range strings.Split(clean, "/") {
		if part == ".." {
			return true
		}
	}
	return false
}

// InspectDockerImageArchive validates a .tar / .tar.gz / .tgz archive exported by
// `docker save` without extracting it to disk.
func InspectDockerImageArchive(archivePath string) (ImageArchiveMeta, error) {
	f, err := os.Open(archivePath)
	if err != nil {
		return ImageArchiveMeta{}, err
	}
	defer f.Close()

	br := bufio.NewReader(f)
	magic, _ := br.Peek(2)
	var r io.Reader = br
	meta := ImageArchiveMeta{}
	if len(magic) == 2 && magic[0] == 0x1f && magic[1] == 0x8b {
		gz, err := gzip.NewReader(br)
		if err != nil {
			return ImageArchiveMeta{}, fmt.Errorf("invalid gzip archive: %w", err)
		}
		defer gz.Close()
		r = gz
		meta.IsGzip = true
	}

	tr := tar.NewReader(r)
	var manifestBytes []byte
	var hasOCILayout bool
	configPayloads := make(map[string][]byte)
	const maxMetaBytes = 4 << 20 // 4 MiB safety cap for JSON metadata

	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return ImageArchiveMeta{}, fmt.Errorf("invalid tar archive: %w", err)
		}
		if isUnsafeTarPath(hdr.Name) {
			return ImageArchiveMeta{}, fmt.Errorf("unsafe archive entry path: %s", hdr.Name)
		}
		cleanName := strings.TrimPrefix(path.Clean(strings.ReplaceAll(hdr.Name, "\\", "/")), "./")
		switch cleanName {
		case "manifest.json":
			if hdr.Size > maxMetaBytes {
				return ImageArchiveMeta{}, errors.New("manifest.json exceeds size limit")
			}
			data, err := io.ReadAll(io.LimitReader(tr, maxMetaBytes+1))
			if err != nil {
				return ImageArchiveMeta{}, err
			}
			if int64(len(data)) > maxMetaBytes {
				return ImageArchiveMeta{}, errors.New("manifest.json exceeds size limit")
			}
			manifestBytes = data
		case "oci-layout":
			hasOCILayout = true
		default:
			if strings.HasSuffix(cleanName, ".json") && hdr.Size > 0 && hdr.Size <= maxMetaBytes {
				// Keep small top-level JSON config blobs in memory to parse Architecture.
				if !strings.Contains(cleanName, "/") || strings.HasPrefix(cleanName, "blobs/sha256/") {
					if data, err := io.ReadAll(io.LimitReader(tr, maxMetaBytes)); err == nil {
						configPayloads[cleanName] = data
					}
				}
			}
		}
	}

	if len(manifestBytes) > 0 {
		var manifests []struct {
			Config   string   `json:"Config"`
			RepoTags []string `json:"RepoTags"`
		}
		if err := json.Unmarshal(manifestBytes, &manifests); err != nil {
			return ImageArchiveMeta{}, fmt.Errorf("invalid manifest.json: %w", err)
		}
		if len(manifests) == 0 {
			return ImageArchiveMeta{}, errors.New("manifest.json contains no images")
		}
		m := manifests[0]
		meta.Config = strings.TrimPrefix(path.Clean(m.Config), "./")
		if len(m.RepoTags) > 0 {
			meta.RepoTag = strings.TrimSpace(m.RepoTags[0])
		}
		if cfgData, ok := configPayloads[meta.Config]; ok {
			var cfg struct {
				Architecture string `json:"architecture"`
			}
			if json.Unmarshal(cfgData, &cfg) == nil && cfg.Architecture != "" {
				meta.Arch = NormalizeArch(cfg.Architecture)
			}
		}
		return meta, nil
	}

	if hasOCILayout {
		meta.IsOCI = true
		return meta, nil
	}
	return ImageArchiveMeta{}, errors.New("archive is not a valid docker save image (missing manifest.json or oci-layout)")
}
