package auth

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/viant/agently-core/service/auth/providerregistry"
	"github.com/viant/agently-core/workspace/repository/oauthprovider"
	authcfg "github.com/viant/mcp/client/auth/config"
	"golang.org/x/oauth2"
)

// tokenResponsePolicy applies only to grants fetched by the server from the
// configured token endpoint. Never use it for client-supplied tokens (OOB or
// session import): response extras in those envelopes are not authoritative.
func tokenResponsePolicy(ctx context.Context, registry *providerregistry.Registry, resolved *resolvedProvider, requirement *authcfg.Requirement, cfg *oauth2.Config) (*oauthprovider.TokenResponse, error) {
	if registry == nil {
		return nil, nil
	}
	doc, err := registry.Provider(ctx, resolved.refKey)
	if providerregistry.IsNotFound(err) {
		return nil, nil // Inline providers cannot enable this policy.
	}
	if err != nil {
		return nil, err
	}
	policy := doc.TokenResponse
	if policy == nil {
		return nil, nil
	}
	if doc.Disabled || providerregistry.GloballyDisabled() {
		return nil, fmt.Errorf("token-response provider is disabled")
	}
	if requirement.TokenType != authcfg.TokenTypeAccessToken {
		return nil, fmt.Errorf("token-response grants require tokenType=accessToken")
	}
	if cfg == nil || strings.TrimSpace(cfg.ClientID) == "" || strings.TrimSpace(cfg.ClientSecret) == "" {
		return nil, fmt.Errorf("token-response grants require a confidential OAuth client")
	}
	endpoint, err := url.Parse(policy.TokenURL)
	if err != nil || endpoint.Scheme != "https" || endpoint.Host == "" || endpoint.User != nil || endpoint.RawQuery != "" || endpoint.Fragment != "" || cfg.Endpoint.TokenURL != policy.TokenURL {
		return nil, fmt.Errorf("token-response grants require the pinned HTTPS token endpoint")
	}
	if strings.TrimSpace(policy.Resource) == "" || !exactURLEqual(policy.Resource, requirement.Resource) {
		return nil, fmt.Errorf("token-response resource does not match the MCP requirement")
	}
	if authcfg.NormalizeIssuer(requirement.Issuer) != authcfg.NormalizeIssuer(doc.Issuer) || strings.TrimSpace(doc.Issuer) == "" {
		return nil, fmt.Errorf("token-response issuer does not match the provider")
	}
	if profile := policy.UserInfo; profile != nil {
		if policy.SubjectPath != "" || policy.SubjectFromIDToken || strings.TrimSpace(profile.SubjectPath) == "" {
			return nil, fmt.Errorf("token-response requires a single subject source and a userInfo subject path")
		}
		u, err := url.Parse(profile.URL)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(profile.URL, "#") {
			return nil, fmt.Errorf("token-response requires a pinned HTTPS userInfo endpoint")
		}
		if len(normalizeScopes(requirement.Scopes)) == 0 {
			return nil, fmt.Errorf("userInfo requires explicit MCP scopes")
		}
	} else if (strings.TrimSpace(policy.SubjectPath) != "") == policy.SubjectFromIDToken {
		return nil, fmt.Errorf("token-response requires exactly one of subjectPath or subjectFromIDToken")
	}
	if policy.SubjectFromIDToken && !scopesCover(requirement.Scopes, []string{"openid"}) {
		return nil, fmt.Errorf("OIDC token-response identity requires the openid scope")
	}
	return policy, nil
}

func tokenResponseSubject(lookup func(string) any, path string) string {
	parts := strings.Split(path, ".")
	value := lookup(parts[0])
	for _, part := range parts[1:] {
		object, ok := value.(map[string]interface{})
		if !ok {
			return ""
		}
		value = object[part]
	}
	subject, _ := value.(string)
	return strings.TrimSpace(subject)
}

// validateTokenResponse receives only a response from an authenticated server
// exchange. Issuer/resource come from its pinned provider policy, not decoded
// token claims. A configured userInfo endpoint must confirm the account on
// every exchange, including refreshes with no subject in the token response.
func validateTokenResponse(ctx context.Context, policy *oauthprovider.TokenResponse, requirement *authcfg.Requirement, token *oauth2.Token, previous *OAuthToken, now time.Time, identity *verifiedGrant) (*verifiedGrant, error) {
	if token == nil || strings.TrimSpace(token.AccessToken) == "" || !strings.EqualFold(token.TokenType, "bearer") || !token.Expiry.After(now) {
		return nil, fmt.Errorf("token response requires a bearer access token with a future expiration")
	}
	scopes, present := oauthResponseScopes(token)
	// A refresh may omit unchanged scopes. An explicit reduction is binding.
	if !present && token.Extra("scope") == nil && previous != nil {
		scopes = previous.Scopes
	}
	if !scopesCover(scopes, requirement.Scopes) {
		return nil, fmt.Errorf("token response scopes do not cover the MCP requirement")
	}
	var subject string
	switch {
	case policy.UserInfo != nil:
		var err error
		subject, err = fetchTokenSubject(ctx, policy.UserInfo, token)
		if err != nil {
			return nil, err
		}
	case policy.SubjectFromIDToken:
		if identity != nil {
			subject = identity.subject
		}
		if subject == "" && previous == nil {
			return nil, fmt.Errorf("token response requires a verified OIDC identity")
		}
	default:
		subject = tokenResponseSubject(token.Extra, policy.SubjectPath)
	}
	if previous != nil {
		if subject != "" && subject != previous.Subject {
			return nil, fmt.Errorf("token refresh changed the provider subject")
		}
		if subject == "" {
			subject = previous.Subject
		}
	}
	if subject == "" {
		return nil, fmt.Errorf("token response carries no provider subject at %q", policy.SubjectPath)
	}
	return &verifiedGrant{
		issuer: authcfg.NormalizeIssuer(requirement.Issuer), subject: subject,
		scopes: normalizeScopes(scopes), accessExpiresAt: token.Expiry,
	}, nil
}

// fetchTokenSubject is only called for the server's own bound exchange.
// Never use a profile URL or identity supplied by a caller or by token extras.
func fetchTokenSubject(ctx context.Context, profile *oauthprovider.UserInfo, token *oauth2.Token) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, profile.URL, nil)
	if err != nil {
		return "", fmt.Errorf("invalid userInfo request")
	}
	req.Header.Set("Accept", "application/json")
	token.SetAuthHeader(req)
	client := pinnedOAuthClient(ctx)
	client.Jar = nil
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("userInfo request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("userInfo returned HTTP %d", resp.StatusCode)
	}
	const limit = 64 << 10
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return "", fmt.Errorf("read userInfo: %w", err)
	}
	var fields map[string]any
	if len(body) > limit || json.Unmarshal(body, &fields) != nil {
		return "", fmt.Errorf("invalid userInfo response")
	}
	subject := tokenResponseSubject(func(key string) any { return fields[key] }, profile.SubjectPath)
	if subject == "" {
		return "", fmt.Errorf("userInfo subject missing")
	}
	return subject, nil
}

// Keep the endpoint pin effective across HTTP redirects. Preserve configured
// transports (including test transports) while rejecting token redirects.
func pinnedTokenExchangeContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, oauth2.HTTPClient, pinnedOAuthClient(ctx))
}

func pinnedOAuthClient(ctx context.Context) *http.Client {
	client := &http.Client{Timeout: 30 * time.Second}
	if configured, ok := ctx.Value(oauth2.HTTPClient).(*http.Client); ok && configured != nil {
		copy := *configured
		client = &copy
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return client
}
