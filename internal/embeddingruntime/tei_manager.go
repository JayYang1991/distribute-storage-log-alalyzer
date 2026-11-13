package embeddingruntime

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"dist-log-analyzer/internal/model"
)

const DefaultTEIDockerImage = "ghcr.io/huggingface/text-embeddings-inference:cpu-1.5"

type managedInstance struct {
	deployment *model.TEIDeployment
	cancel     context.CancelFunc
	cmd        *exec.Cmd
	logs       []string
	logMu      sync.Mutex
}

func (m *managedInstance) appendLog(line string) {
	m.logMu.Lock()
	defer m.logMu.Unlock()
	ts := time.Now().UTC().Format("15:04:05")
	m.logs = append(m.logs, fmt.Sprintf("[%s] %s", ts, line))
	if len(m.logs) > 300 {
		m.logs = m.logs[len(m.logs)-300:]
	}
}

func (m *managedInstance) tailLogs(n int) []string {
	m.logMu.Lock()
	defer m.logMu.Unlock()
	if n <= 0 || n >= len(m.logs) {
		out := make([]string, len(m.logs))
		copy(out, m.logs)
		return out
	}
	out := make([]string, n)
	copy(out, m.logs[len(m.logs)-n:])
	return out
}

// Manager 管理本机（Manager 或 Worker）的 TEI CPU 实例生命周期
type Manager struct {
	mu        sync.Mutex
	instances map[string]*managedInstance
	onChange  func(*model.TEIDeployment)
}

func NewManager(onChange func(*model.TEIDeployment)) *Manager {
	return &Manager{
		instances: make(map[string]*managedInstance),
		onChange:  onChange,
	}
}

