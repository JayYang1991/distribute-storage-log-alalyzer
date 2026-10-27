package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"sync"
	"syscall"
	"time"

	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/web"
	"dist-log-analyzer/internal/worker"
)

// This isolated loopback server exercises the production ChartEngine and embedded
// UI without a deployed cluster. It excludes Manager auth/proxy and remote I/O.
// The server creates a private TMPDIR before touching any benchmark caches.
func serveBrowserBenchmark(address string) error {
	if err := VerifyRegisteredParserCoverage(); err != nil {
		return err
	}
	host, _, err := net.SplitHostPort(address)
	if err != nil || (host != "127.0.0.1" && host != "::1") {
		return fmt.Errorf("browser benchmark must bind a numeric loopback address")
	}
	dir, err := os.MkdirTemp("", "chart-browser-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	originalTmp, hadTmp := os.LookupEnv("TMPDIR")
	cacheDir := filepath.Join(dir, "cache")
	if err := os.Mkdir(cacheDir, 0700); err != nil {
		return err
	}
	if err := os.Setenv("TMPDIR", cacheDir); err != nil {
		return err
	}
	defer func() {
		if hadTmp {
			os.Setenv("TMPDIR", originalTmp)
		} else {
			os.Unsetenv("TMPDIR")
		}
	}()

	var mu sync.Mutex
	var meta *GeneratorMeta
	var rule *model.ChartScriptRule
	var currentPath string
	fs := web.GetFileSystem()
	index, err := fs.Open("index.html")
	if err != nil {
		return err
	}
	html, err := io.ReadAll(index)
	index.Close()
	if err != nil {
		return err
	}
	// Keep production markup, styles, and modules; skip unrelated app startup.
	startup := regexp.MustCompile(`<script src="/js/app\.js[^"]*"></script>`)
	if len(startup.FindAll(html, -1)) != 1 {
		return fmt.Errorf("expected one production app startup script")
	}
	page := startup.ReplaceAllString(string(html), `<script src="/benchmark.js"></script>`)
	mux := http.NewServeMux()
	mux.HandleFunc("/benchmark/engines", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(BenchmarkEngineIDs)
	})

	mux.HandleFunc("/benchmark", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, page)
	})
	mux.HandleFunc("/benchmark.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		io.WriteString(w, browserBenchmarkJS)
	})
	mux.HandleFunc("/benchmark/prepare", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST required", 405)
			return
		}
		var req struct {
			Engine  string `json:"engine"`
			Size    int    `json:"size_mib"`
			Variant string `json:"variant"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		nextRule := BuildBenchmarkRule(req.Engine)
		if nextRule == nil || req.Size < 512 || req.Size > 4096 || (req.Variant != "folded" && req.Variant != "script") {
			http.Error(w, "invalid engine, size or variant", 400)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if currentPath != "" {
			os.Remove(currentPath)
		}
		currentPath = filepath.Join(dir, NormalizeEngineID(req.Engine)+".log")
		if NormalizeEngineID(req.Engine) == "perf" {
			currentPath = filepath.Join(dir, "perf."+req.Variant)
		}
		meta, err = GenerateFixture(req.Engine, currentPath, int64(req.Size)*1024*1024, req.Variant)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		rule = nextRule
		worker.CleanAllChartDiskCaches()
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"file": filepath.Base(currentPath), "rule": rule, "bytes": meta.FileSizeBytes})
	})
	mux.HandleFunc("/api/archives/benchmark/chart-execute", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST required", 405)
			return
		}
		var req struct {
			File      string `json:"file_path"`
			Rule      string `json:"script_rule_id"`
			Group     string `json:"target_group"`
			Start     string `json:"start_time"`
			End       string `json:"end_time"`
			MaxPoints int    `json:"max_points"`
			Buckets   int    `json:"bucket_count"`
			Core      string `json:"core_drilldown"`
			View      string `json:"view_mode"`
			Dimension string `json:"metric_dimension"`
			Exclude   string `json:"device_exclude_pattern"`
			Include   string `json:"device_include_pattern"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if rule == nil || req.File != filepath.Base(currentPath) || req.Rule != rule.ID {
			http.Error(w, "prepare a matching fixture first", 400)
			return
		}
		began := time.Now()
		resp, err := worker.NewChartEngine().ExecuteScriptWithOptions(r.Context(), rule, currentPath, worker.ChartEngineOptions{
			TargetGroup: req.Group, StartTime: req.Start, EndTime: req.End, MaxPoints: req.MaxPoints, BucketCount: req.Buckets, CoreDrilldown: req.Core,
			ViewMode: req.View, MetricDimension: req.Dimension, DeviceExcludePattern: req.Exclude, DeviceIncludePattern: req.Include,
		})
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		duration := time.Since(began)
		// Production groups may project away non-visible sentinel series. Validate
		// the full parsed result after recording UI timings via a separate endpoint.
		w.Header().Set("Server-Timing", fmt.Sprintf("parse;dur=%.3f", float64(duration.Microseconds())/1000))
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(resp)
	})
	mux.HandleFunc("/benchmark/validate", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if rule == nil || meta == nil {
			http.Error(w, "no fixture", 400)
			return
		}
		resp, err := worker.NewChartEngine().ExecuteScriptWithOptions(r.Context(), rule, currentPath, worker.ChartEngineOptions{TargetGroup: "__all__", MaxPoints: 1500, BucketCount: 1000})
		if err == nil {
			_, _, _, err = ValidateResponseAgainstManifest(meta.EngineID, resp, meta.Manifest)
		}
		w.Header().Set("Content-Type", "application/json")
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"correctness_passed": true, "bytes": meta.FileSizeBytes})
	})
	mux.Handle("/", http.FileServer(fs))
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return err
	}
	// Machine-readable discovery sentinel consumed by run_guard.sh.
	fmt.Printf("BROWSER_BENCHMARK_URL=http://%s/benchmark\n", listener.Addr())
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		server.Shutdown(shutdown)
	}()
	err = server.Serve(listener)
	if err == http.ErrServerClosed {
		return nil
	}
	return err
}

