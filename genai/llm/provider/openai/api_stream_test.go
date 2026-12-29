package openai

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/viant/agently-core/genai/llm"
	mcbuf "github.com/viant/agently-core/service/core/modelcall"
)

type recordingObserver struct {
	last     mcbuf.Info
	deltas   []string
	endCount int
	deltaErr error
}

func (r *recordingObserver) OnCallStart(ctx context.Context, info mcbuf.Info) (context.Context, error) {
	return ctx, nil
}

func (r *recordingObserver) OnCallEnd(_ context.Context, info mcbuf.Info) error {
	r.last = info
	r.endCount++
	return nil
}

func (r *recordingObserver) OnStreamDelta(_ context.Context, data []byte) error {
	if r.deltaErr != nil {
		return r.deltaErr
	}
	r.deltas = append(r.deltas, string(data))
	return nil
}

// Data-driven test: verifies stream aggregation with Responses API events.
func TestStream_ToolCalls_Aggregation(t *testing.T) {
	testCases := []struct {
		description string
		lines       []string
		expected    *llm.GenerateResponse
	}{
		{
			description: "tool_calls aggregation with finish",
			lines: []string{
				"event: response.message.tool_call.delta",
				`data: {"index":0,"delta":{"tool_call":{"id":"call_u7wc2k7fbKAxfxIJHjw3BAYF","type":"function","name":"system_exec-execute","arguments":""}}}`,
				"event: response.message.tool_call.delta",
				`data: {"index":0,"delta":{"tool_call":{"arguments":"{\""}}}`,
				"event: response.message.tool_call.delta",
				`data: {"index":0,"delta":{"tool_call":{"arguments":"commands"}}}`,
				"event: response.message.tool_call.delta",
				`data: {"index":0,"delta":{"tool_call":{"arguments":"\\":[\\""}}}`,
				"event: response.message.tool_call.delta",
				`data: {"index":0,"delta":{"tool_call":{"arguments":"date"}}}`,
				"event: response.message.tool_call.delta",
				`data: {"index":0,"delta":{"tool_call":{"arguments":" +"}}}`,
				"event: response.message.tool_call.delta",
				`data: {"index":0,"delta":{"tool_call":{"arguments":"%"}}}`,
				"event: response.message.tool_call.delta",
				`data: {"index":0,"delta":{"tool_call":{"arguments":"A"}}}`,
				"event: response.message.tool_call.delta",
				`data: {"index":0,"delta":{"tool_call":{"arguments":"\"],"}}}`,
				"event: response.message.tool_call.delta",
				`data: {"index":0,"delta":{"tool_call":{"arguments":"\""}}}`,
				"event: response.message.tool_call.delta",
				`data: {"index":0,"delta":{"tool_call":{"arguments":"timeout"}}}`,
				"event: response.message.tool_call.delta",
				`data: {"index":0,"delta":{"tool_call":{"arguments":"Ms"}}}`,
				"event: response.message.tool_call.delta",
				`data: {"index":0,"delta":{"tool_call":{"arguments":"\":\""}}}`,
				"event: response.message.tool_call.delta",
				`data: {"index":0,"delta":{"tool_call":{"arguments":"120"}}}`,
				"event: response.message.tool_call.delta",
				`data: {"index":0,"delta":{"tool_call":{"arguments":"000"}}}`,
				"event: response.message.tool_call.delta",
				`data: {"index":0,"delta":{"tool_call":{"arguments":"}"}}}`,
				// Final response object
				"event: response.completed",
				`data: {"id":"resp_1","status":"completed","model":"o4-mini-2025-04-16","output":[{"type":"message","role":"assistant","content":[],"tool_calls":[{"id":"call_u7wc2k7fbKAxfxIJHjw3BAYF","type":"function","function":{"name":"system_exec-execute","arguments":"{\"commands\":[\"date +%A\"],\"timeoutMs\":120000}"}}]}],"usage":{"input_tokens":0,"output_tokens":0,"total_tokens":0}}`,
			},
			expected: &llm.GenerateResponse{
				Choices: []llm.Choice{
					{
						Index:        0,
						FinishReason: "",
						Message: llm.Message{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{
							{
								ID:        "call_u7wc2k7fbKAxfxIJHjw3BAYF",
								Name:      "system_exec-execute",
								Arguments: map[string]interface{}{"commands": []interface{}{"date +%A"}, "timeoutMs": float64(120000)},
								Type:      "function",
								Function:  llm.FunctionCall{Name: "system_exec-execute", Arguments: `{"commands":["date +%A"],"timeoutMs":120000}`},
							},
						}},
					},
				},
				Usage:      &llm.Usage{},
				Model:      "o4-mini-2025-04-16",
				ResponseID: "resp_1",
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			body := strings.Join(tc.lines, "\n")
			srv := newLocalServerOrSkip(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/responses" {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = fmt.Fprint(w, body)
			}))
			defer srv.Close()

			c := &Client{APIKey: "test"}
			c.BaseURL = srv.URL
			c.HTTPClient = srv.Client()
			c.Model = "o4-mini-2025-04-16"

			req := &llm.GenerateRequest{Messages: []llm.Message{llm.NewUserMessage("run a command")}}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			ch, err := c.Stream(ctx, req)
			if err != nil {
				t.Fatalf("Stream error: %v", err)
			}

			var actual *llm.GenerateResponse
			for ev := range ch {
				if ev.Err != nil {
					t.Fatalf("streaming error: %v", ev.Err)
				}
				actual = ev.Response
			}
			assert.EqualValues(t, tc.expected, actual)
		})
	}
}

