package server

import (
	"compress/gzip"
	"io"
	"net/http"
	"strings"
	"sync"
)

// gzipMinBytes avoids wasting CPU on tiny responses where gzip header overhead
// outweighs savings.
const gzipMinBytes = 1024

var gzipWriterPool = sync.Pool{
	New: func() any {
		w, _ := gzip.NewWriterLevel(io.Discard, gzip.DefaultCompression)
		return w
	},
}

func gzipCompressibleContentType(ct string) bool {
	ct = strings.ToLower(strings.TrimSpace(ct))
	if i := strings.IndexByte(ct, ';'); i >= 0 {
		ct = strings.TrimSpace(ct[:i])
	}
	switch {
	case ct == "":
		return true
	case ct == "text/event-stream":
		return false
	case strings.HasPrefix(ct, "application/json"),
		strings.HasPrefix(ct, "text/"),
		ct == "application/javascript",
		ct == "application/xml",
		ct == "image/svg+xml":
		return true
	default:
		return false
	}
}

type gzipResponseWriter struct {
	http.ResponseWriter
	decided bool
	useGzip bool
	status  int
	buf     []byte
	gz      *gzip.Writer
}

func (w *gzipResponseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *gzipResponseWriter) Header() http.Header { return w.ResponseWriter.Header() }

func (w *gzipResponseWriter) WriteHeader(code int) {
	if w.decided {
		return
	}
	w.status = code
	// Streaming / non-body / already-encoded responses pass through immediately.
	ct := w.Header().Get("Content-Type")
	if code == http.StatusNoContent || code == http.StatusNotModified ||
		w.Header().Get("Content-Encoding") != "" ||
		!gzipCompressibleContentType(ct) {
		w.decided = true
		w.useGzip = false
		w.ResponseWriter.WriteHeader(code)
	}
}

func (w *gzipResponseWriter) startGzip() {
	w.decided = true
	w.useGzip = true
	w.Header().Del("Content-Length")
	w.Header().Set("Content-Encoding", "gzip")
	w.Header().Add("Vary", "Accept-Encoding")
	code := w.status
	if code == 0 {
		code = http.StatusOK
	}
	w.ResponseWriter.WriteHeader(code)
	gz := gzipWriterPool.Get().(*gzip.Writer)
	gz.Reset(w.ResponseWriter)
	w.gz = gz
}

func (w *gzipResponseWriter) startPlain() {
	w.decided = true
	w.useGzip = false
	if w.status != 0 {
		w.ResponseWriter.WriteHeader(w.status)
	}
}

func (w *gzipResponseWriter) Write(p []byte) (int, error) {
	if !w.decided {
		ct := w.Header().Get("Content-Type")
		if w.Header().Get("Content-Encoding") != "" || !gzipCompressibleContentType(ct) {
			w.startPlain()
		} else {
			w.buf = append(w.buf, p...)
			if len(w.buf) >= gzipMinBytes {
				w.startGzip()
				if _, err := w.gz.Write(w.buf); err != nil {
					return 0, err
				}
				w.buf = nil
			}
			return len(p), nil
		}
	}
	if w.useGzip {
		return w.gz.Write(p)
	}
	return w.ResponseWriter.Write(p)
}

func (w *gzipResponseWriter) Flush() {
	if !w.decided {
		w.startPlain()
		if len(w.buf) > 0 {
			_, _ = w.ResponseWriter.Write(w.buf)
			w.buf = nil
		}
	} else if w.useGzip && w.gz != nil {
		_ = w.gz.Flush()
	}
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *gzipResponseWriter) finish() {
	if !w.decided {
		if len(w.buf) >= gzipMinBytes && gzipCompressibleContentType(w.Header().Get("Content-Type")) && w.Header().Get("Content-Encoding") == "" {
			w.startGzip()
			_, _ = w.gz.Write(w.buf)
			w.buf = nil
		} else {
			w.startPlain()
			if len(w.buf) > 0 {
				_, _ = w.ResponseWriter.Write(w.buf)
				w.buf = nil
			}
		}
	}
	if w.useGzip && w.gz != nil {
		_ = w.gz.Close()
		w.gz.Reset(io.Discard)
		gzipWriterPool.Put(w.gz)
		w.gz = nil
	}
}

// withGzipResponse compresses JSON/text API responses >= 1KB when the client
// advertises Accept-Encoding: gzip. SSE (text/event-stream), HEAD, and already-
// compressed binary exports pass through untouched.
func withGzipResponse(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead || !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			next.ServeHTTP(w, r)
			return
		}
		gw := &gzipResponseWriter{ResponseWriter: w}
		defer gw.finish()
		next.ServeHTTP(gw, r)
	})
}
