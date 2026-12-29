package core

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/viant/agently-core/genai/llm"
	"github.com/viant/agently-core/protocol/binding"
	memory "github.com/viant/agently-core/runtime/requestctx"
	"github.com/viant/agently-core/runtime/streaming"
	stream "github.com/viant/agently-core/service/core/stream"
)

func TestService_Stream_RetriesOnTransientStreamEventError(t *testing.T) {
	model := &scriptedStreamModel{
		attempts: []streamAttempt{
			{events: []llm.StreamEvent{{Err: fmt.Errorf("OpenAI API error (status 500): server error (type=server_error)")}}},
			{events: []llm.StreamEvent{assistantChunkEvent("ok", "stop")}},
		},
		advisor: retryByContains("status 500"),
	}

	svc := &Service{llmFinder: &fixedFinder{model: model}}
	out := &StreamOutput{}
	cleanup, err := svc.Stream(context.Background(), newStreamInput(registerErrPropagatingHandler()), out)
	require.NoError(t, err)
	require.NotNil(t, cleanup)
	defer cleanup()

	assert.Equal(t, 2, model.calls, "expected one retry after transient stream event error")
	require.NotEmpty(t, out.Events)
	assert.Equal(t, streaming.EventTypeTextDelta, out.Events[0].Type)
	assert.Equal(t, "ok", out.Events[0].Content)
	for _, ev := range out.Events {
		assert.NotEqual(t, streaming.EventTypeError, ev.Type, "retry should clear transient attempt error output")
	}
}

func TestService_Stream_RetriesOnTransientStartError_Non500(t *testing.T) {
	model := &scriptedStreamModel{
		attempts: []streamAttempt{
			{startErr: fmt.Errorf("provider unavailable (status 503)")},
			{events: []llm.StreamEvent{assistantChunkEvent("ok-503", "stop")}},
		},
		advisor: retryByContains("status 503"),
	}

	svc := &Service{llmFinder: &fixedFinder{model: model}}
	out := &StreamOutput{}
	cleanup, err := svc.Stream(context.Background(), newStreamInput(registerErrPropagatingHandler()), out)
	require.NoError(t, err)
	require.NotNil(t, cleanup)
	defer cleanup()

	assert.Equal(t, 2, model.calls)
	assert.Equal(t, "ok-503", out.Events[0].Content)
}

func TestService_Stream_TextDeltasCarryUTF8ContentOffsets(t *testing.T) {
	model := &scriptedStreamModel{attempts: []streamAttempt{{events: []llm.StreamEvent{
		assistantChunkEvent("hé", ""),
		assistantChunkEvent("llo", "stop"),
	}}}}
	svc := &Service{llmFinder: &fixedFinder{model: model}}
	out := &StreamOutput{}
	cleanup, err := svc.Stream(context.Background(), newStreamInput(registerErrPropagatingHandler()), out)
	require.NoError(t, err)
	require.NotNil(t, cleanup)
	defer cleanup()

	require.GreaterOrEqual(t, len(out.Events), 2)
	require.NotNil(t, out.Events[0].ContentOffset)
	require.NotNil(t, out.Events[1].ContentOffset)
	assert.Equal(t, "delta", out.Events[0].ContentMode)
	assert.Equal(t, 0, *out.Events[0].ContentOffset)
	assert.Equal(t, len([]byte("hé")), *out.Events[1].ContentOffset)
}

func TestService_Stream_DoesNotRetryOnNonTransientStartError(t *testing.T) {
	model := &scriptedStreamModel{
		attempts: []streamAttempt{
			{startErr: fmt.Errorf("OpenAI API error (status 400): invalid request")},
		},
	}

	svc := &Service{llmFinder: &fixedFinder{model: model}}
	out := &StreamOutput{}
	cleanup, err := svc.Stream(context.Background(), newStreamInput(registerErrPropagatingHandler()), out)
	require.Error(t, err)
	require.NotNil(t, cleanup)
	defer cleanup()

	assert.Contains(t, err.Error(), "failed to start Stream")
	assert.Equal(t, 1, model.calls)
}

