package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/viant/agently-core/runtime/evidence"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/viant/agently-core/internal/logx"
	"github.com/viant/agently-core/internal/textutil"

	apiconv "github.com/viant/agently-core/app/store/conversation"
	"github.com/viant/agently-core/app/store/data"
	"github.com/viant/agently-core/genai/llm"
	authctx "github.com/viant/agently-core/internal/auth"
	token "github.com/viant/agently-core/internal/auth/token"
	conversationmodel "github.com/viant/agently-core/model/conversation"
	generatedfilemodel "github.com/viant/agently-core/model/generatedfile"
	messagemodel "github.com/viant/agently-core/model/message"
	runmodel "github.com/viant/agently-core/model/run"
	toolapprovalqueuemodel "github.com/viant/agently-core/model/toolapprovalqueue"
	"github.com/viant/agently-core/protocol/binding"
	scratchpadsvc "github.com/viant/agently-core/protocol/tool/service/scratchpad"
	runtimerequestctx "github.com/viant/agently-core/runtime/requestctx"
	"github.com/viant/agently-core/service/core"
)

func (s *Service) startTurn(ctx context.Context, turn runtimerequestctx.TurnMeta, scheduleID string) error {
	rec := apiconv.NewTurn()
	rec.SetId(turn.TurnID)
	rec.SetConversationID(turn.ConversationID)
	rec.SetStatus("running")
	if starterID := strings.TrimSpace(turn.ParentMessageID); starterID != "" {
		rec.SetStartedByMessageID(starterID)
	}
	if agentID := strings.TrimSpace(turn.Assistant); agentID != "" {
		rec.SetAgentIDUsed(agentID)
	}
	rec.SetRunID(turn.TurnID)
	rec.SetCreatedAt(time.Now())
	logx.Infof("conversation", "agent.startTurn convo=%q turn_id=%q", strings.TrimSpace(turn.ConversationID), strings.TrimSpace(turn.TurnID))
	turnErr := s.conversation.PatchTurn(ctx, rec)
	runErr := s.ensureRunRecord(ctx, turn, "running", strings.TrimSpace(scheduleID))
	convErr := s.patchConversationStatus(ctx, turn.ConversationID, "running")
	if turnErr == nil && convErr == nil && runErr == nil {
		return nil
	}
	if turnErr != nil && convErr != nil && runErr != nil {
		return errors.Join(
			fmt.Errorf("failed to create turn: %w", turnErr),
			fmt.Errorf("failed to create run: %w", runErr),
			fmt.Errorf("failed to update conversation status: %w", convErr),
		)
	}
	if turnErr != nil {
		return fmt.Errorf("failed to create turn: %w", turnErr)
	}
	if runErr != nil {
		return fmt.Errorf("failed to create run: %w", runErr)
	}
	return fmt.Errorf("failed to update conversation status: %w", convErr)
}

func (s *Service) addUserMessage(ctx context.Context, turn *runtimerequestctx.TurnMeta, userID, content, raw string) error {
	var rawPtr *string
	if strings.TrimSpace(raw) != "" {
		rawCopy := raw
		rawPtr = &rawCopy
	}
	logx.Infof("conversation", "agent.addUserMessage convo=%q turn_id=%q user_id=%q content_len=%d content_head=%q content_tail=%q raw_len=%d raw_head=%q raw_tail=%q", strings.TrimSpace(turn.ConversationID), strings.TrimSpace(turn.TurnID), strings.TrimSpace(userID), len(content), textutil.Head(content, 512), textutil.Tail(content, 512), len(raw), textutil.Head(raw, 512), textutil.Tail(raw, 512))
	messageID, err := s.addMessage(ctx, turn, "user", userID, content, rawPtr, "task", "")
	if err != nil {
		return fmt.Errorf("failed to add message: %w", err)
	}
	turn.ParentMessageID = strings.TrimSpace(messageID)
	return nil
}

func (s *Service) patchTurnStartedByMessageID(ctx context.Context, turn runtimerequestctx.TurnMeta) error {
	starterID := strings.TrimSpace(turn.ParentMessageID)
	if starterID == "" {
		return nil
	}
	upd := apiconv.NewTurn()
	upd.SetId(turn.TurnID)
	upd.SetConversationID(turn.ConversationID)
	upd.SetStartedByMessageID(starterID)
	if err := s.conversation.PatchTurn(ctx, upd); err != nil {
		return fmt.Errorf("failed to update turn starter message: %w", err)
	}
	return nil
}

func (s *Service) persistInitialUserMessage(ctx context.Context, turn *runtimerequestctx.TurnMeta, userID, content, raw string) error {
	if err := s.addUserMessage(ctx, turn, userID, content, raw); err != nil {
		return err
	}
	if err := s.patchTurnStartedByMessageID(ctx, *turn); err != nil {
		return err
	}
	return nil
}

func (s *Service) processAttachments(ctx context.Context, turn runtimerequestctx.TurnMeta, input *QueryInput) error {
	if len(input.Attachments) == 0 {
		return nil
	}
	s.attachmentMu.Lock()
	defer s.attachmentMu.Unlock()
	modelName := ""
	if input.ModelOverride != "" {
		modelName = input.ModelOverride
	} else if input.Agent != nil {
		modelName = input.Agent.Model
	}
	model, _ := s.llm.ModelFinder().Find(ctx, modelName)
	var limit int64
	if input.Agent != nil && input.Agent.Attachment != nil && input.Agent.Attachment.LimitBytes > 0 {
		limit = input.Agent.Attachment.LimitBytes
	} else {
		limit = s.llm.ProviderAttachmentLimit(model)
	}
	used := s.llm.AttachmentUsage(turn.ConversationID)
	var appended int64
	for _, att := range input.Attachments {
		if att == nil {
			continue
		}
		if len(att.Data) == 0 {
			if err := s.resolveUploadedAttachment(ctx, turn, att); err != nil {
				return err
			}
		}
		if len(att.Data) == 0 {
			continue
		}
		if limit > 0 {
			remain := limit - used - appended
			size := int64(len(att.Data))
			if remain <= 0 || size > remain {
				name := strings.TrimSpace(att.Name)
				if name == "" {
					name = "(unnamed)"
				}
				limMB := float64(limit) / (1024.0 * 1024.0)
				usedMB := float64(used+appended) / (1024.0 * 1024.0)
				curMB := float64(size) / (1024.0 * 1024.0)
				return fmt.Errorf("attachments exceed agent cap: limit %.3f MB, used %.3f MB, current (%s) %.3f MB", limMB, usedMB, name, curMB)
			}
		}
		if err := s.addAttachment(ctx, turn, att); err != nil {
			return err
		}
		appended += int64(len(att.Data))
	}
	if appended > 0 {
		s.llm.SetAttachmentUsage(turn.ConversationID, used+appended)
		_ = s.updateAttachmentUsageMetadata(ctx, turn.ConversationID, used+appended)
	}
	return nil
}