func TestStream_ResponseCompleted_PreservesToolCallsForObserver(t *testing.T) {
	lines := []string{
		"event: response.output_item.added",
		`data: {"item":{"id":"item_1","type":"function_call","name":"resources-roots","call_id":"call_1"}}`,
		"event: response.function_call_arguments.delta",
		`data: {"item_id":"item_1","delta":"{\"maxRoots\":10}"}`,
		"event: response.output_item.done",
		`data: {"item":{"id":"item_1","type":"function_call","name":"resources-roots","call_id":"call_1","arguments":"{\"maxRoots\":10}"}}`,
		"event: response.completed",
		`data: {"response":{"id":"resp_1","status":"completed","model":"gpt-5.2","output":[{"type":"function_call","id":"item_1","call_id":"call_1","name":"resources-roots","arguments":"{\"maxRoots\":10}"}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`,
	}
	body := strings.Join(lines, "\n")
	srv := newLocalServerOrSkip(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/responses" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, body)
	}))
	defer srv.Close()

	observer := &recordingObserver{}
	c := &Client{APIKey: "test"}
	c.BaseURL = srv.URL
	c.HTTPClient = srv.Client()
	c.Model = "gpt-5.2"

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	ctx = mcbuf.WithObserver(ctx, observer)
	ch, err := c.Stream(ctx, &llm.GenerateRequest{Messages: []llm.Message{llm.NewUserMessage("discover roots")}})
	if err != nil {
		t.Fatalf("Stream error: %v", err)
	}
	for range ch {
	}
	if assert.NotNil(t, observer.last.LLMResponse) {
		if assert.Len(t, observer.last.LLMResponse.Choices, 1) {
			assert.Len(t, observer.last.LLMResponse.Choices[0].Message.ToolCalls, 1)
			assert.Equal(t, "resources-roots", observer.last.LLMResponse.Choices[0].Message.ToolCalls[0].Name)
		}
	}
}

func TestStream_ResponseSnapshotsDoNotReplayForgeOutputTextDeltas(t *testing.T) {
	first := "```forge-report\n{\"version\":1,\"scope\":\"order_2687207\""
	second := ",\"id\":\"order_2687207_troubleshoot\",\"sequence\":1,\"mode\":\"start\"}\n```"
	finalText := first + second
	lines := []string{
		"event: response.output_text.delta",
		`data: {"item_id":"msg_1","delta":` + fmt.Sprintf("%q", first) + `}`,
		"event: response.output_text.delta",
		`data: {"item_id":"msg_1","delta":` + fmt.Sprintf("%q", second) + `}`,
		"event: response.content_part.done",
		`data: {"item_id":"msg_1","content_part":{"type":"output_text","text":` + fmt.Sprintf("%q", finalText) + `}}`,
		"event: response.output_item.done",
		`data: {"item":{"id":"msg_1","type":"message","content":[{"type":"output_text","text":` + fmt.Sprintf("%q", finalText) + `}]}}`,
		"event: response.message.delta",
		`data: {"item_id":"msg_1","delta":{"content":` + fmt.Sprintf("%q", finalText) + `}}`,
		"event: response.completed",
		`data: {"response":{"id":"resp_1","status":"completed","model":"gpt-5.4","output":[{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":` + fmt.Sprintf("%q", finalText) + `}]}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`,
	}
	body := strings.Join(lines, "\n")
	srv := newLocalServerOrSkip(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/responses" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, body)
	}))
	defer srv.Close()

	observer := &recordingObserver{}
	c := &Client{APIKey: "test"}
	c.BaseURL = srv.URL
	c.HTTPClient = srv.Client()
	c.Model = "gpt-5.4"

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	ctx = mcbuf.WithObserver(ctx, observer)
	ch, err := c.Stream(ctx, &llm.GenerateRequest{Messages: []llm.Message{llm.NewUserMessage("hi")}})
	if err != nil {
		t.Fatalf("Stream error: %v", err)
	}

	var gotTextDeltas []string
	var final *llm.GenerateResponse
	for ev := range ch {
		if ev.Err != nil {
			t.Fatalf("streaming error: %v", ev.Err)
		}
		if ev.Kind == llm.StreamEventTextDelta {
			gotTextDeltas = append(gotTextDeltas, ev.Delta)
		}
		if ev.Response != nil {
			final = ev.Response
		}
	}

	assert.Equal(t, []string{first, second}, gotTextDeltas)
	assert.Equal(t, []string{first, second}, observer.deltas)
	assert.Equal(t, finalText, strings.Join(gotTextDeltas, ""))
	if assert.NotNil(t, final) {
		assert.Equal(t, finalText, llm.MessageText(final.Choices[0].Message))
	}
}

