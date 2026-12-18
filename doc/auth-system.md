# Authentication & authorization

Agently supports local login, JWT bearer, OAuth 2.0 with PKCE in BFF
(backend-for-frontend) mode, and mixed per-route policies. All three propagate
the caller's identity via `context.Context` so tools and MCP servers run under
the right user without any parameter plumbing.

## Packages

| Path | Role |
|---|---|
| [service/auth/](../service/auth/) | HTTP handlers: `/v1/api/auth/*` — providers, login, logout, OAuth initiate/callback, OOB, session, me |
| [internal/auth/](../internal/auth/) | `context.Context` keys, token store, claim extractor |
| [internal/auth/token/](../internal/auth/token/) | Token lifecycle (validate, refresh, rotate) |
| [service/auth/session/](../service/auth/session/) | Session cookie, CSRF, idle TTL |
| [protocol/mcp/manager/auth_token.go](../protocol/mcp/manager/auth_token.go) | Injects per-request MCP auth token (see [doc/mcp-integration.md](mcp-integration.md)) |
| [service/policy/](../service/policy/) | Workspace-configured visibility authorization for reports, windows, starter prompts, and intake profiles |

## Modes

### Local
Username/password against a workspace `oauth/local.yaml` user table. Useful for dev, admin, and air-gapped installs. Session is a signed cookie.

### Bearer JWT
Caller sends `Authorization: Bearer <jwt>`. The service validates against a configured OIDC issuer (JWKs refreshed on cache miss). No session cookie needed.

### OAuth BFF (PKCE)
For browser UIs that must not hold access tokens:

1. Client hits `/v1/api/auth/oauth/initiate`. Server generates PKCE verifier + state, returns an authorization URL.
2. User authenticates with the IdP; IdP redirects to `/v1/api/auth/oauth/callback?code=...`.
3. Server swaps code for tokens, stores them server-side keyed by session id, sets an opaque session cookie on the browser.
4. Subsequent calls carry only the cookie; the server attaches the real token to outbound calls (MCP servers, downstream services).
5. Refresh happens transparently on expiry.

Never exposes access or refresh tokens to the browser.

### Mixed
Per-server / per-tool policy. Examples:
- MCP server A requires the user's ID-token (OIDC).
- MCP server B requires a service-account bearer.
- Some internal tools skip auth entirely.

Policy is declared on `mcp/<server>.yaml` (`auth: bff | bearer | id_token | none`) and honoured by the manager.

## Session + cookies

- Session cookie (`agently_session` by default, configurable) is HttpOnly, SameSite, Secure-when-HTTPS.
- CSRF: state-based on initiate, double-submit token on sensitive endpoints.
- Idle TTL + absolute TTL, both configurable. Refresh extends idle, never absolute.

## Token refresh

Inside any request, `internal/auth` checks token expiry before use and
refreshes if needed. The refreshed token is written back to the session and
attached to `ctx` so downstream calls use the fresh one — no caller action.

## Propagation guarantee

Every agent tool call that targets an MCP server runs through:

```
ctx (session-attached)
 └─ mgr.WithAuthTokenContext(ctx, server)     (selects per-server token / policy)
      └─ proxy.CallTool(ctx, ...)             (attaches MCP auth option)
```

Caller code never sees the raw token.

## Workspace config

- `oauth/providers.yaml` — IdP registrations (client id/secret, scopes, audiences).
- `oauth/local.yaml` — local users (dev/admin only).
- `oauth/policies.yaml` — per-route / per-server policies.

## Extensibility

- **New IdP**: add a provider entry; if non-OIDC, implement a claim extractor under `service/auth/providers/`.
- **New session backing**: satisfy `session.Store` (default: in-memory; production: Redis/Datly).
- **New auth mode**: add a case to the MCP auth policy parser + token injector.

## Related docs

- [doc/authorization-policy.md](authorization-policy.md) — external MCP visibility policy and legacy Forge compatibility.
- [doc/mcp-integration.md](mcp-integration.md) — how auth reaches external tools.
- [doc/sdk.md](sdk.md) — which SDK surfaces honour OAuth automatically.

## Delegated grants with a provider profile

For a provider that exposes the signed-in account through a bearer-authenticated
HTTPS endpoint, configure the profile in the trusted workspace provider file.

```yaml
tokenResponse:
  tokenURL: https://identity.example.com/token
  resource: https://api.example.com/mcp
  userInfo:
    url: https://api.example.com/me
    subjectPath: account.id
```

Set the MCP server's `auth.scopes` to include profile access and the required tool
permissions. The server checks the confidential client, issuer, token endpoint,
resource, lifetime and scopes. It sends the bearer only to the configured
profile URL and requires a nonempty string at the selected JSON path. The
profile endpoint must reject invalid tokens. Redirects, missing identity and a
different account on refresh fail the exchange. Reusing an unexpired grant
does not call the profile endpoint. The policy applies only to server exchanges.

## Delegated opaque grants with OIDC identity

A provider with opaque access tokens can establish its account identity from a
signed ID token returned by the server's bound authorization-code exchange.
Declare this policy in `oauth/providers/<provider>.yaml`:

```yaml
tokenResponse:
  tokenURL: https://identity.example.com/token
  resource: https://api.example.com/
  subjectFromIDToken: true
```

This explicit option replaces `subjectPath`; configure exactly one identity
source. Existing plain-subject token-response providers keep their behavior.
The MCP requirement must select `tokenType: accessToken`, the same issuer and
resource, and include `openid` in its scopes. A confidential server-side OAuth
client and the exact pinned HTTPS token endpoint are required. Client secrets
remain in the client's protected `configURL`, outside provider metadata.

The native callback verifies the ID token using trusted provider keys, issuer,
client audience, nonce, lifetime and authorized-party claims. When supplied,
`at_hash` must bind it to the returned access token. A verified subject becomes
the linked account identity; the outgoing credential remains the opaque access
token. Raw client-supplied token imports cannot use this policy.

Refresh retains the linked subject when the provider omits an ID token. If a
refresh returns one, it is verified and must retain the original subject.
Malformed or changed identity fails without replacing the stored credential.
Connection ownership, native storage, refresh leases and workspace-token reuse
policies are unchanged.

## Session-import verification boundary

For auth-enabled workspaces, caller-supplied session tokens are verified before
session persistence or cookie creation. JWT-only workspaces use their configured
JWT keys. OAuth/mixed imports use trusted provider discovery/JWKS, expected
issuer, client/resource audiences, token lifetime and a common verified subject.
Client ID can come from the server-loaded OAuth client configuration; when no
resource audiences are configured, signed access tokens must include that client
ID. Issuer and keys never come from unverified token claims.

The session identity and scopes come only from verified material. Caller
`username`, `expiresAt` and refresh-token claims cannot grant identity, extend
signed token lifetime or add scopes. A supplied ID-token `at_hash` must match the
access token. Public raw opaque-token imports are rejected; existing server-owned
OAuth callback/OOB exchanges retain their separately validated flows. Local JWT
exchange in a mixed workspace requires the configured local key authority and
cannot replace a conflicting OAuth body identity. Explicitly auth-disabled
development mode remains open by configuration.

The legacy raw-token OOB handler uses the same import guard. CLI commands stop
when an explicit flag/environment token is rejected rather than authenticating
as another identity through a fallback flow. RSA/JWKS fixtures cover both handler
implementations, invalid signatures, expiration, issuer/audience/subject mismatch,
access-token binding, and normal config/discovery fallback. Normal protected
host application token shape was audited privately; no credentials or claim values belong
in test logs or documentation.