func (s *Service) resolveUploadedAttachment(ctx context.Context, turn runtimerequestctx.TurnMeta, att *binding.Attachment) error {
	if s == nil || s.conversation == nil || att == nil || len(att.Data) > 0 {
		return nil
	}
	fileID, conversationID := parseUploadedAttachmentURI(att.URI)
	if fileID == "" {
		return nil
	}
	if conversationID == "" {
		conversationID = strings.TrimSpace(turn.ConversationID)
	}
	if conversationID == "" {
		return nil
	}
	gfc, ok := s.conversation.(apiconv.GeneratedFileClient)
	if !ok {
		return nil
	}
	files, err := gfc.GetGeneratedFiles(ctx, &generatedfilemodel.Input{
		ConversationID: conversationID,
		ID:             fileID,
		Has: &generatedfilemodel.Has{
			ConversationID: true,
			ID:             true,
		},
	})
	if err != nil {
		return fmt.Errorf("resolve uploaded attachment %s: %w", fileID, err)
	}
	for _, file := range files {
		if file == nil || strings.TrimSpace(file.Id) != fileID || file.PayloadId == nil {
			continue
		}
		payloadID := strings.TrimSpace(*file.PayloadId)
		if payloadID == "" {
			continue
		}
		payload, err := s.conversation.GetPayload(ctx, payloadID)
		if err != nil {
			return fmt.Errorf("load uploaded attachment payload %s: %w", payloadID, err)
		}
		if payload == nil || payload.InlineBody == nil || len(*payload.InlineBody) == 0 {
			continue
		}
		att.Data = append([]byte(nil), (*payload.InlineBody)...)
		att.PayloadID = payloadID
		if payload.URI != nil {
			bindAttachmentResourceReference(ctx, att, *payload.URI)
		}
		if strings.TrimSpace(att.Name) == "" && file.Filename != nil {
			att.Name = strings.TrimSpace(*file.Filename)
		}
		if strings.TrimSpace(att.Mime) == "" {
			if file.MimeType != nil && strings.TrimSpace(*file.MimeType) != "" {
				att.Mime = strings.TrimSpace(*file.MimeType)
			} else if strings.TrimSpace(payload.MimeType) != "" {
				att.Mime = strings.TrimSpace(payload.MimeType)
			}
		}
		return nil
	}
	return nil
}

func bindAttachmentResourceReference(ctx context.Context, attachment *binding.Attachment, uri string) {
	if attachment == nil {
		return
	}
	attachment.ResourceURI = ""
	attachment.Role, attachment.ImageDetail = "", ""
	if !strings.HasPrefix(uri, "scratchpad://artifact/") {
		return
	}
	// Resolve only the current authenticated user's root. Missing/foreign
	// artifacts retain legacy attachment handling without a trusted reference.
	if descriptor, err := scratchpadsvc.New().DescribeArtifact(ctx, uri); err == nil && descriptor != nil {
		attachment.ResourceURI = descriptor.URI
		attachment.Role = descriptor.Role
		if descriptor.Role == "screenshot" {
			attachment.ImageDetail = "high"
		}
	}
}

func parseUploadedAttachmentURI(raw string) (string, string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", ""
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return "", ""
	}
	uriPath := strings.TrimSpace(parsed.Path)
	if uriPath == "" {
		return "", ""
	}
	if !strings.HasPrefix(uriPath, "/v1/files/") {
		return "", ""
	}
	fileID := strings.TrimSpace(path.Base(uriPath))
	if fileID == "" || fileID == "." || fileID == "/" {
		return "", ""
	}
	conversationID := strings.TrimSpace(parsed.Query().Get("conversationId"))
	return fileID, conversationID
}

func (s *Service) runPlanAndStatus(ctx context.Context, input *QueryInput, output *QueryOutput) (string, error) {
	return s.runPlanAndStatusFrom(ctx, input, output, planLoopStart{})
}

// runPlanAndStatusFrom is runPlanAndStatus with an optional restored loop
// position; the zero start is the ordinary path.
func (s *Service) runPlanAndStatusFrom(ctx context.Context, input *QueryInput, output *QueryOutput, start planLoopStart) (string, error) {
	if err := s.runPlanLoopFrom(ctx, input, output, start); err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return "canceled", err
		}
		return "failed", err
	}
	if output != nil && (len(output.ClientToolCalls) > 0 || len(output.ClientToolDependencies) > 0) {
		return "waiting_for_user", nil
	}
	if turn, ok := runtimerequestctx.TurnMetaFromContext(ctx); ok {
		waitingForUser, err := s.turnAwaitingUserAction(ctx, turn)
		if err != nil {
			return "failed", err
		}
		if waitingForUser {
			return "waiting_for_user", nil
		}
		if s.isTurnCanceled(context.WithoutCancel(ctx), turn.ConversationID, turn.TurnID) {
			return "canceled", context.Canceled
		}
	}
	if err := ctx.Err(); errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return "canceled", err
	}
	if output != nil && output.Plan != nil && output.Plan.IsEmpty() && strings.TrimSpace(output.Content) == "" {
		if turn, ok := runtimerequestctx.TurnMetaFromContext(ctx); ok {
			if recovered := s.findLastAssistantMessageContent(ctx, turn.ConversationID, turn.TurnID); strings.TrimSpace(recovered) != "" {
				output.Content = strings.TrimSpace(recovered)
				return "succeeded", nil
			}
			if modelErr := s.findLastFailedModelCallError(ctx, turn.ConversationID, turn.TurnID); strings.TrimSpace(modelErr) != "" {
				return "failed", fmt.Errorf("model call failed: %s", modelErr)
			}
		}
		return "failed", fmt.Errorf("no final content produced")
	}
	return "succeeded", nil
}