func TestStream_ResponseOutputTextDeltaPreservesWhitespaceOnlyChunks(t *testing.T) {
	lines := []string{
		"event: response.output_text.delta",
		`data: {"item_id":"msg_1","delta":"Hello"}`,
		"event: response.output_text.delta",
		`data: {"item_id":"msg_1","delta":" "}`,
		"event: response.output_text.delta",
		`data: {"item_id":"msg_1","delta":"world"}`,
		"event: response.completed",
		`data: {"response":{"id":"resp_1","status":"completed","model":"gpt-5.4","output":[{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":"Hello world"}]}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`,
	}
	body := strings.Join(lines, "\n")
	srv := newLocalServerOrSkip(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/responses" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, body)
	}))
	defer srv.Close()

	observer := &recordingObserver{}
	c := &Client{APIKey: "test"}
	c.BaseURL = srv.URL
	c.HTTPClient = srv.Client()
	c.Model = "gpt-5.4"

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	ctx = mcbuf.WithObserver(ctx, observer)
	ch, err := c.Stream(ctx, &llm.GenerateRequest{Messages: []llm.Message{llm.NewUserMessage("hi")}})
	if err != nil {
		t.Fatalf("Stream error: %v", err)
	}

	var gotTextDeltas []string
	var final *llm.GenerateResponse
	for ev := range ch {
		if ev.Err != nil {
			t.Fatalf("streaming error: %v", ev.Err)
		}
		if ev.Kind == llm.StreamEventTextDelta {
			gotTextDeltas = append(gotTextDeltas, ev.Delta)
		}
		if ev.Response != nil {
			final = ev.Response
		}
	}

	assert.Equal(t, []string{"Hello", " ", "world"}, gotTextDeltas)
	assert.Equal(t, []string{"Hello", " ", "world"}, observer.deltas)
	if assert.NotNil(t, final) {
		assert.Equal(t, "Hello world", llm.MessageText(final.Choices[0].Message))
	}
}

func TestStream_ResponseFailed_ErrorMessage(t *testing.T) {
	lines := []string{
		"event: response.created",
		`data: {"response":{"id":"resp_1"}}`,
		"event: response.failed",
		`data: {"type":"response.failed","response":{"id":"resp_1","status":"failed","error":{"code":"model_not_found","message":"The model \\\"gpt-5.3-codex\\\" does not exist or you do not have access to it."}}}`,
	}
	body := strings.Join(lines, "\n")
	srv := newLocalServerOrSkip(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/responses" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, body)
	}))
	defer srv.Close()

	c := &Client{APIKey: "test"}
	c.BaseURL = srv.URL
	c.HTTPClient = srv.Client()
	c.Model = "o4-mini-2025-04-16"

	req := &llm.GenerateRequest{Messages: []llm.Message{llm.NewUserMessage("hi")}}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	ch, err := c.Stream(ctx, req)
	if err != nil {
		t.Fatalf("Stream error: %v", err)
	}

	var gotErr error
	for ev := range ch {
		if ev.Err != nil {
			gotErr = ev.Err
			break
		}
	}
	if assert.Error(t, gotErr) {
		assert.Contains(t, gotErr.Error(), "gpt-5.3-codex")
	}
}

func TestStream_EventError_Fallback(t *testing.T) {
	lines := []string{
		"event: error",
		`data: {"type":"error","error":{"code":"model_not_found","message":"The model \\\"gpt-5.3-codex\\\" does not exist or you do not have access to it."}}`,
	}
	body := strings.Join(lines, "\n")
	srv := newLocalServerOrSkip(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/responses" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, body)
	}))
	defer srv.Close()

	c := &Client{APIKey: "test"}
	c.BaseURL = srv.URL
	c.HTTPClient = srv.Client()
	c.Model = "o4-mini-2025-04-16"

	req := &llm.GenerateRequest{Messages: []llm.Message{llm.NewUserMessage("hi")}}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	ch, err := c.Stream(ctx, req)
	if err != nil {
		t.Fatalf("Stream error: %v", err)
	}

	var gotErr error
	for ev := range ch {
		if ev.Err != nil {
			gotErr = ev.Err
			break
		}
	}
	if assert.Error(t, gotErr) {
		assert.Contains(t, gotErr.Error(), "gpt-5.3-codex")
	}
}

