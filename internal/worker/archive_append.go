package worker

import (
	"dist-log-analyzer/internal/model"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type fileStatSnapshot struct {
	Size        int64
	ModTimeNano int64
}

type AppendMergeResult struct {
	AllFiles     []*model.LogFileItem
	TotalLines   int64
	AddedFiles   int
	AddedLines   int64
	ChangedPaths []string
}

func snapshotDirFiles(dir string) map[string]fileStatSnapshot {
	snap := make(map[string]fileStatSnapshot)
	_ = filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info == nil || info.IsDir() {
			return nil
		}
		if model.IsInternalIndexFile(info.Name()) {
			return nil
		}
		rel, rErr := filepath.Rel(dir, path)
		if rErr != nil {
			return nil
		}
		if model.IsChatContextMedia(rel) {
			return nil
		}
		snap[filepath.ToSlash(rel)] = fileStatSnapshot{
			Size:        info.Size(),
			ModTimeNano: info.ModTime().UnixNano(),
		}
		return nil
	})
	return snap
}

func removeStaleIndexFiles(fullPath string) {
	for _, suffix := range []string{".lidx", ".bidx", ".lidx.tmp", ".bidx.tmp"} {
		_ = os.Remove(fullPath + suffix)
	}
}

// AppendArchivesToExtracted extracts appended archive(s) into a staging directory,
// merges them into extractDir with filename disambiguation, consolidates rotated logs,
// cleans stale .lidx/.bidx indexes for modified files, and returns updated inventory + changed paths.
func AppendArchivesToExtracted(
	extractDir string,
	appendPaths []string,
	extractRules []*model.ExtractScriptRule,
	logger *ExtractProcessLogger,
	customPrefixes ...string,
) (*AppendMergeResult, error) {
	if len(appendPaths) == 0 {
		return nil, fmt.Errorf("未提供待追加的压缩包")
	}
	if err := os.MkdirAll(extractDir, 0755); err != nil {
		return nil, fmt.Errorf("创建目标解压目录失败: %w", err)
	}

	beforeSnap := snapshotDirFiles(extractDir)

	workDir, err := os.MkdirTemp("", "archive-append-*")
	if err != nil {
		return nil, fmt.Errorf("创建追加合并临时空间失败: %w", err)
	}
	defer func() {
		_ = os.RemoveAll(workDir)
	}()

	for idx, arcPath := range appendPaths {
		partDir := filepath.Join(workDir, fmt.Sprintf("part_%d", idx))
		if err := os.MkdirAll(partDir, 0755); err != nil {
			return nil, fmt.Errorf("创建追加分卷临时目录失败: %w", err)
		}
		if _, _, _, extErr := ExtractArchiveWithCustomRulesAndLogger(arcPath, partDir, extractRules, logger, customPrefixes...); extErr != nil {
			return nil, fmt.Errorf("解压追加包 [%s] 失败: %w", filepath.Base(arcPath), extErr)
		}
		if err := mergeDirContentsWithDisambiguation(partDir, extractDir, filepath.Base(arcPath), idx+1); err != nil {
			return nil, fmt.Errorf("合并追加包 [%s] 目录树失败: %w", filepath.Base(arcPath), err)
		}
	}

	lineMap := make(map[string]int64)
	consolidateRotatedLogsRecursivelyWithLogger(extractDir, lineMap, logger, customPrefixes...)

	afterSnap := snapshotDirFiles(extractDir)
	var changedPaths []string
	var addedFiles int
	for rel, st := range afterSnap {
		prev, existed := beforeSnap[rel]
		if !existed {
			addedFiles++
			changedPaths = append(changedPaths, filepath.Join(extractDir, filepath.FromSlash(rel)))
			continue
		}
		if prev.Size != st.Size || prev.ModTimeNano != st.ModTimeNano {
			fullPath := filepath.Join(extractDir, filepath.FromSlash(rel))
			removeStaleIndexFiles(fullPath)
			changedPaths = append(changedPaths, fullPath)
		}
	}

	allFiles, totalLines := scanExtractedFiles(extractDir, lineMap)
	var addedLines int64
	for _, f := range allFiles {
		if f.IsDirectory {
			continue
		}
		if _, existed := beforeSnap[f.RelativePath]; !existed {
			addedLines += f.LineCount
		}
	}

	return &AppendMergeResult{
		AllFiles:     allFiles,
		TotalLines:   totalLines,
		AddedFiles:   addedFiles,
		AddedLines:   addedLines,
		ChangedPaths: changedPaths,
	}, nil
}

// RepackRawArchive merges existingArchivePath and appendPaths into a new archive and
// atomically replaces existingArchivePath so raw archive downloads stay in sync.
func RepackRawArchive(existingArchivePath string, appendPaths []string) (int64, error) {
	if existingArchivePath == "" || len(appendPaths) == 0 {
		return 0, fmt.Errorf("原压缩包路径或追加包列表为空")
	}
	if _, err := os.Stat(existingArchivePath); err != nil {
		return 0, fmt.Errorf("原压缩包不存在: %w", err)
	}

	ext := ""
	lower := strings.ToLower(existingArchivePath)
	switch {
	case strings.HasSuffix(lower, ".tar.gz"):
		ext = ".tar.gz"
	case strings.HasSuffix(lower, ".tgz"):
		ext = ".tgz"
	case strings.HasSuffix(lower, ".zip"):
		ext = ".zip"
	case strings.HasSuffix(lower, ".tar"):
		ext = ".tar"
	default:
		ext = ".tar.gz"
	}

	tmpOut := existingArchivePath + ".repack.tmp" + ext
	defer func() {
		_ = os.Remove(tmpOut)
	}()

	parts := append([]string{existingArchivePath}, appendPaths...)
	if err := MergeArchives(parts, tmpOut); err != nil {
		return 0, fmt.Errorf("重打包原压缩包失败: %w", err)
	}
	if err := os.Rename(tmpOut, existingArchivePath); err != nil {
		return 0, fmt.Errorf("原子替换原压缩包失败: %w", err)
	}
	fi, err := os.Stat(existingArchivePath)
	if err != nil {
		return 0, err
	}
	return fi.Size(), nil
}
