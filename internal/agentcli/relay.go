package agentcli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"dist-log-analyzer/internal/diagnosisclient"
)

// ClientRoute records routing, telemetry and active state for a downstream client.
type ClientRoute struct {
	ClientID           string    `json:"client_id"`
	Name               string    `json:"name"`
	RemoteAddr         string    `json:"remote_addr"`
	TokenPrefix        string    `json:"token_prefix,omitempty"`
	TokenHash          string    `json:"token_hash,omitempty"`
	Platform           string    `json:"platform,omitempty"`
	ClientVersion      string    `json:"client_version,omitempty"`
	FirstSeen          time.Time `json:"first_seen"`
	LastSeen           time.Time `json:"last_seen"`
	Status             string    `json:"status"` // "active", "idle", "disconnected"
	ActiveTasks        []string  `json:"active_tasks"`
	RequestCount       int64     `json:"request_count"`
	BytesSentToManager int64     `json:"bytes_sent_to_manager"`
	BytesSentToClient  int64     `json:"bytes_sent_to_client"`
	LastEndpoint       string    `json:"last_endpoint,omitempty"`
	LastError          string    `json:"last_error,omitempty"`

	// Hot-path atomic counters avoid exclusive write locks on high-frequency relays.
	reqCount         atomic.Int64
	bytesToManager   atomic.Int64
	bytesToClient    atomic.Int64
	lastSeenUnixNano atomic.Int64
}

// ForwardingRouter maintains thread-safe forwarding routing state for multiple downstream clients.
type ForwardingRouter struct {
	mu            sync.RWMutex
	routes        map[string]*ClientRoute // clientID -> route
	tokenToClient map[[32]byte]string     // sha256(token) -> clientID
	runToClient   map[string]string       // runID -> clientID
	ipToClient    map[string]string       // clientIP -> clientID
}

// NewForwardingRouter creates an initialized ForwardingRouter.
func NewForwardingRouter() *ForwardingRouter {
	return &ForwardingRouter{
		routes:        make(map[string]*ClientRoute),
		tokenToClient: make(map[[32]byte]string),
		runToClient:   make(map[string]string),
		ipToClient:    make(map[string]string),
	}
}

func clientTokenKey(token string) ([32]byte, bool) {
	token = strings.TrimSpace(token)
	if token == "" {
		return [32]byte{}, false
	}
	return sha256.Sum256([]byte(token)), true
}

func clientTokenHash(token string) string {
	key, ok := clientTokenKey(token)
	if !ok {
		return ""
	}
	return hex.EncodeToString(key[:])
}

// IdentifyClient attempts to deduce the ClientID and TokenHash from request metadata and body preview.
func (r *ForwardingRouter) IdentifyClient(req *http.Request, body []byte) (clientID, tokenHash string) {
	// 1. Direct explicit header
	if id := strings.TrimSpace(req.Header.Get("X-Client-ID")); id != "" {
		clientID = id
	}

	// 2. Authorization Bearer Token (compute SHA-256 outside lock)
	var tokenKey [32]byte
	var hasToken bool
	auth := strings.TrimSpace(req.Header.Get("Authorization"))
	if strings.HasPrefix(auth, "Bearer ") {
		tokenKey, hasToken = clientTokenKey(strings.TrimPrefix(auth, "Bearer "))
		if hasToken {
			tokenHash = hex.EncodeToString(tokenKey[:])
		}
	}

	r.mu.RLock()
	if hasToken {
		if mapped, ok := r.tokenToClient[tokenKey]; ok && mapped != "" {
			clientID = mapped
		}
	}

	// 3. Only inspect JSON body when headers did not already identify the client.
	if clientID == "" && len(body) > 0 {
		var peek struct {
			ClientID string `json:"client_id"`
			RunID    string `json:"run_id"`
		}
		if json.Unmarshal(body, &peek) == nil {
			if peek.ClientID != "" {
				clientID = peek.ClientID
			} else if peek.RunID != "" {
				if mapped, ok := r.runToClient[peek.RunID]; ok && mapped != "" {
					clientID = mapped
				}
			}
		}
	}

	// 4. Fallback: IP-based association
	if clientID == "" {
		host, _, err := net.SplitHostPort(req.RemoteAddr)
		if err == nil && host != "" {
			if mapped, ok := r.ipToClient[host]; ok && mapped != "" {
				clientID = mapped
			} else {
				clientID = "node-" + host
			}
		}
	}
	r.mu.RUnlock()

	if clientID == "" {
		clientID = "unknown-client"
	}
	return clientID, tokenHash
}

