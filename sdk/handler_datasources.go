package sdk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	convdata "github.com/viant/agently-core/app/store/data"
	dsproto "github.com/viant/agently-core/protocol/datasource"
	"github.com/viant/agently-core/protocol/primitive/observe"
	identity "github.com/viant/agently-core/protocol/resource"
	runtimerequestctx "github.com/viant/agently-core/runtime/requestctx"
	"github.com/viant/agently-core/sdk/api"
	dssvc "github.com/viant/agently-core/service/datasource"
	"github.com/viant/agently-core/service/policy"
	"github.com/viant/agently-core/service/ui/permittedview"
	"github.com/viant/authz"
	"github.com/viant/authz/gating"
	"github.com/viant/jsonrpc"
)

// ErrDatasourceStackNotConfigured is returned by Backend implementations that
// have not wired the datasource / overlay services. HTTP handlers translate
// it into 501 Not Implemented so clients can distinguish from transient
// errors.
var ErrDatasourceStackNotConfigured = errors.New("datasource stack not configured")

func handleFetchDatasource(client Backend) http.HandlerFunc {
	return handleFetchDatasourceWithBindings(client, nil)
}
func handleFetchDatasourceWithBindings(client Backend, bindings *PublishedWindowBindings) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		var timings *datasourceTimingCollector
		trace := os.Getenv("BACKEND_PRIMITIVE_TRACE") == "1"
		perf := r.URL.Query().Get("perf") == "1"
		if perf || trace {
			timings = &datasourceTimingCollector{trace: trace}
			r = r.WithContext(observe.WithObserver(r.Context(), timings))
		}
		if trace {
			defer func() { log.Printf("primitive datasource timing (nested spans overlap): %s", timings.traceJSON()) }()
		}
		id := strings.TrimSpace(r.PathValue("id"))
		if id == "" {
			httpError(w, http.StatusBadRequest, fmt.Errorf("datasource id is required"))
			return
		}
		var in api.FetchDatasourceInput
		if err := decodeJSONBody(r, &in); err != nil {
			httpError(w, http.StatusBadRequest, err)
			return
		}
		in.ID = id
		ctx := runtimerequestctx.WithUIBridgeSessionID(r.Context(), r.Header.Get("Mcp-Session-Id"))
		ctx = runtimerequestctx.WithUIWindowID(ctx, r.URL.Query().Get("windowId"))
		convID := strings.TrimSpace(in.ConversationID)
		if convID == "" {
			convID = strings.TrimSpace(r.URL.Query().Get("conversationId"))
		}
		if convID != "" {
			if err := authorizeDatasourceConversation(ctx, client, convID); err != nil {
				httpError(w, statusForDatasourceConversationErr(err), err)
				return
			}
			ctx = runtimerequestctx.WithConversationID(ctx, convID)
			in.ConversationID = convID
		}
		var out *api.FetchDatasourceOutput
		var err error
		var handled bool
		if bindings != nil && r.URL.Query().Get("windowId") != "" && r.Header.Get("Mcp-Session-Id") != "" {
			out, handled, err = bindings.Fetch(ctx, r.URL.Query().Get("windowId"), in.ID, in.Inputs, in.WindowParameters)
		}
		if !handled {
			if r.URL.Query().Get("cohort") == "1" {
				if perf {
					setDatasourceTimingHeader(w, timings, started)
				}
				if bindings != nil && r.URL.Query().Get("windowId") != "" && r.Header.Get("Mcp-Session-Id") != "" {
					// A verified caller lost only its server-side window binding,
					// for example across a host restart. The UI may reopen the
					// metadata once; this endpoint never creates a binding.
					httpJSON(w, http.StatusForbidden, map[string]string{
						"error": "window binding required", "code": "window_binding_required", "scope": "window",
					})
					return
				}
				writeDatasourceFetchError(w, identity.ErrResourceDenied, nil)
				return
			}
			if bindings != nil && r.URL.Query().Get("windowId") != "" && r.Header.Get("Mcp-Session-Id") != "" {
				ctx = dssvc.WithUnboundWindowProviderGuard(ctx, bindings.protectedProviderIdentities())
			}
			out, err = client.FetchDatasource(ctx, &in)
		}
		if err != nil {
			if perf {
				setDatasourceTimingHeader(w, timings, started)
			}
			resource := in.Resource
			if handled {
				resource = nil
			} // browser provenance never classifies cohort denial
			writeDatasourceFetchError(w, err, resource)
			return
		}
		if out == nil {
			out = &api.FetchDatasourceOutput{}
		}
		if out.Rows == nil {
			out.Rows = make([]map[string]interface{}, 0)
		}
		encode := observe.Start(ctx, "datasource.response.encode", observe.Labels{})
		payload := encodeHTTPJSON(w, out)
		if payload == nil {
			encode.End(observe.Error, observe.CacheUnknown)
			return
		}
		encode.End(observe.OK, observe.CacheUnknown)
		w.Header().Add("Vary", "Accept-Encoding")
		if len(payload) > datasourceGzipThreshold && w.Header().Get("Content-Encoding") == "" && acceptsDatasourceGzip(r.Header) {
			span := observe.Start(ctx, "datasource.response.gzip", observe.Labels{})
			compressed, err := gzipDatasource(payload)
			span.End(observe.OutcomeFor(err), observe.CacheUnknown)
			if err != nil {
				log.Printf("sdk datasource gzip failed: %v", err)
				http.Error(w, "Response compression failed", http.StatusInternalServerError)
				return
			}
			payload = compressed
			w.Header().Set("Content-Encoding", "gzip")
			w.Header().Del("Content-Length")
		}
		if perf {
			setDatasourceTimingHeader(w, timings, started)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload)
	}
}

