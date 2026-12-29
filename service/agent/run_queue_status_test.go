package agent

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	apiconv "github.com/viant/agently-core/app/store/conversation"
	cancelstore "github.com/viant/agently-core/app/store/conversation/cancel"
	"github.com/viant/agently-core/app/store/data"
	"github.com/viant/agently-core/genai/llm"
	memconv "github.com/viant/agently-core/internal/service/conversation/memory"
	messagemodel "github.com/viant/agently-core/model/message"
	toolapprovalqueuemodel "github.com/viant/agently-core/model/toolapprovalqueue"
	turnmodel "github.com/viant/agently-core/model/turn"
	memory "github.com/viant/agently-core/runtime/requestctx"
)

func TestService_PatchQueuedStarterMessageStatus(t *testing.T) {
	testCases := []struct {
		name       string
		inStatus   string
		wantStatus string
	}{
		{name: "failed normalizes to rejected", inStatus: "failed", wantStatus: "rejected"},
		{name: "canceled normalizes to cancel", inStatus: "canceled", wantStatus: "cancel"},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			client := memconv.New()
			svc := &Service{conversation: client}

			conv := apiconv.NewConversation()
			conv.SetId("c1")
			require.NoError(t, client.PatchConversations(ctx, conv))

			turn := apiconv.NewTurn()
			turn.SetId("t1")
			turn.SetConversationID("c1")
			turn.SetStatus("queued")
			require.NoError(t, client.PatchTurn(ctx, turn))

			msg := apiconv.NewMessage()
			msg.SetId("m1")
			msg.SetConversationID("c1")
			msg.SetTurnID("t1")
			msg.SetRole("user")
			msg.SetType("task")
			msg.SetContent("hello")
			require.NoError(t, client.PatchMessage(ctx, msg))

			svc.patchQueuedStarterMessageStatus(ctx, "c1", "t1", "m1", tc.inStatus)

			got, err := client.GetMessage(ctx, "m1")
			require.NoError(t, err)
			require.NotNil(t, got)
			require.NotNil(t, got.Status)
			require.Equal(t, tc.wantStatus, *got.Status)
		})
	}
}

func TestService_FinalizeTurn_UpdatesStarterMessageStatus(t *testing.T) {
	boom := errors.New("boom")
	testCases := []struct {
		name           string
		turnStatus     string
		runErr         error
		initialStatus  string
		wantTurnStatus string
		wantMsgStatus  string
	}{
		{
			name:           "failed turn marks starter message rejected",
			turnStatus:     "failed",
			runErr:         boom,
			initialStatus:  "pending",
			wantTurnStatus: "failed",
			wantMsgStatus:  "rejected",
		},
		{
			name:           "error turn marks starter message rejected",
			turnStatus:     "error",
			runErr:         boom,
			initialStatus:  "pending",
			wantTurnStatus: "error",
			wantMsgStatus:  "rejected",
		},
		{
			name:           "canceled turn marks starter message cancel",
			turnStatus:     "canceled",
			runErr:         context.Canceled,
			initialStatus:  "pending",
			wantTurnStatus: "canceled",
			wantMsgStatus:  "cancel",
		},
		{
			name:           "succeeded turn leaves starter message unchanged",
			turnStatus:     "succeeded",
			initialStatus:  "pending",
			wantTurnStatus: "succeeded",
			wantMsgStatus:  "pending",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			client := memconv.New()
			svc := &Service{conversation: client}
			seedTurnState(t, ctx, client, "c1", "t1", "m1", tc.initialStatus)

			turn := memory.TurnMeta{
				ConversationID:  "c1",
				TurnID:          "t1",
				ParentMessageID: "m1",
			}
			gotErr := svc.finalizeTurn(ctx, turn, tc.turnStatus, tc.runErr)
			if tc.runErr != nil {
				require.ErrorIs(t, gotErr, tc.runErr)
			} else {
				require.NoError(t, gotErr)
			}

			gotTurn, err := client.GetConversation(ctx, "c1")
			require.NoError(t, err)
			require.NotNil(t, gotTurn)
			require.Len(t, gotTurn.Transcript, 1)
			require.Equal(t, tc.wantTurnStatus, gotTurn.Transcript[0].Status)

			gotMsg, err := client.GetMessage(ctx, "m1")
			require.NoError(t, err)
			require.NotNil(t, gotMsg)
			require.NotNil(t, gotMsg.Status)
			require.Equal(t, tc.wantMsgStatus, *gotMsg.Status)
		})
	}
}

