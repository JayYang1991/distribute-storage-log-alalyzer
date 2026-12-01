// Package clientupdate validates portable upgrade archives without extracting arbitrary paths.
package clientupdate

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"

	"dist-log-analyzer/internal/model"
)

const MaxPackageSize int64 = 256 << 20
const MaxBinarySize int64 = 256 << 20
const ManifestName = "agent-cli-release.json"

type Manifest struct {
	Version      string `json:"version"`
	OS           string `json:"os"`
	Arch         string `json:"arch"`
	BinarySHA256 string `json:"binary_sha256"`
}

func ValidTarget(target string) bool {
	switch target {
	case "linux-amd64", "linux-arm64", "windows-amd64", "windows-arm64":
		return true
	}
	return false
}
func BinaryName(target string) string {
	if strings.HasPrefix(target, "windows-") {
		return "agent-cli.exe"
	}
	return "agent-cli"
}
func Digest(filename string) (string, int64, error) {
	f, err := os.Open(filename)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, MaxPackageSize+1))
	if n > MaxPackageSize {
		return "", 0, errors.New("upgrade package too large")
	}
	return hex.EncodeToString(h.Sum(nil)), n, err
}

// Inspect validates manifest and binary digest. Only the binary is written to dst.
func Inspect(filename, target string, dst io.Writer) (model.ClientRelease, error) {
	var release model.ClientRelease
	if !ValidTarget(target) {
		return release, errors.New("unsupported upgrade platform")
	}
	digest, size, err := Digest(filename)
	if err != nil {
		return release, err
	}
	prefix := "agent-cli-" + target + "/"
	var manifest Manifest
	var manifestSeen, binarySeen bool
	var binaryDigest string
	read := func(name string, regular bool, size int64, reader io.Reader) error {
		name = strings.TrimPrefix(name, "./")
		if name != prefix+ManifestName && name != prefix+BinaryName(target) {
			return nil
		}
		if !regular || size < 1 {
			return errors.New("invalid upgrade entry")
		}
		if path.Base(name) == ManifestName {
			if manifestSeen || size > 4096 {
				return errors.New("invalid upgrade manifest")
			}
			manifestSeen = true
			d := json.NewDecoder(io.LimitReader(reader, 4097))
			d.DisallowUnknownFields()
			if err := d.Decode(&manifest); err != nil {
				return err
			}
			if d.Decode(&struct{}{}) != io.EOF {
				return errors.New("extra manifest data")
			}
			return nil
		}
		if binarySeen || size > MaxBinarySize {
			return errors.New("invalid upgrade binary")
		}
		binarySeen = true
		h := sha256.New()
		output := io.Writer(h)
		if dst != nil {
			output = io.MultiWriter(h, dst)
		}
		n, err := io.Copy(output, io.LimitReader(reader, MaxBinarySize+1))
		if err != nil {
			return err
		}
		if n != size || n > MaxBinarySize {
			return errors.New("invalid binary size")
		}
		binaryDigest = hex.EncodeToString(h.Sum(nil))
		return nil
	}
	if strings.HasPrefix(target, "windows-") {
		z, err := zip.OpenReader(filename)
		if err != nil {
			return release, err
		}
		defer z.Close()
		if len(z.File) > 256 {
			return release, errors.New("too many archive entries")
		}
		for _, entry := range z.File {
			if entry.UncompressedSize64 > uint64(MaxBinarySize) {
				return release, errors.New("oversized archive entry")
			}
			f, err := entry.Open()
			if err != nil {
				return release, err
			}
			err = read(entry.Name, entry.Mode().IsRegular(), int64(entry.UncompressedSize64), f)
			f.Close()
			if err != nil {
				return release, err
			}
		}
	} else {
		f, err := os.Open(filename)
		if err != nil {
			return release, err
		}
		defer f.Close()
		gz, err := gzip.NewReader(f)
		if err != nil {
			return release, err
		}
		defer gz.Close()
		tr := tar.NewReader(io.LimitReader(gz, MaxPackageSize*2))
		count := 0
		for {
			header, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				return release, err
			}
			count++
			if count > 256 || header.Size > MaxBinarySize {
				return release, errors.New("oversized archive")
			}
			if err = read(header.Name, header.Typeflag == tar.TypeReg, header.Size, tr); err != nil {
				return release, err
			}
		}
	}
	if !manifestSeen || !binarySeen || manifest.Version == "" || len(manifest.Version) > 80 || strings.ContainsAny(manifest.Version, "\r\n\t ") || manifest.OS+"-"+manifest.Arch != target || binaryDigest != manifest.BinarySHA256 {
		return release, fmt.Errorf("missing or mismatched upgrade manifest/binary")
	}
	ext := ".tar.gz"
	if manifest.OS == "windows" {
		ext = ".zip"
	}
	return model.ClientRelease{Version: manifest.Version, Platform: manifest.OS + "/" + manifest.Arch, SHA256: digest, Size: size, Filename: "agent-cli-" + target + ext}, nil
}

