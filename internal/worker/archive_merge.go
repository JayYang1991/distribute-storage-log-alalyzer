package worker

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// MergeArchives 接收多个压缩包路径，将每个压缩包执行 1 层单次解包后，
// 合并其内部文件与目录树，并按照目标文件 destArchivePath 的命名与格式重新打包为一个完整归档文件。
func MergeArchives(archivePaths []string, destArchivePath string) error {
	if len(archivePaths) == 0 {
		return fmt.Errorf("未指定待合并的归档包列表")
	}
	if len(archivePaths) == 1 {
		// 单文件无需合并，若源与目标路径不同则直接复制
		if archivePaths[0] == destArchivePath {
			return nil
		}
		return copyFile(archivePaths[0], destArchivePath, nil)
	}

	// 1. 创建私有临时工作目录
	workDir, err := os.MkdirTemp("", "archive-merge-*")
	if err != nil {
		return fmt.Errorf("创建合并临时空间失败: %w", err)
	}
	defer func() {
		_ = os.RemoveAll(workDir)
	}()

	stagingDir := filepath.Join(workDir, "staging")
	if err := os.MkdirAll(stagingDir, 0755); err != nil {
		return fmt.Errorf("创建合并输出目录失败: %w", err)
	}

	// 2. 依次对每个归档包执行 1 层解包并合并至 stagingDir
	for idx, arcPath := range archivePaths {
		partDir := filepath.Join(workDir, fmt.Sprintf("part_%d", idx))
		if err := os.MkdirAll(partDir, 0755); err != nil {
			return fmt.Errorf("创建分卷临时目录失败: %w", err)
		}

		if err := ExtractOneArchive(arcPath, partDir); err != nil {
			return fmt.Errorf("解压归档包 [%s] 失败: %w", filepath.Base(arcPath), err)
		}

		// 将当前分卷的内容合并入 stagingDir
		if err := mergeDirContentsWithDisambiguation(partDir, stagingDir, filepath.Base(arcPath), idx); err != nil {
			return fmt.Errorf("合并归档包 [%s] 目录树失败: %w", filepath.Base(arcPath), err)
		}
	}

	// 3. 确保目标文件所在父目录存在
	if err := os.MkdirAll(filepath.Dir(destArchivePath), 0755); err != nil {
		return fmt.Errorf("创建目标目录失败: %w", err)
	}

	// 4. 根据目标文件后缀格式重新压缩打包
	lower := strings.ToLower(destArchivePath)
	if strings.HasSuffix(lower, ".zip") {
		return compressDirToZip(stagingDir, destArchivePath)
	} else if strings.HasSuffix(lower, ".tar") {
		return compressDirToTar(stagingDir, destArchivePath, false)
	}
	// 默认为 .tar.gz / .tgz 或其它扩展名，统一采用 tar.gz 格式打包
	return compressDirToTar(stagingDir, destArchivePath, true)
}

// mergeDirContentsWithDisambiguation 将 srcDir 中的所有文件及目录结构递归移入/合并至 dstDir。
// 若出现同名文件，自动追加源包名称消歧，确保多个包内的同名日志不会发生覆盖丢失。
func mergeDirContentsWithDisambiguation(srcDir, dstDir, arcFilename string, partIdx int) error {
	arcBase := filepath.Base(arcFilename)
	// 清理常见压缩后缀
	for _, ext := range []string{".tar.gz", ".tgz", ".tar.bz2", ".tbz2", ".tar.xz", ".txz", ".tar", ".zip", ".7z", ".rar", ".gz", ".bz2", ".xz", ".zst", ".lz4"} {
		if strings.HasSuffix(strings.ToLower(arcBase), ext) {
			arcBase = arcBase[:len(arcBase)-len(ext)]
			break
		}
	}
	if arcBase == "" {
		arcBase = fmt.Sprintf("part%d", partIdx+1)
	}

	return filepath.Walk(srcDir, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == srcDir {
			return nil
		}

		rel, err := filepath.Rel(srcDir, path)
		if err != nil {
			return err
		}

		targetPath := filepath.Join(dstDir, rel)
		if info.IsDir() {
			return os.MkdirAll(targetPath, 0755)
		}

		// 确保目标所在目录已创建
		if err := os.MkdirAll(filepath.Dir(targetPath), 0755); err != nil {
			return err
		}

		// 检查目标文件是否已存在
		if _, err := os.Lstat(targetPath); err == nil {
			// 同路径存在同名文件，执行消歧重命名
			dir := filepath.Dir(targetPath)
			ext := filepath.Ext(rel)
			baseName := strings.TrimSuffix(filepath.Base(rel), ext)
			disambiguated := fmt.Sprintf("%s_%s%s", baseName, arcBase, ext)
			targetPath = filepath.Join(dir, disambiguated)

			// 如果消歧后依然冲突，循环追加数字序号
			counter := 1
			for {
				if _, err := os.Lstat(targetPath); os.IsNotExist(err) {
					break
				}
				counter++
				targetPath = filepath.Join(dir, fmt.Sprintf("%s_%s_%d%s", baseName, arcBase, counter, ext))
			}
		}

		// 优先尝试原子性重命名移动
		if err := os.Rename(path, targetPath); err == nil {
			return nil
		}
		// 跨设备移动失败时降级为复制
		if err := copyFile(path, targetPath, nil); err != nil {
			return err
		}
		return os.Remove(path)
	})
}

// compressDirToZip 将 srcDir 目录下所有文件打为 zip 格式
func compressDirToZip(srcDir, destFile string) error {
	out, err := os.Create(destFile)
	if err != nil {
		return err
	}
	defer out.Close()

	bw := bufio.NewWriterSize(out, 1024*1024)
	zw := zip.NewWriter(bw)

	err = filepath.Walk(srcDir, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(srcDir, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		relSlash := filepath.ToSlash(rel)

		if info.IsDir() {
			_, err = zw.Create(relSlash + "/")
			return err
		}

		header, err := zip.FileInfoHeader(info)
		if err != nil {
			return err
		}
		header.Name = relSlash
		header.Method = zip.Deflate

		w, err := zw.CreateHeader(header)
		if err != nil {
			return err
		}

		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()

		_, err = io.Copy(w, f)
		return err
	})
	if err != nil {
		_ = zw.Close()
		return err
	}

	if err := zw.Close(); err != nil {
		return err
	}
	return bw.Flush()
}

// compressDirToTar 将 srcDir 目录下所有文件打为 tar 或 tar.gz 格式
func compressDirToTar(srcDir, destFile string, useGzip bool) error {
	out, err := os.Create(destFile)
	if err != nil {
		return err
	}
	defer out.Close()

	bw := bufio.NewWriterSize(out, 1024*1024)
	var tw *tar.Writer
	var gw *gzip.Writer

	if useGzip {
		gw = gzip.NewWriter(bw)
		tw = tar.NewWriter(gw)
	} else {
		tw = tar.NewWriter(bw)
	}

	err = filepath.Walk(srcDir, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(srcDir, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		relSlash := filepath.ToSlash(rel)

		header, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		header.Name = relSlash
		if info.IsDir() {
			header.Name += "/"
		}

		if err := tw.WriteHeader(header); err != nil {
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
	if err != nil {
		if gw != nil {
			_ = gw.Close()
		}
		_ = tw.Close()
		return err
	}

	if err := tw.Close(); err != nil {
		return err
	}
	if gw != nil {
		if err := gw.Close(); err != nil {
			return err
		}
	}
	return bw.Flush()
}
