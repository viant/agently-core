package openai

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/viant/agently-core/genai/llm"
)

// openAIRetryAfterError keeps OpenAI's Retry-After value attached to the
// existing error without changing its text or the behavior of other errors.
type openAIRetryAfterError struct {
	err        error
	retryAfter time.Duration
	hasDelay   bool
}

func (e *openAIRetryAfterError) Error() string {
	return e.err.Error()
}

func (e *openAIRetryAfterError) Unwrap() error {
	return e.err
}

func withOpenAIRetryAfter(err error, statusCode int, header http.Header) error {
	if err == nil || statusCode != http.StatusServiceUnavailable {
		return err
	}
	delay, ok := parseRetryAfter(header.Get("Retry-After"), time.Now())
	return &openAIRetryAfterError{err: err, retryAfter: delay, hasDelay: ok}
}

// AdviseBackoff only overrides the existing retry delay when OpenAI supplied a
// valid Retry-After value. Otherwise core falls back to its existing policy.
func (c *Client) AdviseBackoff(err error, _ int) (time.Duration, bool) {
	var retryErr *openAIRetryAfterError
	if errors.As(err, &retryErr) && retryErr.hasDelay {
		return retryErr.retryAfter, true
	}
	return 0, false
}

func parseRetryAfter(value string, now time.Time) (time.Duration, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, false
	}
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil {
		if seconds < 0 || seconds > int64(time.Duration(1<<63-1)/time.Second) {
			return 0, false
		}
		return time.Duration(seconds) * time.Second, true
	}
	retryAt, err := http.ParseTime(value)
	if err != nil {
		return 0, false
	}
	delay := retryAt.Sub(now)
	if delay <= 0 {
		return 0, false
	}
	return delay, true
}

// Parameter paths are part of the provider error contract. Never classify
// failures by matching prose, which may include user-supplied text.
func (e openAIErrorBody) classify(cause error) (error, string) {
	if e.Type != "invalid_request_error" {
		return cause, e.Code
	}
	rest, ok := strings.CutPrefix(e.Param, "tools[")
	if !ok {
		return cause, e.Code
	}
	index, path, ok := strings.Cut(rest, "]")
	if !ok || (path != ".parameters" && path != ".function.parameters") {
		return cause, e.Code
	}
	if _, err := strconv.ParseUint(index, 10, 32); err != nil {
		return cause, e.Code
	}
	code := e.Code
	if code == "" {
		code = "tool_schema_rejected"
	}
	return fmt.Errorf("%w: %w", llm.ErrToolSchemaRejected, cause), code
}

func providerHTTPError(api string, resp *http.Response, body []byte) (error, string) {
	detail := parseOpenAIError(body)
	msg := detail.description()
	if msg == "" {
		msg = strings.TrimSpace(string(body))
	}
	err := fmt.Errorf("%s error (status %d): %s", api, resp.StatusCode, msg)
	if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusOK {
		return detail.classify(err)
	}
	return withOpenAIRetryAfter(err, resp.StatusCode, resp.Header), detail.Code
}

func (p *streamProcessor) httpFailure(resp *http.Response, body []byte) {
	failure, code := providerHTTPError("OpenAI API", resp, body)
	p.events <- llm.StreamEvent{Err: failure}
	if p.observer != nil && !p.state.ended {
		if err := endObserverErrorOnce(p.observer, p.ctx, p.state.lastModel, body, failure.Error(), code, &p.state.ended); err != nil {
			p.events <- llm.StreamEvent{Err: fmt.Errorf("observer OnCallEnd failed: %w", err)}
		}
	}
}