func TestService_Stream_RetryExhaustedOnRetryableStartError(t *testing.T) {
	model := &scriptedStreamModel{
		attempts: []streamAttempt{
			{startErr: fmt.Errorf("ThrottlingException")},
			{startErr: fmt.Errorf("ThrottlingException")},
			{startErr: fmt.Errorf("ThrottlingException")},
		},
		advisor: retryByContains("throttling"),
	}

	svc := &Service{llmFinder: &fixedFinder{model: model}}
	out := &StreamOutput{}
	cleanup, err := svc.Stream(context.Background(), newStreamInput(registerErrPropagatingHandler()), out)
	require.Error(t, err)
	require.NotNil(t, cleanup)
	defer cleanup()

	assert.Contains(t, err.Error(), "failed to start Stream")
	assert.Equal(t, 3, model.calls)
}

func TestService_Stream_DoesNotRetryOnContextLimitStartError(t *testing.T) {
	model := &scriptedStreamModel{
		attempts: []streamAttempt{
			{startErr: fmt.Errorf("maximum context length exceeded")},
		},
	}

	svc := &Service{llmFinder: &fixedFinder{model: model}}
	out := &StreamOutput{}
	cleanup, err := svc.Stream(context.Background(), newStreamInput(registerErrPropagatingHandler()), out)
	require.Error(t, err)
	require.NotNil(t, cleanup)
	defer cleanup()

	assert.True(t, errors.Is(err, ErrContextLimitExceeded))
	assert.Equal(t, 1, model.calls)
}

func TestService_Stream_DoesNotRetryWhenConsumeProducedMeaningfulEvents(t *testing.T) {
	model := &scriptedStreamModel{
		attempts: []streamAttempt{
			{
				events: []llm.StreamEvent{
					assistantChunkEvent("partial", ""),
					{Err: fmt.Errorf("provider unavailable (status 503)")},
				},
			},
			{events: []llm.StreamEvent{assistantChunkEvent("should-not-run", "stop")}},
		},
		advisor: retryByContains("status 503"),
	}

	svc := &Service{llmFinder: &fixedFinder{model: model}}
	out := &StreamOutput{}
	cleanup, err := svc.Stream(context.Background(), newStreamInput(registerErrPropagatingHandler()), out)
	require.Error(t, err)
	require.NotNil(t, cleanup)
	defer cleanup()

	assert.Contains(t, err.Error(), "failed to handle Stream event")
	assert.Equal(t, 1, model.calls, "must not retry after meaningful output in failed attempt")
	require.NotEmpty(t, out.Events)
	assert.Equal(t, streaming.EventTypeTextDelta, out.Events[0].Type)
	assert.Equal(t, "partial", out.Events[0].Content)
}

func TestService_Stream_RejectsNonEmptyOutputEvents(t *testing.T) {
	svc := &Service{llmFinder: &fixedFinder{model: &scriptedStreamModel{}}}
	out := &StreamOutput{Events: []streaming.Event{{Type: streaming.EventTypeError, Error: "old"}}}

	_, err := svc.Stream(context.Background(), newStreamInput("stream-id"), out)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "stream output must be empty at start")
}

func TestCanRetryStreamConsume(t *testing.T) {
	err500 := fmt.Errorf("OpenAI API error (status 500): server error")
	assert.True(t, canRetryStreamConsume(err500, &StreamOutput{}))
	assert.True(t, canRetryStreamConsume(err500, &StreamOutput{Events: []streaming.Event{{Type: streaming.EventTypeError, Error: "boom"}}}))
	assert.False(t, canRetryStreamConsume(err500, &StreamOutput{Events: []streaming.Event{{Type: streaming.EventTypeTextDelta, Content: "partial"}}}))
}

func TestShouldFallbackFromContinuation_Status404WithoutMeaningfulOutput(t *testing.T) {
	req := &llm.GenerateRequest{PreviousResponseID: "resp_123"}
	err404 := fmt.Errorf("failed to handle Stream event: OpenAI API error (status 404):")

	assert.True(t, shouldFallbackFromContinuation(req, err404, &StreamOutput{}))
	assert.True(t, shouldFallbackFromContinuation(req, err404, &StreamOutput{
		Events: []streaming.Event{{Type: streaming.EventTypeError, Error: "boom"}},
	}))
	assert.False(t, shouldFallbackFromContinuation(req, err404, &StreamOutput{
		Events: []streaming.Event{{Type: streaming.EventTypeTextDelta, Content: "partial"}},
	}))
	assert.False(t, shouldFallbackFromContinuation(&llm.GenerateRequest{}, err404, &StreamOutput{}))
}

