package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/viant/agently-core/service/auth/providerregistry"
	"github.com/viant/agently-core/workspace/repository/oauthprovider"
	authcfg "github.com/viant/mcp/client/auth/config"
	"golang.org/x/oauth2"
)

const fixtureProfileURL = "https://profile.example.test/me"

func TestProfileTokenResponseCallback(t *testing.T) {
	cfg := testDelegatedMCPConfig(false)
	provider := cfg.Auth.InlineProvider
	cfg.Auth.ProviderRef, cfg.Auth.InlineProvider = provider.ID, nil
	fixture := newMCPLinkFixtureWithConfig(t, cfg)
	policy := &oauthprovider.TokenResponse{TokenURL: "https://idp.test/token", Resource: testMCPResource,
		UserInfo: &oauthprovider.UserInfo{URL: fixtureProfileURL, SubjectPath: "account_id"}}
	doc := &oauthprovider.Document{OAuthProvider: *provider, TokenResponse: policy}
	registry := providerregistry.NewWithLoader(&fakeProviderLoader{docs: map[string]*oauthprovider.Document{provider.ID: doc}})
	fixture.delegated.registry, fixture.delegated.resolver.registry = registry, registry
	fixture.service.loadClientConfig = func(context.Context, string) (*oauth2.Config, error) {
		return &oauth2.Config{ClientID: testClientID, ClientSecret: "fixture-secret", Endpoint: oauth2.Endpoint{AuthURL: "https://idp.test/authorize", TokenURL: policy.TokenURL}}, nil
	}
	// The resource server owns this format. Its JWT-shaped token names a
	// different issuer and contains a subject that must never become the owner.
	raw := makeTestJWT(t, map[string]any{"iss": "https://other.example.test", "sub": "untrusted"})
	token := (&oauth2.Token{AccessToken: raw, TokenType: "Bearer", Expiry: time.Now().Add(time.Hour)}).WithExtra(map[string]any{"account_id": "ignored", "scope": "plan:read"})
	fixture.service.exchangeCode = func(_ context.Context, _ *oauth2.Config, _, _, verifier, resource string) (*oauth2.Token, error) {
		if verifier == "" || resource != testMCPResource {
			t.Fatal("missing exchange binding")
		}
		return token, nil
	}
	calls := 0
	ctx := oauthRefreshContext(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Method != http.MethodGet || r.URL.String() != fixtureProfileURL || r.Header.Get("Authorization") != "Bearer "+raw {
			t.Fatal("incorrect identity request")
		}
		return oauthRefreshResponse(r, 200, "application/json", `{"account_id":"verified-id"}`), nil
	})
	if _, err := fixture.service.completeOOBLink(ctx, testMCPServer, token, fixture.canonical, ""); err == nil || calls != 0 {
		t.Fatal("import admitted or sent to identity endpoint")
	}
	mux := fixture.mux()
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, fixture.request("POST", "/v1/api/auth/mcp/"+testMCPServer+"/initiate", true, fixture.service.keyring.mcpCSRFToken(fixture.session.ID)))
	redirect, _ := decodeJSONBody(t, rec)["authorizationURL"].(string)
	parsed, err := url.Parse(redirect)
	if err != nil || parsed.Query().Get("state") == "" {
		t.Fatal("missing callback state")
	}
	callback := func() int {
		req := fixture.request("GET", "/v1/api/auth/mcp/callback?code=test&state="+url.QueryEscape(parsed.Query().Get("state")), true, "")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req.WithContext(ctx))
		return rec.Code
	}
	if status := callback(); status != 200 || calls != 1 {
		t.Fatalf("callback HTTP %d, profile calls %d", status, calls)
	}
	stored, err := fixture.delegated.resolver.store.GetExact(ctx, fixture.canonical, DelegatedProviderStorageKey("default", provider.ID))
	if err != nil || stored == nil || stored.Subject != "verified-id" || stored.Resource != testMCPResource || stored.Issuer != authcfg.NormalizeIssuer(testIssuer) {
		t.Fatal("incorrect stored grant")
	}
	if callback() != 400 || calls != 1 {
		t.Fatal("replayed callback reached profile endpoint")
	}
}