func (s *Service) finalizeTurn(ctx context.Context, turn runtimerequestctx.TurnMeta, status string, runErr error) error {
	var emsg string
	if runErr != nil && !errors.Is(runErr, context.Canceled) && !errors.Is(runErr, context.DeadlineExceeded) {
		emsg = runErr.Error()
	}
	patchCtx, cancelPatch := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancelPatch()
	upd := apiconv.NewTurn()
	upd.SetId(turn.TurnID)
	upd.SetStatus(status)
	if emsg != "" {
		upd.SetErrorMessage(emsg)
	}

	runPatchErr := s.patchRunTerminalState(patchCtx, turn, status, emsg)
	if runPatchErr != nil {
		logx.Errorf("conversation", "agent.finalizeTurn patch run failed convo=%q turn_id=%q status=%q err=%v", strings.TrimSpace(turn.ConversationID), strings.TrimSpace(turn.TurnID), strings.TrimSpace(status), runPatchErr)
	}
	conversationPatchErr := s.patchConversationStatus(patchCtx, turn.ConversationID, status)
	if conversationPatchErr != nil {
		logx.Errorf("conversation", "agent.finalizeTurn patch conversation failed convo=%q turn_id=%q status=%q err=%v", strings.TrimSpace(turn.ConversationID), strings.TrimSpace(turn.TurnID), strings.TrimSpace(status), conversationPatchErr)
	}
	terminalMessageErr := s.persistTerminalFailureMessage(patchCtx, turn, status, runErr)
	if terminalMessageErr != nil {
		logx.Errorf("conversation", "agent.finalizeTurn terminal failure message failed convo=%q turn_id=%q err=%v", strings.TrimSpace(turn.ConversationID), strings.TrimSpace(turn.TurnID), terminalMessageErr)
	}
	// Patch the turn last. PatchTurn emits the terminal SSE event, so this ordering
	// ensures transcript-level state (conversation + run) is already durable when
	// the client observes turn_completed/turn_failed/turn_canceled.
	turnPatchErr := s.conversation.PatchTurn(patchCtx, upd)
	if turnPatchErr == nil {
		s.patchStarterMessageTerminalStatus(patchCtx, turn, status)
	}
	if turnPatchErr != nil {
		logx.Errorf("conversation", "agent.finalizeTurn patch turn failed convo=%q turn_id=%q status=%q err=%v", strings.TrimSpace(turn.ConversationID), strings.TrimSpace(turn.TurnID), strings.TrimSpace(status), turnPatchErr)
	}

	errs := make([]error, 0, 3)
	if runErr != nil {
		logx.Errorf("conversation", "agent.finalizeTurn convo=%q turn_id=%q status=%q err=%v", strings.TrimSpace(turn.ConversationID), strings.TrimSpace(turn.TurnID), strings.TrimSpace(status), runErr)
		errs = append(errs, runErr)
	}
	if turnPatchErr != nil {
		errs = append(errs, fmt.Errorf("failed to update turn: %w", turnPatchErr))
	}
	if runPatchErr != nil {
		errs = append(errs, fmt.Errorf("failed to update run: %w", runPatchErr))
	}
	if conversationPatchErr != nil {
		errs = append(errs, fmt.Errorf("failed to update conversation: %w", conversationPatchErr))
	}
	if terminalMessageErr != nil {
		errs = append(errs, fmt.Errorf("failed to persist terminal failure message: %w", terminalMessageErr))
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}

	logx.Infof("conversation", "agent.finalizeTurn convo=%q turn_id=%q status=%q", strings.TrimSpace(turn.ConversationID), strings.TrimSpace(turn.TurnID), strings.TrimSpace(status))
	runtimerequestctx.CleanupTurn(turn.TurnID)
	s.triggerQueueDrain(turn.ConversationID)
	return nil
}

func (s *Service) persistTerminalFailureMessage(ctx context.Context, turn runtimerequestctx.TurnMeta, status string, runErr error) error {
	if s == nil || s.conversation == nil {
		return nil
	}
	normalizedStatus := strings.ToLower(strings.TrimSpace(status))
	if normalizedStatus != "failed" && normalizedStatus != "error" {
		return nil
	}
	content, attachmentFailure := llm.AttachmentCapabilityUserMessage(runErr)
	if errors.Is(runErr, llm.ErrToolSchemaRejected) {
		content = "The model rejected a tool definition. Editing your question won’t fix this. Ask your workspace administrator to check the tool configuration."
	} else if !attachmentFailure || strings.TrimSpace(content) == "" {
		content = "I couldn’t complete this request. You can review the details and retry."
	}
	conversationID := strings.TrimSpace(turn.ConversationID)
	turnID := strings.TrimSpace(turn.TurnID)
	if conversationID == "" || turnID == "" {
		return nil
	}
	messageID := strings.TrimSpace(runtimerequestctx.TurnModelMessageID(turnID))
	if messageID == "" {
		messageID = strings.TrimSpace(runtimerequestctx.ModelMessageIDFromContext(ctx))
	}
	if !attachmentFailure {
		// Persist one terminal response even when binding failed before a model
		// message existed. Keep any streamed/partial model content untouched.
		messageID = uuid.NewSHA1(uuid.NameSpaceOID, []byte("turn-failure:"+conversationID+":"+turnID)).String()
	} else if messageID == "" {
		messageID = uuid.NewString()
	}
	msg := apiconv.NewMessage()
	msg.SetId(messageID)
	msg.SetConversationID(conversationID)
	msg.SetTurnID(turnID)
	msg.SetRole("assistant")
	msg.SetType("text")
	msg.SetContent(strings.TrimSpace(content))
	msg.SetStatus("failed")
	msg.SetInterim(0)
	return s.conversation.PatchMessage(runtimerequestctx.WithMessageAddEvent(ctx), msg)
}