const MaxManagedScriptSize int64 = 256 << 10

func managedScriptNames(target string) map[string]bool {
	switch {
	case strings.HasPrefix(target, "windows-"):
		return map[string]bool{
			"start.bat":                     true,
			"stop.bat":                      true,
			"status.bat":                    true,
			"run.bat":                       true,
			"install-windows-service.ps1":   true,
			"uninstall-windows-service.ps1": true,
		}
	case strings.HasPrefix(target, "linux-"):
		return map[string]bool{
			"start.sh":          true,
			"stop.sh":           true,
			"status.sh":         true,
			"run.sh":            true,
			"agent-cli.service": true,
		}
	default:
		return nil
	}
}

// ExtractManagedScripts extracts only allowlisted wrapper/service scripts from a
// verified release archive without touching config files or unknown paths.
func ExtractManagedScripts(filename, target string) (map[string][]byte, error) {
	if !ValidTarget(target) {
		return nil, errors.New("unsupported upgrade platform")
	}
	allowed := managedScriptNames(target)
	if len(allowed) == 0 {
		return nil, nil
	}
	prefix := "agent-cli-" + target + "/"
	out := make(map[string][]byte)

	collect := func(name string, regular bool, size int64, reader io.Reader) error {
		name = strings.TrimPrefix(name, "./")
		if !strings.HasPrefix(name, prefix) {
			return nil
		}
		base := strings.TrimPrefix(name, prefix)
		if strings.Contains(base, "/") || !allowed[base] {
			return nil
		}
		if !regular || size < 0 || size > MaxManagedScriptSize {
			return nil
		}
		if _, exists := out[base]; exists {
			return fmt.Errorf("duplicate managed script entry: %s", base)
		}
		data, err := io.ReadAll(io.LimitReader(reader, MaxManagedScriptSize+1))
		if err != nil {
			return err
		}
		if int64(len(data)) > MaxManagedScriptSize {
			return fmt.Errorf("managed script too large: %s", base)
		}
		out[base] = data
		return nil
	}

	if strings.HasPrefix(target, "windows-") {
		z, err := zip.OpenReader(filename)
		if err != nil {
			return nil, err
		}
		defer z.Close()
		if len(z.File) > 256 {
			return nil, errors.New("too many archive entries")
		}
		for _, entry := range z.File {
			f, err := entry.Open()
			if err != nil {
				return nil, err
			}
			err = collect(entry.Name, entry.Mode().IsRegular(), int64(entry.UncompressedSize64), f)
			f.Close()
			if err != nil {
				return nil, err
			}
		}
		return out, nil
	}

	f, err := os.Open(filename)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	defer gz.Close()
	tr := tar.NewReader(io.LimitReader(gz, MaxPackageSize*2))
	count := 0
	for {
		header, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		count++
		if count > 256 {
			return nil, errors.New("oversized archive")
		}
		if err = collect(header.Name, header.Typeflag == tar.TypeReg, header.Size, tr); err != nil {
			return nil, err
		}
	}
	return out, nil
}
