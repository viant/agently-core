package sdk

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

const datasourceGzipThreshold = 2048

// Each request owns its buffer. Reuse only the compressor, detached from
// the previous response before another request can take it.
var datasourceGzipWriters = sync.Pool{New: func() any {
	w, err := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed)
	if err != nil {
		panic(err)
	} // constant compression level
	return w
}}

func gzipDatasource(payload []byte) ([]byte, error) {
	var buf bytes.Buffer
	w := datasourceGzipWriters.Get().(*gzip.Writer)
	w.Reset(&buf)
	_, err := w.Write(payload)
	if closeErr := w.Close(); err == nil {
		err = closeErr
	}
	w.Reset(io.Discard)
	datasourceGzipWriters.Put(w)
	if err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Only gzip and identity are available here. An explicit coding overrides
// the wildcard, including when the client refuses gzip with q=0.
func acceptsDatasourceGzip(header http.Header) bool {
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