func TestStream_ObserverDeltaFailureStillFinalizesModelCall(t *testing.T) {
	lines := []string{
		"event: response.output_text.delta",
		`data: {"item_id":"msg_1","delta":"Hi"}`,
		`data: [DONE]`,
	}
	body := strings.Join(lines, "\n")
	srv := newLocalServerOrSkip(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/responses" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, body)
	}))
	defer srv.Close()

	observer := &recordingObserver{deltaErr: fmt.Errorf("observer delta failed")}
	c := &Client{APIKey: "test"}
	c.BaseURL = srv.URL
	c.HTTPClient = srv.Client()
	c.Model = "gpt-5.4"

	ctx, cancel := context.WithTimeout(mcbuf.WithObserver(context.Background(), observer), 2*time.Second)
	defer cancel()
	ch, err := c.Stream(ctx, &llm.GenerateRequest{Messages: []llm.Message{llm.NewUserMessage("hi")}})
	require.NoError(t, err)

	// Err delivery precedes deferred finalization. Channel closure is the
	// completion boundary before reading observer-owned state.
	var gotErr error
	for ev := range ch {
		if ev.Err != nil && gotErr == nil {
			gotErr = ev.Err
		}
	}
	require.Error(t, gotErr)
	require.Contains(t, gotErr.Error(), "observer OnStreamDelta failed")
	require.Equal(t, 1, observer.endCount, "stream early-exit should still invoke OnCallEnd via finalize")
	require.False(t, observer.last.CompletedAt.IsZero())
}

func TestStream_ObserverReceivesWhitespaceDeltaChunks(t *testing.T) {
	lines := []string{
		`data: {"id":"chatcmpl-1","object":"chat.completion.chunk","model":"gpt-4o-mini","choices":[{"index":0,"delta":{"role":"assistant","content":"Hello"},"finish_reason":null}]}`,
		`data: {"id":"chatcmpl-1","object":"chat.completion.chunk","model":"gpt-4o-mini","choices":[{"index":0,"delta":{"content":" "},"finish_reason":null}]}`,
		`data: {"id":"chatcmpl-1","object":"chat.completion.chunk","model":"gpt-4o-mini","choices":[{"index":0,"delta":{"content":"world"},"finish_reason":"stop"}]}`,
		`data: [DONE]`,
	}
	body := strings.Join(lines, "\n")
	srv := newLocalServerOrSkip(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, body)
	}))
	defer srv.Close()

	continuationEnabled := false
	c := &Client{APIKey: "test", ContextContinuation: &continuationEnabled}
	c.BaseURL = srv.URL
	c.HTTPClient = srv.Client()
	c.Model = "gpt-4o-mini"

	req := &llm.GenerateRequest{Messages: []llm.Message{llm.NewUserMessage("hi")}}
	observer := &recordingObserver{}
	ctx, cancel := context.WithTimeout(mcbuf.WithObserver(context.Background(), observer), 2*time.Second)
	defer cancel()

	ch, err := c.Stream(ctx, req)
	if err != nil {
		t.Fatalf("Stream error: %v", err)
	}
	for ev := range ch {
		if ev.Err != nil {
			t.Fatalf("streaming error: %v", ev.Err)
		}
	}

	assert.Equal(t, []string{"Hello", " ", "world"}, observer.deltas)
}

func TestStream_NonSSE_JSONError_TopLevel(t *testing.T) {
	body := `{"error":{"code":"model_not_found","message":"The model \"gpt-5.3-codex\" does not exist or you do not have access to it.","type":"invalid_request_error"}}`
	srv := newLocalServerOrSkip(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/responses" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, body)
	}))
	defer srv.Close()

	c := &Client{APIKey: "test"}
	c.BaseURL = srv.URL
	c.HTTPClient = srv.Client()
	c.Model = "o4-mini-2025-04-16"

	req := &llm.GenerateRequest{Messages: []llm.Message{llm.NewUserMessage("hi")}}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	ch, err := c.Stream(ctx, req)
	if err != nil {
		t.Fatalf("Stream error: %v", err)
	}

	var gotErr error
	for ev := range ch {
		if ev.Err != nil {
			gotErr = ev.Err
			break
		}
	}
	if assert.Error(t, gotErr) {
		assert.Contains(t, gotErr.Error(), "gpt-5.3-codex")
	}
}

