package clientupdate

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInspectReleaseArchives(t *testing.T) {
	for _, target := range []string{"linux-amd64", "windows-arm64"} {
		t.Run(target, func(t *testing.T) {
			binary := []byte("synthetic executable fixture")
			hash := sha256.Sum256(binary)
			parts := strings.Split(target, "-")
			for _, failure := range []string{"", "digest", "platform", "missing", "duplicate", "symlink", "traversal"} {
				t.Run(failure, func(t *testing.T) {
					manifest := Manifest{Version: "v2", OS: parts[0], Arch: parts[1], BinarySHA256: hex.EncodeToString(hash[:])}
					if failure == "digest" {
						manifest.BinarySHA256 = strings.Repeat("0", 64)
					}
					if failure == "platform" {
						manifest.Arch = "wrong"
					}
					raw, _ := json.Marshal(manifest)
					prefix := "agent-cli-" + target + "/"
					name := prefix + BinaryName(target)
					if failure == "traversal" {
						name = "../" + name
					}
					file := filepath.Join(t.TempDir(), "package")
					f, _ := os.Create(file)
					if strings.HasPrefix(target, "windows") {
						z := zip.NewWriter(f)
						write := func(name string, data []byte, link bool) {
							h := &zip.FileHeader{Name: name, Method: zip.Deflate}
							h.SetMode(0700)
							if link {
								h.SetMode(os.ModeSymlink | 0700)
							}
							w, _ := z.CreateHeader(h)
							w.Write(data)
						}
						write(name, binary, failure == "symlink")
						if failure != "missing" {
							write(prefix+ManifestName, raw, false)
						}
						if failure == "duplicate" {
							write(name, binary, false)
						}
						z.Close()
					} else {
						gz := gzip.NewWriter(f)
						tr := tar.NewWriter(gz)
						write := func(name string, data []byte, link bool) {
							h := &tar.Header{Name: name, Mode: 0700, Size: int64(len(data)), Typeflag: tar.TypeReg}
							if link {
								h.Typeflag = tar.TypeSymlink
								h.Size = 0
								h.Linkname = "/etc/passwd"
							}
							tr.WriteHeader(h)
							if !link {
								tr.Write(data)
							}
						}
						write(name, binary, failure == "symlink")
						if failure != "missing" {
							write(prefix+ManifestName, raw, false)
						}
						if failure == "duplicate" {
							write(name, binary, false)
						}
						tr.Close()
						gz.Close()
					}
					f.Close()
					var out bytes.Buffer
					release, err := Inspect(file, target, &out)
					if failure != "" {
						if err == nil {
							t.Fatal("accepted", failure)
						}
						return
					}
					if err != nil || release.Version != "v2" || release.Platform != parts[0]+"/"+parts[1] || !bytes.Equal(out.Bytes(), binary) {
						t.Fatalf("release=%+v err=%v", release, err)
					}
				})
			}
		})
	}
}