func TestService_FinalizeTurn_PersistsAttachmentCapabilityFailureMessage(t *testing.T) {
	ctx := context.Background()
	client := memconv.New()
	svc := &Service{conversation: client}
	seedTurnState(t, ctx, client, "c1", "t1", "m1", "pending")

	turn := memory.TurnMeta{
		ConversationID:  "c1",
		TurnID:          "t1",
		ParentMessageID: "m1",
	}
	runErr := llm.NewAttachmentCapabilityError(
		"sample.mp3",
		"audio/mpeg",
		"openai_gpt-5.5",
		"ref",
		errors.New("unsupported uploaded binary content item mime type: \"audio/mpeg\""),
	)
	gotErr := svc.finalizeTurn(ctx, turn, "failed", runErr)
	require.ErrorIs(t, gotErr, runErr)

	gotConv, err := client.GetConversation(ctx, "c1")
	require.NoError(t, err)
	require.NotNil(t, gotConv)
	require.Len(t, gotConv.Transcript, 1)

	var failureContent string
	var failureStatus *string
	for _, msg := range gotConv.Transcript[0].Message {
		if msg == nil || msg.Role != "assistant" {
			continue
		}
		failureContent = valueOrEmpty(msg.Content)
		failureStatus = msg.Status
		break
	}
	require.NotEmpty(t, failureContent)
	require.Contains(t, failureContent, "This attachment cannot be processed by the selected model or attachment mode.")
	require.Contains(t, failureContent, "sample.mp3")
	require.Contains(t, failureContent, "audio/mpeg")
	require.NotNil(t, failureStatus)
	require.Equal(t, "failed", *failureStatus)
}

func TestService_FinalizeTurn_PersistsNeutralFailureResponse(t *testing.T) {
	ctx := context.Background()
	client := memconv.New()
	svc := &Service{conversation: client}
	seedTurnState(t, ctx, client, "c1", "t1", "m1", "pending")

	turn := memory.TurnMeta{
		ConversationID:  "c1",
		TurnID:          "t1",
		ParentMessageID: "m1",
	}
	runErr := errors.New("plain model failure")
	gotErr := svc.finalizeTurn(ctx, turn, "failed", runErr)
	require.ErrorIs(t, gotErr, runErr)

	gotConv, err := client.GetConversation(ctx, "c1")
	require.NoError(t, err)
	require.NotNil(t, gotConv)
	require.Len(t, gotConv.Transcript, 1)
	var responses []string
	for _, msg := range gotConv.Transcript[0].Message {
		if msg != nil && msg.Role == "assistant" {
			responses = append(responses, valueOrEmpty(msg.Content))
		}
	}
	require.Equal(t, []string{"I couldn’t complete this request. You can review the details and retry."}, responses)
	require.ErrorIs(t, svc.finalizeTurn(ctx, turn, "failed", runErr), runErr)
	again, err := client.GetConversation(ctx, "c1")
	require.NoError(t, err)
	count := 0
	for _, msg := range again.Transcript[0].Message {
		if msg != nil && msg.Role == "assistant" {
			count++
		}
	}
	require.Equal(t, 1, count, "repeated finalization must not duplicate the response")
}

