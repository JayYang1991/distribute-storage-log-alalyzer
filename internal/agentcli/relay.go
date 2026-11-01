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
}

// ForwardingRouter maintains thread-safe forwarding routing state for multiple downstream clients.
type ForwardingRouter struct {
	mu            sync.RWMutex
	routes        map[string]*ClientRoute // clientID -> route
	tokenToClient map[string]string       // tokenHash -> clientID
	runToClient   map[string]string       // runID -> clientID
	ipToClient    map[string]string       // clientIP -> clientID
}

// NewForwardingRouter creates an initialized ForwardingRouter.
func NewForwardingRouter() *ForwardingRouter {
	return &ForwardingRouter{
		routes:        make(map[string]*ClientRoute),
		tokenToClient: make(map[string]string),
		runToClient:   make(map[string]string),
		ipToClient:    make(map[string]string),
	}
}

func clientTokenHash(token string) string {
	token = strings.TrimSpace(token)
	if token == "" {
		return ""
	}
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

// IdentifyClient attempts to deduce the ClientID and TokenHash from request metadata and body preview.
func (r *ForwardingRouter) IdentifyClient(req *http.Request, body []byte) (clientID, tokenHash string) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	// 1. Direct explicit header
	if id := strings.TrimSpace(req.Header.Get("X-Client-ID")); id != "" {
		clientID = id
	}

	// 2. Authorization Bearer Token
	auth := strings.TrimSpace(req.Header.Get("Authorization"))
	if strings.HasPrefix(auth, "Bearer ") {
		token := strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
		if token != "" {
			tokenHash = clientTokenHash(token)
			if mapped, ok := r.tokenToClient[tokenHash]; ok && mapped != "" {
				clientID = mapped
			}
		}
	}

	// 3. Inspect JSON body for client_id or task run_id if still unknown
	if len(body) > 0 {
		var peek struct {
			ClientID string `json:"client_id"`
			RunID    string `json:"run_id"`
		}
		if json.Unmarshal(body, &peek) == nil {
			if clientID == "" && peek.ClientID != "" {
				clientID = peek.ClientID
			}
			if clientID == "" && peek.RunID != "" {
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

	if clientID == "" {
		clientID = "unknown-client"
	}
	return clientID, tokenHash
}

// RecordRequest tracks a request arriving from a downstream client headed for Manager.
func (r *ForwardingRouter) RecordRequest(clientID, remoteAddr, endpoint string, reqBytes int64) {
	r.mu.Lock()
	defer r.mu.Unlock()

	route, exists := r.routes[clientID]
	now := time.Now().UTC()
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
			if cur, exists := r.ipToClient[host]; !exists || cur == clientID || cur == "" {
				r.ipToClient[host] = clientID
			}
		}
	}

	if len(r.routes) > 50 {
		for cid, rt := range r.routes {
			if rt == nil || now.Sub(rt.LastSeen) > 24*time.Hour {
				delete(r.routes, cid)
				if rt != nil && rt.TokenHash != "" {
					delete(r.tokenToClient, rt.TokenHash)
				}
			}
		}
	}

	route.LastSeen = now
	route.Status = "active"
	route.RequestCount++
	route.BytesSentToManager += reqBytes
	route.LastEndpoint = endpoint
}

// RecordResponse updates route metadata and active tasks based on Manager's response.
func (r *ForwardingRouter) RecordResponse(clientID, endpoint string, statusCode int, respBytes int64, respBody []byte, reqBody []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()

	route := r.routes[clientID]
	if route == nil {
		return
	}
	route.BytesSentToClient += respBytes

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
				tHash := clientTokenHash(regResp.Token)
				route.TokenHash = tHash
				pfx := regResp.Token
				if len(pfx) > 8 {
					pfx = pfx[:8] + "..."
				}
				route.TokenPrefix = pfx
				r.tokenToClient[tHash] = clientID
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
		cp := *route
		cp.ActiveTasks = append([]string(nil), route.ActiveTasks...)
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
		if now.Sub(route.LastSeen) > 24*time.Hour {
			delete(r.routes, cid)
			if route.TokenHash != "" {
				delete(r.tokenToClient, route.TokenHash)
			}
			for _, runID := range route.ActiveTasks {
				delete(r.runToClient, runID)
			}
			pruned++
		}
	}
	return pruned
}

// RelayServer forwards HTTP requests between downstream clients and upstream Manager.
type RelayServer struct {
	ManagerURL string
	ListenAddr string
	Router     *ForwardingRouter
	HTTPClient *http.Client
	Logger     *log.Logger

	listener net.Listener
	server   *http.Server
	ready    chan struct{}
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
		MaxIdleConns:          256,
		MaxIdleConnsPerHost:   64,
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
			Timeout:   0, // No blanket timeout to support large file downloads and long-polling
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		ready: make(chan struct{}),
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
		Handler: mux,
	}

	go func() {
		if e := s.server.Serve(ln); e != nil && e != http.ErrServerClosed {
			if s.Logger != nil {
				s.Logger.Printf("[RelayServer] serve error: %v", e)
			}
		}
	}()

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

	// Read body into memory for control requests up to 32MB
	var bodyBytes []byte
	var bodyReader io.Reader = req.Body
	if req.Body != nil {
		var buf bytes.Buffer
		n, err := io.Copy(&buf, io.LimitReader(req.Body, 32<<20))
		if err != nil {
			http.Error(w, "reading request body failed", http.StatusBadRequest)
			return
		}
		bodyBytes = buf.Bytes()
		bodyReader = bytes.NewReader(bodyBytes)
		_ = n
	}

	endpoint := req.URL.Path
	trackRoute := !(req.Method == http.MethodGet && endpoint == "/api/diagnosis/client/capabilities")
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

	// Copy all headers
	for k, vv := range req.Header {
		for _, v := range vv {
			upstreamReq.Header.Add(k, v)
		}
	}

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
	if err != nil {
		if trackRoute {
			s.Router.RecordResponse(clientID, endpoint, http.StatusBadGateway, 0, nil, bodyBytes)
		}
		http.Error(w, "upstream manager unreachable: "+err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	// Copy response headers
	for k, vv := range resp.Header {
		for _, v := range vv {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)

	flusher, _ := w.(http.Flusher)

	// For JSON control messages, buffer response to inspect tokens and tasks
	isStreaming := strings.HasPrefix(resp.Header.Get("Content-Type"), "application/octet-stream") ||
		strings.Contains(endpoint, "/materializations/") ||
		strings.Contains(endpoint, "/upgrade-package/")

	if !isStreaming {
		respBodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		if trackRoute {
			s.Router.RecordResponse(clientID, endpoint, resp.StatusCode, int64(len(respBodyBytes)), respBodyBytes, bodyBytes)
		}
		_, _ = w.Write(respBodyBytes)
		if flusher != nil {
			flusher.Flush()
		}
		return
	}

	// Streaming copy for materialization downloads and package binaries
	buf := make([]byte, 64*1024)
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
}