func TestService_AppendStreamEvent_DoesNotProjectLegacySnapshotAsDelta(t *testing.T) {
	svc := &Service{}
	out := &StreamOutput{}

	ctx := memory.WithTurnMeta(context.Background(), memory.TurnMeta{
		TurnID:          "turn-1",
		ConversationID:  "conv-1",
		ParentMessageID: "user-1",
	})

	err := svc.appendStreamEvent(ctx, &llm.StreamEvent{
		Response: &llm.GenerateResponse{
			Choices: []llm.Choice{
				{
					Message: llm.Message{Content: " "},
				},
			},
		},
	}, out)
	require.NoError(t, err)
	require.Empty(t, out.Events)
}

func TestIsTransientNetworkError_Status500And503(t *testing.T) {
	err500 := fmt.Errorf("failed to handle Stream event: OpenAI API error (status 500): server error (type=server_error)")
	err503 := fmt.Errorf("failed to start Stream: provider unavailable (status 503)")
	assert.True(t, isTransientNetworkError(err500))
	assert.True(t, isTransientNetworkError(err503))
}

func newStreamInput(streamID string) *StreamInput {
	return &StreamInput{
		StreamID: streamID,
		GenerateInput: &GenerateInput{
			ModelSelection: llm.ModelSelection{Model: "mock-model"},
			UserID:         "user-1",
			Prompt:         &binding.Prompt{Text: "hello"},
			Binding:        &binding.Binding{},
		},
	}
}

func registerErrPropagatingHandler() string {
	return stream.Register(func(_ context.Context, event *llm.StreamEvent) error {
		if event == nil || event.Response != nil {
			return nil
		}
		// Mirror orchestrator behavior: propagate provider stream errors from events.
		return event.Err
	})
}

func assistantChunkEvent(content, finishReason string) llm.StreamEvent {
	return llm.StreamEvent{
		Kind:         llm.StreamEventTextDelta,
		Delta:        content,
		Role:         llm.RoleAssistant,
		FinishReason: finishReason,
	}
}

func retryByContains(needle string) func(error, int) (time.Duration, bool) {
	return func(err error, _ int) (time.Duration, bool) {
		if err == nil {
			return 0, false
		}
		if strings.Contains(strings.ToLower(err.Error()), strings.ToLower(needle)) {
			return 0, true
		}
		return 0, false
	}
}

type fixedFinder struct {
	model llm.Model
	err   error
}

func (f *fixedFinder) Find(_ context.Context, _ string) (llm.Model, error) {
	return f.model, f.err
}

type streamAttempt struct {
	startErr error
	events   []llm.StreamEvent
}

type scriptedStreamModel struct {
	attempts []streamAttempt
	advisor  func(error, int) (time.Duration, bool)
	calls    int
}

func (m *scriptedStreamModel) Generate(_ context.Context, _ *llm.GenerateRequest) (*llm.GenerateResponse, error) {
	return nil, fmt.Errorf("not implemented")
}

func (m *scriptedStreamModel) Implements(_ string) bool {
	return true
}

func (m *scriptedStreamModel) Stream(_ context.Context, _ *llm.GenerateRequest) (<-chan llm.StreamEvent, error) {
	if m.calls >= len(m.attempts) {
		return nil, fmt.Errorf("unexpected Stream call #%d", m.calls+1)
	}
	attempt := m.attempts[m.calls]
	m.calls++
	if attempt.startErr != nil {
		return nil, attempt.startErr
	}
	ch := make(chan llm.StreamEvent, len(attempt.events))
	for _, ev := range attempt.events {
		ch <- ev
	}
	close(ch)
	return ch, nil
}

func (m *scriptedStreamModel) AdviseBackoff(err error, attempt int) (time.Duration, bool) {
	if m.advisor == nil {
		return 0, false
	}
	return m.advisor(err, attempt)
}

func TestStreamDoesNotRetryRejectedToolSchema(t *testing.T) {
	failure := fmt.Errorf("%w: service unavailable in a description", llm.ErrToolSchemaRejected)
	model := &scriptedStreamModel{attempts: []streamAttempt{
		{events: []llm.StreamEvent{{Err: failure}}},
		{events: []llm.StreamEvent{assistantChunkEvent("unexpected retry", "stop")}},
	}}
	svc := &Service{llmFinder: &fixedFinder{model: model}}
	cleanup, err := svc.Stream(t.Context(), newStreamInput(registerErrPropagatingHandler()), &StreamOutput{})
	if cleanup != nil {
		defer cleanup()
	}
	require.ErrorIs(t, err, llm.ErrToolSchemaRejected)
	require.Equal(t, 1, model.calls)
}