func TestService_RegisterTurnCancel_UpdatesStarterMessageStatus(t *testing.T) {
	ctx := context.Background()
	client := memconv.New()
	svc := &Service{conversation: client}
	seedTurnState(t, ctx, client, "c1", "t1", "m1", "pending")

	turn := memory.TurnMeta{
		ConversationID:  "c1",
		TurnID:          "t1",
		ParentMessageID: "m1",
	}
	_, cancel := svc.registerTurnCancel(ctx, turn)
	cancel()

	gotConv, err := client.GetConversation(ctx, "c1")
	require.NoError(t, err)
	require.NotNil(t, gotConv)
	require.Len(t, gotConv.Transcript, 1)
	require.Equal(t, "canceled", gotConv.Transcript[0].Status)

	gotMsg, err := client.GetMessage(ctx, "m1")
	require.NoError(t, err)
	require.NotNil(t, gotMsg)
	require.NotNil(t, gotMsg.Status)
	require.Equal(t, "cancel", *gotMsg.Status)
}

func TestService_RegisterTurnCancel_UpdatesCurrentTurnUserMessageWhenParentMessageMissing(t *testing.T) {
	ctx := context.Background()
	client := memconv.New()
	svc := &Service{conversation: client}
	seedTurnState(t, ctx, client, "c-top", "t-top", "m-top", "pending")

	turn := memory.TurnMeta{
		ConversationID: "c-top",
		TurnID:         "t-top",
	}
	_, cancel := svc.registerTurnCancel(ctx, turn)
	cancel()

	gotMsg, err := client.GetMessage(ctx, "m-top")
	require.NoError(t, err)
	require.NotNil(t, gotMsg)
	require.NotNil(t, gotMsg.Status)
	require.Equal(t, "cancel", *gotMsg.Status)
}

func TestService_RegisterTurnCancel_CancelsLinkedChildConversations(t *testing.T) {
	ctx := context.Background()
	client := memconv.New()
	reg := cancelstore.NewMemory()
	svc := &Service{conversation: client, cancelReg: reg}
	seedTurnState(t, ctx, client, "parent-conv", "parent-turn", "starter-msg", "pending")

	childConv := apiconv.NewConversation()
	childConv.SetId("child-conv")
	childConv.SetStatus("running")
	require.NoError(t, client.PatchConversations(ctx, childConv))

	childTurn := apiconv.NewTurn()
	childTurn.SetId("child-turn")
	childTurn.SetConversationID("child-conv")
	childTurn.SetStatus("running")
	require.NoError(t, client.PatchTurn(ctx, childTurn))

	linked := apiconv.NewMessage()
	linked.SetId("assistant-msg")
	linked.SetConversationID("parent-conv")
	linked.SetTurnID("parent-turn")
	linked.SetRole("assistant")
	linked.SetType("text")
	linked.SetContent("child is running")
	linked.SetLinkedConversationID("child-conv")
	require.NoError(t, client.PatchMessage(ctx, linked))

	parentConv, err := client.GetConversation(ctx, "parent-conv")
	require.NoError(t, err)
	require.NotNil(t, parentConv)
	require.Len(t, parentConv.Transcript, 1)
	require.Len(t, parentConv.Transcript[0].Message, 2)
	require.Equal(t, "child-conv", pointerString(parentConv.Transcript[0].Message[1].LinkedConversationId))

	turn := memory.TurnMeta{
		ConversationID:  "parent-conv",
		TurnID:          "parent-turn",
		ParentMessageID: "starter-msg",
	}
	_, childDone := svc.registerTurnCancel(ctx, memory.TurnMeta{
		ConversationID: "child-conv",
		TurnID:         "child-turn",
	})
	defer childDone()
	_, done := svc.registerTurnCancel(ctx, turn)
	defer done()
	require.True(t, reg.CancelConversation("parent-conv"))

	gotChild, err := client.GetConversation(ctx, "child-conv")
	require.NoError(t, err)
	require.NotNil(t, gotChild)
	require.Equal(t, "canceled", pointerString(gotChild.Status))
}

