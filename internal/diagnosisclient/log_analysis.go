package diagnosisclient

import (
	"context"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/logdata"
	"dist-log-analyzer/internal/model"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

func (b *TaskBroker) runLogAnalysis(ctx context.Context, t diagnosis.Task, req diagnosis.ToolRequest) (json.RawMessage, error) {
	if req.Mode == "platform" {
		var out json.RawMessage
		e := b.client.call(ctx, "tool", map[string]any{"job_id": t.JobID, "run_id": t.Run.ID, "tool": req}, &out)
		return out, e
	}
	if req.File == "" {
		return nil, errors.New("exact file required")
	}
	inputs, e := b.ListLocalInputs()
	if e != nil {
		return nil, e
	}
	var manifest *model.MaterializationManifest
	for n := range inputs {
		if inputs[n].FileID == req.File && inputs[n].Complete {
			manifest = &inputs[n]
			break
		}
	}
	localPath := ""
	if manifest == nil {
		manifest, localPath, e = b.RequestMaterialization(ctx, req.File, model.MaterializationSelection{Kind: "full"})
		if e != nil {
			return nil, e
		}
	} else {
		localPath = filepath.Join(b.ws.RootDir, manifest.LocalRelativePath)
	}
	opts := logdata.ScanOptions{Query: req.Query, Terms: req.Terms, Operator: req.Operator, Regex: req.IsRegex, CaseSensitive: req.CaseSensitive, WholeWord: req.WholeWord, Level: req.Level, StartTime: req.StartTime, EndTime: req.EndTime, Timezone: req.Timezone}
	opts, e = logdata.BoundOptions(opts, t.WindowStart, t.WindowEnd)
	if e != nil {
		return nil, e
	}
	b.client.trackTaskUpdate(t.Run.ID, func(task *ActiveTask) { task.CurrentAction = "本地全量扫描与完整匹配落盘：" + req.File })
	identity := b.client.ManagerURL + "/" + b.client.Token + "/" + manifest.Owner + "/" + manifest.ArchiveID + "/" + manifest.FileID + "/" + manifest.ContentSHA256
	result, resultPath, e := logdata.RunCached(ctx, localPath, filepath.Join(b.ws.BaseDir, "analysis-cache-v1"), identity, opts)
	if e != nil {
		return nil, e
	}
	if result.SourceSHA256 != manifest.ContentSHA256 {
		return nil, errors.New("local source changed after materialization")
	}
	var record model.LogAnalysisRecord
	e = b.client.call(ctx, "log-analyses", map[string]any{"job_id": t.JobID, "run_id": t.Run.ID, "materialization_id": manifest.MaterializationID, "result": result}, &record)
	if e != nil {
		return nil, e
	}
	path := filepath.Join(b.ws.OutputsDir, record.ID+".jsonl")
	if e = copyAnalysisFile(ctx, resultPath, path); e != nil {
		return nil, e
	}
	f, e := os.Open(path)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	request, e := http.NewRequestWithContext(ctx, "PUT", strings.TrimRight(b.client.ManagerURL, "/")+"/api/diagnosis/client/log-analyses/"+record.ID, f)
	if e != nil {
		return nil, e
	}
	request.Header.Set("Authorization", "Bearer "+b.client.Token)
	request.Header.Set("X-Job-ID", t.JobID)
	client := http.DefaultClient
	if b.client.HTTP != nil {
		client = b.client.HTTP
	}
	copyClient := *client
	copyClient.Timeout = 0
	response, e := copyClient.Do(request)
	if e != nil {
		return nil, e
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		return nil, fmt.Errorf("analysis dataset upload: HTTP %d", response.StatusCode)
	}
	metadata, _ := json.Marshal(map[string]any{"analysis_id": record.ID, "local_path": path, "result": result})
	if e = os.WriteFile(filepath.Join(b.ws.OutputsDir, record.ID+".json"), metadata, 0600); e != nil {
		return nil, e
	}
	// Keep only bounded representative evidence in model context; the complete
	// summary and JSONL remain available locally and in the platform record.
	result.Histogram = nil
	result.Traces = nil
	if len(result.Clusters) > 8 {
		result.Clusters = result.Clusters[:8]
	}
	return json.Marshal(map[string]any{"analysis_id": record.ID, "local_result_path": path, "summary": result, "execution": "native_client_reported", "notice": "Local deterministic scan; shared results are not independent verification. To independently confirm critical checks, call run_log_analysis with mode=platform and identical options before assigning a final root cause."})
}
func copyAnalysisFile(ctx context.Context, src, dst string) error {
	in, e := os.Open(src)
	if e != nil {
		return e
	}
	defer in.Close()
	out, e := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if e != nil {
		return e
	}
	_, e = io.Copy(out, logdata.ContextReader{Ctx: ctx, Reader: in})
	ce := out.Close()
	if e == nil {
		e = ce
	}
	return e
}
func (b *TaskBroker) exportMatches(id string) (json.RawMessage, error) {
	if !strings.HasPrefix(id, "analysis-") || filepath.Base(id) != id || strings.ContainsAny(id, "/\\") {
		return nil, errors.New("invalid analysis ID")
	}
	data, e := os.ReadFile(filepath.Join(b.ws.OutputsDir, id+".json"))
	if e != nil {
		return nil, errors.New("analysis is not in this workspace; use existing platform analysis reference or rerun with cached inputs")
	}
	var result struct {
		Path string `json:"local_path"`
	}
	if e = json.Unmarshal(data, &result); e != nil {
		return nil, e
	}
	return json.Marshal(map[string]string{"analysis_id": id, "local_path": result.Path, "format": "jsonl"})
}
