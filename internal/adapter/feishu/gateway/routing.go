package gateway

import (
	"fmt"
	"strconv"
	"strings"

	larkcallback "github.com/larksuite/oapi-sdk-go/v3/event/dispatcher/callback"
	larkapplication "github.com/larksuite/oapi-sdk-go/v3/service/application/v6"
	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"

	"github.com/kxn/codex-remote-feishu/internal/adapter/feishu/selectflow"
	"github.com/kxn/codex-remote-feishu/internal/core/agentproto"
	"github.com/kxn/codex-remote-feishu/internal/core/control"
	frontstagecontract "github.com/kxn/codex-remote-feishu/internal/core/frontstagecontract"
	"github.com/kxn/codex-remote-feishu/internal/feishuidentity"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

func ParseCardActionTriggerEvent(env RoutingEnv, event *larkcallback.CardActionTriggerEvent) (control.Action, bool) {
	if event == nil || event.Event == nil || event.Event.Action == nil {
		return control.Action{}, false
	}
	meta := InboundMetaFromCardActionEvent(event)
	value := event.Event.Action.Value
	kind := actionPayloadKind(value)
	if kind == "" {
		return control.Action{}, false
	}
	gatewayID := strings.TrimSpace(env.GatewayID)

	operatorID := operatorUserIDFromCard(event.Event.Operator)
	chatID := ""
	messageID := ""
	if event.Event.Context != nil {
		chatID = strings.TrimSpace(event.Event.Context.OpenChatID)
		messageID = strings.TrimSpace(event.Event.Context.OpenMessageID)
	}
	surfaceSessionID := ""
	if env.SurfaceForCardAction != nil {
		surfaceSessionID = strings.TrimSpace(env.SurfaceForCardAction(CardActionSurfaceLookup{
			MessageID:               messageID,
			PayloadSurfaceSessionID: stringMapValue(value, frontstagecontract.CardActionPayloadKeySurfaceSessionID),
			ChatID:                  chatID,
			OperatorID:              operatorID,
		}))
	}
	if surfaceSessionID == "" {
		return control.Action{}, false
	}

	switch kind {
	case frontstagecontract.CardActionKindAsyncUserInput:
		requestID := strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyRequestID))
		if requestID == "" {
			return control.Action{}, false
		}
		answers := requestAnswersFromFormValue(event.Event.Action.FormValue)
		if len(answers) == 0 && strings.TrimSpace(event.Event.Action.InputValue) != "" {
			answers = map[string][]string{"answer": {strings.TrimSpace(event.Event.Action.InputValue)}}
		}
		return control.Action{
			Kind: control.ActionAsyncUserInput, GatewayID: gatewayID, SurfaceSessionID: surfaceSessionID,
			ChatID: chatID, ActorUserID: operatorID, MessageID: messageID, Inbound: meta,
			Request: &control.ActionRequestResponse{
				RequestID: requestID, RequestRevision: intMapValue(value, frontstagecontract.CardActionPayloadKeyRequestRevision),
				RequestOptionID: strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyOptionID)), Answers: answers,
			},
		}, true
	case cardActionKindAttachInstance:
		instanceID := strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyInstanceID))
		if instanceID == "" {
			return control.Action{}, false
		}
		return control.Action{
			Kind:             control.ActionAttachInstance,
			GatewayID:        gatewayID,
			SurfaceSessionID: surfaceSessionID,
			ChatID:           chatID,
			ActorUserID:      operatorID,
			MessageID:        messageID,
			InstanceID:       instanceID,
			Inbound:          meta,
		}, true
	case cardActionKindAttachWorkspace:
		workspaceKey := strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyWorkspaceKey))
		if workspaceKey == "" {
			return control.Action{}, false
		}
		return control.Action{
			Kind:             control.ActionAttachWorkspace,
			GatewayID:        gatewayID,
			SurfaceSessionID: surfaceSessionID,
			ChatID:           chatID,
			ActorUserID:      operatorID,
			MessageID:        messageID,
			WorkspaceKey:     workspaceKey,
			Inbound:          meta,
		}, true
	case cardActionKindUseThread:
		threadID := selectflow.ThreadSelectionFlow.RecoverSelectedValue(value, event.Event.Action)
		if threadID == "" {
			return control.Action{}, false
		}
		return control.Action{
			Kind:                control.ActionUseThread,
			GatewayID:           gatewayID,
			SurfaceSessionID:    surfaceSessionID,
			ChatID:              chatID,
			ActorUserID:         operatorID,
			MessageID:           messageID,
			ThreadID:            threadID,
			AllowCrossWorkspace: boolMapValue(value, frontstagecontract.CardActionPayloadKeyAllowCrossWorkspace),
			Inbound:             meta,
		}, true
	case cardActionKindThreadSelectionPage:
		viewMode := strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyViewMode))
		if viewMode == "" {
			return control.Action{}, false
		}
		return control.Action{
			Kind:             control.ActionThreadSelectionPage,
			GatewayID:        gatewayID,
			SurfaceSessionID: surfaceSessionID,
			ChatID:           chatID,
			ActorUserID:      operatorID,
			MessageID:        messageID,
			ViewMode:         viewMode,
			Cursor:           intMapValue(value, frontstagecontract.CardActionPayloadKeyCursor),
			Inbound:          meta,
		}, true
	case cardActionKindShowScopedThreads:
		return control.Action{
			Kind:             control.ActionShowScopedThreads,
			GatewayID:        gatewayID,
			SurfaceSessionID: surfaceSessionID,
			ChatID:           chatID,
			ActorUserID:      operatorID,
			MessageID:        messageID,
			ViewMode:         strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyViewMode)),
			Page:             intMapValue(value, frontstagecontract.CardActionPayloadKeyPage),
			Inbound:          meta,
		}, true
	case cardActionKindShowThreads:
		return control.Action{
			Kind:             control.ActionShowThreads,
			GatewayID:        gatewayID,
			SurfaceSessionID: surfaceSessionID,
			ChatID:           chatID,
			ActorUserID:      operatorID,
			MessageID:        messageID,
			ViewMode:         strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyViewMode)),
			Page:             intMapValue(value, frontstagecontract.CardActionPayloadKeyPage),
			Inbound:          meta,
		}, true
	case cardActionKindShowAllThreads:
		return control.Action{
			Kind:             control.ActionShowAllThreads,
			GatewayID:        gatewayID,
			SurfaceSessionID: surfaceSessionID,
			ChatID:           chatID,
			ActorUserID:      operatorID,
			MessageID:        messageID,
			ViewMode:         strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyViewMode)),
			Page:             intMapValue(value, frontstagecontract.CardActionPayloadKeyPage),
			Inbound:          meta,
		}, true
	case cardActionKindShowAllThreadWorkspaces:
		return control.Action{
			Kind:             control.ActionShowAllThreadWorkspaces,
			GatewayID:        gatewayID,
			SurfaceSessionID: surfaceSessionID,
			ChatID:           chatID,
			ActorUserID:      operatorID,
			MessageID:        messageID,
			Page:             intMapValue(value, frontstagecontract.CardActionPayloadKeyPage),
			Inbound:          meta,
		}, true
	case cardActionKindShowRecentThreadWorkspaces:
		return control.Action{
			Kind:             control.ActionShowRecentThreadWorkspaces,
			GatewayID:        gatewayID,
			SurfaceSessionID: surfaceSessionID,
			ChatID:           chatID,
			ActorUserID:      operatorID,
			MessageID:        messageID,
			Page:             intMapValue(value, frontstagecontract.CardActionPayloadKeyPage),
			Inbound:          meta,
		}, true
	case cardActionKindShowWorkspaceThreads:
		workspaceKey := strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyWorkspaceKey))
		if workspaceKey == "" {
			return control.Action{}, false
		}
		return control.Action{
			Kind:             control.ActionShowWorkspaceThreads,
			GatewayID:        gatewayID,
			SurfaceSessionID: surfaceSessionID,
			ChatID:           chatID,
			ActorUserID:      operatorID,
			MessageID:        messageID,
			WorkspaceKey:     workspaceKey,
			Page:             intMapValue(value, frontstagecontract.CardActionPayloadKeyPage),
			ReturnPage:       intMapValue(value, frontstagecontract.CardActionPayloadKeyReturnPage),
			Inbound:          meta,
		}, true
	case cardActionKindShowAllWorkspaces:
		return control.Action{
			Kind:             control.ActionShowAllWorkspaces,
			GatewayID:        gatewayID,
			SurfaceSessionID: surfaceSessionID,
			ChatID:           chatID,
			ActorUserID:      operatorID,
			MessageID:        messageID,
			Page:             intMapValue(value, frontstagecontract.CardActionPayloadKeyPage),
			Inbound:          meta,
		}, true
	case cardActionKindShowRecentWorkspaces:
		return control.Action{
			Kind:             control.ActionShowRecentWorkspaces,
			GatewayID:        gatewayID,
			SurfaceSessionID: surfaceSessionID,
			ChatID:           chatID,
			ActorUserID:      operatorID,
			MessageID:        messageID,
			Page:             intMapValue(value, frontstagecontract.CardActionPayloadKeyPage),
			Inbound:          meta,
		}, true
	case cardActionKindKickThreadConfirm:
		threadID := strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyThreadID))
		if threadID == "" {
			return control.Action{}, false
		}
		return control.Action{
			Kind:             control.ActionConfirmKickThread,
			GatewayID:        gatewayID,
			SurfaceSessionID: surfaceSessionID,
			ChatID:           chatID,
			ActorUserID:      operatorID,
			MessageID:        messageID,
			ThreadID:         threadID,
			Inbound:          meta,
		}, true
	case cardActionKindKickThreadCancel:
		return control.Action{
			Kind:             control.ActionCancelKickThread,
			GatewayID:        gatewayID,
			SurfaceSessionID: surfaceSessionID,
			ChatID:           chatID,
			ActorUserID:      operatorID,
			MessageID:        messageID,
			Inbound:          meta,
		}, true
	case cardActionKindRequestRespond:
		requestID := strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyRequestID))
		if requestID == "" {
			return control.Action{}, false
		}
		requestAnswers := requestAnswersFromValue(value)
		optionID := strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyRequestOptionID))
		return control.Action{
			Kind:             control.ActionRespondRequest,
			GatewayID:        gatewayID,
			SurfaceSessionID: surfaceSessionID,
			ChatID:           chatID,
			ActorUserID:      operatorID,
			MessageID:        messageID,
			Request: &control.ActionRequestResponse{
				RequestID:       requestID,
				RequestType:     strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyRequestType)),
				RequestOptionID: optionID,
				Answers:         requestAnswers,
				RequestRevision: intMapValue(value, frontstagecontract.CardActionPayloadKeyRequestRevision),
			},
			Inbound: meta,
		}, true
	case cardActionKindRequestControl:
		requestID := strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyRequestID))
		requestControl := strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyRequestControl))
		if requestID == "" || requestControl == "" {
			return control.Action{}, false
		}
		return control.Action{
			Kind:             control.ActionControlRequest,
			GatewayID:        gatewayID,
			SurfaceSessionID: surfaceSessionID,
			ChatID:           chatID,
			ActorUserID:      operatorID,
			MessageID:        messageID,
			RequestControl: &control.ActionRequestControl{
				RequestID:       requestID,
				RequestType:     strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyRequestType)),
				Control:         requestControl,
				QuestionID:      strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyQuestionID)),
				RequestRevision: intMapValue(value, frontstagecontract.CardActionPayloadKeyRequestRevision),
			},
			Inbound: meta,
		}, true
	case cardActionKindPageAction, cardActionKindPageLocalAction:
		actionKind := control.ActionKind(strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyActionKind)))
		if actionKind == "" {
			return control.Action{}, false
		}
		actionArg := strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyActionArg))
		catalogFamilyID := strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyCatalogFamilyID))
		catalogVariantID := strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyCatalogVariantID))
		catalogBackend := agentproto.NormalizeBackend(agentproto.Backend(strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyCatalogBackend))))
		if kind == cardActionKindPageLocalAction {
			catalogFamilyID = ""
			catalogVariantID = ""
			catalogBackend = ""
		}
		var threadID, instanceID, goalOperationID string
		if actionKind == control.ActionGoalCommand {
			threadID = strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyThreadID))
			instanceID = strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyInstanceID))
			goalOperationID = strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyGoalOperationID))
		}
		return control.Action{
			Kind:             actionKind,
			GatewayID:        gatewayID,
			SurfaceSessionID: surfaceSessionID,
			ChatID:           chatID,
			ActorUserID:      operatorID,
			MessageID:        messageID,
			ThreadID:         threadID,
			InstanceID:       instanceID,
			GoalOperationID:  goalOperationID,
			Text:             control.BuildFeishuActionText(actionKind, actionArg),
			CatalogFamilyID:  catalogFamilyID,
			CatalogVariantID: catalogVariantID,
			CatalogBackend:   catalogBackend,
			LocalPageAction:  kind == cardActionKindPageLocalAction,
			Cursor:           intMapValue(value, frontstagecontract.CardActionPayloadKeyCursor),
			Inbound:          meta,
		}, true
	case cardActionKindUpgradeOwnerFlow:
		flowID := strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyPickerID))
		optionID := strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyOptionID))
		if flowID == "" || optionID == "" {
			return control.Action{}, false
		}
		return control.Action{
			Kind:             control.ActionUpgradeOwnerFlow,
			GatewayID:        gatewayID,
			SurfaceSessionID: surfaceSessionID,
			ChatID:           chatID,
			ActorUserID:      operatorID,
			MessageID:        messageID,
			OwnerFlow: &control.ActionOwnerCardFlow{
				FlowID:   flowID,
				OptionID: optionID,
			},
			Inbound: meta,
		}, true
	case cardActionKindPlanProposal:
		flowID := strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyPickerID))
		optionID := strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyOptionID))
		if flowID == "" || optionID == "" {
			return control.Action{}, false
		}
		return control.Action{
			Kind:             control.ActionPlanProposalDecision,
			GatewayID:        gatewayID,
			SurfaceSessionID: surfaceSessionID,
			ChatID:           chatID,
			ActorUserID:      operatorID,
			MessageID:        messageID,
			PickerID:         flowID,
			OptionID:         optionID,
			Inbound:          meta,
		}, true
	case cardActionKindPageSubmit, cardActionKindPageLocalSubmit:
		actionKind := control.ActionKind(strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyActionKind)))
		if actionKind == "" {
			return control.Action{}, false
		}
		fieldName := strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyFieldName))
		if fieldName == "" {
			fieldName = cardActionPayloadDefaultCommandFieldName
		}
		actionArg := strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyActionArgPrefix))
		argValue := commandFormArgumentValue(event.Event.Action, fieldName)
		if argValue != "" {
			if actionArg != "" {
				actionArg += " "
			}
			actionArg += argValue
		}
		catalogFamilyID := strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyCatalogFamilyID))
		catalogVariantID := strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyCatalogVariantID))
		catalogBackend := agentproto.NormalizeBackend(agentproto.Backend(strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyCatalogBackend))))
		if kind == cardActionKindPageLocalSubmit {
			catalogFamilyID = ""
			catalogVariantID = ""
			catalogBackend = ""
		}
		var threadID, instanceID, goalOperationID string
		if actionKind == control.ActionGoalCommand {
			threadID = strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyThreadID))
			instanceID = strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyInstanceID))
			goalOperationID = strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyGoalOperationID))
		}
		return control.Action{
			Kind:             actionKind,
			GatewayID:        gatewayID,
			SurfaceSessionID: surfaceSessionID,
			ChatID:           chatID,
			ActorUserID:      operatorID,
			MessageID:        messageID,
			ThreadID:         threadID,
			InstanceID:       instanceID,
			GoalOperationID:  goalOperationID,
			Text:             control.BuildFeishuActionText(actionKind, actionArg),
			CatalogFamilyID:  catalogFamilyID,
			CatalogVariantID: catalogVariantID,
			CatalogBackend:   catalogBackend,
			LocalPageAction:  kind == cardActionKindPageLocalSubmit,
			Inbound:          meta,
		}, true
	case cardActionKindSubmitRequestForm:
		requestID := strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyRequestID))
		if requestID == "" {
			return control.Action{}, false
		}
		requestAnswers := requestAnswersFromFormValue(event.Event.Action.FormValue)
		if len(requestAnswers) == 0 && strings.TrimSpace(event.Event.Action.InputValue) != "" {
			fieldName := strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyFieldName))
			if fieldName != "" {
				if requestAnswers == nil {
					requestAnswers = map[string][]string{}
				}
				requestAnswers[fieldName] = []string{strings.TrimSpace(event.Event.Action.InputValue)}
			}
		}
		return control.Action{
			Kind:             control.ActionRespondRequest,
			GatewayID:        gatewayID,
			SurfaceSessionID: surfaceSessionID,
			ChatID:           chatID,
			ActorUserID:      operatorID,
			MessageID:        messageID,
			Request: &control.ActionRequestResponse{
				RequestID:       requestID,
				RequestType:     strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyRequestType)),
				RequestOptionID: strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyRequestOptionID)),
				Answers:         requestAnswers,
				RequestRevision: intMapValue(value, frontstagecontract.CardActionPayloadKeyRequestRevision),
			},
			Inbound: meta,
		}, true
	case cardActionKindPathPickerEnter, cardActionKindPathPickerSelect:
		pickerID := strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyPickerID))
		flow := selectflow.PathPickerDirectoryFlow
		actionKind := control.ActionPathPickerEnter
		if actionPayloadKind(value) == cardActionKindPathPickerSelect {
			flow = selectflow.PathPickerFileFlow
			actionKind = control.ActionPathPickerSelect
		}
		entryName := flow.RecoverSelectedValue(value, event.Event.Action)
		if pickerID == "" || entryName == "" {
			return control.Action{}, false
		}
		return control.Action{
			Kind:             actionKind,
			GatewayID:        gatewayID,
			SurfaceSessionID: surfaceSessionID,
			ChatID:           chatID,
			ActorUserID:      operatorID,
			MessageID:        messageID,
			PickerID:         pickerID,
			PickerEntry:      entryName,
			Inbound:          meta,
		}, true
	case cardActionKindPathPickerUp, cardActionKindPathPickerConfirm, cardActionKindPathPickerCancel:
		pickerID := strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyPickerID))
		if pickerID == "" {
			return control.Action{}, false
		}
		actionKind := control.ActionPathPickerUp
		switch actionPayloadKind(value) {
		case cardActionKindPathPickerConfirm:
			actionKind = control.ActionPathPickerConfirm
		case cardActionKindPathPickerCancel:
			actionKind = control.ActionPathPickerCancel
		}
		return control.Action{
			Kind:             actionKind,
			GatewayID:        gatewayID,
			SurfaceSessionID: surfaceSessionID,
			ChatID:           chatID,
			ActorUserID:      operatorID,
			MessageID:        messageID,
			PickerID:         pickerID,
			Inbound:          meta,
		}, true
	case cardActionKindPathPickerPage:
		pickerID := strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyPickerID))
		fieldName := strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyFieldName))
		if pickerID == "" || fieldName == "" {
			return control.Action{}, false
		}
		return control.Action{
			Kind:             control.ActionPathPickerPage,
			GatewayID:        gatewayID,
			SurfaceSessionID: surfaceSessionID,
			ChatID:           chatID,
			ActorUserID:      operatorID,
			MessageID:        messageID,
			PickerID:         pickerID,
			FieldName:        fieldName,
			Cursor:           intMapValue(value, frontstagecontract.CardActionPayloadKeyCursor),
			Inbound:          meta,
		}, true
	case cardActionKindTargetPickerSelectWorkspace,
		cardActionKindTargetPickerSelectSession,
		cardActionKindTargetPickerPage,
		cardActionKindTargetPickerOpenPathPicker,
		cardActionKindTargetPickerCancel,
		cardActionKindTargetPickerBack,
		cardActionKindTargetPickerConfirm:
		return parseTargetPickerCardAction(env, value, event, meta, surfaceSessionID, chatID, operatorID, messageID)
	case cardActionKindHistoryPage:
		pickerID := strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyPickerID))
		if pickerID == "" {
			return control.Action{}, false
		}
		return control.Action{
			Kind:             control.ActionHistoryPage,
			GatewayID:        gatewayID,
			SurfaceSessionID: surfaceSessionID,
			ChatID:           chatID,
			ActorUserID:      operatorID,
			MessageID:        messageID,
			PickerID:         pickerID,
			Page:             intMapValue(value, frontstagecontract.CardActionPayloadKeyPage),
			Inbound:          meta,
		}, true
	case cardActionKindHistoryDetail:
		pickerID := strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyPickerID))
		if pickerID == "" {
			return control.Action{}, false
		}
		turnID := selectflow.HistoryTurnFlow.RecoverSelectedValue(value, event.Event.Action)
		if turnID == "" {
			return control.Action{}, false
		}
		return control.Action{
			Kind:             control.ActionHistoryDetail,
			GatewayID:        gatewayID,
			SurfaceSessionID: surfaceSessionID,
			ChatID:           chatID,
			ActorUserID:      operatorID,
			MessageID:        messageID,
			PickerID:         pickerID,
			TurnID:           turnID,
			Inbound:          meta,
		}, true
	case frontstagecontract.CardActionKindTeamDecision:
		decisionID := strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyDecisionID))
		if decisionID == "" {
			return control.Action{}, false
		}
		optionID := strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyOptionID))
		if optionID == "" {
			optionID = selectflow.SelectedOptionValue(event.Event.Action)
		}
		comment := strings.TrimSpace(formStringValue(event.Event.Action.FormValue, "comment"))
		if comment == "" {
			comment = strings.TrimSpace(event.Event.Action.InputValue)
		}
		if optionID == "" && comment == "" {
			return control.Action{}, false
		}
		return control.Action{
			Kind:             control.ActionTeamDecision,
			GatewayID:        gatewayID,
			SurfaceSessionID: surfaceSessionID,
			ChatID:           chatID,
			ActorUserID:      operatorID,
			MessageID:        messageID,
			TeamDecision: &control.ActionTeamDecisionResponse{
				DecisionID: decisionID,
				OptionID:   optionID,
				Comment:    comment,
			},
			Inbound: meta,
		}, true
	case frontstagecontract.CardActionKindTeamStatusControl:
		projectID := strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyTargetValue))
		op := strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyActionArg))
		if projectID == "" || op == "" {
			return control.Action{}, false
		}
		return control.Action{
			Kind:             control.ActionTeamStatusControl,
			GatewayID:        gatewayID,
			SurfaceSessionID: surfaceSessionID,
			ChatID:           chatID,
			ActorUserID:      operatorID,
			MessageID:        messageID,
			TeamStatusControl: &control.ActionTeamStatusControlRequest{
				ProjectID: projectID,
				Operation: op,
			},
			Inbound: meta,
		}, true
	case cardActionKindPromptSuggestionSubmit:
		instanceID := strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyInstanceID))
		threadID := strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyThreadID))
		turnID := strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyTurnID))
		if threadID == "" || turnID == "" {
			return control.Action{}, false
		}
		optionID := strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyOptionID))
		fieldName := strings.TrimSpace(stringMapValue(value, frontstagecontract.CardActionPayloadKeyFieldName))
		if fieldName == "" {
			fieldName = cardPromptSuggestionInputFieldName
		}
		var (
			inputPresent bool
			text         string
		)
		if event.Event.Action != nil && event.Event.Action.FormValue != nil {
			if _, hasField := event.Event.Action.FormValue[fieldName]; hasField {
				inputPresent = true
				text = strings.TrimSpace(formStringValue(event.Event.Action.FormValue, fieldName))
			}
		}
		if !inputPresent && event.Event.Action != nil && strings.TrimSpace(event.Event.Action.InputValue) != "" {
			inputPresent = true
			text = strings.TrimSpace(event.Event.Action.InputValue)
		}
		return control.Action{
			Kind:                         control.ActionSubmitPromptSuggestion,
			GatewayID:                    gatewayID,
			SurfaceSessionID:             surfaceSessionID,
			ChatID:                       chatID,
			ActorUserID:                  operatorID,
			MessageID:                    messageID,
			OptionID:                     optionID,
			InstanceID:                   instanceID,
			ThreadID:                     threadID,
			TurnID:                       turnID,
			FieldName:                    fieldName,
			Text:                         text,
			PromptSuggestionInputPresent: inputPresent,
			Inbound:                      meta,
		}, true
	default:
		return control.Action{}, false
	}
}