func (s *Service) patchConversationStatus(ctx context.Context, conversationID, status string) error {
	if s == nil || s.conversation == nil {
		return nil
	}
	conversationID = strings.TrimSpace(conversationID)
	status = strings.TrimSpace(status)
	if conversationID == "" || status == "" {
		return nil
	}
	err := s.conversation.PatchConversations(ctx, conversationmodel.NewConversationStatus(conversationID, status))
	if err != nil {
		return err
	}
	if s.dataService != nil {
		if _, dsErr := s.dataService.PatchConversations(ctx, []*conversationmodel.Conversation{
			conversationmodel.NewConversationStatus(conversationID, status),
		}); dsErr != nil {
			logx.Warnf("conversation", "agent.patchConversationStatus data-service failed convo=%q status=%q err=%v", conversationID, status, dsErr)
		}
	}
	return nil
}

func (s *Service) updateDefaultModel(ctx context.Context, turn runtimerequestctx.TurnMeta, output *QueryOutput) error {
	if strings.TrimSpace(output.Model) == "" {
		return nil
	}
	w := &conversationmodel.Conversation{Has: &conversationmodel.ConversationHas{}}
	w.SetId(turn.ConversationID)
	w.SetDefaultModel(output.Model)
	if s.conversation != nil {
		mw := conversationmodel.Conversation(*w)
		if err := s.conversation.PatchConversations(ctx, (*apiconv.MutableConversation)(&mw)); err != nil {
			// Updating the default model is a best-effort write; the turn has
			// already succeeded, so log and continue rather than unwind.
			logx.Warnf("conversation", "agent.updateDefaultModel failed convo=%q model=%q err=%v", strings.TrimSpace(turn.ConversationID), strings.TrimSpace(output.Model), err)
		}
	}
	return nil
}

func (s *Service) executeChainsAfter(ctx context.Context, input *QueryInput, output *QueryOutput, turn runtimerequestctx.TurnMeta, conv *apiconv.Conversation, status string) error {
	cc := NewChainContext(input, output, &turn)
	cc.Conversation = conv
	return s.executeChains(ctx, cc, status)
}

func (s *Service) captureSecurityContext(ctx context.Context, input *QueryInput) {
	if s.dataService == nil || input == nil {
		return
	}
	runID := strings.TrimSpace(input.MessageID)
	if runID == "" {
		return
	}
	run := &runmodel.MutableRunView{}
	run.SetId(runID)
	if secData, err := token.MarshalSecurityContext(ctx); err == nil && secData != "" {
		run.SetSecurityContext(secData)
	}
	userID := authctx.EffectiveUserID(ctx)
	if userID == "" {
		userID = strings.TrimSpace(input.UserId)
	}
	if userID != "" {
		run.SetEffectiveUserID(userID)
	}
	if userID == "" && run.SecurityContext == nil {
		return
	}
	_, _ = s.dataService.PatchRuns(ctx, []*runmodel.MutableRunView{run})
}

func valueOrEmpty(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}

func (s *Service) ensureRunRecord(ctx context.Context, turn runtimerequestctx.TurnMeta, status, scheduleID string) error {
	if s == nil || s.dataService == nil {
		return nil
	}
	now := runLeaseTimestamp(time.Now())
	run := &runmodel.MutableRunView{}
	run.SetId(turn.TurnID)
	run.SetTurnID(turn.TurnID)
	run.SetConversationID(turn.ConversationID)
	if scheduleID != "" {
		run.SetScheduleID(scheduleID)
		run.SetConversationKind("scheduled")
	} else {
		run.SetConversationKind("interactive")
		run.SetCreatedAt(now)
		s.populateInteractiveRunRuntime(run, now)
	}
	run.SetStatus(status)
	run.SetIteration(1)
	run.SetStartedAt(now)
	if lease := runLeaseFromContext(ctx); lease != nil && scheduleID == "" {
		// Admission writes the unique per-turn lease token in the same PATCH.
		run.SetLeaseOwner(lease.Owner())
	}
	_, err := s.dataService.PatchRuns(ctx, []*runmodel.MutableRunView{run})
	return err
}

func (s *Service) updateRunIteration(ctx context.Context, turn runtimerequestctx.TurnMeta, iteration int, scheduleID string) {
	if s == nil || s.dataService == nil || iteration <= 0 {
		return
	}
	run := &runmodel.MutableRunView{}
	run.SetId(turn.TurnID)
	run.SetIteration(iteration)
	run.SetStatus("running")
	// Scheduled runs keep their lease under scheduler ownership. This existing
	// iteration PATCH remains a best-effort activity touch; the background
	// heartbeat performs fencing-token rotation and authoritative verification.
	if strings.TrimSpace(scheduleID) == "" {
		s.touchInteractiveRunHeartbeat(run, time.Now())
		s.applyRunLease(ctx, run)
	}
	if _, err := s.dataService.PatchRuns(ctx, []*runmodel.MutableRunView{run}); err != nil {
		logx.Warnf("conversation", "agent.updateRunIteration failed convo=%q turn_id=%q iter=%d err=%v", strings.TrimSpace(turn.ConversationID), strings.TrimSpace(turn.TurnID), iteration, err)
	}
}