func handleInvalidateDatasourceCache(client Backend) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimSpace(r.PathValue("id"))
		if id == "" {
			httpError(w, http.StatusBadRequest, fmt.Errorf("datasource id is required"))
			return
		}
		inputsHash := strings.TrimSpace(r.URL.Query().Get("inputsHash"))
		if err := client.InvalidateDatasourceCache(r.Context(), &api.InvalidateDatasourceCacheInput{
			ID: id, InputsHash: inputsHash,
		}); err != nil {
			writeDatasourceError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func handleListLookupRegistry(client Backend) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctxParam := strings.TrimSpace(r.URL.Query().Get("context"))
		if ctxParam == "" {
			httpError(w, http.StatusBadRequest, fmt.Errorf("context query parameter is required (e.g. ?context=template:foo)"))
			return
		}
		query := r.URL.Query()
		input := &api.ListLookupRegistryInput{Context: ctxParam, ProviderIdentity: query.Get("providerIdentity"), StarterTaskID: query.Get("starterTaskId"), StarterTaskFingerprint: query.Get("starterTaskFingerprint")}
		if owner := strings.TrimSpace(r.URL.Query().Get("owner")); owner != "" {
			input.Owner = &identity.ResourceRef{URI: owner, Revision: r.URL.Query().Get("revision")}
		}
		out, err := client.ListLookupRegistry(r.Context(), input)
		if err != nil {
			log.Printf("lookup registry diagnostic: %v", err)
			writeDatasourceError(w, err)
			return
		}
		httpJSON(w, http.StatusOK, out)
	}
}

// statusForDatasourceErr maps the sentinel "not configured" error to 501 so
// clients can distinguish it from genuine internal errors.
func statusForDatasourceErr(err error) int {
	if errors.Is(err, context.Canceled) {
		return http.StatusRequestTimeout
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return http.StatusGatewayTimeout
	}
	if errors.Is(err, authz.ErrIdentityDenied) || errors.Is(err, policy.ErrIdentityRejected) {
		return http.StatusUnauthorized
	}
	var upstream *dsproto.UpstreamAuthorizationError
	var rpcError *jsonrpc.Error
	if errors.As(err, &rpcError) && isAuthStatus(rpcError.Code) {
		return rpcError.Code
	}
	if errors.Is(err, dsproto.ErrDatasourceDenied) {
		return http.StatusForbidden
	}
	if errors.As(err, &upstream) && (upstream.Status == 401 || upstream.Status == 403) {
		return upstream.Status
	}
	if errors.Is(err, policy.ErrDenied) || errors.Is(err, identity.ErrResourceDenied) || errors.Is(err, identity.ErrResourceStale) {
		return http.StatusForbidden
	}
	if errors.Is(err, authz.ErrUnavailable) || errors.Is(err, gating.ErrUnavailable) {
		return http.StatusServiceUnavailable
	}
	if errors.Is(err, authz.ErrDenied) {
		return http.StatusForbidden
	}
	if errors.Is(err, permittedview.ErrUnavailable) {
		return http.StatusServiceUnavailable
	}
	if errors.Is(err, ErrDatasourceStackNotConfigured) {
		return http.StatusNotImplemented
	}
	if status, ok := upstreamAuthStatusFromError(err); ok {
		return status
	}
	if status := upstreamTypedHTTPStatus(err); status != 0 {
		return status
	}
	return http.StatusInternalServerError
}