func TestService_TurnAwaitingUserAction(t *testing.T) {
	ctx := context.Background()
	client := memconv.New()
	svc := &Service{conversation: client}

	conv := apiconv.NewConversation()
	conv.SetId("c-await")
	require.NoError(t, client.PatchConversations(ctx, conv))

	turn := apiconv.NewTurn()
	turn.SetId("t-await")
	turn.SetConversationID("c-await")
	turn.SetStatus("running")
	require.NoError(t, client.PatchTurn(ctx, turn))

	userMsg := apiconv.NewMessage()
	userMsg.SetId("m-user")
	userMsg.SetConversationID("c-await")
	userMsg.SetTurnID("t-await")
	userMsg.SetRole("user")
	userMsg.SetType("task")
	userMsg.SetContent("What is my LOGNAME?")
	require.NoError(t, client.PatchMessage(ctx, userMsg))

	assistantMsg := apiconv.NewMessage()
	assistantMsg.SetId("m-assistant")
	assistantMsg.SetConversationID("c-await")
	assistantMsg.SetTurnID("t-await")
	assistantMsg.SetRole("assistant")
	assistantMsg.SetType("text")
	assistantMsg.SetContent("I will read the LOGNAME environment variable.")
	assistantMsg.SetInterim(1)
	require.NoError(t, client.PatchMessage(ctx, assistantMsg))

	toolMsg := apiconv.NewMessage()
	toolMsg.SetId("m-tool")
	toolMsg.SetConversationID("c-await")
	toolMsg.SetTurnID("t-await")
	toolMsg.SetParentMessageID("m-assistant")
	toolMsg.SetRole("tool")
	toolMsg.SetType("tool_op")
	toolMsg.SetToolName("system/os/getEnv")
	toolMsg.SetStatus("queued")
	toolMsg.SetContent("queued for user approval")
	require.NoError(t, client.PatchMessage(ctx, toolMsg))

	waiting, err := svc.turnAwaitingUserAction(ctx, memory.TurnMeta{
		ConversationID: "c-await",
		TurnID:         "t-await",
	})
	require.NoError(t, err)
	require.True(t, waiting)

	toolMsgDone := apiconv.NewMessage()
	toolMsgDone.SetId("m-tool")
	toolMsgDone.SetStatus("completed")
	toolMsgDone.SetContent(`{"values":{"LOGNAME":"awitas"}}`)
	require.NoError(t, client.PatchMessage(ctx, toolMsgDone))

	waiting, err = svc.turnAwaitingUserAction(ctx, memory.TurnMeta{
		ConversationID: "c-await",
		TurnID:         "t-await",
	})
	require.NoError(t, err)
	require.False(t, waiting)
}

func TestService_TurnAwaitingUserAction_DetachedQueueDoesNotBlock(t *testing.T) {
	ctx := context.Background()
	client := memconv.New()
	svc := &Service{conversation: client}

	conv := apiconv.NewConversation()
	conv.SetId("c-detach")
	require.NoError(t, client.PatchConversations(ctx, conv))

	turn := apiconv.NewTurn()
	turn.SetId("t-detach")
	turn.SetConversationID("c-detach")
	turn.SetStatus("queued")
	require.NoError(t, client.PatchTurn(ctx, turn))

	userMsg := apiconv.NewMessage()
	userMsg.SetId("m-detach-user")
	userMsg.SetConversationID("c-detach")
	userMsg.SetTurnID("t-detach")
	userMsg.SetRole("user")
	userMsg.SetType("task")
	userMsg.SetContent("queue it")
	require.NoError(t, client.PatchMessage(ctx, userMsg))

	toolMsg := apiconv.NewMessage()
	toolMsg.SetId("m-detach-tool")
	toolMsg.SetConversationID("c-detach")
	toolMsg.SetTurnID("t-detach")
	toolMsg.SetRole("tool")
	toolMsg.SetType("tool_op")
	toolMsg.SetToolName("workspace/RecordPatch")
	toolMsg.SetStatus("queued")
	toolMsg.SetContent("queued for user approval")
	require.NoError(t, client.PatchMessage(ctx, toolMsg))

	meta, err := json.Marshal(map[string]interface{}{"queueBehavior": llm.ApprovalQueueBehaviorDetach})
	require.NoError(t, err)
	queue := &toolapprovalqueuemodel.ToolApprovalQueue{}
	queue.SetId("q-detach")
	queue.SetUserId("u1")
	queue.SetConversationId("c-detach")
	queue.SetTurnId("t-detach")
	queue.SetToolName("workspace/RecordPatch")
	queue.SetArguments([]byte(`{}`))
	queue.SetMetadata(meta)
	queue.SetStatus("pending")
	require.NoError(t, client.PatchToolApprovalQueue(ctx, queue))

	waiting, err := svc.turnAwaitingUserAction(ctx, memory.TurnMeta{
		ConversationID: "c-detach",
		TurnID:         "t-detach",
	})
	require.NoError(t, err)
	require.False(t, waiting)
}