func (s *Service) startRunHeartbeat(ctx context.Context, turn runtimerequestctx.TurnMeta) func() {
	if s == nil || s.dataService == nil || strings.TrimSpace(turn.TurnID) == "" {
		return func() {}
	}
	interval := s.runHeartbeatEvery
	if interval <= 0 {
		if s.runHeartbeatIntervalSec > 0 {
			interval = time.Duration(s.runHeartbeatIntervalSec) * time.Second / 2
		}
		if interval <= 0 {
			interval = 30 * time.Second
		}
	}
	if interval < time.Second {
		interval = time.Second
	}
	heartbeatCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	lease := runLeaseFromContext(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-heartbeatCtx.Done():
				return
			case <-ticker.C:
				if lease != nil && !lease.Active() {
					return
				}
				run := &runmodel.MutableRunView{}
				run.SetId(turn.TurnID)
				s.touchInteractiveRunHeartbeat(run, time.Now())
				proposedOwner := ""
				if lease != nil {
					expectedOwner := lease.Owner()
					proposedOwner = s.newRunLeaseOwner()
					run.SetLeaseOwner(proposedOwner)
					run.SetCondition(runmodel.RunPatchCondition{LeaseOwner: &expectedOwner})
				}
				if _, err := s.dataService.PatchRuns(heartbeatCtx, []*runmodel.MutableRunView{run}); err != nil {
					logx.Warnf("conversation", "agent.runHeartbeat failed convo=%q turn_id=%q err=%v", strings.TrimSpace(turn.ConversationID), strings.TrimSpace(turn.TurnID), err)
					continue
				}
				if lease != nil {
					s.verifyRunLease(heartbeatCtx, turn, lease, proposedOwner)
				}
			}
		}
	}()
	return func() {
		cancel()
		<-done
		if lease != nil {
			lease.close()
		}
	}
}

func (s *Service) populateInteractiveRunRuntime(run *runmodel.MutableRunView, now time.Time) {
	if s == nil || run == nil {
		return
	}
	now = runLeaseTimestamp(now)
	if strings.TrimSpace(s.runWorkerHost) != "" {
		run.SetWorkerHost(strings.TrimSpace(s.runWorkerHost))
	}
	if strings.TrimSpace(s.runLeaseOwner) != "" {
		run.SetLeaseOwner(strings.TrimSpace(s.runLeaseOwner))
	}
	if s.runHeartbeatIntervalSec > 0 {
		run.SetHeartbeatIntervalSec(s.runHeartbeatIntervalSec)
		run.SetLeaseUntil(now.Add(2 * time.Duration(s.runHeartbeatIntervalSec) * time.Second))
	}
	run.SetLastHeartbeatAt(now)
}

func (s *Service) touchInteractiveRunHeartbeat(run *runmodel.MutableRunView, now time.Time) {
	if s == nil || run == nil {
		return
	}
	now = runLeaseTimestamp(now)
	if strings.TrimSpace(s.runLeaseOwner) != "" {
		run.SetLeaseOwner(strings.TrimSpace(s.runLeaseOwner))
	}
	if s.runHeartbeatIntervalSec > 0 {
		run.SetHeartbeatIntervalSec(s.runHeartbeatIntervalSec)
		run.SetLeaseUntil(now.Add(2 * time.Duration(s.runHeartbeatIntervalSec) * time.Second))
	}
	run.SetLastHeartbeatAt(now)
}

func (s *Service) markAssistantMessageInterim(ctx context.Context, turn *runtimerequestctx.TurnMeta, genOutput *core.GenerateOutput) {
	if s == nil || s.conversation == nil || turn == nil {
		return
	}
	msgID := ""
	if genOutput != nil {
		msgID = strings.TrimSpace(genOutput.MessageID)
	}
	if msgID == "" {
		msgID = strings.TrimSpace(runtimerequestctx.ModelMessageIDFromContext(ctx))
	}
	if msgID == "" {
		msgID = s.findLastAssistantMessageID(ctx, turn.ConversationID, turn.TurnID)
	}
	if msgID == "" {
		return
	}
	msg := apiconv.NewMessage()
	msg.SetId(msgID)
	msg.SetConversationID(turn.ConversationID)
	msg.SetInterim(1)
	_ = s.conversation.PatchMessage(ctx, msg)
	s.archiveOlderInterimAssistantMessages(ctx, turn.ConversationID, turn.TurnID, msgID)
}

func (s *Service) persistFinalAssistantMessage(ctx context.Context, turn *runtimerequestctx.TurnMeta, messageID, content string) error {
	if s == nil || s.conversation == nil || turn == nil {
		return nil
	}
	content = strings.TrimSpace(content)
	if content == "" {
		return nil
	}
	messageID = strings.TrimSpace(messageID)
	var err error
	content, err = evidence.RewriteContent(ctx, content)
	if err != nil {
		return err
	}
	rewritten := strings.TrimSpace(s.rewriteGeneratedFileLinks(ctx, turn.ConversationID, turn.TurnID, messageID, content))
	if messageID == "" {
		messageID = uuid.NewString()
		msg := apiconv.NewMessage()
		msg.SetId(messageID)
		msg.SetConversationID(turn.ConversationID)
		msg.SetTurnID(turn.TurnID)
		msg.SetRole("assistant")
		msg.SetType("text")
		msg.SetContent(rewritten)
		msg.SetInterim(0)
		if err := s.conversation.PatchMessage(ctx, msg); err != nil {
			return err
		}
		return nil
	}
	msg := apiconv.NewMessage()
	msg.SetId(messageID)
	msg.SetConversationID(turn.ConversationID)
	msg.SetContent(rewritten)
	msg.SetInterim(0)
	if err := s.conversation.PatchMessage(ctx, msg); err != nil {
		return err
	}
	s.archiveOlderInterimAssistantMessages(ctx, turn.ConversationID, turn.TurnID, messageID)
	return nil
}