// Availability is classified by trusted sentinels; upstream payloads are omitted.
func writeDatasourceError(w http.ResponseWriter, err error) {
	status := statusForDatasourceErr(err)
	if isAuthStatus(status) {
		if errors.Is(err, dsproto.ErrDatasourceDenied) {
			err = dsproto.ErrDatasourceDenied
		} else {
			err = &dsproto.UpstreamAuthorizationError{Status: status, Cause: err}
		}
	}
	switch status {
	case http.StatusRequestTimeout:
		err = context.Canceled
	case http.StatusConflict:
		err = errors.New("The resource changed. Refresh it before retrying.")
	case http.StatusNotFound:
		var producer interface {
			HTTPStatusCode() int
			HTTPErrorCode() string
		}
		if errors.As(err, &producer) && producer.HTTPStatusCode() == status && producer.HTTPErrorCode() == "not_found" {
			httpJSON(w, status, map[string]string{"error": "Requested data was not found.", "code": "not_found"})
			return
		}
		err = errors.New("The upstream service returned Not Found.")
	case http.StatusGatewayTimeout:
		err = context.DeadlineExceeded
	case http.StatusServiceUnavailable:
		err = permittedview.ErrUnavailable
	}
	httpError(w, status, err)
}

// A window artifact failure is distinct from managing-MCP data denial. The
// request selects the artifact kind; only trusted error types set this scope.
func writeDatasourceFetchError(w http.ResponseWriter, err error, resource *identity.ResolvedResource) {
	if resource != nil && statusForDatasourceErr(err) == http.StatusForbidden &&
		(errors.Is(err, identity.ErrResourceDenied) || errors.Is(err, identity.ErrResourceStale)) {
		uri, parseErr := identity.ParseResourceURI(resource.URI)
		if parseErr == nil && uri.Kind == "window" {
			if errors.Is(err, identity.ErrResourceStale) && !errors.Is(err, identity.ErrResourceDenied) {
				httpJSON(w, http.StatusForbidden, map[string]string{
					"error": "window binding required", "code": "window_binding_required", "scope": "window",
				})
				return
			}
			httpJSON(w, http.StatusForbidden, map[string]string{
				"error": "window artifact access denied", "code": "resource_denied", "scope": "window",
			})
			return
		}
	}
	writeDatasourceError(w, err)
}

type datasourceErrorEnvelope struct {
	Status  string                  `json:"status"`
	Message string                  `json:"message"`
	Errors  []datasourceErrorDetail `json:"errors"`
}

type datasourceErrorDetail struct {
	View       string                  `json:"view"`
	Parameter  string                  `json:"parameter"`
	StatusCode int                     `json:"statusCode"`
	Message    string                  `json:"message"`
	Object     []datasourceErrorDetail `json:"object"`
}

// Tool and datasource HTTP endpoints preserve the same explicit validation
// provenance. Message text alone cannot supply a validation status.
func upstreamInputStatusFromError(err error) (int, bool) {
	status := upstreamTypedHTTPStatus(err)
	return status, status == http.StatusBadRequest || status == http.StatusUnprocessableEntity
}

