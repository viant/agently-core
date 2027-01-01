package runtime

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"
	"github.com/viant/agently-core/app/executor"
	"github.com/viant/agently-core/service/auth"
	"github.com/viant/agently-core/service/ui/permittedview"
	"github.com/viant/agently-core/workspace"
	wscfg "github.com/viant/agently-core/workspace/config"
	"github.com/viant/authz/oauth"
	scyauth "github.com/viant/scy/auth"
)

func TestPresentationAccountProjectionFromHTTPProviderConfig(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	var userInfoCalls atomic.Int32
	var changeAfter atomic.Int32

	token := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{
		"iss": server.URL, "aud": "test-client", "sub": "test-user",
		"account": "21", "exp": time.Now().Add(5 * time.Minute).Unix(),
	})
	token.Header["kid"] = "test-key"
	signed, err := token.SignedString(key)
	require.NoError(t, err)
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kty": "RSA", "kid": "test-key", "alg": "RS256",
			"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()), "e": "AQAB",
		}}})
	})
	mux.HandleFunc("/userinfo", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+signed {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if n := userInfoCalls.Add(1); changeAfter.Load() > 0 && n > changeAfter.Load() {
			_, _ = w.Write([]byte(`{"sub":"test-user","account":"21","display":{"value":8}}`))
			return
		}
		_, _ = w.Write([]byte(`{"sub":"test-user","account":"21","display":{"value":7},"roles":["editor"],"features":["edit"],"groups":["writers"],"permissions":[{"type":"document","id":"1","permissions":["write"]}]}`))
	})

	for _, tc := range []struct {
		name       string
		projection map[string]string
		want       map[string]any
	}{
		{name: "absent", want: map[string]any{"id": "21"}},
		{name: "mapped", projection: map[string]string{"displayValue": "display.value"}, want: map[string]any{"id": "21", "displayValue": json.Number("7")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(oauth.HTTPIdentityConfig{
				Kind: "oidc-userinfo", Issuer: server.URL, Audience: "test-client", Algorithms: []string{"RS256"},
				UserInfoURL: server.URL + "/userinfo", JWKSURL: server.URL + "/jwks", JWKSRefreshInterval: "1h",
				TenantByAccount: map[string]string{"21": "test-tenant"},
				Mapping: oauth.HTTPIdentityMapping{
					Subject: "sub", AccountID: "account", JWTAccountID: "account", AccountProjection: tc.projection,
				},
			})
			require.NoError(t, err)
			root := t.TempDir()
			originalRoot := workspace.Root()
			workspace.SetRoot(root)
			t.Cleanup(func() { workspace.SetRoot(originalRoot) })
			t.Setenv("AGENTLY_RUNTIME_ROOT", root)
			t.Setenv("AGENTLY_STATE_PATH", filepath.Join(root, "state"))
			t.Setenv("AGENTLY_DB_DSN", "")
			t.Setenv("AGENTLY_DB_PATH", "")
			require.NoError(t, os.WriteFile(filepath.Join(root, "identity.json"), raw, 0600))
			config := &wscfg.Root{Raw: map[string]any{"ui": map[string]any{
				"presentation": map[string]any{"identityFile": "identity.json"},
			}}}
			options, err := configurePresentation(Options{}, root, config)
			require.NoError(t, err)

			startup, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			builder := executor.NewBuilder().
				WithModelFinder(reportCompositionModelFinder{}).
				WithAgentFinder(reportCompositionAgentFinder{}).
				WithSkipRegistryInitialize(true)
			require.NoError(t, options.ConfigureBuilder(startup, builder))
			runtime, err := builder.Build(startup)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, runtime.Close(context.Background())) })

			resolver := runtime.PresentationResolver()
			require.NotNil(t, resolver)
			before := userInfoCalls.Load()
			ctx := auth.InjectTokens(startup, &scyauth.Token{IDToken: signed})
			snapshot, err := resolver.Resolve(ctx, &permittedview.Request{IncludePrincipal: true})
			require.NoError(t, err)
			require.Equal(t, tc.want, snapshot.Account)
			require.Equal(t, "test-user", snapshot.Principal["subject"])
			require.Empty(t, snapshot.Principal["roles"])
			require.Empty(t, snapshot.Principal["features"])
			require.Empty(t, snapshot.Resources)
			require.Empty(t, snapshot.GlobalCapabilities)
			require.Nil(t, runtime.PermittedResolver)
			require.Nil(t, runtime.ToolAuthorizer)
			if len(tc.projection) == 0 {
				require.Equal(t, int32(1), userInfoCalls.Load()-before)
			} else {
				// A changed profile for the same subject and account cannot be
				// combined with a previously resolved set of principal facts.
				changeAfter.Store(userInfoCalls.Load() + 1)
				t.Cleanup(func() { changeAfter.Store(0) })
				stale, err := resolver.Resolve(ctx, &permittedview.Request{IncludePrincipal: true})
				require.ErrorIs(t, err, permittedview.ErrUnavailable)
				require.Nil(t, stale)
			}
		})
	}
}