func formStringValue(values map[string]interface{}, key string) string {
	return selectflow.FormValue(values, key)
}

func commandFormArgumentValue(action *larkcallback.CallBackAction, fieldName string) string {
	if action == nil {
		return ""
	}
	if text := strings.TrimSpace(formStringValue(action.FormValue, fieldName)); text != "" {
		return text
	}
	if option := selectflow.SelectedOptionValue(action); option != "" {
		return option
	}
	return strings.TrimSpace(action.InputValue)
}

func requestAnswersFromValue(values map[string]interface{}) map[string][]string {
	if len(values) == 0 {
		return nil
	}
	raw, ok := values[frontstagecontract.CardActionPayloadKeyRequestAnswers]
	if !ok || raw == nil {
		return nil
	}
	switch typed := raw.(type) {
	case map[string]interface{}:
		return requestAnswersFromMap(typed)
	default:
		return nil
	}
}

func requestAnswersFromFormValue(values map[string]interface{}) map[string][]string {
	return requestAnswersFromMap(values)
}

func targetPickerDraftAnswersFromFormValue(values map[string]interface{}) map[string][]string {
	if len(values) == 0 {
		return nil
	}
	answers := map[string][]string{}
	for _, fieldName := range []string{
		control.FeishuTargetPickerLocalDirectoryNameFieldName,
		control.FeishuTargetPickerGitRepoURLFieldName,
		control.FeishuTargetPickerGitDirectoryNameFieldName,
		control.FeishuTargetPickerWorktreeBranchFieldName,
		control.FeishuTargetPickerWorktreeDirectoryFieldName,
	} {
		if _, ok := values[fieldName]; !ok {
			continue
		}
		answers[fieldName] = []string{strings.TrimSpace(formStringValue(values, fieldName))}
	}
	if len(answers) == 0 {
		return nil
	}
	return answers
}

