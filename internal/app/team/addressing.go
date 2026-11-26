package team

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
)

type TargetKind string

const (
	TargetGroup      TargetKind = "group"
	TargetThread     TargetKind = "thread"
	TargetWorkroom   TargetKind = "workroom"
	TargetDirectRole TargetKind = "dm"
)

type TargetRef struct {
	Kind            TargetKind `json:"kind"`
	Canonical       string     `json:"canonical"`
	ShortMsgID      string     `json:"shortMsgId,omitempty"`
	ThreadRootMsgID string     `json:"threadRootMsgId,omitempty"`
	TaskID          string     `json:"taskId,omitempty"`
	TaskNumber      int        `json:"taskNumber,omitempty"`
	WorkroomCardID  string     `json:"workroomCardId,omitempty"`
	PeerRoleID      string     `json:"peerRoleId,omitempty"`
}

func NewShortMsgID() string {
	var raw [3]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "m000001"
	}
	return "m" + hex.EncodeToString(raw[:])
}

// ResolveTargetRef normalizes Raft addressing syntax (`#group`, `#group:<shortId>`,
// `#group:#<N>`, `dm:<role>`, plus legacy `group`, `thread`, `role:<id>`).
func ResolveTargetRef(ctx context.Context, store *Store, projectID, rawTarget, threadOverride string, callerTask *Task) (TargetRef, error) {
	raw := strings.TrimSpace(rawTarget)
	threadOverride = strings.TrimSpace(threadOverride)

	switch {
	case raw == "" || raw == "group" || raw == "#group":
		return TargetRef{Kind: TargetGroup, Canonical: "#group"}, nil

	case strings.HasPrefix(raw, "role:") || strings.HasPrefix(raw, "dm:"):
		peerID := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(raw, "role:"), "dm:"))
		if peerID == "" {
			return TargetRef{}, fmt.Errorf("%w: empty direct message role id", ErrInvalidArgument)
		}
		return TargetRef{
			Kind:       TargetDirectRole,
			Canonical:  "dm:" + peerID,
			PeerRoleID: peerID,
		}, nil

	case raw == "thread":
		if threadOverride != "" {
			return resolveThreadRef(ctx, store, projectID, threadOverride, callerTask)
		}
		if callerTask != nil && strings.TrimSpace(callerTask.ThreadRootMsgID) != "" {
			return resolveThreadRef(ctx, store, projectID, callerTask.ThreadRootMsgID, callerTask)
		}
		if callerTask != nil && callerTask.TaskNumber > 0 {
			return TargetRef{
				Kind:            TargetWorkroom,
				Canonical:       fmt.Sprintf("#group:#%d", callerTask.TaskNumber),
				TaskID:          callerTask.ID,
				TaskNumber:      callerTask.TaskNumber,
				ThreadRootMsgID: callerTask.ThreadRootMsgID,
				WorkroomCardID:  callerTask.WorkroomCardMsgID,
			}, nil
		}
		return TargetRef{}, fmt.Errorf("%w: thread target requires --thread or active task context", ErrInvalidArgument)

	case strings.HasPrefix(raw, "#group:#") || strings.HasPrefix(raw, "#") || strings.HasPrefix(raw, "task:"):
		if num, ok := ParseTaskNumberRef(raw); ok && store != nil {
			t, err := store.GetTaskByRef(ctx, projectID, fmt.Sprintf("#%d", num))
			if err != nil {
				return TargetRef{}, err
			}
			return TargetRef{
				Kind:            TargetWorkroom,
				Canonical:       fmt.Sprintf("#group:#%d", t.TaskNumber),
				TaskID:          t.ID,
				TaskNumber:      t.TaskNumber,
				ThreadRootMsgID: t.ThreadRootMsgID,
				WorkroomCardID:  t.WorkroomCardMsgID,
			}, nil
		}
		if strings.HasPrefix(raw, "task:") && store != nil {
			t, err := store.GetTaskByRef(ctx, projectID, strings.TrimPrefix(raw, "task:"))
			if err != nil {
				return TargetRef{}, err
			}
			return TargetRef{
				Kind:            TargetWorkroom,
				Canonical:       fmt.Sprintf("#group:#%d", t.TaskNumber),
				TaskID:          t.ID,
				TaskNumber:      t.TaskNumber,
				ThreadRootMsgID: t.ThreadRootMsgID,
				WorkroomCardID:  t.WorkroomCardMsgID,
			}, nil
		}

	case strings.HasPrefix(raw, "#group:"):
		suffix := strings.TrimSpace(strings.TrimPrefix(raw, "#group:"))
		if strings.HasPrefix(suffix, "#") && store != nil {
			return ResolveTargetRef(ctx, store, projectID, suffix, threadOverride, callerTask)
		}
		return resolveThreadRef(ctx, store, projectID, suffix, callerTask)
	}

	return TargetRef{}, fmt.Errorf("%w: unsupported target %q", ErrInvalidArgument, rawTarget)
}

func resolveThreadRef(ctx context.Context, store *Store, projectID, ref string, _ *Task) (TargetRef, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return TargetRef{}, fmt.Errorf("%w: empty thread reference", ErrInvalidArgument)
	}
	shortID := ref
	feishuRootID := ref
	if store != nil {
		if msg, err := store.GetMessageByRef(ctx, projectID, ref); err == nil {
			if msg.ShortID != "" {
				shortID = msg.ShortID
			}
			if msg.FeishuMsgID != "" {
				feishuRootID = msg.FeishuMsgID
			} else if msg.SourceMsgID != "" {
				feishuRootID = msg.SourceMsgID
			}
		}
	}
	return TargetRef{
		Kind:            TargetThread,
		Canonical:       "#group:" + shortID,
		ShortMsgID:      shortID,
		ThreadRootMsgID: feishuRootID,
	}, nil
}