func (s *Service) archiveOlderInterimAssistantMessages(ctx context.Context, conversationID, turnID, keepMessageID string) {
	if s == nil || s.conversation == nil || strings.TrimSpace(conversationID) == "" || strings.TrimSpace(turnID) == "" || strings.TrimSpace(keepMessageID) == "" {
		return
	}
	conv, err := s.conversation.GetConversation(ctx, conversationID, apiconv.WithIncludeTranscript(true))
	if err != nil || conv == nil {
		return
	}
	for _, turn := range conv.GetTranscript() {
		if turn == nil || strings.TrimSpace(turn.Id) != strings.TrimSpace(turnID) {
			continue
		}
		for _, message := range turn.Message {
			if message == nil {
				continue
			}
			if strings.TrimSpace(message.Id) == strings.TrimSpace(keepMessageID) {
				continue
			}
			if !strings.EqualFold(strings.TrimSpace(message.Role), "assistant") || message.Interim != 1 {
				continue
			}
			if message.Archived != nil && *message.Archived == 1 {
				continue
			}
			mode := strings.ToLower(strings.TrimSpace(valueOrEmpty(message.Mode)))
			switch mode {
			case "chain", "router", "summary":
				continue
			}
			upd := apiconv.NewMessage()
			upd.SetId(message.Id)
			upd.SetConversationID(conversationID)
			upd.SetArchived(1)
			upd.SupersededBy = &keepMessageID
			upd.Has.SupersededBy = true
			_ = s.conversation.PatchMessage(ctx, upd)
		}
		return
	}
}

func (s *Service) findLastInterimAssistantMessageID(ctx context.Context, conversationID, turnID string) string {
	if s.conversation == nil || conversationID == "" || turnID == "" {
		return ""
	}
	conv, err := s.conversation.GetConversation(ctx, conversationID)
	if err != nil || conv == nil {
		return ""
	}
	transcript := conv.GetTranscript()
	for i := len(transcript) - 1; i >= 0; i-- {
		t := transcript[i]
		if t == nil || strings.TrimSpace(t.Id) != turnID {
			continue
		}
		var lastMsgID string
		for _, msg := range t.Message {
			if msg == nil {
				continue
			}
			if !strings.EqualFold(strings.TrimSpace(msg.Role), "assistant") {
				continue
			}
			if msg.Interim != 1 {
				continue
			}
			lastMsgID = msg.Id
		}
		return lastMsgID
	}
	return ""
}

func (s *Service) findLastAssistantMessageID(ctx context.Context, conversationID, turnID string) string {
	if s.conversation == nil || conversationID == "" || turnID == "" {
		return ""
	}
	conv, err := s.conversation.GetConversation(ctx, conversationID)
	if err != nil || conv == nil {
		return ""
	}
	transcript := conv.GetTranscript()
	for i := len(transcript) - 1; i >= 0; i-- {
		t := transcript[i]
		if t == nil || strings.TrimSpace(t.Id) != turnID {
			continue
		}
		for j := len(t.Message) - 1; j >= 0; j-- {
			msg := t.Message[j]
			if msg == nil {
				continue
			}
			if !strings.EqualFold(strings.TrimSpace(msg.Role), "assistant") {
				continue
			}
			if strings.TrimSpace(msg.Id) != "" {
				return msg.Id
			}
		}
		return ""
	}
	return ""
}

func (s *Service) findLastAssistantMessageContent(ctx context.Context, conversationID, turnID string) string {
	if s.conversation == nil || conversationID == "" || turnID == "" {
		return ""
	}
	conv, err := s.conversation.GetConversation(ctx, conversationID)
	if err != nil || conv == nil {
		return ""
	}
	transcript := conv.GetTranscript()
	for i := len(transcript) - 1; i >= 0; i-- {
		t := transcript[i]
		if t == nil || strings.TrimSpace(t.Id) != turnID {
			continue
		}
		for j := len(t.Message) - 1; j >= 0; j-- {
			msg := t.Message[j]
			if msg == nil {
				continue
			}
			if !strings.EqualFold(strings.TrimSpace(msg.Role), "assistant") {
				continue
			}
			if msg.Content != nil && strings.TrimSpace(*msg.Content) != "" {
				return strings.TrimSpace(*msg.Content)
			}
		}
		return ""
	}
	return ""
}

func (s *Service) findLastFailedModelCallError(ctx context.Context, conversationID, turnID string) string {
	if s.conversation == nil || conversationID == "" || turnID == "" {
		return ""
	}
	conv, err := s.conversation.GetConversation(ctx, conversationID, apiconv.WithIncludeTranscript(true), apiconv.WithIncludeModelCall(true))
	if err != nil || conv == nil {
		return ""
	}
	transcript := conv.GetTranscript()
	for i := len(transcript) - 1; i >= 0; i-- {
		t := transcript[i]
		if t == nil || strings.TrimSpace(t.Id) != turnID {
			continue
		}
		for j := len(t.Message) - 1; j >= 0; j-- {
			msg := t.Message[j]
			if msg == nil || msg.ModelCall == nil {
				continue
			}
			modelCall := msg.ModelCall
			if !strings.EqualFold(strings.TrimSpace(modelCall.Status), "failed") {
				continue
			}
			if modelCall.ErrorMessage != nil && strings.TrimSpace(*modelCall.ErrorMessage) != "" {
				return strings.TrimSpace(*modelCall.ErrorMessage)
			}
			if modelCall.ErrorCode != nil && strings.TrimSpace(*modelCall.ErrorCode) != "" {
				return strings.TrimSpace(*modelCall.ErrorCode)
			}
		}
		return ""
	}
	return ""
}

func (s *Service) patchRunTerminalState(ctx context.Context, turn runtimerequestctx.TurnMeta, status, errorMessage string) error {
	if s == nil || s.dataService == nil {
		return nil
	}
	run := &runmodel.MutableRunView{}
	run.SetId(turn.TurnID)
	runStatus := status
	if strings.EqualFold(strings.TrimSpace(status), "waiting_for_user") {
		runStatus = "completed"
	}
	run.SetStatus(runStatus)
	run.SetCompletedAt(time.Now())
	if strings.TrimSpace(errorMessage) != "" {
		run.SetErrorMessage(errorMessage)
	}
	// Finalization only lands when this execution still owns the run.
	s.applyRunLease(ctx, run)
	_, err := s.dataService.PatchRuns(ctx, []*runmodel.MutableRunView{run})
	return err
}

// runLease is the in-memory ownership guard for one turn execution. The
// heartbeat goroutine is the only writer; dispatch checks it without I/O.
type runLease struct {
	owner    string
	mu       sync.Mutex
	lost     bool
	closed   bool
	deadline time.Time
	timer    *time.Timer
	onLost   func()
}