func TestStream_NonSSE_JSONError_ResponseWrapped(t *testing.T) {
	body := `{"response":{"error":{"code":"model_not_found","message":"The model \"gpt-5.3-codex\" does not exist or you do not have access to it.","type":"invalid_request_error"}}}`
	srv := newLocalServerOrSkip(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/responses" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, body)
	}))
	defer srv.Close()

	c := &Client{APIKey: "test"}
	c.BaseURL = srv.URL
	c.HTTPClient = srv.Client()
	c.Model = "o4-mini-2025-04-16"

	req := &llm.GenerateRequest{Messages: []llm.Message{llm.NewUserMessage("hi")}}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	ch, err := c.Stream(ctx, req)
	if err != nil {
		t.Fatalf("Stream error: %v", err)
	}

	var gotErr error
	for ev := range ch {
		if ev.Err != nil {
			gotErr = ev.Err
			break
		}
	}
	if assert.Error(t, gotErr) {
		assert.Contains(t, gotErr.Error(), "gpt-5.3-codex")
	}
}

func TestStream_NonSSE_ContinuationError(t *testing.T) {
	body := `{"error":{"code":"invalid_request_error","message":"previous_response_id is invalid"}}`
	srv := newLocalServerOrSkip(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/responses" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, body)
	}))
	defer srv.Close()

	c := &Client{APIKey: "test"}
	c.BaseURL = srv.URL
	c.HTTPClient = srv.Client()
	c.Model = "o4-mini-2025-04-16"

	req := &llm.GenerateRequest{Messages: []llm.Message{llm.NewUserMessage("hi")}}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	ch, err := c.Stream(ctx, req)
	if err != nil {
		t.Fatalf("Stream error: %v", err)
	}

	var gotErr error
	for ev := range ch {
		if ev.Err != nil {
			gotErr = ev.Err
			break
		}
	}
	if assert.Error(t, gotErr) {
		assert.Contains(t, gotErr.Error(), "continuation")
	}
}

func runStreamLines(t *testing.T, lines []string) (*llm.GenerateResponse, error) {
	t.Helper()
	body := strings.Join(lines, "\n")
	srv := newLocalServerOrSkip(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/responses" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, body)
	}))
	defer srv.Close()

	c := &Client{APIKey: "test"}
	c.BaseURL = srv.URL
	c.HTTPClient = srv.Client()
	c.Model = "o4-mini-2025-04-16"

	req := &llm.GenerateRequest{Messages: []llm.Message{llm.NewUserMessage("hi")}}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	ch, err := c.Stream(ctx, req)
	if err != nil {
		return nil, err
	}

	var gotErr error
	var gotResp *llm.GenerateResponse
	for ev := range ch {
		if ev.Err != nil {
			gotErr = ev.Err
			break
		}
		if ev.Response != nil {
			gotResp = ev.Response
		}
	}
	return gotResp, gotErr
}

func TestStream_ResponseOutputItemDelta_Message(t *testing.T) {
	lines := []string{
		"event: response.output_item.delta",
		`data: {"item":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Hello"}]}}`,
		"event: response.completed",
		`data: {"id":"resp_item_delta","status":"completed","model":"o4-mini-2025-04-16","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Hello"}]}],"usage":{"input_tokens":0,"output_tokens":0,"total_tokens":0}}`,
	}
	resp, err := runStreamLines(t, lines)
	if assert.NoError(t, err) {
		assert.Equal(t, "Hello", resp.Choices[0].Message.Content)
	}
}

func TestStream_ResponseOutputItemDone_Message(t *testing.T) {
	lines := []string{
		"event: response.output_item.done",
		`data: {"item":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Hello"}]} }`,
		"event: response.completed",
		`data: {"id":"resp_item_done","status":"completed","model":"o4-mini-2025-04-16","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Hello"}]}],"usage":{"input_tokens":0,"output_tokens":0,"total_tokens":0}}`,
	}
	resp, err := runStreamLines(t, lines)
	if assert.NoError(t, err) {
		assert.Equal(t, "Hello", resp.Choices[0].Message.Content)
	}
}

func TestStream_ResponseContentPart(t *testing.T) {
	lines := []string{
		"event: response.content_part.added",
		`data: {"part":{"type":"output_text","text":"Hello"}}`,
		"event: response.content_part.done",
		`data: {"content_part":{"type":"output_text","text":" world"}}`,
		"event: response.completed",
		`data: {"id":"resp_parts","status":"completed","model":"o4-mini-2025-04-16","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Hello world"}]}],"usage":{"input_tokens":0,"output_tokens":0,"total_tokens":0}}`,
	}
	resp, err := runStreamLines(t, lines)
	if assert.NoError(t, err) {
		assert.Equal(t, "Hello world", resp.Choices[0].Message.Content)
	}
}