func TestService_TurnAwaitingUserAction_WaitQueueStillBlocks(t *testing.T) {
	ctx := context.Background()
	client := memconv.New()
	svc := &Service{conversation: client}

	conv := apiconv.NewConversation()
	conv.SetId("c-wait")
	require.NoError(t, client.PatchConversations(ctx, conv))

	turn := apiconv.NewTurn()
	turn.SetId("t-wait")
	turn.SetConversationID("c-wait")
	turn.SetStatus("queued")
	require.NoError(t, client.PatchTurn(ctx, turn))

	toolMsg := apiconv.NewMessage()
	toolMsg.SetId("m-wait-tool")
	toolMsg.SetConversationID("c-wait")
	toolMsg.SetTurnID("t-wait")
	toolMsg.SetRole("tool")
	toolMsg.SetType("tool_op")
	toolMsg.SetToolName("workspace/RecordPatch")
	toolMsg.SetStatus("queued")
	toolMsg.SetContent("queued for user approval")
	require.NoError(t, client.PatchMessage(ctx, toolMsg))

	meta, err := json.Marshal(map[string]interface{}{"queueBehavior": llm.ApprovalQueueBehaviorWait})
	require.NoError(t, err)
	queue := &toolapprovalqueuemodel.ToolApprovalQueue{}
	queue.SetId("q-wait")
	queue.SetUserId("u1")
	queue.SetConversationId("c-wait")
	queue.SetTurnId("t-wait")
	queue.SetToolName("workspace/RecordPatch")
	queue.SetArguments([]byte(`{}`))
	queue.SetMetadata(meta)
	queue.SetStatus("pending")
	require.NoError(t, client.PatchToolApprovalQueue(ctx, queue))

	waiting, err := svc.turnAwaitingUserAction(ctx, memory.TurnMeta{
		ConversationID: "c-wait",
		TurnID:         "t-wait",
	})
	require.NoError(t, err)
	require.True(t, waiting)
}

func TestService_TurnAwaitingUserAction_UsesDataService(t *testing.T) {
	ctx := context.Background()
	svc := &Service{
		conversation: panicAwaitingConversationClient{},
		dataService: &awaitingUserDataService{
			turn: &turnmodel.TurnLookupView{
				Id:             "t-await",
				ConversationId: "c-await",
				Status:         "running",
			},
			page: &data.MessagePage{
				Rows: []*messagemodel.MessageRowsView{
					{
						Id:             "m-tool",
						ConversationId: "c-await",
						TurnId:         strPtrAwaiting("t-await"),
						Role:           "tool",
						Type:           "tool_op",
						Status:         strPtrAwaiting("queued"),
					},
				},
			},
		},
	}

	waiting, err := svc.turnAwaitingUserAction(ctx, memory.TurnMeta{
		ConversationID: "c-await",
		TurnID:         "t-await",
	})
	require.NoError(t, err)
	require.True(t, waiting)
}

