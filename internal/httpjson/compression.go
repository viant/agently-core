// Package httpjson shares response negotiation for non-streaming JSON.
package httpjson

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

const GzipThreshold = 2048

// Each request owns its buffer. Reuse only the compressor, detached from
// the previous response before another request can take it.
var gzipWriters = sync.Pool{New: func() any {
	w, err := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed)
	if err != nil {
		panic(err)
	} // constant compression level
	return w
}}

func Gzip(header http.Header, payload []byte) ([]byte, error) {
	var buf bytes.Buffer
	w := gzipWriters.Get().(*gzip.Writer)
	w.Reset(&buf)
	_, err := w.Write(payload)
	if closeErr := w.Close(); err == nil {
		err = closeErr
	}
	w.Reset(io.Discard)
	gzipWriters.Put(w)
	if err != nil {
		return nil, err
	}
	header.Set("Content-Encoding", "gzip")
	header.Del("Content-Length")
	return buf.Bytes(), nil
}

// NegotiateGzip records both representation choices before any conditional read.
func NegotiateGzip(response, request http.Header) bool {
	response.Add("Vary", "Accept-Encoding")
	return response.Get("Content-Encoding") == "" && acceptsGzip(request)
}

// Only gzip and identity are available here. An explicit coding overrides
// the wildcard, including when the client refuses gzip with q=0.
func acceptsGzip(header http.Header) bool {
	gzipQ, wildcardQ, identityQ := -1.0, 0.0, 0.0
	for _, line := range header.Values("Accept-Encoding") {
		for item := range strings.SplitSeq(line, ",") {
			coding, params, weighted := strings.Cut(item, ";")
			coding = strings.TrimSpace(coding)
			q := 1.0
			if weighted {
				key, value, ok := strings.Cut(params, "=")
				weight, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
				if !ok || !strings.EqualFold(strings.TrimSpace(key), "q") || err != nil || !(weight >= 0 && weight <= 1) {
					q = 0
				} else {
					q = weight
				}
			}
			switch {
			case strings.EqualFold(coding, "gzip"):
				gzipQ = q
			case strings.EqualFold(coding, "identity"):
				identityQ = q
			case coding == "*":
				wildcardQ = q
			}
		}
	}
	if gzipQ < 0 {
		gzipQ = wildcardQ
	}
	return gzipQ > 0 && gzipQ >= identityQ
}
