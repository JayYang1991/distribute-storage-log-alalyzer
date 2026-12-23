package diagnosisclient

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"
)

// SandboxProxy exposes a per-run local IPC endpoint (Unix domain socket on Unix,
// loopback TCP on Windows) so executor subprocesses can call Manager's sandbox
// APIs without ever holding runtime_token or requiring outbound network access
// (compatible with bwrap --unshare-net workspace_strict mode).
type SandboxProxy struct {
	addr     string
	listener net.Listener
	server   *http.Server
	client   *Client
	jobID    string
	runID    string
}

func (p *SandboxProxy) Addr() string {
	if p == nil {
		return ""
	}
	return p.addr
}

func (p *SandboxProxy) Close() {
	if p == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = p.server.Shutdown(ctx)
	_ = p.listener.Close()
	if runtime.GOOS != "windows" && strings.HasPrefix(p.addr, "unix://") {
		_ = os.Remove(strings.TrimPrefix(p.addr, "unix://"))
	}
}

func (c *Client) startSandboxProxy(ws *TaskWorkspace, jobID, runID string) (*SandboxProxy, error) {
	if c == nil || ws == nil {
		return nil, fmt.Errorf("client and workspace are required")
	}
	var ln net.Listener
	var addr string
	var err error
	if runtime.GOOS == "windows" {
		ln, err = net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return nil, err
		}
		addr = "http://" + ln.Addr().String()
	} else {
		sockPath := filepath.Join(ws.TmpDir, "sandbox.sock")
		if len(sockPath) > 96 {
			sum := sha256.Sum256([]byte(runID + "|" + ws.InstanceID))
			sockPath = filepath.Join(os.TempDir(), "dla-sb-"+hex.EncodeToString(sum[:8])+".sock")
		}
		_ = os.Remove(sockPath)
		ln, err = net.Listen("unix", sockPath)
		if err != nil {
			return nil, err
		}
		_ = os.Chmod(sockPath, 0600)
		addr = "unix://" + sockPath
	}

	p := &SandboxProxy{
		addr:     addr,
		listener: ln,
		client:   c,
		jobID:    jobID,
		runID:    runID,
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/push", p.handlePush)
	mux.HandleFunc("/exec", p.handleExec)
	mux.HandleFunc("/pull", p.handlePull)
	p.server = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}

	go func() {
		_ = p.server.Serve(ln)
	}()
	return p, nil
}

func (p *SandboxProxy) handlePush(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req model.SandboxPushRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	req.JobID = p.jobID
	req.RunID = p.runID
	var resp model.SandboxPushResponse
	if err := p.client.call(r.Context(), "sandbox/push", req, &resp); err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func (p *SandboxProxy) handleExec(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req model.SandboxExecRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	req.JobID = p.jobID
	req.RunID = p.runID
	var resp model.SandboxExecResponse
	if err := p.client.call(r.Context(), "sandbox/exec", req, &resp); err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func (p *SandboxProxy) handlePull(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req model.SandboxPullRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	req.JobID = p.jobID
	req.RunID = p.runID
	var resp model.SandboxPullResponse
	if err := p.client.call(r.Context(), "sandbox/pull", req, &resp); err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

// NewSandboxProxyHTTPClient builds an HTTP client targeting either unix://<sock> or http://127.0.0.1:<port>.
func NewSandboxProxyHTTPClient(addr string, timeout time.Duration) (*http.Client, string, error) {
	if strings.HasPrefix(addr, "unix://") {
		sock := strings.TrimPrefix(addr, "unix://")
		tr := &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", sock)
			},
		}
		return &http.Client{Transport: tr, Timeout: timeout}, "http://sandbox.local", nil
	}
	if strings.HasPrefix(addr, "http://127.0.0.1:") || strings.HasPrefix(addr, "http://localhost:") {
		return &http.Client{Timeout: timeout}, strings.TrimRight(addr, "/"), nil
	}
	return nil, "", fmt.Errorf("invalid TASK_SANDBOX_SOCK address: %q", addr)
}

func DoSandboxProxyCall(ctx context.Context, addr, endpoint string, reqBody any, out any, timeout time.Duration) error {
	hc, baseURL, err := NewSandboxProxyHTTPClient(addr, timeout)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(reqBody)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+endpoint, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("sandbox proxy returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return json.NewDecoder(resp.Body).Decode(out)
}