// Deploy 启动一个 TEI CPU 实例（优先 Docker，缺失时兜底原生 text-embeddings-router）
func (m *Manager) Deploy(ctx context.Context, dep *model.TEIDeployment, asset *model.EmbeddingModelAsset) (*model.TEIDeployment, error) {
	if dep == nil || asset == nil {
		return nil, fmt.Errorf("deployment 和 model asset 不能为空")
	}

	if dep.BindHost == "" {
		dep.BindHost = "127.0.0.1"
	}
	if dep.Port <= 0 {
		dep.Port = 8081
	}
	if dep.OMPNumThreads <= 0 {
		threads := runtime.NumCPU()
		if threads > 8 {
			threads = 8
		}
		dep.OMPNumThreads = threads
	}
	if dep.MaxConcurrentRequests <= 0 {
		dep.MaxConcurrentRequests = 64
	}
	if dep.MaxBatchTokens <= 0 {
		dep.MaxBatchTokens = 4096
	}
	if dep.MaxClientBatchSize <= 0 {
		dep.MaxClientBatchSize = 16
	}
	if dep.RuntimeMode == "" {
		dep.RuntimeMode = "auto"
	}

	preflight := RunPreflight(ctx, dep.NodeID, dep.ImageOrBinary)
	actualRuntime := dep.RuntimeMode
	if actualRuntime == "auto" {
		if preflight.DockerAvailable {
			actualRuntime = "docker"
		} else if preflight.NativeAvailable {
			actualRuntime = "native"
		} else {
			return nil, fmt.Errorf("当前节点无可用 TEI 运行时（既无 Docker Daemon 也无 text-embeddings-router 二进制）")
		}
	} else if actualRuntime == "docker" && !preflight.DockerAvailable {
		return nil, fmt.Errorf("指定了 docker 模式但当前节点 Docker 不可用")
	} else if actualRuntime == "native" && !preflight.NativeAvailable {
		return nil, fmt.Errorf("指定了 native 模式但未找到 text-embeddings-router 二进制")
	}

	// 停止同 ID 旧实例
	_ = m.Stop(ctx, dep.ID)

	depCopy := *dep
	depCopy.ActualRuntime = actualRuntime
	depCopy.Dimensions = asset.Dimensions
	depCopy.ModelName = asset.Name
	depCopy.Status = "starting"
	depCopy.LastError = ""
	depCopy.EndpointURL = fmt.Sprintf("http://%s:%d", depCopy.BindHost, depCopy.Port)
	depCopy.UpdatedAt = time.Now().UTC()

	instCtx, cancel := context.WithCancel(context.Background())
	inst := &managedInstance{
		deployment: &depCopy,
		cancel:     cancel,
	}

	m.mu.Lock()
	m.instances[depCopy.ID] = inst
	m.mu.Unlock()

	if actualRuntime == "docker" {
		image := depCopy.ImageOrBinary
		if image == "" {
			image = DefaultTEIDockerImage
		}
		depCopy.ImageOrBinary = image
		containerName := "loganalyzer-tei-" + sanitizeName(depCopy.ID)
		// 先尝试清理同名遗留容器
		_ = exec.Command("docker", "rm", "-f", containerName).Run()

		args := []string{
			"run", "-d",
			"--name", containerName,
			"-p", fmt.Sprintf("%s:%d:80", depCopy.BindHost, depCopy.Port),
			"-v", fmt.Sprintf("%s:/data:ro", asset.LocalDir),
			"-e", "HF_HUB_OFFLINE=1",
			"-e", fmt.Sprintf("OMP_NUM_THREADS=%d", depCopy.OMPNumThreads),
			image,
			"--model-id", "/data",
			"--max-concurrent-requests", strconv.Itoa(depCopy.MaxConcurrentRequests),
			"--max-batch-tokens", strconv.Itoa(depCopy.MaxBatchTokens),
			"--max-client-batch-size", strconv.Itoa(depCopy.MaxClientBatchSize),
		}
		inst.appendLog("启动 Docker TEI 容器: docker " + strings.Join(args, " "))
		out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
		if err != nil {
			depCopy.Status = "failed"
			depCopy.LastError = fmt.Sprintf("docker run 失败: %v (%s)", err, strings.TrimSpace(string(out)))
			inst.appendLog("ERROR: " + depCopy.LastError)
			m.notify(&depCopy)
			return &depCopy, fmt.Errorf("%s", depCopy.LastError)
		}
		depCopy.ContainerOrPID = containerName
		inst.appendLog("容器已创建: " + containerName)
	} else {
		binPath := preflight.NativeBinaryPath
		if depCopy.ImageOrBinary != "" {
			binPath = depCopy.ImageOrBinary
		}
		depCopy.ImageOrBinary = binPath
		args := []string{
			"--model-id", asset.LocalDir,
			"--hostname", depCopy.BindHost,
			"--port", strconv.Itoa(depCopy.Port),
			"--max-concurrent-requests", strconv.Itoa(depCopy.MaxConcurrentRequests),
			"--max-batch-tokens", strconv.Itoa(depCopy.MaxBatchTokens),
			"--max-client-batch-size", strconv.Itoa(depCopy.MaxClientBatchSize),
		}
		cmd := exec.CommandContext(instCtx, binPath, args...)
		cmd.Env = append(cmd.Environ(),
			"HF_HUB_OFFLINE=1",
			fmt.Sprintf("OMP_NUM_THREADS=%d", depCopy.OMPNumThreads),
		)
		stdout, _ := cmd.StdoutPipe()
		stderr, _ := cmd.StderrPipe()
		inst.appendLog("启动原生 TEI 进程: " + binPath + " " + strings.Join(args, " "))
		if err := cmd.Start(); err != nil {
			depCopy.Status = "failed"
			depCopy.LastError = fmt.Sprintf("启动原生 TEI 进程失败: %v", err)
			inst.appendLog("ERROR: " + depCopy.LastError)
			m.notify(&depCopy)
			return &depCopy, fmt.Errorf("%s", depCopy.LastError)
		}
		inst.cmd = cmd
		depCopy.ContainerOrPID = strconv.Itoa(cmd.Process.Pid)
		go pipeLines(stdout, inst.appendLog)
		go pipeLines(stderr, inst.appendLog)
		go func() {
			if err := cmd.Wait(); err != nil && instCtx.Err() == nil {
				m.mu.Lock()
				inst.deployment.Status = "failed"
				inst.deployment.LastError = fmt.Sprintf("原生进程异常退出: %v", err)
				inst.deployment.UpdatedAt = time.Now().UTC()
				snap := *inst.deployment
				m.mu.Unlock()
				inst.appendLog("ERROR: " + snap.LastError)
				m.notify(&snap)
			}
		}()
	}

	m.notify(&depCopy)
	go m.waitHealthyLoop(instCtx, inst)
	return &depCopy, nil
}

func (m *Manager) waitHealthyLoop(ctx context.Context, inst *managedInstance) {
	deadline := time.Now().Add(90 * time.Second)
	client := &http.Client{Timeout: 3 * time.Second}
	healthURL := inst.deployment.EndpointURL + "/health"

	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}

		resp, err := client.Get(healthURL)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				testRes := TestEndpoint(ctx, inst.deployment.EndpointURL, inst.deployment.Dimensions)
				m.mu.Lock()
				if testRes.OK && testRes.DimensionOK {
					inst.deployment.Status = "running"
					inst.deployment.LastError = ""
					inst.appendLog(fmt.Sprintf("TEI 服务就绪: dimensions=%d latency=%dms", testRes.Dimensions, testRes.LatencyMs))
				} else {
					inst.deployment.Status = "unhealthy"
					inst.deployment.LastError = testRes.ErrorMessage
					inst.appendLog("WARN: /health 通过但 /v1/embeddings 校验未通过: " + testRes.ErrorMessage)
				}
				inst.deployment.UpdatedAt = time.Now().UTC()
				snap := *inst.deployment
				m.mu.Unlock()
				m.notify(&snap)
				return
			}
		}
	}

	m.mu.Lock()
	if inst.deployment.Status == "starting" {
		inst.deployment.Status = "unhealthy"
		inst.deployment.LastError = "TEI 服务在 90s 内未就绪 (/health 超时)"
		inst.deployment.UpdatedAt = time.Now().UTC()
		snap := *inst.deployment
		m.mu.Unlock()
		inst.appendLog("ERROR: " + snap.LastError)
		m.notify(&snap)
		return
	}
	m.mu.Unlock()
}