func requestAnswersFromMap(values map[string]interface{}) map[string][]string {
	if len(values) == 0 {
		return nil
	}
	answers := map[string][]string{}
	for key, raw := range values {
		name := strings.TrimSpace(key)
		if name == "" || raw == nil {
			continue
		}
		var out []string
		switch typed := raw.(type) {
		case string:
			if text := strings.TrimSpace(typed); text != "" {
				out = []string{text}
			}
		case []interface{}:
			for _, item := range typed {
				if text := strings.TrimSpace(fmt.Sprint(item)); text != "" {
					out = append(out, text)
				}
			}
		default:
			if text := strings.TrimSpace(fmt.Sprint(typed)); text != "" {
				out = []string{text}
			}
		}
		if len(out) != 0 {
			answers[name] = out
		}
	}
	if len(answers) == 0 {
		return nil
	}
	return answers
}

func parseTextAction(text string) (control.Action, bool) {
	return control.ParseFeishuTextActionWithoutCatalog(text)
}

func menuAction(eventKey string) (control.Action, bool) {
	return control.ParseFeishuMenuActionWithoutCatalog(eventKey)
}

func NormalizeMenuEventKey(value string) string {
	return control.NormalizeFeishuMenuEventKey(value)
}

func surfaceID(gatewayID, chatID, fallbackUserID string) string {
	if chatID != "" {
		return feishuidentity.SurfaceRef{
			Platform:  feishuidentity.PlatformFeishu,
			GatewayID: strings.TrimSpace(gatewayID),
			ScopeKind: feishuidentity.ScopeKindChat,
			ScopeID:   strings.TrimSpace(chatID),
		}.SurfaceID()
	}
	return feishuidentity.SurfaceRef{
		Platform:  feishuidentity.PlatformFeishu,
		GatewayID: strings.TrimSpace(gatewayID),
		ScopeKind: feishuidentity.ScopeKindUser,
		ScopeID:   strings.TrimSpace(fallbackUserID),
	}.SurfaceID()
}

