package manager

import (
	"compress/gzip"
	"io"
	"net/http"
	"strings"
	"sync"
)

var gzipWriterPool = sync.Pool{
	New: func() interface{} {
		gw, _ := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed)
		return gw
	},
}

func shouldSkipGzipPath(path string) bool {
	if path == "/api/ha/snapshot" {
		return true
	}
	for _, seg := range []string{"/events", "/control-stream", "/stream", "/download", "/content", "/bundle", "/upload", "/export"} {
		if strings.HasSuffix(path, seg) || strings.Contains(path, seg+"/") {
			return true
		}
	}
	return false
}

func shouldSkipGzipContentType(ct string) bool {
	if ct == "" {
		return false
	}
	ct = strings.ToLower(ct)
	for _, skip := range []string{"text/event-stream", "application/octet-stream", "application/gzip", "application/zip", "image/", "video/", "audio/"} {
		if strings.HasPrefix(ct, skip) {
			return true
		}
	}
	return false
}

type gzipResponseWriter struct {
	http.ResponseWriter
	gw          *gzip.Writer
	decided     bool
	useGzip     bool
	wroteHeader bool
}

func (w *gzipResponseWriter) decide(status int) {
	if w.decided {
		return
	}
	w.decided = true
	if status == http.StatusNoContent || status == http.StatusNotModified || (status >= 100 && status < 200) {
		return
	}
	if w.Header().Get("Content-Encoding") != "" {
		return
	}
	if shouldSkipGzipContentType(w.Header().Get("Content-Type")) {
		return
	}
	w.useGzip = true
	w.Header().Set("Content-Encoding", "gzip")
	w.Header().Del("Content-Length")
	w.Header().Add("Vary", "Accept-Encoding")
	gw := gzipWriterPool.Get().(*gzip.Writer)
	gw.Reset(w.ResponseWriter)
	w.gw = gw
}

func (w *gzipResponseWriter) WriteHeader(status int) {
	w.decide(status)
	w.wroteHeader = true
	w.ResponseWriter.WriteHeader(status)
}

func (w *gzipResponseWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		if w.Header().Get("Content-Type") == "" {
			w.Header().Set("Content-Type", http.DetectContentType(p))
		}
		w.WriteHeader(http.StatusOK)
	}
	if w.useGzip && w.gw != nil {
		return w.gw.Write(p)
	}
	return w.ResponseWriter.Write(p)
}

func (w *gzipResponseWriter) Flush() {
	if w.useGzip && w.gw != nil {
		_ = w.gw.Flush()
	}
	if fl, ok := w.ResponseWriter.(http.Flusher); ok {
		fl.Flush()
	}
}

func (w *gzipResponseWriter) close() {
	if w.gw != nil {
		_ = w.gw.Close()
		w.gw.Reset(io.Discard)
		gzipWriterPool.Put(w.gw)
		w.gw = nil
	}
}

func (s *Server) gzipMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead || !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") || shouldSkipGzipPath(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		if strings.EqualFold(r.Header.Get("Connection"), "upgrade") || r.Header.Get("Upgrade") != "" {
			next.ServeHTTP(w, r)
			return
		}
		gzw := &gzipResponseWriter{ResponseWriter: w}
		defer gzw.close()
		next.ServeHTTP(gzw, r)
	})
}