func TestService_TurnAwaitingUserAction_IgnoresRootProxyElicitation(t *testing.T) {
	ctx := context.Background()
	client := memconv.New()

	root := apiconv.NewConversation()
	root.SetId("c-root")
	require.NoError(t, client.PatchConversations(ctx, root))

	rootTurn := apiconv.NewTurn()
	rootTurn.SetId("t-root")
	rootTurn.SetConversationID("c-root")
	rootTurn.SetStatus("running")
	require.NoError(t, client.PatchTurn(ctx, rootTurn))

	childConv := apiconv.NewConversation()
	childConv.SetId("c-child")
	require.NoError(t, client.PatchConversations(ctx, childConv))

	childTurn := apiconv.NewTurn()
	childTurn.SetId("t-child")
	childTurn.SetConversationID("c-child")
	childTurn.SetStatus("running")
	require.NoError(t, client.PatchTurn(ctx, childTurn))

	proxy := apiconv.NewMessage()
	proxy.SetId("m-proxy")
	proxy.SetConversationID("c-root")
	proxy.SetTurnID("t-root")
	proxy.SetRole("assistant")
	proxy.SetType("text")
	proxy.SetStatus("pending")
	proxy.SetElicitationID("elic-1")
	require.NoError(t, client.PatchMessage(ctx, proxy))

	child := apiconv.NewMessage()
	child.SetId("m-child")
	child.SetConversationID("c-child")
	child.SetTurnID("t-child")
	child.SetRole("assistant")
	child.SetType("text")
	child.SetStatus("pending")
	child.SetElicitationID("elic-1")
	child.SetParentMessageID("m-proxy")
	require.NoError(t, client.PatchMessage(ctx, child))

	svc := &Service{
		conversation: client,
		dataService: &awaitingUserDataService{
			page: &data.MessagePage{Rows: []*messagemodel.MessageRowsView{{
				Id:             "m-proxy",
				ConversationId: "c-root",
				TurnId:         strPtrAwaiting("t-root"),
				Role:           "assistant",
				Type:           "text",
				Status:         strPtrAwaiting("pending"),
				ElicitationId:  strPtrAwaiting("elic-1"),
			}}},
		},
	}

	waiting, err := svc.turnAwaitingUserAction(ctx, memory.TurnMeta{
		ConversationID: "c-root",
		TurnID:         "t-root",
	})
	require.NoError(t, err)
	require.False(t, waiting)

	svc.dataService = &awaitingUserDataService{
		page: &data.MessagePage{Rows: []*messagemodel.MessageRowsView{{
			Id:             "m-real",
			ConversationId: "c-root",
			TurnId:         strPtrAwaiting("t-root"),
			Role:           "assistant",
			Type:           "text",
			Status:         strPtrAwaiting("pending"),
			ElicitationId:  strPtrAwaiting("elic-real"),
		}}},
	}
	waiting, err = svc.turnAwaitingUserAction(ctx, memory.TurnMeta{
		ConversationID: "c-root",
		TurnID:         "t-root",
	})
	require.NoError(t, err)
	require.True(t, waiting)
}

func TestService_FinalizeTurn_PatchesConversationBeforeTurnTerminalEvent(t *testing.T) {
	ctx := context.Background()
	rec := &orderingConvClient{}
	svc := &Service{conversation: rec}

	turn := memory.TurnMeta{
		ConversationID: "c1",
		TurnID:         "t1",
	}
	err := svc.finalizeTurn(ctx, turn, "succeeded", nil)
	require.NoError(t, err)
	require.Equal(t, []string{"conversation:succeeded", "turn:succeeded"}, rec.calls)
}

func seedTurnState(t *testing.T, ctx context.Context, client *memconv.Client, conversationID, turnID, messageID, messageStatus string) {
	t.Helper()

	conv := apiconv.NewConversation()
	conv.SetId(conversationID)
	require.NoError(t, client.PatchConversations(ctx, conv))

	turn := apiconv.NewTurn()
	turn.SetId(turnID)
	turn.SetConversationID(conversationID)
	turn.SetStatus("queued")
	turn.SetStartedByMessageID(messageID)
	require.NoError(t, client.PatchTurn(ctx, turn))

	msg := apiconv.NewMessage()
	msg.SetId(messageID)
	msg.SetConversationID(conversationID)
	msg.SetTurnID(turnID)
	msg.SetRole("user")
	msg.SetType("task")
	msg.SetContent("hello")
	if messageStatus != "" {
		msg.SetStatus(messageStatus)
	}
	require.NoError(t, client.PatchMessage(ctx, msg))
}

