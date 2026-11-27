package daemon

import (
	"strings"
	"time"

	"github.com/kxn/codex-remote-feishu/internal/core/eventcontract"
	"github.com/kxn/codex-remote-feishu/internal/core/orchestrator"
	"github.com/kxn/codex-remote-feishu/internal/xutil"
)

func surfaceResumeFailureSpecificity(code string) int {
	return orchestrator.SurfaceResumeFailureSpecificity(code)
}

func shouldUpgradeSurfaceResumeStickyFailure(current, next string) bool {
	if isTerminalSurfaceResumeFailure(next) && !isTerminalSurfaceResumeFailure(current) {
		return true
	}
	return surfaceResumeFailureSpecificity(next) > surfaceResumeFailureSpecificity(current)
}

func isTerminalSurfaceResumeFailure(code string) bool {
	return orchestrator.IsTerminalSurfaceResumeFailure(code)
}

func shouldEmitSurfaceResumeFailureNotice(recovery *surfaceResumeRecoveryState, code string) bool {
	if recovery != nil && strings.EqualFold(strings.TrimSpace(recovery.Entry.ProductMode), "vscode") {
		return true
	}
	return isTerminalSurfaceResumeFailure(code)
}

func (a *App) recordSurfaceResumeFailureLocked(surfaceID, code string, now time.Time) (string, bool) {
	recovery := a.surfaceResumeRuntime.recovery[strings.TrimSpace(surfaceID)]
	if recovery == nil {
		return strings.TrimSpace(code), false
	}
	code = strings.TrimSpace(code)
	recovery.LastAttemptAt = now
	recovery.NextAttemptAt = now.Add(surfaceResumeRetryBackoff)
	recovery.LastFailureCode = code
	if isTerminalSurfaceResumeFailure(code) {
		recovery.TerminalFailureCode = code
	}
	if shouldUpgradeSurfaceResumeStickyFailure(recovery.StickyFailureCode, code) {
		recovery.StickyFailureCode = code
	}
	displayCode := strings.TrimSpace(xutil.FirstNonEmpty(recovery.StickyFailureCode, code))
	if displayCode == "" {
		return "", false
	}
	if !shouldEmitSurfaceResumeFailureNotice(recovery, displayCode) {
		return displayCode, false
	}
	if recovery.LastNoticeCode == "" {
		recovery.LastNoticeCode = displayCode
		return displayCode, true
	}
	if displayCode == recovery.LastNoticeCode {
		return displayCode, false
	}
	if recovery.StickyFailureCode != "" {
		recovery.LastNoticeCode = displayCode
		return displayCode, true
	}
	return displayCode, false
}

func (a *App) rewriteHeadlessRestoreFailureEventsLocked(surfaceID string, events []eventcontract.Event, displayCode string, emit bool) []eventcontract.Event {
	if !emit {
		return nil
	}
	displayCode = strings.TrimSpace(displayCode)
	if displayCode == "" {
		return events
	}
	var repair []eventcontract.Event
	if a != nil && a.service != nil {
		repair = a.service.BuildAutoRestoreRepairEvents(surfaceID, displayCode)
	}
	rewritten := make([]eventcontract.Event, 0, len(events)+len(repair))
	repairInserted := false
	for _, event := range events {
		if event.Kind == eventcontract.KindNotice && event.Notice != nil {
			if len(repair) > 0 {
				if !repairInserted {
					rewritten = append(rewritten, repair...)
					repairInserted = true
				}
				continue
			}
			if notice := orchestrator.NoticeForHeadlessRestoreFailure(displayCode); notice != nil {
				event.Notice = notice
			}
		}
		rewritten = append(rewritten, event)
	}
	if len(repair) > 0 && !repairInserted {
		rewritten = append(rewritten, repair...)
	}
	return rewritten
}