// RecordRequest tracks a request arriving from a downstream client headed for Manager.
func (r *ForwardingRouter) RecordRequest(clientID, remoteAddr, endpoint string, reqBytes int64) {
	now := time.Now().UTC()

	// Fast path: existing route updates atomic counters under RLock when metadata is unchanged.
	r.mu.RLock()
	route, exists := r.routes[clientID]
	if exists && route != nil && (remoteAddr == "" || route.RemoteAddr == remoteAddr) && route.LastEndpoint == endpoint {
		route.lastSeenUnixNano.Store(now.UnixNano())
		route.reqCount.Add(1)
		if reqBytes > 0 {
			route.bytesToManager.Add(reqBytes)
		}
		r.mu.RUnlock()
		return
	}
	r.mu.RUnlock()

	r.mu.Lock()
	defer r.mu.Unlock()

	route, exists = r.routes[clientID]
	if !exists || route == nil {
		route = &ClientRoute{
			ClientID:    clientID,
			Name:        clientID,
			RemoteAddr:  remoteAddr,
			FirstSeen:   now,
			ActiveTasks: []string{},
		}
		r.routes[clientID] = route
	}

	if remoteAddr != "" {
		route.RemoteAddr = remoteAddr
		if host, _, err := net.SplitHostPort(remoteAddr); err == nil && host != "" {
			if cur, ok := r.ipToClient[host]; !ok || cur == clientID || cur == "" {
				r.ipToClient[host] = clientID
			}
		}
	}

	route.LastSeen = now
	route.lastSeenUnixNano.Store(0)
	route.Status = "active"
	route.reqCount.Add(1)
	if reqBytes > 0 {
		route.bytesToManager.Add(reqBytes)
	}
	route.LastEndpoint = endpoint
}

// addBytesToManager updates the streamed request byte counter without taking a write lock.
func (r *ForwardingRouter) addBytesToManager(clientID string, n int64) {
	if clientID == "" || n <= 0 {
		return
	}
	r.mu.RLock()
	if route := r.routes[clientID]; route != nil {
		route.bytesToManager.Add(n)
	}
	r.mu.RUnlock()
}