// Walk wrapped/joined errors so an input error cannot hide a real denial.
func upstreamTypedHTTPStatus(err error) int {
	var hasStatus func(error, int) bool
	hasStatus = func(err error, wanted int) bool {
		if err == nil {
			return false
		}
		if value, ok := err.(interface{ HTTPStatusCode() int }); ok && value.HTTPStatusCode() == wanted {
			return true
		}
		if isAuthStatus(wanted) {
			if value, ok := err.(*dsproto.UpstreamAuthorizationError); ok && value.Status == wanted {
				return true
			}
			if value, ok := err.(*jsonrpc.Error); ok && value.Code == wanted {
				return true
			}
		}
		switch value := err.(type) {
		case interface{ Unwrap() []error }:
			for _, child := range value.Unwrap() {
				if hasStatus(child, wanted) {
					return true
				}
			}
		case interface{ Unwrap() error }:
			return hasStatus(value.Unwrap(), wanted)
		}
		return false
	}
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusBadRequest, http.StatusUnprocessableEntity, http.StatusConflict, http.StatusNotFound} {
		if hasStatus(err, status) {
			return status
		}
	}
	return 0
}

func upstreamAuthStatusFromError(err error) (int, bool) {
	if err == nil {
		return 0, false
	}
	if status := upstreamTypedHTTPStatus(err); status != 0 {
		return status, isAuthStatus(status) // numeric input status outranks message wording
	}
	msg := strings.TrimSpace(err.Error())
	if msg == "" {
		return 0, false
	}
	body := datasourceErrorBody(msg)
	if body == "" {
		return upstreamAuthStatusFromMessage(msg)
	}
	var envelope datasourceErrorEnvelope
	if json.Unmarshal([]byte(body), &envelope) != nil {
		return upstreamAuthStatusFromMessage(msg)
	}
	if status := datasourceDetailStatus(envelope.Errors); status != 0 {
		return status, true
	}
	return upstreamAuthStatusFromMessage(strings.TrimSpace(envelope.Message + " " + msg))
}

func datasourceErrorBody(msg string) string {
	if idx := strings.Index(msg, "{"); idx >= 0 {
		candidate := strings.TrimSpace(msg[idx:])
		if strings.HasPrefix(candidate, "{") {
			return candidate
		}
	}
	return ""
}

func datasourceDetailStatus(details []datasourceErrorDetail) int {
	best := 0
	for _, detail := range details {
		if isAuthStatus(detail.StatusCode) && detail.StatusCode > best {
			best = detail.StatusCode
		}
		if nested := datasourceDetailStatus(detail.Object); nested > best {
			best = nested
		}
	}
	return best
}

func isAuthStatus(status int) bool {
	return status == http.StatusUnauthorized || status == http.StatusForbidden
}

func upstreamAuthStatusFromMessage(msg string) (int, bool) {
	text := strings.ToLower(strings.TrimSpace(msg))
	if text == "" {
		return 0, false
	}
	switch {
	case strings.Contains(text, "authorization required"),
		strings.Contains(text, "unauthorized"),
		strings.Contains(text, "oauth session is missing a valid token"),
		strings.Contains(text, "missing usable oauth tokens"),
		strings.Contains(text, "missing valid token"):
		return http.StatusUnauthorized, true
	case strings.Contains(text, "forbidden"),
		strings.Contains(text, "permission denied"),
		strings.Contains(text, "user access denied"):
		return http.StatusForbidden, true
	default:
		return 0, false
	}
}

func authorizeDatasourceConversation(ctx context.Context, client Backend, conversationID string) error {
	conversationID = strings.TrimSpace(conversationID)
	if conversationID == "" {
		return nil
	}
	conversation, err := readConversationHeader(ctx, client, conversationID)
	if err != nil {
		return err
	}
	if conversation == nil {
		return convdata.ErrConversationNotFound
	}
	return nil
}

func statusForDatasourceConversationErr(err error) int {
	switch {
	case err == nil:
		return http.StatusOK
	case errors.Is(err, convdata.ErrPermissionDenied):
		return http.StatusForbidden
	case errors.Is(err, convdata.ErrConversationNotFound):
		return http.StatusNotFound
	}
	msg := strings.ToLower(strings.TrimSpace(err.Error()))
	switch {
	case strings.Contains(msg, "permission denied"), strings.Contains(msg, "forbidden"):
		return http.StatusForbidden
	case strings.Contains(msg, "conversation not found"), strings.Contains(msg, "not found"):
		return http.StatusNotFound
	default:
		return http.StatusInternalServerError
	}
}

// decodeJSONBody is a small helper tolerant of empty bodies.
func decodeJSONBody(r *http.Request, out interface{}) error {
	if r.Body == nil {
		return nil
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		return nil
	}
	return json.Unmarshal(body, out)
}
