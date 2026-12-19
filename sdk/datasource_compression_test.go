package sdk

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	dsproto "github.com/viant/agently-core/protocol/datasource"
	"github.com/viant/agently-core/sdk/api"
)

type compressionBackend struct {
	Backend
	calls atomic.Int32
	rows  []map[string]any
}

func (b *compressionBackend) FetchDatasource(context.Context, *api.FetchDatasourceInput) (*api.FetchDatasourceOutput, error) {
	b.calls.Add(1)
	return &api.FetchDatasourceOutput{Rows: b.rows}, nil
}

func TestDatasourceHTTPCompression(t *testing.T) {
	// Synthetic catalog. Exercise the actual HTTP handler and client decoding.
	b := &compressionBackend{}
	for i := 0; i < 2000; i++ {
		b.rows = append(b.rows, map[string]any{"id": i, "label": fmt.Sprintf("Example %d", i), "description": strings.Repeat("example text ", 94)})
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/api/datasources/{id}/fetch", handleFetchDatasource(b))
	srv := httptest.NewServer(mux)
	defer srv.Close()
	fetch := func(encoding string) []byte {
		started := time.Now()
		req, err := http.NewRequest(http.MethodPost, srv.URL+"/v1/api/datasources/items/fetch?perf=1", strings.NewReader("{}"))
		require.NoError(t, err)
		if encoding != "" {
			req.Header.Set("Accept-Encoding", encoding)
		}
		resp, err := srv.Client().Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		require.Equal(t, 200, resp.StatusCode)
		require.Equal(t, "application/json", resp.Header.Get("Content-Type"))
		wire, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		t.Logf("accept=%q received=%d duration=%v timing=%s", encoding, len(wire), time.Since(started), resp.Header.Get("Server-Timing"))
		if encoding == "" {
			require.True(t, resp.Uncompressed)
			return wire
		}
		if encoding == "identity" {
			require.Empty(t, resp.Header.Get("Content-Encoding"))
			return wire
		}
		require.Equal(t, "gzip", resp.Header.Get("Content-Encoding"))
		require.Contains(t, resp.Header.Values("Vary"), "Accept-Encoding")
		require.Contains(t, resp.Header.Get("Server-Timing"), "ds_gzip;dur=")
		require.Less(t, len(wire), 250000)
		z, err := gzip.NewReader(bytes.NewReader(wire))
		require.NoError(t, err)
		defer z.Close()
		decoded, err := io.ReadAll(z)
		require.NoError(t, err)
		return decoded
	}
	plain := fetch("identity")
	require.True(t, json.Valid(plain))
	require.Equal(t, plain, fetch("gzip, deflate, br, zstd"))
	require.Equal(t, plain, fetch("gzip"))
	require.Equal(t, plain, fetch(""))
	require.Equal(t, int32(4), b.calls.Load())
}

func TestDatasourceCompressionNegotiation(t *testing.T) {
	for _, tc := range []struct {
		accept string
		size   int
		want   string
	}{
		{"gzip", 2048, ""}, {"gzip", 2049, "gzip"}, {"", 4096, ""}, {"identity", 4096, ""},
		{"br", 4096, ""}, {"GZip;q=0.8, br", 4096, "gzip"}, {"gzip;q=0, *;q=1", 4096, ""},
		{"gzip;q=0.1, identity;q=1", 4096, ""}, {"*", 4096, "gzip"}, {"gzip;q=invalid", 4096, ""},
	} {
		t.Run(fmt.Sprintf("%s/%d", tc.accept, tc.size), func(t *testing.T) {
			const fixed = "{\"rows\":[{\"s\":\"\"}]}\n"
			b := &compressionBackend{rows: []map[string]any{{"s": strings.Repeat("a", tc.size-len(fixed))}}}
			req := httptest.NewRequest(http.MethodPost, "/fetch", strings.NewReader("{}"))
			req.SetPathValue("id", "items")
			req.Header.Set("Accept-Encoding", tc.accept)
			w := httptest.NewRecorder()
			w.Header().Set("Vary", "Authorization")
			handleFetchDatasource(b)(w, req)
			require.Equal(t, 200, w.Code)
			require.Equal(t, tc.want, w.Header().Get("Content-Encoding"))
			require.Contains(t, w.Header().Values("Vary"), "Authorization")
			require.Contains(t, w.Header().Values("Vary"), "Accept-Encoding")
			require.Empty(t, w.Header().Get("Server-Timing"))
			if tc.want == "" {
				require.Equal(t, tc.size, w.Body.Len())
			}
		})
	}
}

func TestPublishedDatasourceCompression(t *testing.T) {
	calls := 0
	registry, opens, _ := cohortTestRegistry(t, func(context.Context, *dsproto.DataSource, map[string]interface{}, map[string]any) (*api.FetchDatasourceOutput, error) {
		calls++
		return &api.FetchDatasourceOutput{Rows: []map[string]any{{"label": strings.Repeat("demo", 1024)}}}, nil
	})
	legacy := &dsStubBackend{}
	handler := handleFetchDatasourceWithBindings(legacy, registry)
	r := httptest.NewRequest(http.MethodPost, "/v1/api/datasources/connectors/fetch?cohort=1&windowId=window-1", strings.NewReader("{}"))
	r.SetPathValue("id", "connectors")
	r.Header.Set("Mcp-Session-Id", "session-1")
	r.Header.Add("Accept-Encoding", "br")
	r.Header.Add("Accept-Encoding", "gzip")
	r = r.WithContext(cohortTestContext("alice", "session-1"))
	w := httptest.NewRecorder()
	handler(w, r)
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, "gzip", w.Header().Get("Content-Encoding"))
	require.Equal(t, 1, calls)
	require.Equal(t, 2, *opens)
	require.Zero(t, legacy.fetchCalls)
}

func TestDatasourceCompressionLeavesErrorsAndExistingEncodingsAlone(t *testing.T) {
	for _, tc := range []struct {
		name     string
		backend  Backend
		status   int
		encoding string
	}{
		{"invalid output", &compressionBackend{rows: []map[string]any{{"value": make(chan int)}}}, 500, ""},
		{"upstream failure", scopedFetchErrorBackend{err: fmt.Errorf("%s", strings.Repeat("failure", 500))}, 500, ""},
		{"already encoded", &compressionBackend{rows: []map[string]any{{"value": strings.Repeat("item", 1024)}}}, 200, "br"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/fetch", strings.NewReader("{}"))
			r.SetPathValue("id", "items")
			r.Header.Set("Accept-Encoding", "gzip")
			w := httptest.NewRecorder()
			if tc.encoding != "" {
				w.Header().Set("Content-Encoding", tc.encoding)
			}
			handleFetchDatasource(tc.backend)(w, r)
			require.Equal(t, tc.status, w.Code)
			require.Equal(t, tc.encoding, w.Header().Get("Content-Encoding"))
			require.True(t, json.Valid(w.Body.Bytes()))
		})
	}
}