type orderingConvClient struct {
	calls []string
}

type panicAwaitingConversationClient struct{}

func (panicAwaitingConversationClient) GetConversation(context.Context, string, ...apiconv.Option) (*apiconv.Conversation, error) {
	panic("conversation client should not be used")
}

func (panicAwaitingConversationClient) GetConversations(context.Context, *apiconv.Input) ([]*apiconv.Conversation, error) {
	panic("conversation client should not be used")
}

func (panicAwaitingConversationClient) PatchConversations(context.Context, *apiconv.MutableConversation) error {
	panic("conversation client should not be used")
}

func (panicAwaitingConversationClient) GetPayload(context.Context, string) (*apiconv.Payload, error) {
	panic("conversation client should not be used")
}

func (panicAwaitingConversationClient) PatchPayload(context.Context, *apiconv.MutablePayload) error {
	panic("conversation client should not be used")
}

func (panicAwaitingConversationClient) PatchMessage(context.Context, *apiconv.MutableMessage) error {
	panic("conversation client should not be used")
}

func (panicAwaitingConversationClient) GetMessage(context.Context, string, ...apiconv.Option) (*apiconv.Message, error) {
	panic("conversation client should not be used")
}

func (panicAwaitingConversationClient) GetMessageByElicitation(context.Context, string, string) (*apiconv.Message, error) {
	panic("conversation client should not be used")
}

func (panicAwaitingConversationClient) PatchModelCall(context.Context, *apiconv.MutableModelCall) error {
	panic("conversation client should not be used")
}

func (panicAwaitingConversationClient) PatchToolCall(context.Context, *apiconv.MutableToolCall) error {
	panic("conversation client should not be used")
}

func (panicAwaitingConversationClient) PatchTurn(context.Context, *apiconv.MutableTurn) error {
	panic("conversation client should not be used")
}

func (panicAwaitingConversationClient) DeleteConversation(context.Context, string) error {
	panic("conversation client should not be used")
}

func (panicAwaitingConversationClient) DeleteMessage(context.Context, string, string) error {
	panic("conversation client should not be used")
}

type awaitingUserDataService struct {
	data.Service
	turn *turnmodel.TurnLookupView
	page *data.MessagePage
}

func (s *awaitingUserDataService) GetTurnByID(context.Context, *turnmodel.TurnLookupInput, ...data.Option) (*turnmodel.TurnLookupView, error) {
	return s.turn, nil
}

func (s *awaitingUserDataService) GetMessagesPage(context.Context, *messagemodel.MessageRowsInput, *data.PageInput, ...data.Option) (*data.MessagePage, error) {
	return s.page, nil
}

func strPtrAwaiting(value string) *string {
	return &value
}

func (o *orderingConvClient) GetConversation(ctx context.Context, id string, options ...apiconv.Option) (*apiconv.Conversation, error) {
	return nil, nil
}

func (o *orderingConvClient) GetConversations(ctx context.Context, input *apiconv.Input) ([]*apiconv.Conversation, error) {
	return nil, nil
}

func (o *orderingConvClient) PatchConversations(ctx context.Context, conversations *apiconv.MutableConversation) error {
	status := ""
	if conversations != nil && conversations.Status != nil {
		status = *conversations.Status
	}
	o.calls = append(o.calls, "conversation:"+status)
	return nil
}

func (o *orderingConvClient) GetPayload(ctx context.Context, id string) (*apiconv.Payload, error) {
	return nil, nil
}

func (o *orderingConvClient) PatchPayload(ctx context.Context, payload *apiconv.MutablePayload) error {
	return nil
}