func (l *runLease) Owner() string {
	if l == nil {
		return ""
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.owner
}

// Active reports whether the last conditional renewal still matched this token.
func (l *runLease) Active() bool {
	if l == nil {
		return true
	}
	l.mu.Lock()
	lost := l.lost
	expired := !l.deadline.IsZero() && !time.Now().Before(l.deadline)
	l.mu.Unlock()
	if !lost && expired {
		l.markLost()
		return false
	}
	return !lost
}

func (l *runLease) renew(owner string, deadline time.Time) {
	if l == nil || strings.TrimSpace(owner) == "" || deadline.IsZero() {
		return
	}
	l.arm(strings.TrimSpace(owner), deadline.Add(-time.Second))
}

func (l *runLease) markLost() {
	if l == nil {
		return
	}
	l.mu.Lock()
	already := l.lost || l.closed
	if l.timer != nil {
		l.timer.Stop()
		l.timer = nil
	}
	l.lost = true
	onLost := l.onLost
	l.mu.Unlock()
	if !already && onLost != nil {
		onLost()
	}
}

func (l *runLease) arm(owner string, deadline time.Time) {
	if l == nil {
		return
	}
	l.mu.Lock()
	if l.lost || l.closed {
		l.mu.Unlock()
		return
	}
	if strings.TrimSpace(owner) != "" {
		l.owner = strings.TrimSpace(owner)
	}
	l.deadline = deadline
	if l.timer != nil {
		l.timer.Stop()
	}
	delay := time.Until(deadline)
	if delay < 0 {
		delay = 0
	}
	l.timer = time.AfterFunc(delay, l.markLost)
	l.mu.Unlock()
}

func (l *runLease) close() {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.closed = true
	if l.timer != nil {
		l.timer.Stop()
		l.timer = nil
	}
	l.mu.Unlock()
}

type runLeaseKeyT struct{}

func withRunLease(ctx context.Context, lease *runLease) context.Context {
	if lease == nil {
		return ctx
	}
	return context.WithValue(ctx, runLeaseKeyT{}, lease)
}

func runLeaseFromContext(ctx context.Context) *runLease {
	if ctx == nil {
		return nil
	}
	lease, _ := ctx.Value(runLeaseKeyT{}).(*runLease)
	return lease
}

// newRunLeaseOwner returns an opaque token unique per admission or claim. The
// process identity prefix is diagnostic only; the uuid makes it unique.
func (s *Service) newRunLeaseOwner() string {
	prefix := ""
	if s != nil {
		prefix = strings.TrimSpace(s.runLeaseOwner)
	}
	if prefix == "" {
		prefix = "run"
	}
	return prefix + ":" + uuid.NewString()
}

func (s *Service) newRunLease(owner string, onLost func()) *runLease {
	owner = strings.TrimSpace(owner)
	if owner == "" {
		owner = s.newRunLeaseOwner()
	}
	lease := &runLease{owner: owner, onLost: onLost}
	lease.arm(owner, time.Now().Add(s.runLeaseDuration()-time.Second))
	return lease
}

func (s *Service) runLeaseDuration() time.Duration {
	if s != nil && s.runHeartbeatIntervalSec > 0 {
		return 2 * time.Duration(s.runHeartbeatIntervalSec) * time.Second
	}
	return 2 * time.Minute
}

// runLeaseTimestamp is the persistence representation for lease/activity
// timestamps. MySQL DATETIME has no timezone, so all writers use UTC; whole
// seconds avoid driver-specific fractional precision differences across
// MySQL and SQLite without changing either schema.
func runLeaseTimestamp(value time.Time) time.Time {
	return value.UTC().Truncate(time.Second)
}

// applyRunLease carries the execution's lease token in an existing run PATCH
// and makes that PATCH conditional on still owning the run.
func (s *Service) applyRunLease(ctx context.Context, run *runmodel.MutableRunView) {
	lease := runLeaseFromContext(ctx)
	if lease == nil || run == nil {
		return
	}
	owner := lease.Owner()
	if run.Has != nil && run.Has.LeaseOwner {
		run.SetLeaseOwner(owner)
	}
	run.SetCondition(runmodel.RunPatchCondition{LeaseOwner: &owner})
}

// verifyRunLease is the heartbeat's authoritative ownership check: the
// conditional renewal cannot report affected rows through the Datly handler
// contract, so the heartbeat reads the run once and compares the stored token.
func (s *Service) verifyRunLease(ctx context.Context, turn runtimerequestctx.TurnMeta, lease *runLease, proposedOwner string) {
	if s == nil || s.dataService == nil || lease == nil {
		return
	}
	row, err := s.dataService.GetActiveRun(ctx, &runmodel.ActiveRunsInput{
		TurnId: strings.TrimSpace(turn.TurnID),
		Has:    &runmodel.ActiveRunsInputHas{TurnId: true},
	})
	if err != nil || row == nil {
		return
	}
	owner := strings.TrimSpace(valueOrEmpty(row.LeaseOwner))
	if owner != strings.TrimSpace(proposedOwner) || !strings.EqualFold(strings.TrimSpace(row.Status), "running") || row.LeaseUntil == nil || !runLeaseTimestamp(time.Now()).Before(runLeaseTimestamp(*row.LeaseUntil)) {
		logx.Warnf("conversation", "agent.runHeartbeat lease lost convo=%q turn_id=%q owner=%q status=%q", strings.TrimSpace(turn.ConversationID), strings.TrimSpace(turn.TurnID), owner, strings.TrimSpace(row.Status))
		lease.markLost()
		return
	}
	lease.renew(owner, *row.LeaseUntil)
}

func (s *Service) turnAwaitingUserAction(ctx context.Context, turn runtimerequestctx.TurnMeta) (bool, error) {
	if s == nil {
		return false, nil
	}
	conversationID := strings.TrimSpace(turn.ConversationID)
	turnID := strings.TrimSpace(turn.TurnID)
	if conversationID == "" || turnID == "" {
		return false, nil
	}
	if s.dataService != nil {
		waiting, err := s.turnAwaitingUserActionData(ctx, conversationID, turnID)
		if err != nil {
			return false, err
		}
		return s.normalizeDetachedQueueWaiting(ctx, conversationID, turnID, waiting)
	}
	if s.conversation == nil {
		return false, nil
	}
	conv, err := s.conversation.GetConversation(ctx, conversationID, apiconv.WithIncludeTranscript(true))
	if err != nil {
		return false, fmt.Errorf("load conversation %s: %w", conversationID, err)
	}
	if conv == nil {
		return false, nil
	}
	for _, transcriptTurn := range conv.GetTranscript() {
		if transcriptTurn == nil || strings.TrimSpace(transcriptTurn.Id) != turnID {
			continue
		}
		status := strings.ToLower(strings.TrimSpace(transcriptTurn.Status))
		if status == "waiting_for_user" || status == "queued" {
			return s.normalizeDetachedQueueWaiting(ctx, conversationID, turnID, true)
		}
		for _, msg := range transcriptTurn.GetMessages() {
			if messageAwaitingUserAction(msg) {
				return s.normalizeDetachedQueueWaiting(ctx, conversationID, turnID, true)
			}
		}
		return false, nil
	}
	return false, nil
}

func (s *Service) turnAwaitingUserActionData(ctx context.Context, conversationID, turnID string) (bool, error) {
	page, err := s.dataService.GetMessagesPage(context.Background(), &messagemodel.MessageRowsInput{
		ConversationId: conversationID,
		TurnId:         turnID,
		Has: &messagemodel.MessageRowsInputHas{
			ConversationId: true,
			TurnId:         true,
		},
	}, &data.PageInput{Limit: 1000, Direction: data.DirectionLatest})
	if err != nil {
		return false, fmt.Errorf("load turn messages %s/%s: %w", conversationID, turnID, err)
	}
	if page == nil {
		return false, nil
	}
	for _, msg := range page.Rows {
		if s.messageRowAwaitingUserAction(ctx, msg) {
			return s.normalizeDetachedQueueWaiting(ctx, conversationID, turnID, true)
		}
	}
	return false, nil
}

type proxyElicitationPairGetter interface {
	GetMessageByParentAndElicitation(ctx context.Context, parentMessageID, elicitationID string) (*apiconv.Message, error)
}

type toolApprovalQueueLister interface {
	ListToolApprovalQueues(ctx context.Context, in *toolapprovalqueuemodel.QueueRowsInput) ([]*toolapprovalqueuemodel.QueueRowView, error)
}

type toolApprovalQueueMetadata struct {
	QueueBehavior string `json:"queueBehavior,omitempty"`
}

func (s *Service) normalizeDetachedQueueWaiting(ctx context.Context, conversationID, turnID string, waiting bool) (bool, error) {
	if !waiting || s == nil || s.conversation == nil {
		return waiting, nil
	}
	lister, ok := s.conversation.(toolApprovalQueueLister)
	if !ok || lister == nil {
		return waiting, nil
	}
	rows, err := lister.ListToolApprovalQueues(ctx, &toolapprovalqueuemodel.QueueRowsInput{
		ConversationId: strings.TrimSpace(conversationID),
		TurnId:         strings.TrimSpace(turnID),
		QueueStatus:    "pending",
		Has: &toolapprovalqueuemodel.QueueRowsInputHas{
			ConversationId: true,
			TurnId:         true,
			QueueStatus:    true,
		},
	})
	if err != nil {
		return false, fmt.Errorf("load tool approval queue %s/%s: %w", conversationID, turnID, err)
	}
	if len(rows) == 0 {
		return waiting, nil
	}
	for _, row := range rows {
		if row == nil {
			return waiting, nil
		}
		meta := toolApprovalQueueMetadata{}
		if row.Metadata == nil || len(*row.Metadata) == 0 {
			return waiting, nil
		}
		if err := json.Unmarshal(*row.Metadata, &meta); err != nil {
			return waiting, nil
		}
		if strings.TrimSpace(meta.QueueBehavior) != string(llm.ApprovalQueueBehaviorDetach) {
			return waiting, nil
		}
	}
	return false, nil
}

func messageAwaitingUserAction(msg *apiconv.Message) bool {
	if msg == nil {
		return false
	}
	if statusIndicatesAwaitingUser(valueOrEmpty(msg.Status)) {
		return true
	}
	for _, toolMsg := range msg.ToolMessage {
		if toolMsg == nil {
			continue
		}
		if toolMsg.ToolCall != nil && statusIndicatesAwaitingUser(toolMsg.ToolCall.Status) {
			return true
		}
	}
	return false
}

func messageRowAwaitingUserAction(msg *messagemodel.MessageRowsView) bool {
	if msg == nil {
		return false
	}
	return statusIndicatesAwaitingUser(valueOrEmpty(msg.Status))
}

func (s *Service) messageRowAwaitingUserAction(ctx context.Context, msg *messagemodel.MessageRowsView) bool {
	if msg == nil || !messageRowAwaitingUserAction(msg) {
		return false
	}
	if strings.TrimSpace(valueOrEmpty(msg.ElicitationId)) == "" || strings.TrimSpace(msg.Id) == "" {
		return true
	}
	if s == nil || s.conversation == nil {
		return true
	}
	getter, ok := s.conversation.(proxyElicitationPairGetter)
	if !ok || getter == nil {
		return true
	}
	child, err := getter.GetMessageByParentAndElicitation(ctx, strings.TrimSpace(msg.Id), strings.TrimSpace(valueOrEmpty(msg.ElicitationId)))
	if err != nil || child == nil {
		return true
	}
	return strings.TrimSpace(child.ConversationId) == "" || strings.TrimSpace(child.ConversationId) == strings.TrimSpace(msg.ConversationId)
}

func statusIndicatesAwaitingUser(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "queued", "pending", "waiting_for_user":
		return true
	default:
		return false
	}
}