func TestStream_ResponseRefusalDelta(t *testing.T) {
	lines := []string{
		"event: response.refusal.delta",
		`data: {"delta":"I can't help with that."}`,
		"event: response.completed",
		`data: {"id":"resp_refusal","status":"completed","model":"o4-mini-2025-04-16","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"I can't help with that."}]}],"usage":{"input_tokens":0,"output_tokens":0,"total_tokens":0}}`,
	}
	resp, err := runStreamLines(t, lines)
	if assert.NoError(t, err) {
		assert.Equal(t, "I can't help with that.", resp.Choices[0].Message.Content)
	}
}

func TestStream_ResponseMessageDelta(t *testing.T) {
	lines := []string{
		"event: response.message.delta",
		`data: {"delta":{"content":"Hello"}}`,
		"event: response.completed",
		`data: {"id":"resp_msg_delta","status":"completed","model":"o4-mini-2025-04-16","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Hello"}]}],"usage":{"input_tokens":0,"output_tokens":0,"total_tokens":0}}`,
	}
	resp, err := runStreamLines(t, lines)
	if assert.NoError(t, err) {
		assert.Equal(t, "Hello", resp.Choices[0].Message.Content)
	}
}

func TestStream_ResponseSnapshotEventsDoNotEmitTextDeltas(t *testing.T) {
	testCases := []struct {
		name           string
		lines          []string
		expectedDeltas []string
	}{
		{
			name: "response.output_item.delta message content",
			lines: []string{
				"event: response.output_item.delta",
				`data: {"item":{"id":"item-1","type":"message","role":"assistant","content":[{"type":"output_text","text":"Hello"}]}}`,
				"event: response.completed",
				`data: {"id":"resp_item_delta","status":"completed","model":"o4-mini-2025-04-16","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Hello"}]}],"usage":{"input_tokens":0,"output_tokens":0,"total_tokens":0}}`,
			},
			expectedDeltas: nil,
		},
		{
			name: "response.output_item.done message content",
			lines: []string{
				"event: response.output_item.done",
				`data: {"item":{"id":"item-2","type":"message","role":"assistant","content":[{"type":"output_text","text":"Hello"}]}}`,
				"event: response.completed",
				`data: {"id":"resp_item_done","status":"completed","model":"o4-mini-2025-04-16","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Hello"}]}],"usage":{"input_tokens":0,"output_tokens":0,"total_tokens":0}}`,
			},
			expectedDeltas: nil,
		},
		{
			name: "response.content_part events",
			lines: []string{
				"event: response.content_part.added",
				`data: {"item_id":"item-3","part":{"type":"output_text","text":"Hello"}}`,
				"event: response.content_part.done",
				`data: {"item_id":"item-3","content_part":{"type":"output_text","text":" world"}}`,
				"event: response.completed",
				`data: {"id":"resp_parts","status":"completed","model":"o4-mini-2025-04-16","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Hello world"}]}],"usage":{"input_tokens":0,"output_tokens":0,"total_tokens":0}}`,
			},
			expectedDeltas: nil,
		},
		{
			name: "response.refusal.delta",
			lines: []string{
				"event: response.refusal.delta",
				`data: {"item_id":"item-4","delta":"I can't help with that."}`,
				"event: response.completed",
				`data: {"id":"resp_refusal","status":"completed","model":"o4-mini-2025-04-16","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"I can't help with that."}]}],"usage":{"input_tokens":0,"output_tokens":0,"total_tokens":0}}`,
			},
			expectedDeltas: []string{"I can't help with that."},
		},
		{
			name: "response.message.delta",
			lines: []string{
				"event: response.message.delta",
				`data: {"item_id":"item-5","delta":{"content":"Hello"}}`,
				"event: response.completed",
				`data: {"id":"resp_msg_delta","status":"completed","model":"o4-mini-2025-04-16","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Hello"}]}],"usage":{"input_tokens":0,"output_tokens":0,"total_tokens":0}}`,
			},
			expectedDeltas: nil,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			body := strings.Join(tc.lines, "\n")
			srv := newLocalServerOrSkip(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/responses" {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = fmt.Fprint(w, body)
			}))
			defer srv.Close()

			c := &Client{APIKey: "test"}
			c.BaseURL = srv.URL
			c.HTTPClient = srv.Client()
			c.Model = "o4-mini-2025-04-16"

			req := &llm.GenerateRequest{Messages: []llm.Message{llm.NewUserMessage("say hi")}}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			ch, err := c.Stream(ctx, req)
			if err != nil {
				t.Fatalf("Stream error: %v", err)
			}

			var deltas []string
			var final *llm.GenerateResponse
			for ev := range ch {
				if ev.Err != nil {
					t.Fatalf("streaming error: %v", ev.Err)
				}
				if ev.Kind == llm.StreamEventTextDelta {
					deltas = append(deltas, ev.Delta)
				}
				if ev.Response != nil {
					final = ev.Response
				}
			}

			assert.Equal(t, tc.expectedDeltas, deltas)
			if assert.NotNil(t, final) {
				assert.NotEmpty(t, final.Choices)
			}
		})
	}
}