func (o *orderingConvClient) PatchMessage(ctx context.Context, message *apiconv.MutableMessage) error {
	return nil
}

func (o *orderingConvClient) GetMessage(ctx context.Context, id string, options ...apiconv.Option) (*apiconv.Message, error) {
	return nil, nil
}

func (o *orderingConvClient) GetMessageByElicitation(ctx context.Context, conversationID, elicitationID string) (*apiconv.Message, error) {
	return nil, nil
}

func (o *orderingConvClient) PatchModelCall(ctx context.Context, modelCall *apiconv.MutableModelCall) error {
	return nil
}

func (o *orderingConvClient) PatchToolCall(ctx context.Context, toolCall *apiconv.MutableToolCall) error {
	return nil
}

func (o *orderingConvClient) PatchTurn(ctx context.Context, turn *apiconv.MutableTurn) error {
	o.calls = append(o.calls, "turn:"+turn.Status)
	return nil
}

func (o *orderingConvClient) DeleteConversation(ctx context.Context, id string) error {
	return nil
}

func (o *orderingConvClient) DeleteMessage(ctx context.Context, conversationID, messageID string) error {
	return nil
}

func TestService_FinalizeTurn_FailurePreservesPartialResponseAndPrivateCause(t *testing.T) {
	ctx := memory.WithModelMessageID(context.Background(), "partial-response")
	client := memconv.New()
	svc := &Service{conversation: client}
	seedTurnState(t, ctx, client, "failure-conversation", "failure-turn", "request", "pending")
	partial := apiconv.NewMessage()
	partial.SetId("partial-response")
	partial.SetConversationID("failure-conversation")
	partial.SetTurnID("failure-turn")
	partial.SetRole("assistant")
	partial.SetType("text")
	partial.SetContent("The draft was saved; validation has not completed.")
	require.NoError(t, client.PatchMessage(ctx, partial))
	cause := errors.New("PRIVATE_BACKEND_DIAGNOSTIC")
	require.ErrorIs(t, svc.finalizeTurn(ctx, memory.TurnMeta{ConversationID: "failure-conversation", TurnID: "failure-turn"}, "failed", cause), cause)
	saved, err := client.GetMessage(ctx, "partial-response")
	require.NoError(t, err)
	require.Equal(t, "The draft was saved; validation has not completed.", valueOrEmpty(saved.Content))
	conv, err := client.GetConversation(ctx, "failure-conversation")
	require.NoError(t, err)
	count := 0
	for _, msg := range conv.Transcript[0].Message {
		if msg != nil && msg.Role == "assistant" {
			count++
			require.NotContains(t, valueOrEmpty(msg.Content), "PRIVATE_BACKEND_DIAGNOSTIC")
		}
	}
	require.Equal(t, 2, count, "partial evidence and terminal response must both remain visible")
}

func TestFinalizeTurnToolDefinitionFailure(t *testing.T) {
	ctx := t.Context()
	client := memconv.New()
	svc := &Service{conversation: client}
	seedTurnState(t, ctx, client, "c1", "t1", "m1", "pending")
	turn := memory.TurnMeta{ConversationID: "c1", TurnID: "t1", ParentMessageID: "m1"}
	failure := errors.Join(llm.ErrToolSchemaRejected, errors.New("private provider detail"))
	require.ErrorIs(t, svc.finalizeTurn(ctx, turn, "failed", failure), llm.ErrToolSchemaRejected)
	got, err := client.GetConversation(ctx, "c1")
	require.NoError(t, err)
	require.Len(t, got.Transcript, 1)
	var responses []string
	for _, msg := range got.Transcript[0].Message {
		if msg != nil && msg.Role == "assistant" {
			responses = append(responses, valueOrEmpty(msg.Content))
		}
	}
	require.Len(t, responses, 1)
	require.Contains(t, responses[0], "tool definition")
	require.NotContains(t, responses[0], "private provider detail")
}