func TestProfileTokenResponseRefresh(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		ok         bool
	}{
		{"same", `{"id":"synthetic-subject"}`, true},
		{"changed", `{"id":"different"}`, false},
		{"missing", `{}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newFakeDelegatedStore()
			original := seededSampleToken(time.Now().Add(-time.Minute))
			store.seed(original)
			doc := sampleProviderDoc(false)
			doc.TokenResponse = &oauthprovider.TokenResponse{TokenURL: "https://idp.example.invalid/token", Resource: original.Resource, UserInfo: &oauthprovider.UserInfo{URL: fixtureProfileURL, SubjectPath: "id"}}
			resolver := newTestResolver(t, store, doc)
			resolver.loadClientConfig = func(context.Context, string) (*oauth2.Config, error) {
				return &oauth2.Config{ClientID: "fixture", ClientSecret: "fixture-secret", Endpoint: oauth2.Endpoint{TokenURL: doc.TokenResponse.TokenURL}}, nil
			}
			resolver.refreshToken = func(context.Context, *oauth2.Config, *oauth2.Token, []string, string) (*oauth2.Token, error) {
				return opaqueResponse("ignored", time.Now()), nil
			}
			calls := 0
			client := &http.Client{Transport: oauthRefreshRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.Header.Get("Authorization") != "Bearer opaque-fixture" {
					t.Fatal("refresh did not check new token")
				}
				return oauthRefreshResponse(r, 200, "application/json", tc.body), nil
			})}
			ctx := context.WithValue(delegatedCtx(original.Username), oauth2.HTTPClient, client)
			_, err := resolver.Resolve(ctx, sampleRequirement())
			if (err == nil) != tc.ok || calls != 1 {
				t.Fatalf("profile requests=%d err=%v", calls, err)
			}
			stored, err := store.GetExact(ctx, original.Username, original.Provider)
			if err != nil || stored == nil || stored.Subject != original.Subject {
				t.Fatal("lost original identity")
			}
			if !tc.ok && stored.AccessToken != original.AccessToken {
				t.Fatal("invalid refresh persisted")
			}
			if tc.ok {
				if _, err := resolver.Resolve(ctx, sampleRequirement()); err != nil || calls != 1 || stored.AccessToken != "opaque-fixture" {
					t.Fatal("grant was not reused")
				}
			}
		})
	}
}

func TestProfileTokenResponseRejectsUnsafeResponses(t *testing.T) {
	policy := &oauthprovider.TokenResponse{UserInfo: &oauthprovider.UserInfo{URL: fixtureProfileURL, SubjectPath: "id"}}
	req := sampleRequirement()
	now := time.Now()
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"redirect", 302, ""}, {"denied", 403, "private-error"}, {"oversize", 200, `{"id":"valid"}` + strings.Repeat(" ", 65536)}, {"invalid", 200, `{"id":123}`}, {"trailing", 200, `{"id":"valid"}{}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			ctx := oauthRefreshContext(func(r *http.Request) (*http.Response, error) {
				calls++
				resp := oauthRefreshResponse(r, tc.status, "application/json", tc.body)
				resp.Header.Set("Location", "https://other.example.test/")
				return resp, nil
			})
			token := opaqueResponse("owner", now).WithExtra(map[string]any{"scope": req.Scopes})
			_, err := validateTokenResponse(ctx, policy, &req, token, nil, now, nil)
			if err == nil || calls != 1 || strings.Contains(err.Error(), "private-error") {
				t.Fatalf("identity rejection calls=%d err=%v", calls, err)
			}
		})
	}
	ctx := oauthRefreshContext(func(r *http.Request) (*http.Response, error) {
		t.Fatal("rejected grant sent to profile")
		return nil, nil
	})
	if _, err := validateTokenResponse(ctx, policy, &req, opaqueResponse("owner", now), nil, now, nil); err == nil {
		t.Fatal("missing scopes accepted")
	}
	expired := opaqueResponse("owner", now.Add(-2*time.Hour)).WithExtra(map[string]any{"scope": req.Scopes})
	if _, err := validateTokenResponse(ctx, policy, &req, expired, nil, now, nil); err == nil {
		t.Fatal("expired grant accepted")
	}
	ctx = oauthRefreshContext(func(r *http.Request) (*http.Response, error) { return nil, context.Canceled })
	token := opaqueResponse("owner", now).WithExtra(map[string]any{"scope": req.Scopes})
	if _, err := validateTokenResponse(ctx, policy, &req, token, nil, now, nil); !errors.Is(err, context.Canceled) {
		t.Fatal("lost cancellation")
	}
}