// Data-driven test: usage in final completed event should be captured.
func TestStream_UsageOnlyFinalChunk_NoEmptyChoicesEmission(t *testing.T) {
	testCases := []struct {
		description string
		lines       []string
		expected    *llm.GenerateResponse
	}{
		{
			description: "accumulate content; completed with usage",
			lines: []string{
				// content deltas
				"event: response.output_text.delta",
				`data: {"delta":"Hello"}`,
				"event: response.output_text.delta",
				`data: {"delta":" world"}`,
				// final
				"event: response.completed",
				`data: {"id":"resp_2","status":"completed","model":"o4-mini-2025-04-16","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Hello world"}]}],"usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15}}`,
			},
			expected: &llm.GenerateResponse{Choices: []llm.Choice{{
				Index:        0,
				FinishReason: "",
				Message:      llm.Message{Role: llm.RoleAssistant, Content: "Hello world"},
			}}, Usage: &llm.Usage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15}, Model: "o4-mini-2025-04-16", ResponseID: "resp_2"},
		},
		{
			description: "assistant text via multiple deltas and final completed",
			lines: []string{
				"event: response.output_text.delta",
				`data: {"delta":"Part1-"}`,
				"event: response.output_text.delta",
				`data: {"delta":"Part2"}`,
				"event: response.completed",
				`data: {"id":"resp_3","status":"completed","model":"o4-mini-2025-04-16","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Part1-Part2"}]}],"usage":{"input_tokens":1,"output_tokens":2,"total_tokens":3}}`,
			},
			expected: &llm.GenerateResponse{Choices: []llm.Choice{{
				Index:        0,
				FinishReason: "",
				Message:      llm.Message{Role: llm.RoleAssistant, Content: "Part1-Part2"},
			}}, Usage: &llm.Usage{PromptTokens: 1, CompletionTokens: 2, TotalTokens: 3}, Model: "o4-mini-2025-04-16", ResponseID: "resp_3"},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.description, func(t *testing.T) {
			body := strings.Join(tc.lines, "\n")
			srv := newLocalServerOrSkip(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/responses" {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = fmt.Fprint(w, body)
			}))
			defer srv.Close()

			c := &Client{APIKey: "test"}
			c.BaseURL = srv.URL
			c.HTTPClient = srv.Client()
			c.Model = "o4-mini-2025-04-16"

			req := &llm.GenerateRequest{Messages: []llm.Message{llm.NewUserMessage("say hi")}}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			ch, err := c.Stream(ctx, req)
			if err != nil {
				t.Fatalf("Stream error: %v", err)
			}

			var actual *llm.GenerateResponse
			for ev := range ch {
				if ev.Err != nil {
					t.Fatalf("streaming error: %v", ev.Err)
				}
				actual = ev.Response
			}
			assert.EqualValues(t, tc.expected, actual)
		})
	}
}

func TestStream_ResponseCompleted_DoesNotReplayAlreadyStreamedText(t *testing.T) {
	lines := []string{
		"event: response.output_text.delta",
		`data: {"delta":"PDF_TEST_TOKEN_4729"}`,
		"event: response.completed",
		`data: {"id":"resp_pdf","status":"completed","model":"gpt-5.2","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"PDF_TEST_TOKEN_4729"}]}],"usage":{"input_tokens":1,"output_tokens":2,"total_tokens":3}}`,
	}
	body := strings.Join(lines, "\n")
	srv := newLocalServerOrSkip(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/responses" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, body)
	}))
	defer srv.Close()

	c := &Client{APIKey: "test"}
	c.BaseURL = srv.URL
	c.HTTPClient = srv.Client()
	c.Model = "gpt-5.2"

	req := &llm.GenerateRequest{Messages: []llm.Message{llm.NewUserMessage("extract token")}}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	ch, err := c.Stream(ctx, req)
	if err != nil {
		t.Fatalf("Stream error: %v", err)
	}

	var textDeltas []string
	var final *llm.GenerateResponse
	for ev := range ch {
		if ev.Err != nil {
			t.Fatalf("streaming error: %v", ev.Err)
		}
		if ev.Kind == llm.StreamEventTextDelta {
			textDeltas = append(textDeltas, ev.Delta)
		}
		if ev.Response != nil {
			final = ev.Response
		}
	}

	if assert.NotNil(t, final) {
		assert.Equal(t, "PDF_TEST_TOKEN_4729", final.Choices[0].Message.Content)
	}
	assert.Equal(t, []string{"PDF_TEST_TOKEN_4729"}, textDeltas)
}

