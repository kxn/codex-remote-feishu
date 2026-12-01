package team

import (
	"context"
	"log"
	"strings"
	"sync"
	"time"
)

type OutboxSender interface {
	Send(ctx context.Context, item OutboxItem) (externalMsgID string, retryable bool, err error)
}

type OutboxSenderFunc func(ctx context.Context, item OutboxItem) (externalMsgID string, retryable bool, err error)

func (f OutboxSenderFunc) Send(ctx context.Context, item OutboxItem) (string, bool, error) {
	return f(ctx, item)
}

type OutboxConfig struct {
	MaxAttempts  int
	BaseBackoff  time.Duration
	PollInterval time.Duration
	BatchSize    int
	SendTimeout  time.Duration
	Now          func() time.Time
	OnSent       func(ctx context.Context, item OutboxItem, externalMsgID string)
	OnFailed     func(ctx context.Context, item OutboxItem, errMsg string)
}

type OutboxWorker struct {
	store  *Store
	sender OutboxSender
	cfg    OutboxConfig
	wakeCh chan struct{}
	wg     sync.WaitGroup
}

func NewOutboxWorker(store *Store, sender OutboxSender, cfg OutboxConfig) *OutboxWorker {
	if cfg.MaxAttempts <= 0 {
		cfg.MaxAttempts = 5
	}
	if cfg.BaseBackoff <= 0 {
		cfg.BaseBackoff = time.Second
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = 500 * time.Millisecond
	}
	if cfg.BatchSize <= 0 {
		cfg.BatchSize = 16
	}
	if cfg.SendTimeout <= 0 {
		cfg.SendTimeout = 15 * time.Second
	}
	if cfg.Now == nil {
		cfg.Now = func() time.Time { return time.Now().UTC() }
	}
	return &OutboxWorker{
		store:  store,
		sender: sender,
		cfg:    cfg,
		wakeCh: make(chan struct{}, 1),
	}
}

func (w *OutboxWorker) Wake() {
	if w == nil {
		return
	}
	select {
	case w.wakeCh <- struct{}{}:
	default:
	}
}

func (w *OutboxWorker) Wait() {
	if w == nil {
		return
	}
	w.wg.Wait()
}

func (w *OutboxWorker) Run(ctx context.Context) error {
	w.wg.Add(1)
	defer w.wg.Done()
	if ctx == nil {
		ctx = context.Background()
	}
	ticker := time.NewTicker(w.cfg.PollInterval)
	defer ticker.Stop()

	if _, err := w.DrainOnce(ctx); err != nil && ctx.Err() == nil {
		log.Printf("team outbox initial drain failed: %v", err)
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-w.wakeCh:
		case <-ticker.C:
		}
		if _, err := w.DrainOnce(ctx); err != nil && ctx.Err() == nil {
			log.Printf("team outbox drain failed: %v", err)
		}
	}
}

func (w *OutboxWorker) DrainOnce(ctx context.Context) (int, error) {
	if w == nil || w.store == nil || w.sender == nil {
		return 0, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	processed := 0
	for i := 0; i < w.cfg.BatchSize; i++ {
		if ctx.Err() != nil {
			break
		}
		now := w.cfg.Now().UTC()
		items, err := w.store.ClaimDueOutbox(ctx, now, 1)
		if err != nil {
			return processed, err
		}
		if len(items) == 0 {
			break
		}
		item := items[0]
		sendCtx, cancel := context.WithTimeout(ctx, w.cfg.SendTimeout)
		externalID, retryable, sendErr := w.sender.Send(sendCtx, item)
		cancel()

		commitCtx, cancelCommit := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		doneAt := w.cfg.Now().UTC()
		if sendErr == nil {
			if err := w.store.MarkOutboxSent(commitCtx, item.ID, externalID, doneAt); err != nil {
				cancelCommit()
				return processed, err
			}
			if w.cfg.OnSent != nil {
				w.cfg.OnSent(commitCtx, item, externalID)
			}
			cancelCommit()
			processed++
			continue
		}
		errMsg := strings.TrimSpace(sendErr.Error())
		if errMsg == "" {
			errMsg = "outbox send failed"
		}
		updated, err := w.store.ScheduleOutboxRetryOrFail(
			commitCtx, item.ID, errMsg, retryable, doneAt, w.cfg.MaxAttempts, w.cfg.BaseBackoff,
		)
		if err != nil {
			cancelCommit()
			return processed, err
		}
		if updated.Status == OutboxFailed && w.cfg.OnFailed != nil {
			w.cfg.OnFailed(commitCtx, updated, errMsg)
		}
		cancelCommit()
		processed++
	}
	return processed, nil
}