// RecordResponse updates route metadata and active tasks based on Manager's response.
func (r *ForwardingRouter) RecordResponse(clientID, endpoint string, statusCode int, respBytes int64, respBody []byte, reqBody []byte) {
	needMetadataUpdate := statusCode >= 400 ||
		(strings.HasSuffix(endpoint, "/register") && statusCode == 200 && len(respBody) > 0) ||
		(strings.HasSuffix(endpoint, "/claim") && statusCode == 200 && len(respBody) > 0) ||
		((strings.HasSuffix(endpoint, "/complete") || strings.HasSuffix(endpoint, "/fail")) && statusCode == 200 && len(reqBody) > 0)

	// Fast path: non-control responses only update atomic byte counter under RLock.
	if !needMetadataUpdate {
		r.mu.RLock()
		if route := r.routes[clientID]; route != nil {
			if respBytes > 0 {
				route.bytesToClient.Add(respBytes)
			}
		}
		r.mu.RUnlock()
		return
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	route := r.routes[clientID]
	if route == nil {
		return
	}
	if respBytes > 0 {
		route.bytesToClient.Add(respBytes)
	}

	if statusCode >= 400 {
		errMsg := strings.TrimSpace(string(respBody))
		if len(errMsg) > 200 {
			errMsg = errMsg[:200] + "..."
		}
		route.LastError = fmt.Sprintf("HTTP %d: %s", statusCode, errMsg)
		return
	}

	route.LastError = ""

	// Process registration response
	if strings.HasSuffix(endpoint, "/register") && statusCode == 200 && len(respBody) > 0 {
		var regResp struct {
			ID      string `json:"id"`
			Name    string `json:"name"`
			Token   string `json:"token"`
			Runtime struct {
				ID            string `json:"id"`
				Name          string `json:"name"`
				Platform      string `json:"platform"`
				ClientVersion string `json:"client_version"`
			} `json:"runtime"`
		}
		if json.Unmarshal(respBody, &regResp) == nil {
			realID := regResp.ID
			if realID == "" {
				realID = regResp.Runtime.ID
			}
			if realID != "" && realID != clientID {
				// Re-key route if clientID was placeholder
				delete(r.routes, clientID)
				route.ClientID = realID
				r.routes[realID] = route
				clientID = realID
			}
			if regResp.Name != "" {
				route.Name = regResp.Name
			} else if regResp.Runtime.Name != "" {
				route.Name = regResp.Runtime.Name
			}
			if regResp.Runtime.Platform != "" {
				route.Platform = regResp.Runtime.Platform
			}
			if regResp.Runtime.ClientVersion != "" {
				route.ClientVersion = regResp.Runtime.ClientVersion
			}
			if regResp.Token != "" {
				if tKey, ok := clientTokenKey(regResp.Token); ok {
					route.TokenHash = hex.EncodeToString(tKey[:])
					pfx := regResp.Token
					if len(pfx) > 8 {
						pfx = pfx[:8] + "..."
					}
					route.TokenPrefix = pfx
					r.tokenToClient[tKey] = clientID
				}
			}
		}
	}

	// Process claim response (task assigned)
	if strings.HasSuffix(endpoint, "/claim") && statusCode == 200 && len(respBody) > 0 {
		var taskResp struct {
			JobID string `json:"job_id"`
			Run   struct {
				ID string `json:"id"`
			} `json:"run"`
		}
		if json.Unmarshal(respBody, &taskResp) == nil && taskResp.Run.ID != "" {
			runID := taskResp.Run.ID
			found := false
			for _, id := range route.ActiveTasks {
				if id == runID {
					found = true
					break
				}
			}
			if !found {
				route.ActiveTasks = append(route.ActiveTasks, runID)
			}
			r.runToClient[runID] = clientID
		}
	}

	// Process complete / fail requests (task finished)
	if (strings.HasSuffix(endpoint, "/complete") || strings.HasSuffix(endpoint, "/fail")) && statusCode == 200 && len(reqBody) > 0 {
		var finishReq struct {
			RunID string `json:"run_id"`
		}
		if json.Unmarshal(reqBody, &finishReq) == nil && finishReq.RunID != "" {
			runID := finishReq.RunID
			filtered := make([]string, 0, len(route.ActiveTasks))
			for _, id := range route.ActiveTasks {
				if id != runID {
					filtered = append(filtered, id)
				}
			}
			route.ActiveTasks = filtered
			delete(r.runToClient, runID)
		}
	}
}

// GetRoutes returns a snapshot of all active and idle client forwarding routes.
func (r *ForwardingRouter) GetRoutes() []ClientRoute {
	r.mu.RLock()
	defer r.mu.RUnlock()

	now := time.Now().UTC()
	res := make([]ClientRoute, 0, len(r.routes))
	for _, route := range r.routes {
		if route == nil {
			continue
		}
		cp := ClientRoute{
			ClientID:           route.ClientID,
			Name:               route.Name,
			RemoteAddr:         route.RemoteAddr,
			TokenPrefix:        route.TokenPrefix,
			TokenHash:          route.TokenHash,
			Platform:           route.Platform,
			ClientVersion:      route.ClientVersion,
			FirstSeen:          route.FirstSeen,
			LastSeen:           route.LastSeen,
			ActiveTasks:        append([]string(nil), route.ActiveTasks...),
			RequestCount:       route.reqCount.Load(),
			BytesSentToManager: route.bytesToManager.Load(),
			BytesSentToClient:  route.bytesToClient.Load(),
			LastEndpoint:       route.LastEndpoint,
			LastError:          route.LastError,
		}
		if ns := route.lastSeenUnixNano.Load(); ns > 0 {
			t := time.Unix(0, ns).UTC()
			if t.After(cp.LastSeen) {
				cp.LastSeen = t
			}
		}
		if now.Sub(cp.LastSeen) > 90*time.Second {
			cp.Status = "idle"
		} else {
			cp.Status = "active"
		}
		res = append(res, cp)
	}

	sort.Slice(res, func(i, j int) bool {
		if res[i].LastSeen.Equal(res[j].LastSeen) {
			return res[i].ClientID < res[j].ClientID
		}
		return res[i].LastSeen.After(res[j].LastSeen)
	})
	return res
}

// RouteCount returns the total number of registered routes.
func (r *ForwardingRouter) RouteCount() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.routes)
}