// newLocalServerOrSkip attempts to start an httptest.Server and skips the test
// when the environment does not permit binding a local TCP listener.
func newLocalServerOrSkip(t *testing.T, handler http.Handler) *httptest.Server {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Skipf("skipping test: unable to start local HTTP server: %v", r)
		}
	}()
	return httptest.NewServer(handler)
}

type barrierEndObserver struct {
	recordingObserver
	entered chan struct{}
	release chan struct{}
}

func (o *barrierEndObserver) OnCallEnd(ctx context.Context, info mcbuf.Info) error {
	close(o.entered)
	<-o.release
	return o.recordingObserver.OnCallEnd(ctx, info)
}

func TestStream_ObserverFailureFinalizesBeforeChannelClosure(t *testing.T) {
	srv := newLocalServerOrSkip(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: response.output_text.delta\ndata: {\"item_id\":\"msg_1\",\"delta\":\"Hi\"}\n\ndata: [DONE]\n")
	}))
	defer srv.Close()
	observer := &barrierEndObserver{recordingObserver: recordingObserver{deltaErr: fmt.Errorf("observer delta failed")}, entered: make(chan struct{}), release: make(chan struct{})}
	defer func() {
		select {
		case <-observer.release:
		default:
			close(observer.release)
		}
	}()
	c := &Client{APIKey: "test"}
	c.BaseURL = srv.URL
	c.HTTPClient = srv.Client()
	c.Model = "gpt-5.4"
	ctx, cancel := context.WithTimeout(mcbuf.WithObserver(context.Background(), observer), 2*time.Second)
	defer cancel()
	events, err := c.Stream(ctx, &llm.GenerateRequest{Messages: []llm.Message{llm.NewUserMessage("hi")}})
	require.NoError(t, err)
	var failure llm.StreamEvent
	select {
	case failure = <-events:
	case <-ctx.Done():
		t.Fatal("stream error was not delivered")
	}
	require.ErrorContains(t, failure.Err, "observer OnStreamDelta failed")
	select {
	case <-observer.entered:
	case <-ctx.Done():
		t.Fatal("finalizer did not run")
	}
	// While OnCallEnd is held, observing channel closure would incorrectly let
	// callers read incomplete model-call state.
	select {
	case _, open := <-events:
		if !open {
			t.Fatal("stream closed before observer finalization")
		}
		t.Fatal("unexpected event during finalization")
	default:
	}
	close(observer.release)
	for event := range events {
		require.NoError(t, event.Err)
	}
	require.Equal(t, 1, observer.endCount)
	require.False(t, observer.last.CompletedAt.IsZero())
}

func TestToolSchemaRejectionUsesStructuredProviderFields(t *testing.T) {
	for _, tc := range []struct {
		param    string
		kind     string
		rejected bool
	}{
		{"tools[2].parameters", "invalid_request_error", true},
		{"tools[2].function.parameters", "invalid_request_error", true},
		{"tools[2].parameters", "server_error", false},
		{"tools[invalid].parameters", "invalid_request_error", false},
		{"input", "invalid_request_error", false},
	} {
		t.Run(tc.param+"/"+tc.kind, func(t *testing.T) {
			raw := fmt.Sprintf(`{"error":{"message":"example mentions tools[2].parameters","type":%q,"param":%q}}`, tc.kind, tc.param)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(raw))
			}))
			defer srv.Close()
			c := NewClient("test", "gpt-test")
			c.BaseURL = srv.URL
			req := &llm.GenerateRequest{Messages: []llm.Message{llm.NewUserMessage("question")}}
			for _, stream := range []bool{false, true} {
				obs := &recordingObserver{}
				ctx := mcbuf.WithObserver(t.Context(), obs)
				var failure error
				if stream {
					events, err := c.Stream(ctx, req)
					require.NoError(t, err)
					for event := range events {
						if event.Err != nil {
							failure = event.Err
						}
					}
				} else {
					_, failure = c.Generate(ctx, req)
				}
				require.Error(t, failure)
				require.Equal(t, tc.rejected, errors.Is(failure, llm.ErrToolSchemaRejected))
				require.ErrorContains(t, failure, "status 400")
				require.Equal(t, 1, obs.endCount)
				require.JSONEq(t, raw, string(obs.last.ResponseJSON))
				if tc.rejected {
					require.Equal(t, "tool_schema_rejected", obs.last.ErrorCode)
				}
			}
		})
	}
}
