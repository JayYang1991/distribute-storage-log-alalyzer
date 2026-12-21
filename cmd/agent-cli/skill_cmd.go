package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"dist-log-analyzer/internal/agentcli"
	"dist-log-analyzer/internal/diagnosisclient"
	"dist-log-analyzer/internal/model"
)

func resolveSkillManagerAndToken(configPath, managerURL, apiToken string) (string, string, error) {
	urlStr := strings.TrimRight(strings.TrimSpace(managerURL), "/")
	if urlStr == "" && configPath != "" {
		if cfg, err := agentcli.LoadConfig(configPath); err == nil {
			urlStr = strings.TrimRight(strings.TrimSpace(cfg.ManagerURL), "/")
		}
	}
	if urlStr == "" {
		return "", "", errors.New("manager URL is required (use --manager-url or --config)")
	}
	token := strings.TrimSpace(apiToken)
	if token == "" {
		token = strings.TrimSpace(os.Getenv("DIAGNOSIS_API_TOKEN"))
	}
	return urlStr, token, nil
}

func runSkillCommand(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("skill requires an action: scan, push, pull, or list")
	}
	action := args[0]
	fs := flag.NewFlagSet("agent-cli skill "+action, flag.ContinueOnError)
	fs.SetOutput(out)
	configPath := fs.String("config", agentcli.DefaultConfigPath(), "local configuration file")
	managerURL := fs.String("manager-url", "", "Manager HTTP/HTTPS URL")
	apiToken := fs.String("api-token", "", "API bearer token (or DIAGNOSIS_API_TOKEN env)")
	dir := fs.String("dir", "", "local skill directory or root")
	outDir := fs.String("out", "", "output directory for pull")
	skillID := fs.String("id", "", "skill ID")
	onConflict := fs.String("on-conflict", "skip", "conflict policy: skip|overwrite|rename")
	asJSON := fs.Bool("json", false, "output in JSON format")
	if err := fs.Parse(args[1:]); err != nil {
		if err == flag.ErrHelp {
			return nil
		}
		return err
	}

	switch action {
	case "scan":
		var roots []string
		if strings.TrimSpace(*dir) != "" {
			roots = []string{*dir}
		}
		found := diagnosisclient.ScanLocalRuntimeSkills(roots...)
		if *asJSON {
			enc := json.NewEncoder(out)
			enc.SetIndent("", "  ")
			return enc.Encode(found)
		}
		if len(found) == 0 {
			_, err := fmt.Fprintln(out, "No local skills discovered.")
			return err
		}
		for _, item := range found {
			short := item.ContentSHA256
			if len(short) > 12 {
				short = short[:12]
			}
			fmt.Fprintf(out, "%s\t%s\tfiles=%d\tsha256=%s\troot=%s\n", item.ID, item.Name, item.FileCount, short, item.SourceRoot)
		}
		return nil

	case "list":
		base, token, err := resolveSkillManagerAndToken(*configPath, *managerURL, *apiToken)
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/diagnosis/skills", nil)
		if err != nil {
			return err
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		client := &http.Client{Timeout: 20 * time.Second}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			return err
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
		}
		if *asJSON {
			_, err = out.Write(body)
			if err == nil && len(body) > 0 && body[len(body)-1] != '\n' {
				_, err = out.Write([]byte("\n"))
			}
			return err
		}
		var parsed struct {
			Skills []model.DiagnosisSkill `json:"skills"`
		}
		if err := json.Unmarshal(body, &parsed); err != nil {
			return err
		}
		for _, sk := range parsed.Skills {
			fmt.Fprintf(out, "%s\tv%d\t%s\t%s\n", sk.ID, sk.Version, model.NormalizeSkillStatus(sk.Status), sk.Name)
		}
		return nil

	case "push":
		if strings.TrimSpace(*dir) == "" {
			return errors.New("--dir is required for skill push")
		}
		base, token, err := resolveSkillManagerAndToken(*configPath, *managerURL, *apiToken)
		if err != nil {
			return err
		}
		zipBytes, err := packSkillDirZip(*dir)
		if err != nil {
			return err
		}
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		_ = mw.WriteField("on_conflict", *onConflict)
		if strings.TrimSpace(*skillID) != "" {
			_ = mw.WriteField("id", strings.TrimSpace(*skillID))
		}
		part, err := mw.CreateFormFile("file", filepath.Base(*dir)+".zip")
		if err != nil {
			return err
		}
		if _, err := part.Write(zipBytes); err != nil {
			return err
		}
		if err := mw.Close(); err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/diagnosis/skills/import-zip", &body)
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", mw.FormDataContentType())
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		client := &http.Client{Timeout: 30 * time.Second}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		respBody, err := io.ReadAll(resp.Body)
		if err != nil {
			return err
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
		}
		_, err = fmt.Fprintln(out, strings.TrimSpace(string(respBody)))
		return err

	case "pull":
		id := strings.TrimSpace(*skillID)
		if id == "" || !model.IsValidSkillID(id) {
			return errors.New("valid --id is required for skill pull")
		}
		targetDir := strings.TrimSpace(*outDir)
		if targetDir == "" {
			targetDir = id
		}
		base, token, err := resolveSkillManagerAndToken(*configPath, *managerURL, *apiToken)
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/diagnosis/skills/"+url.PathEscape(id)+"/export", nil)
		if err != nil {
			return err
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		client := &http.Client{Timeout: 30 * time.Second}
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		zipBytes, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		if err != nil {
			return err
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(zipBytes)))
		}
		if err := extractSkillZipSafely(zipBytes, targetDir); err != nil {
			return err
		}
		fmt.Fprintf(out, "Pulled skill %s to %s\n", id, targetDir)
		return nil

	default:
		return fmt.Errorf("unknown skill action %q (expected scan, push, pull, or list)", action)
	}
}