// PruneStale clears routes that have been inactive for over 24h, and removes finished/expired active tasks.
func (r *ForwardingRouter) PruneStale(now time.Time) int {
	r.mu.Lock()
	defer r.mu.Unlock()

	pruned := 0
	for cid, route := range r.routes {
		if route == nil {
			delete(r.routes, cid)
			continue
		}
		lastSeen := route.LastSeen
		if ns := route.lastSeenUnixNano.Load(); ns > 0 {
			if t := time.Unix(0, ns).UTC(); t.After(lastSeen) {
				lastSeen = t
			}
		}
		if now.Sub(lastSeen) > 24*time.Hour {
			delete(r.routes, cid)
			if route.TokenHash != "" {
				if raw, err := hex.DecodeString(route.TokenHash); err == nil && len(raw) == 32 {
					var key [32]byte
					copy(key[:], raw)
					delete(r.tokenToClient, key)
				}
			}
			for _, runID := range route.ActiveTasks {
				delete(r.runToClient, runID)
			}
			pruned++
		}
	}
	return pruned
}

// relayCopyBufPool reuses 64KB buffers across concurrent streaming forwards.
var relayCopyBufPool = sync.Pool{
	New: func() interface{} {
		buf := make([]byte, 64*1024)
		return &buf
	},
}

// hopByHopHeaders lists RFC 7230 §6.1 connection-specific headers that must not be forwarded.
var hopByHopHeaders = map[string]struct{}{
	"Connection":          {},
	"Keep-Alive":          {},
	"Proxy-Authenticate":  {},
	"Proxy-Authorization": {},
	"Te":                  {},
	"Trailer":             {},
	"Transfer-Encoding":   {},
	"Upgrade":             {},
}

func copyHeadersStrippingHopByHop(dst, src http.Header) {
	var extraDrop map[string]struct{}
	for _, connVal := range src.Values("Connection") {
		for _, tok := range strings.Split(connVal, ",") {
			if name := http.CanonicalHeaderKey(strings.TrimSpace(tok)); name != "" {
				if extraDrop == nil {
					extraDrop = make(map[string]struct{})
				}
				extraDrop[name] = struct{}{}
			}
		}
	}
	for k, vv := range src {
		ck := http.CanonicalHeaderKey(k)
		if _, drop := hopByHopHeaders[ck]; drop {
			continue
		}
		if _, drop := extraDrop[ck]; drop {
			continue
		}
		for _, v := range vv {
			dst.Add(k, v)
		}
	}
}

func needsReqBodyInspect(endpoint string) bool {
	return strings.HasSuffix(endpoint, "/register") ||
		strings.HasSuffix(endpoint, "/complete") ||
		strings.HasSuffix(endpoint, "/fail")
}

func needsRespBodyInspect(endpoint string, statusCode int) bool {
	if statusCode >= 400 {
		return true
	}
	return strings.HasSuffix(endpoint, "/register") ||
		strings.HasSuffix(endpoint, "/claim")
}

func isLowLatencyStream(endpoint, contentType string) bool {
	ct := strings.ToLower(contentType)
	return strings.HasPrefix(ct, "text/event-stream") ||
		strings.HasPrefix(ct, "application/x-ndjson") ||
		strings.HasSuffix(endpoint, "/control-stream") ||
		strings.HasSuffix(endpoint, "/model-stream")
}

type countingReadCloser struct {
	rc    io.ReadCloser
	count atomic.Int64
}

func (c *countingReadCloser) Read(p []byte) (int, error) {
	n, err := c.rc.Read(p)
	if n > 0 {
		c.count.Add(int64(n))
	}
	return n, err
}

func (c *countingReadCloser) Close() error {
	return c.rc.Close()
}