const browserBenchmarkJS = `
window.chartBenchmarkErrors = [];
window.addEventListener('error', e => window.chartBenchmarkErrors.push(e.message));
window.addEventListener('unhandledrejection', e => window.chartBenchmarkErrors.push(String(e.reason)));
window.alert = message => window.chartBenchmarkErrors.push(String(message));
window.runChartBenchmark = async (engine, sizeMiB, variant = 'folded') => {
 const prepare = await fetch('/benchmark/prepare', {method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({engine,size_mib:sizeMiB,variant})});
 if (!prepare.ok) throw new Error(await prepare.text());
 const fixture = await prepare.json();
 app.chartScripts = [fixture.rule];
 app.activeChartData = null;
 app.activeFlamegraph = null;
 window.chartBenchmarkErrors.length = 0;
 let apiMS = null, parseMS = null, apiBytes = 0, drawMS = null;
 const originalAPI = app.api;
 const originalDraw = app.drawChart;
 const originalFlame = app.renderFlameGraph;
 let resolveDraw;
 const drew = new Promise(resolve => { resolveDraw = resolve; });
 let rendered = false;
 const markDraw = start => {
  if (rendered || !app.activeChartData) return;
  if (engine === 'perf') {
   if (!document.getElementById('chart-flamegraph-viewport').children.length) return;
  } else {
   const canvas = document.getElementById('chart-canvas');
   if (!canvas.width || !canvas.height || !app.activeChartData.x_axis?.data?.length) return;
   if (app.activeChartState.viewMode === 'heatmap') {
    if (!app.activeChartData.heatmap?.matrix?.length) return;
   } else if (!app.chartLayout) { return; }
   const pixels = canvas.getContext('2d').getImageData(0,0,canvas.width,canvas.height).data;
   let nonzero = false;
   for (let i=3;i<pixels.length;i+=4) {if (pixels[i]) {nonzero=true;break;}}
   if (!nonzero) return;
  }
  rendered = true;
  drawMS = performance.now() - start;
  // Two rAF boundaries ensure a frame containing the draw can be presented.
  requestAnimationFrame(() => requestAnimationFrame(() => resolveDraw(performance.now())));
 };
 app.api = async function(...args) {
  const start = performance.now();
  const response = await originalAPI.apply(this,args);
  if (apiMS !== null) return response;
  apiMS = performance.now()-start;
  const timing = response.headers.get('Server-Timing') || '';
  const match = timing.match(/dur=([0-9.]+)/);
  if (match) parseMS = Number(match[1]);
  apiBytes = Number(response.headers.get('Content-Length') || 0);
  return response;
 };
 app.drawChart = function(...args) {const start=performance.now();const result=originalDraw.apply(this,args);markDraw(start);return result;};
 app.renderFlameGraph = function(...args) {const start=performance.now();const result=originalFlame.apply(this,args);markDraw(start);return result;};
 const start = performance.now();
 let timeout;
 try {
  const deadline = new Promise((_,reject) => {timeout=setTimeout(()=>reject(new Error('chart did not render within 30s')),30000);});
  await app.openChartView('benchmark',fixture.file,fixture.rule.id);
  const painted = await Promise.race([drew,deadline]);
  const elapsed = painted-start;
  const data = app.activeChartData;
  const validation = await fetch('/benchmark/validate',{method:'POST'});
  if (!validation.ok) throw new Error(await validation.text());
  const proof = await validation.json();
  const result = {engine,variant,size_mib:sizeMiB,bytes:fixture.bytes,total_ms:elapsed,api_headers_ms:apiMS,parse_ms:parseMS,draw_ms:drawMS,response_bytes:(performance.getEntriesByType("resource").find(entry=>entry.name.includes("/chart-execute") && entry.startTime>=start)?.encodedBodySize || apiBytes),
   points:data.x_axis?.data?.length || 0,series:data.series?.length || 0,flame_samples:data.flamegraph?.total_samples || 0,
   correctness_passed:proof.correctness_passed,errors:[...window.chartBenchmarkErrors],status:elapsed<=1000 && !window.chartBenchmarkErrors.length ? 'PASS':'FAIL_SLO'};
  window.lastChartBenchmark=result;
  return result;
 } finally {clearTimeout(timeout);app.api=originalAPI;app.drawChart=originalDraw;app.renderFlameGraph=originalFlame;}
};
`