func SurfaceIDForInbound(gatewayID, chatID, chatType, fallbackUserID string) string {
	if strings.EqualFold(chatType, "p2p") && fallbackUserID != "" {
		return surfaceID(gatewayID, "", fallbackUserID)
	}
	return surfaceID(gatewayID, chatID, fallbackUserID)
}

func userIDFromMessage(sender *larkim.EventSender) string {
	if sender == nil || sender.SenderId == nil {
		return ""
	}
	return userIDFromLarkUserID(sender.SenderId)
}

func senderTypeFromMessageSender(sender *larkim.EventSender) string {
	if sender == nil {
		return ""
	}
	return strings.TrimSpace(xutil.StringValue(sender.SenderType))
}

func userIDFromLarkUserID(userID *larkim.UserId) string {
	if userID == nil {
		return ""
	}
	return preferredFeishuUserID(xutil.StringValue(userID.OpenId), xutil.StringValue(userID.UserId), xutil.StringValue(userID.UnionId))
}

func operatorUserID(operator *larkapplication.Operator) string {
	if operator == nil || operator.OperatorId == nil {
		return ""
	}
	return preferredFeishuUserID(
		xutil.StringValue(operator.OperatorId.OpenId),
		xutil.StringValue(operator.OperatorId.UserId),
		xutil.StringValue(operator.OperatorId.UnionId),
	)
}