// Stop 停止并清理指定部署实例
func (m *Manager) Stop(ctx context.Context, deploymentID string) error {
	m.mu.Lock()
	inst, ok := m.instances[deploymentID]
	m.mu.Unlock()
	if !ok {
		return nil
	}

	if inst.cancel != nil {
		inst.cancel()
	}
	if inst.deployment.ActualRuntime == "docker" && inst.deployment.ContainerOrPID != "" {
		_ = exec.CommandContext(ctx, "docker", "rm", "-f", inst.deployment.ContainerOrPID).Run()
	} else if inst.cmd != nil && inst.cmd.Process != nil {
		_ = inst.cmd.Process.Kill()
	}

	m.mu.Lock()
	inst.deployment.Status = "stopped"
	inst.deployment.UpdatedAt = time.Now().UTC()
	snap := *inst.deployment
	m.mu.Unlock()

	inst.appendLog("TEI 实例已停止")
	m.notify(&snap)
	return nil
}

// Status 返回当前托管的所有或指定部署快照
func (m *Manager) Status(deploymentID string) *model.TEIDeployment {
	m.mu.Lock()
	defer m.mu.Unlock()
	inst, ok := m.instances[deploymentID]
	if !ok {
		return nil
	}
	cp := *inst.deployment
	return &cp
}

// Logs 返回最近 N 行运行日志（Docker 模式额外拉取容器尾行日志）
func (m *Manager) Logs(ctx context.Context, deploymentID string, tail int) []string {
	m.mu.Lock()
	inst, ok := m.instances[deploymentID]
	m.mu.Unlock()
	if !ok {
		return nil
	}
	lines := inst.tailLogs(tail)
	if inst.deployment.ActualRuntime == "docker" && inst.deployment.ContainerOrPID != "" {
		nStr := "50"
		if tail > 0 {
			nStr = strconv.Itoa(tail)
		}
		if out, err := exec.CommandContext(ctx, "docker", "logs", "--tail", nStr, inst.deployment.ContainerOrPID).CombinedOutput(); err == nil {
			for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
				if l != "" {
					lines = append(lines, l)
				}
			}
		}
	}
	return lines
}

// TestEndpoint 向 TEI /v1/embeddings 发起真实向量化请求并校验延迟和输出维度
func TestEndpoint(ctx context.Context, endpointURL string, expectedDim int) *model.TEITestResult {
	start := time.Now()
	res := &model.TEITestResult{
		EndpointURL: endpointURL,
		ExpectedDim: expectedDim,
	}

	reqPayload, _ := json.Marshal(map[string]interface{}{
		"model": "tei",
		"input": []string{"logkb embedding connectivity probe"},
	})
	url := strings.TrimRight(endpointURL, "/") + "/v1/embeddings"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(reqPayload))
	if err != nil {
		res.ErrorMessage = err.Error()
		return res
	}
	req.Header.Set("Content-Type", "application/json")

	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		res.ErrorMessage = fmt.Sprintf("请求 TEI 失败: %v", err)
		return res
	}
	defer resp.Body.Close()
	res.LatencyMs = time.Since(start).Milliseconds()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		res.ErrorMessage = fmt.Sprintf("TEI 返回 HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
		return res
	}

	var embResp struct {
		Data []struct {
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&embResp); err != nil {
		res.ErrorMessage = fmt.Sprintf("解析 TEI 响应失败: %v", err)
		return res
	}
	if len(embResp.Data) == 0 || len(embResp.Data[0].Embedding) == 0 {
		res.ErrorMessage = "TEI 返回空向量"
		return res
	}

	res.OK = true
	res.Dimensions = len(embResp.Data[0].Embedding)
	res.DimensionOK = expectedDim <= 0 || res.Dimensions == expectedDim
	if !res.DimensionOK {
		res.ErrorMessage = fmt.Sprintf("维度不匹配: 预期 %d，实际返回 %d", expectedDim, res.Dimensions)
	}
	return res
}

func (m *Manager) notify(dep *model.TEIDeployment) {
	if m.onChange != nil && dep != nil {
		cp := *dep
		m.onChange(&cp)
	}
}

func pipeLines(r io.Reader, fn func(string)) {
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		fn(scanner.Text())
	}
}

func sanitizeName(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	return b.String()
}