// RelayServer forwards HTTP requests between downstream clients and upstream Manager.
type RelayServer struct {
	ManagerURL string
	ListenAddr string
	Router     *ForwardingRouter
	HTTPClient *http.Client
	Logger     *log.Logger

	listener  net.Listener
	server    *http.Server
	ready     chan struct{}
	stopPrune chan struct{}
	stopOnce  sync.Once
}

// NewRelayServer creates a RelayServer instance.
func NewRelayServer(managerURL, listenAddr string, logger *log.Logger) *RelayServer {
	if listenAddr == "" {
		listenAddr = fmt.Sprintf("0.0.0.0:%d", diagnosisclient.DefaultForwardPort)
	}
	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          512,
		MaxIdleConnsPerHost:   256,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
	return &RelayServer{
		ManagerURL: managerURL,
		ListenAddr: listenAddr,
		Router:     NewForwardingRouter(),
		Logger:     logger,
		HTTPClient: &http.Client{
			Transport: transport,
			Timeout:   0, // No blanket timeout to support large file downloads, SSE, and model-stream
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		ready:     make(chan struct{}),
		stopPrune: make(chan struct{}),
	}
}

// Addr returns the actual bound listening address.
func (s *RelayServer) Addr() string {
	if s.listener != nil {
		return s.listener.Addr().String()
	}
	return s.ListenAddr
}

// Start launches the relay HTTP server asynchronously.
func (s *RelayServer) Start() error {
	ln, err := net.Listen("tcp", s.ListenAddr)
	if err != nil {
		return fmt.Errorf("relay listener failed on %s: %w", s.ListenAddr, err)
	}
	s.listener = ln
	close(s.ready)

	mux := http.NewServeMux()
	mux.HandleFunc("/api/diagnosis/client/", s.handleForward)
	mux.HandleFunc("/api/diagnosis/client", s.handleForward)
	// Healthcheck endpoint for relay listener
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})

	s.server = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	go func() {
		if e := s.server.Serve(ln); e != nil && e != http.ErrServerClosed {
			if s.Logger != nil {
				s.Logger.Printf("[RelayServer] serve error: %v", e)
			}
		}
	}()

	// Periodic background pruning keeps stale route cleanup off the request hot path.
	if s.Router != nil && s.stopPrune != nil {
		go func() {
			ticker := time.NewTicker(10 * time.Minute)
			defer ticker.Stop()
			for {
				select {
				case <-s.stopPrune:
					return
				case now := <-ticker.C:
					s.Router.PruneStale(now.UTC())
				}
			}
		}()
	}

	if s.Logger != nil {
		s.Logger.Printf("[RelayServer] forwarding enabled, listening on %s -> %s", ln.Addr().String(), s.ManagerURL)
	}
	return nil
}

