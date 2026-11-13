package embeddingruntime

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// ModelInspectResult 保存 HuggingFace 模型目录校验与元数据提取结果
type ModelInspectResult struct {
	ResolvedDir            string `json:"resolved_dir"`
	SizeBytes              int64  `json:"size_bytes"`
	SHA256                 string `json:"sha256"`
	Dimensions             int    `json:"dimensions"`
	MaxSequenceLength      int    `json:"max_sequence_length"`
	ModelType              string `json:"model_type"`
	RecommendedQueryPrefix string `json:"recommended_query_prefix,omitempty"`
}

// InspectAndValidateModelDir 校验 HuggingFace 模型目录完整性并提取维度与上下文长度。
// 如果目录内只有一个子目录（例如打包压缩包解压后产生的顶层目录），会自动下探一层。
func InspectAndValidateModelDir(dir string) (*ModelInspectResult, error) {
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return nil, fmt.Errorf("模型目录不存在或不可访问: %s", dir)
	}

	resolved := resolveSingleSubdirIfNeeded(dir)

	configPath := filepath.Join(resolved, "config.json")
	cfgRaw, err := os.ReadFile(configPath)
	if err != nil {
		return nil, fmt.Errorf("缺少必需的 HuggingFace 配置文件 config.json: %w", err)
	}

	var hfCfg struct {
		HiddenSize            int      `json:"hidden_size"`
		Dim                   int      `json:"dim"`
		MaxPositionEmbeddings int      `json:"max_position_embeddings"`
		ModelType             string   `json:"model_type"`
		Architectures         []string `json:"architectures"`
	}
	if err := json.Unmarshal(cfgRaw, &hfCfg); err != nil {
		return nil, fmt.Errorf("config.json 格式非法: %w", err)
	}

	dims := hfCfg.HiddenSize
	if dims <= 0 {
		dims = hfCfg.Dim
	}
	if dims <= 0 {
		return nil, fmt.Errorf("无法从 config.json 提取有效的向量维度 (hidden_size/dim)")
	}

	// 检查分词器文件
	if !fileExists(filepath.Join(resolved, "tokenizer.json")) &&
		!fileExists(filepath.Join(resolved, "tokenizer_config.json")) &&
		!fileExists(filepath.Join(resolved, "vocab.txt")) {
		return nil, fmt.Errorf("缺少分词器文件 (tokenizer.json / tokenizer_config.json / vocab.txt)")
	}

	// 检查权重文件
	if !hasModelWeights(resolved) {
		return nil, fmt.Errorf("缺少模型权重文件 (model.safetensors / pytorch_model.bin / *.onnx)")
	}

	sizeBytes, shaHex, err := computeDirFingerprint(resolved)
	if err != nil {
		return nil, fmt.Errorf("计算模型目录校验和失败: %w", err)
	}

	maxSeq := hfCfg.MaxPositionEmbeddings
	if maxSeq <= 0 {
		maxSeq = 512
	}

	prefix := ""
	lowerDir := strings.ToLower(resolved)
	if strings.Contains(lowerDir, "bge-") && !strings.Contains(lowerDir, "bge-m3") {
		if strings.Contains(lowerDir, "-zh") {
			prefix = "为这个句子生成表示以用于检索相关文章："
		} else {
			prefix = "Represent this sentence for searching relevant passages: "
		}
	} else if strings.Contains(lowerDir, "e5-") {
		prefix = "query: "
	}

	return &ModelInspectResult{
		ResolvedDir:            resolved,
		SizeBytes:              sizeBytes,
		SHA256:                 shaHex,
		Dimensions:             dims,
		MaxSequenceLength:      maxSeq,
		ModelType:              hfCfg.ModelType,
		RecommendedQueryPrefix: prefix,
	}, nil
}

// ExtractModelArchive 安全解压 .tar.gz / .tgz / .zip 模型压缩包到目标目录（防 ZipSlip/TarSlip）
func ExtractModelArchive(archivePath, destDir string) error {
	if err := os.MkdirAll(destDir, 0755); err != nil {
		return err
	}
	lower := strings.ToLower(archivePath)
	switch {
	case strings.HasSuffix(lower, ".tar.gz") || strings.HasSuffix(lower, ".tgz"):
		return extractTarGzSecure(archivePath, destDir)
	case strings.HasSuffix(lower, ".zip"):
		return extractZipSecure(archivePath, destDir)
	default:
		return fmt.Errorf("不支持的模型压缩格式，仅支持 .tar.gz / .tgz / .zip")
	}
}

