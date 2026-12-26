package ui

import (
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	forgetypes "github.com/viant/forge/backend/types"
)

func TestPublishedWindowCompression(t *testing.T) {
	window := &forgetypes.Window{WindowKey: "example", View: forgetypes.View{Content: &forgetypes.Container{ID: strings.Repeat("item", 2400)}}}
	source := &publishedWindowFixture{variant: &forgetypes.WindowResourceVariant{Window: window, PublishedVersion: 41}}
	handler := NewEmbeddedHandlerWithAuthorization(t.TempDir(), nil, nil, nil, WithWindowResourceProvider(&windowAccessFixture{}), WithArtifactCohortWindowSourceForNamespaces("provider", source, nil, "catalog"))
	request := func(accept, tag string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/window/"+url.PathEscape("window://catalog/example"), nil)
		r.Header.Set("Accept-Encoding", accept)
		r.Header.Set("If-None-Match", tag)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	plain := request("gzip;q=0, *;q=1", "")
	zipped := request("gzip, br", "")
	if plain.Code != 200 || plain.Header().Get("Content-Encoding") != "" || zipped.Code != 200 || zipped.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("unexpected representations: %d/%d encoding=%q", plain.Code, zipped.Code, zipped.Header().Get("Content-Encoding"))
	}
	if zipped.Body.Len() >= plain.Body.Len() {
		t.Fatal("repetitive content did not shrink")
	}
	reader, err := gzip.NewReader(zipped.Body)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if err = reader.Close(); err != nil || !bytes.Equal(body, plain.Body.Bytes()) {
		t.Fatalf("response changed: %v", err)
	}
	for _, res := range []*httptest.ResponseRecorder{plain, zipped} {
		for _, key := range []string{"Accept-Encoding", "Cookie", "Authorization"} {
			if !strings.Contains(strings.Join(res.Header().Values("Vary"), ","), key) {
				t.Fatalf("missing Vary for %s", key)
			}
		}
		if res.Header().Get("X-Artifact-Version") != "41" || res.Header().Get("X-Artifact-Hash") != "abcdef" {
			t.Fatal("lost publication metadata")
		}
	}
	tag := zipped.Header().Get("ETag")
	if tag == "" || tag == plain.Header().Get("ETag") {
		t.Fatal("strong validators must distinguish representations")
	}
	if hit := request("gzip", tag); hit.Code != 304 || hit.Body.Len() != 0 || source.calls != 3 {
		t.Fatal("conditional request did not recheck admission")
	}
	if changed := request("identity", tag); changed.Code != 200 || !bytes.Equal(changed.Body.Bytes(), body) {
		t.Fatal("coding changed without a fresh response")
	}
	source.err = errors.New("revoked")
	if denied := request("gzip", tag); denied.Code != 403 || denied.Header().Get("Content-Encoding") != "" {
		t.Fatal("revocation did not win over a cache hit")
	}
	source.err = nil
	window.View.Content.ID = "item"
	if small := request("gzip", ""); small.Code != 200 || small.Header().Get("Content-Encoding") != "" {
		t.Fatal("small response compressed")
	}
}

func TestPersonalizedWindowCompression(t *testing.T) {
	provider := &publishedPresentationProvider{windowAccessFixture: &windowAccessFixture{}, features: []string{strings.Repeat("synthetic", 700)}}
	source := &publishedWindowFixture{variant: &forgetypes.WindowResourceVariant{Window: &forgetypes.Window{WindowKey: "example", Authorization: &forgetypes.AuthorizationSpec{Scope: "principal"}, View: forgetypes.View{Content: &forgetypes.Container{ID: "published"}}}}}
	handler := NewEmbeddedHandlerWithAuthorization(t.TempDir(), nil, nil, nil, WithWindowResourceProvider(provider), WithArtifactCohortWindowSourceForNamespaces("provider", source, nil, "catalog"))
	var tag string
	for i := 0; i < 2; i++ {
		w := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/window/"+url.PathEscape("window://catalog/example"), nil)
		req.Header.Set("Accept-Encoding", "gzip")
		req.Header.Set("If-None-Match", tag)
		handler.ServeHTTP(w, req)
		if w.Code != 200 || w.Header().Get("Cache-Control") != "private, no-store" || w.Header().Get("Content-Encoding") != "gzip" || provider.projections != i+1 {
			t.Fatalf("personalized read %d: status %d projections %d", i, w.Code, provider.projections)
		}
		tag = w.Header().Get("ETag")
	}
}