func packSkillDirZip(dir string) ([]byte, error) {
	cleanDir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	info, err := os.Lstat(cleanDir)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil, errors.New("skill path must be a regular directory (symlinks rejected)")
	}
	mdInfo, err := os.Lstat(filepath.Join(cleanDir, "SKILL.md"))
	if err != nil || mdInfo.Mode()&os.ModeSymlink != 0 || !mdInfo.Mode().IsRegular() {
		return nil, errors.New("directory must contain a regular SKILL.md file")
	}

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	rootName := filepath.Base(cleanDir)
	err = filepath.WalkDir(cleanDir, func(p string, d os.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if p == cleanDir {
			return nil
		}
		fi, lerr := os.Lstat(p)
		if lerr != nil {
			return lerr
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("symlinks are not allowed: %s", p)
		}
		if fi.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(cleanDir, p)
		if rerr != nil || strings.HasPrefix(rel, "..") {
			return errors.New("path escapes skill directory")
		}
		slashRel := strings.ReplaceAll(filepath.ToSlash(rel), "\\", "/")
		data, rerr := os.ReadFile(p)
		if rerr != nil {
			return rerr
		}
		if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
			return fmt.Errorf("only UTF-8 text files are allowed: %s", slashRel)
		}
		f, cerr := zw.Create(rootName + "/" + slashRel)
		if cerr != nil {
			return cerr
		}
		_, cerr = f.Write(data)
		return cerr
	})
	if err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func extractSkillZipSafely(data []byte, destDir string) error {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return err
	}
	cleanDest, err := filepath.Abs(destDir)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(cleanDest, 0755); err != nil {
		return err
	}
	for _, zf := range zr.File {
		norm := strings.ReplaceAll(zf.Name, "\\", "/")
		if strings.HasSuffix(norm, "/") {
			continue
		}
		cleaned := path.Clean(strings.TrimPrefix(norm, "./"))
		if cleaned == "." || strings.HasPrefix(cleaned, "/") || strings.Contains(cleaned, "..") {
			return fmt.Errorf("unsafe zip entry path: %s", zf.Name)
		}
		target := filepath.Join(cleanDest, filepath.FromSlash(cleaned))
		rel, rerr := filepath.Rel(cleanDest, target)
		if rerr != nil || strings.HasPrefix(rel, "..") {
			return fmt.Errorf("zip entry escapes destination: %s", zf.Name)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
			return err
		}
		rc, err := zf.Open()
		if err != nil {
			return err
		}
		content, err := io.ReadAll(io.LimitReader(rc, 2<<20))
		_ = rc.Close()
		if err != nil {
			return err
		}
		mode := os.FileMode(0644)
		if strings.HasPrefix(strings.ToLower(cleaned), "scripts/") || bytes.HasPrefix(content, []byte("#!")) {
			mode = 0755
		}
		if err := os.WriteFile(target, content, mode); err != nil {
			return err
		}
	}
	return nil
}