func extractTarGzSecure(archivePath, destDir string) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer f.Close()

	gr, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer gr.Close()

	tr := tar.NewReader(gr)
	cleanDest := filepath.Clean(destDir)

	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		target := filepath.Join(cleanDest, hdr.Name)
		if !strings.HasPrefix(filepath.Clean(target), cleanDest+string(os.PathSeparator)) && filepath.Clean(target) != cleanDest {
			return fmt.Errorf("检测到非法路径穿越条目: %s", hdr.Name)
		}

		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
				return err
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
			if err != nil {
				return err
			}
			if _, err := io.Copy(out, tr); err != nil {
				_ = out.Close()
				return err
			}
			_ = out.Close()
		}
	}
	return nil
}

func extractZipSecure(archivePath, destDir string) error {
	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		return err
	}
	defer zr.Close()

	cleanDest := filepath.Clean(destDir)
	for _, f := range zr.File {
		target := filepath.Join(cleanDest, f.Name)
		if !strings.HasPrefix(filepath.Clean(target), cleanDest+string(os.PathSeparator)) && filepath.Clean(target) != cleanDest {
			return fmt.Errorf("检测到非法路径穿越条目: %s", f.Name)
		}
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0755); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
			return err
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
		if err != nil {
			_ = rc.Close()
			return err
		}
		if _, err := io.Copy(out, rc); err != nil {
			_ = out.Close()
			_ = rc.Close()
			return err
		}
		_ = out.Close()
		_ = rc.Close()
	}
	return nil
}

// PackModelDirTarGz 将已校验的本地模型目录打包为 .tar.gz 流写入 writer，用于分发到 Worker 节点
func PackModelDirTarGz(modelDir string, w io.Writer) error {
	gw := gzip.NewWriter(w)
	defer gw.Close()
	tw := tar.NewWriter(gw)
	defer tw.Close()

	cleanRoot := filepath.Clean(modelDir)
	return filepath.Walk(cleanRoot, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(cleanRoot, path)
		if err != nil || rel == "." {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil
		}
		hdr, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		hdr.Name = filepath.ToSlash(rel)
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.Copy(tw, f)
		return err
	})
}

func resolveSingleSubdirIfNeeded(dir string) string {
	if fileExists(filepath.Join(dir, "config.json")) {
		return dir
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return dir
	}
	var subdirs []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") || e.Name() == "__MACOSX" {
			continue
		}
		if e.IsDir() {
			subdirs = append(subdirs, filepath.Join(dir, e.Name()))
		} else {
			return dir
		}
	}
	if len(subdirs) == 1 && fileExists(filepath.Join(subdirs[0], "config.json")) {
		return subdirs[0]
	}
	return dir
}

func hasModelWeights(dir string) bool {
	weightFiles := []string{
		"model.safetensors",
		"pytorch_model.bin",
		"model.safetensors.index.json",
		"pytorch_model.bin.index.json",
		"model.onnx",
	}
	for _, wf := range weightFiles {
		if fileExists(filepath.Join(dir, wf)) {
			return true
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		lower := strings.ToLower(e.Name())
		if strings.HasSuffix(lower, ".safetensors") || strings.HasSuffix(lower, ".bin") || strings.HasSuffix(lower, ".onnx") {
			return true
		}
	}
	return false
}

func computeDirFingerprint(dir string) (int64, string, error) {
	var totalSize int64
	h := sha256.New()
	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return nil
		}
		rel, _ := filepath.Rel(dir, path)
		totalSize += info.Size()
		_, _ = fmt.Fprintf(h, "%s:%d;", filepath.ToSlash(rel), info.Size())
		// 对关键配置文件做完整内容哈希，超大权重文件结合大小+文件名+首尾块采样哈希（兼顾秒级性能）
		if info.Size() <= 4*1024*1024 {
			if f, oErr := os.Open(path); oErr == nil {
				_, _ = io.Copy(h, f)
				_ = f.Close()
			}
		} else if f, oErr := os.Open(path); oErr == nil {
			buf := make([]byte, 64*1024)
			if n, rErr := f.Read(buf); rErr == nil || rErr == io.EOF {
				h.Write(buf[:n])
			}
			_, _ = f.Seek(-64*1024, io.SeekEnd)
			if n, rErr := f.Read(buf); rErr == nil || rErr == io.EOF {
				h.Write(buf[:n])
			}
			_ = f.Close()
		}
		return nil
	})
	return totalSize, hex.EncodeToString(h.Sum(nil)), err
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}