// WaitReady blocks until the relay server is listening.
func (s *RelayServer) WaitReady(ctx context.Context) error {
	select {
	case <-s.ready:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Shutdown stops the relay HTTP server gracefully.
func (s *RelayServer) Shutdown(ctx context.Context) error {
	s.stopOnce.Do(func() {
		if s.stopPrune != nil {
			close(s.stopPrune)
		}
	})
	if s.server != nil {
		return s.server.Shutdown(ctx)
	}
	if s.listener != nil {
		return s.listener.Close()
	}
	return nil
}

func (s *RelayServer) handleForward(w http.ResponseWriter, req *http.Request) {
	if s.ManagerURL == "" {
		http.Error(w, "upstream manager URL is empty", http.StatusBadGateway)
		return
	}

	endpoint := req.URL.Path
	trackRoute := !(req.Method == http.MethodGet && endpoint == "/api/diagnosis/client/capabilities")

	// Buffer request body ONLY for small control endpoints we inspect for routing/task metadata.
	// Everything else (including model-stream NDJSON, model-complete, tool results) streams zero-copy.
	var bodyBytes []byte
	var bodyReader io.Reader
	var streamedReqCounter *countingReadCloser
	if req.Body != nil {
		if needsReqBodyInspect(endpoint) {
			var buf bytes.Buffer
			if _, err := io.Copy(&buf, io.LimitReader(req.Body, 4<<20)); err != nil {
				http.Error(w, "reading request body failed", http.StatusBadRequest)
				return
			}
			bodyBytes = buf.Bytes()
			bodyReader = bytes.NewReader(bodyBytes)
		} else if trackRoute {
			streamedReqCounter = &countingReadCloser{rc: req.Body}
			bodyReader = streamedReqCounter
		} else {
			bodyReader = req.Body
		}
	}

	clientID := ""
	if trackRoute {
		clientID, _ = s.Router.IdentifyClient(req, bodyBytes)
		s.Router.RecordRequest(clientID, req.RemoteAddr, endpoint, int64(len(bodyBytes)))
	}

	// Build target URL pointing to Manager
	targetURL := strings.TrimRight(s.ManagerURL, "/") + req.URL.RequestURI()
	upstreamReq, err := http.NewRequestWithContext(req.Context(), req.Method, targetURL, bodyReader)
	if err != nil {
		http.Error(w, "constructing upstream request failed: "+err.Error(), http.StatusInternalServerError)
		return
	}
	if streamedReqCounter == nil && bodyBytes != nil {
		upstreamReq.ContentLength = int64(len(bodyBytes))
	} else if req.ContentLength >= 0 {
		upstreamReq.ContentLength = req.ContentLength
	}

	copyHeadersStrippingHopByHop(upstreamReq.Header, req.Header)

	// Forward client source IP
	clientIP, _, err := net.SplitHostPort(req.RemoteAddr)
	if err == nil && clientIP != "" {
		if prior := upstreamReq.Header.Get("X-Forwarded-For"); prior != "" {
			upstreamReq.Header.Set("X-Forwarded-For", prior+", "+clientIP)
		} else {
			upstreamReq.Header.Set("X-Forwarded-For", clientIP)
		}
	}
	if req.Host != "" {
		upstreamReq.Header.Set("X-Forwarded-Host", req.Host)
	}
	if clientID != "" {
		upstreamReq.Header.Set("X-Client-ID", clientID)
	}

	client := s.HTTPClient
	if client == nil {
		client = http.DefaultClient
	}

	resp, err := client.Do(upstreamReq)
	if streamedReqCounter != nil {
		s.Router.addBytesToManager(clientID, streamedReqCounter.count.Load())
	}
	if err != nil {
		if trackRoute {
			s.Router.RecordResponse(clientID, endpoint, http.StatusBadGateway, 0, nil, bodyBytes)
		}
		http.Error(w, "upstream manager unreachable: "+err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	copyHeadersStrippingHopByHop(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)

	flusher, _ := w.(http.Flusher)
	respCT := resp.Header.Get("Content-Type")

	// 1. Low-latency event/token streams (control-stream SSE, model-stream NDJSON): flush every chunk immediately.
	if isLowLatencyStream(endpoint, respCT) {
		if flusher != nil {
			flusher.Flush()
		}
		bufPtr := relayCopyBufPool.Get().(*[]byte)
		defer relayCopyBufPool.Put(bufPtr)
		buf := *bufPtr
		var totalCopied int64
		for {
			nr, rerr := resp.Body.Read(buf)
			if nr > 0 {
				nw, werr := w.Write(buf[:nr])
				if nw > 0 {
					totalCopied += int64(nw)
				}
				if flusher != nil {
					flusher.Flush()
				}
				if werr != nil {
					break
				}
			}
			if rerr != nil {
				break
			}
		}
		if trackRoute {
			s.Router.RecordResponse(clientID, endpoint, resp.StatusCode, totalCopied, nil, bodyBytes)
		}
		return
	}

	// 2. Small control responses (/register, /claim, errors): buffer to update router metadata.
	if needsRespBodyInspect(endpoint, resp.StatusCode) {
		respBodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		if trackRoute {
			s.Router.RecordResponse(clientID, endpoint, resp.StatusCode, int64(len(respBodyBytes)), respBodyBytes, bodyBytes)
		}
		_, _ = w.Write(respBodyBytes)
		return
	}

	// 3. Bulk downloads and ordinary responses: stream zero-copy without forced per-read Flush().
	bufPtr := relayCopyBufPool.Get().(*[]byte)
	defer relayCopyBufPool.Put(bufPtr)
	totalCopied, _ := io.CopyBuffer(w, resp.Body, *bufPtr)
	if trackRoute {
		s.Router.RecordResponse(clientID, endpoint, resp.StatusCode, totalCopied, nil, bodyBytes)
	}
}