func operatorUserIDFromCard(operator *larkcallback.Operator) string {
	if operator == nil {
		return ""
	}
	return preferredFeishuUserID(strings.TrimSpace(operator.OpenID), xutil.StringValue(operator.UserID), "")
}

func chooseFirst(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func preferredFeishuUserID(openID, userID, unionID string) string {
	return chooseFirst(
		strings.TrimSpace(openID),
		strings.TrimSpace(userID),
		strings.TrimSpace(unionID),
	)
}

func stringMapValue(values map[string]interface{}, key string) string {
	if len(values) == 0 {
		return ""
	}
	value, ok := values[key]
	if !ok || value == nil {
		return ""
	}
	switch current := value.(type) {
	case string:
		return current
	case fmt.Stringer:
		return current.String()
	default:
		return fmt.Sprint(current)
	}
}

func boolMapValue(values map[string]interface{}, key string) bool {
	if len(values) == 0 {
		return false
	}
	value, ok := values[key]
	if !ok || value == nil {
		return false
	}
	current, _ := value.(bool)
	return current
}

func intMapValue(values map[string]interface{}, key string) int {
	if len(values) == 0 {
		return 0
	}
	value, ok := values[key]
	if !ok || value == nil {
		return 0
	}
	switch current := value.(type) {
	case int:
		return current
	case int8:
		return int(current)
	case int16:
		return int(current)
	case int32:
		return int(current)
	case int64:
		return int(current)
	case uint:
		return int(current)
	case uint8:
		return int(current)
	case uint16:
		return int(current)
	case uint32:
		return int(current)
	case uint64:
		return int(current)
	case float32:
		return int(current)
	case float64:
		return int(current)
	case string:
		current = strings.TrimSpace(current)
		if current == "" {
			return 0
		}
		parsed, err := strconv.Atoi(current)
		if err == nil {
			return parsed
		}
	default:
		return 0
	}
	return 0
}

func ResolveReceiveTarget(chatID, actorUserID string) (string, string) {
	if strings.TrimSpace(chatID) != "" {
		return chatID, "chat_id"
	}
	actorUserID = strings.TrimSpace(actorUserID)
	if actorUserID == "" {
		return "", ""
	}
	switch {
	case strings.HasPrefix(actorUserID, "ou_"):
		return actorUserID, "open_id"
	case strings.HasPrefix(actorUserID, "on_"):
		return actorUserID, "union_id"
	default:
		return actorUserID, "user_id"
	}
}
