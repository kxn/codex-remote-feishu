package feishu

import frontstagecontract "github.com/kxn/codex-remote-feishu/internal/core/frontstagecontract"

const (
	cardPathPickerDirectorySelectFieldName    = frontstagecontract.CardPathPickerDirectorySelectFieldName
	cardPathPickerFileSelectFieldName         = frontstagecontract.CardPathPickerFileSelectFieldName
	cardTargetPickerWorkspaceFieldName        = frontstagecontract.CardTargetPickerWorkspaceFieldName
	cardTargetPickerSessionFieldName          = frontstagecontract.CardTargetPickerSessionFieldName
	cardSelectionThreadFieldName              = frontstagecontract.CardSelectionThreadFieldName
	cardThreadHistoryTurnFieldName            = frontstagecontract.CardThreadHistoryTurnFieldName
	cardPromptSuggestionInputFieldName        = frontstagecontract.CardPromptSuggestionInputFieldName
	cardActionPayloadDefaultCommandFieldName  = frontstagecontract.CardActionPayloadDefaultCommandFieldName
	cardActionKindAttachInstance              = frontstagecontract.CardActionKindAttachInstance
	cardActionKindAttachWorkspace             = frontstagecontract.CardActionKindAttachWorkspace
	cardActionKindUseThread                   = frontstagecontract.CardActionKindUseThread
	cardActionKindShowScopedThreads           = frontstagecontract.CardActionKindShowScopedThreads
	cardActionKindShowThreads                 = frontstagecontract.CardActionKindShowThreads
	cardActionKindShowAllThreads              = frontstagecontract.CardActionKindShowAllThreads
	cardActionKindShowAllThreadWorkspaces     = frontstagecontract.CardActionKindShowAllThreadWorkspaces
	cardActionKindShowRecentThreadWorkspaces  = frontstagecontract.CardActionKindShowRecentThreadWorkspaces
	cardActionKindShowWorkspaceThreads        = frontstagecontract.CardActionKindShowWorkspaceThreads
	cardActionKindShowAllWorkspaces           = frontstagecontract.CardActionKindShowAllWorkspaces
	cardActionKindShowRecentWorkspaces        = frontstagecontract.CardActionKindShowRecentWorkspaces
	cardActionKindKickThreadConfirm           = frontstagecontract.CardActionKindKickThreadConfirm
	cardActionKindKickThreadCancel            = frontstagecontract.CardActionKindKickThreadCancel
	cardActionKindRequestRespond              = frontstagecontract.CardActionKindRequestRespond
	cardActionKindRequestControl              = frontstagecontract.CardActionKindRequestControl
	cardActionKindPageAction                  = frontstagecontract.CardActionKindPageAction
	cardActionKindPageLocalAction             = frontstagecontract.CardActionKindPageLocalAction
	cardActionKindUpgradeOwnerFlow            = frontstagecontract.CardActionKindUpgradeOwnerFlow
	cardActionKindPlanProposal                = frontstagecontract.CardActionKindPlanProposal
	cardActionKindPageSubmit                  = frontstagecontract.CardActionKindPageSubmit
	cardActionKindPageLocalSubmit             = frontstagecontract.CardActionKindPageLocalSubmit
	cardActionKindSubmitRequestForm           = frontstagecontract.CardActionKindSubmitRequestForm
	cardActionKindPathPickerEnter             = frontstagecontract.CardActionKindPathPickerEnter
	cardActionKindPathPickerUp                = frontstagecontract.CardActionKindPathPickerUp
	cardActionKindPathPickerSelect            = frontstagecontract.CardActionKindPathPickerSelect
	cardActionKindPathPickerPage              = frontstagecontract.CardActionKindPathPickerPage
	cardActionKindPathPickerConfirm           = frontstagecontract.CardActionKindPathPickerConfirm
	cardActionKindPathPickerCancel            = frontstagecontract.CardActionKindPathPickerCancel
	cardActionKindTargetPickerSelectWorkspace = frontstagecontract.CardActionKindTargetPickerSelectWorkspace
	cardActionKindTargetPickerSelectSession   = frontstagecontract.CardActionKindTargetPickerSelectSession
	cardActionKindTargetPickerPage            = frontstagecontract.CardActionKindTargetPickerPage
	cardActionKindTargetPickerOpenPathPicker  = frontstagecontract.CardActionKindTargetPickerOpenPathPicker
	cardActionKindTargetPickerCancel          = frontstagecontract.CardActionKindTargetPickerCancel
	cardActionKindTargetPickerBack            = frontstagecontract.CardActionKindTargetPickerBack
	cardActionKindTargetPickerConfirm         = frontstagecontract.CardActionKindTargetPickerConfirm
	cardActionKindHistoryPage                 = frontstagecontract.CardActionKindHistoryPage
	cardActionKindHistoryDetail               = frontstagecontract.CardActionKindHistoryDetail
	cardActionKindPromptSuggestionSubmit      = frontstagecontract.CardActionKindPromptSuggestionSubmit
)

var (
	actionPayloadWithLifecycle     = frontstagecontract.ActionPayloadWithLifecycle
	actionPayloadNavigation        = frontstagecontract.ActionPayloadNavigation
	actionPayloadPageLocalAction   = frontstagecontract.ActionPayloadPageLocalAction
	actionPayloadUpgradeOwnerFlow  = frontstagecontract.ActionPayloadUpgradeOwnerFlow
	actionPayloadPageSubmit        = frontstagecontract.ActionPayloadPageSubmit
	actionPayloadSubmitRequestForm = frontstagecontract.ActionPayloadSubmitRequestForm
)
