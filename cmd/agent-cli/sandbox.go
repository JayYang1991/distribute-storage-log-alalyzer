package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"dist-log-analyzer/internal/diagnosisclient"
	"dist-log-analyzer/internal/model"
)

const (
	maxClientPushBytes = 2 << 20 // 2 MiB
	maxClientPullBytes = 4 << 20 // 4 MiB
)

func runSandboxSubcommand(ctx context.Context, sub string, args []string, out io.Writer) error {
	sock := strings.TrimSpace(os.Getenv("TASK_SANDBOX_SOCK"))
	if sock == "" {
		return errors.New("TASK_SANDBOX_SOCK is not set; remote Docker sandbox is not active for this task")
	}

	switch sub {
	case "sandbox-push":
		fs := flag.NewFlagSet("sandbox-push", flag.ContinueOnError)
		fs.SetOutput(out)
		filePath := fs.String("file", "", "local script file to upload")
		dest := fs.String("dest", "", "relative path inside remote /workspace (default basename of --file)")
		if err := fs.Parse(args); err != nil {
			return err
		}
		if *filePath == "" {
			return errors.New("sandbox-push requires --file")
		}
		cleanSrc := filepath.ToSlash(filepath.Clean(*filePath))
		for _, seg := range strings.Split(cleanSrc, "/") {
			if seg == ".git" {
				return errors.New("refusing to push .git content to remote sandbox")
			}
		}
		info, err := os.Stat(*filePath)
		if err != nil || info.IsDir() {
			return fmt.Errorf("source must be a regular file: %s", *filePath)
		}
		if info.Size() > maxClientPushBytes {
			return fmt.Errorf("file exceeds 2 MiB push limit (%d bytes)", info.Size())
		}
		content, err := os.ReadFile(*filePath)
		if err != nil {
			return err
		}
		targetDest := strings.TrimSpace(*dest)
		if targetDest == "" {
			targetDest = filepath.Base(*filePath)
		}
		var resp model.SandboxPushResponse
		if err := diagnosisclient.DoSandboxProxyCall(ctx, sock, "/push", model.SandboxPushRequest{
			Dest:    targetDest,
			Content: content,
			Mode:    uint32(info.Mode().Perm()),
		}, &resp, 60*time.Second); err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(resp)

	case "sandbox-exec":
		fs := flag.NewFlagSet("sandbox-exec", flag.ContinueOnError)
		fs.SetOutput(out)
		cmdStr := fs.String("cmd", "", "shell command to execute inside remote /workspace")
		workDir := fs.String("workdir", "", "optional relative directory under /workspace")
		timeoutSec := fs.Int("timeout", 120, "execution timeout in seconds (max 600)")
		maxBytes := fs.Int("max-bytes", 65536, "max stdout/stderr bytes returned")
		if err := fs.Parse(args); err != nil {
			return err
		}
		if strings.TrimSpace(*cmdStr) == "" {
			return errors.New("sandbox-exec requires --cmd")
		}
		timeout := *timeoutSec
		if timeout <= 0 {
			timeout = 120
		}
		var resp model.SandboxExecResponse
		if err := diagnosisclient.DoSandboxProxyCall(ctx, sock, "/exec", model.SandboxExecRequest{
			Command:    *cmdStr,
			WorkDir:    *workDir,
			TimeoutSec: timeout,
			MaxBytes:   *maxBytes,
		}, &resp, time.Duration(timeout+30)*time.Second); err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(resp)

	case "sandbox-pull":
		fs := flag.NewFlagSet("sandbox-pull", flag.ContinueOnError)
		fs.SetOutput(out)
		remotePath := fs.String("path", "", "artifact path relative to remote /outputs")
		dest := fs.String("dest", "", "local destination file path")
		maxBytes := fs.Int64("max-bytes", 1<<20, "maximum artifact bytes to pull (max 4 MiB)")
		if err := fs.Parse(args); err != nil {
			return err
		}
		rp := strings.TrimSpace(*remotePath)
		if rp == "" || *dest == "" {
			return errors.New("sandbox-pull requires --path and --dest")
		}
		if strings.HasPrefix(rp, "/inputs") || strings.HasPrefix(rp, "inputs/") || rp == "inputs" {
			return errors.New("pulling raw logs from /inputs is forbidden")
		}
		if *maxBytes <= 0 || *maxBytes > maxClientPullBytes {
			*maxBytes = maxClientPullBytes
		}
		var resp model.SandboxPullResponse
		if err := diagnosisclient.DoSandboxProxyCall(ctx, sock, "/pull", model.SandboxPullRequest{
			Path:     rp,
			MaxBytes: *maxBytes,
		}, &resp, 60*time.Second); err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(*dest), 0700); err != nil {
			return err
		}
		if err := os.WriteFile(*dest, resp.Content, 0600); err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(map[string]any{
			"path":       resp.Path,
			"dest":       *dest,
			"size_bytes": resp.SizeBytes,
			"sha256":     resp.SHA256,
		})
	default:
		return fmt.Errorf("unknown sandbox subcommand: %s", sub)
	}
}
