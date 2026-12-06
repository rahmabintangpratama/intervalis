package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

const queueNotifyChannel = "intervalis_queue"

// StartQueueNotifications listens on a dedicated connection. PostgreSQL remains
// authoritative; notifications only wake bounded long-poll claim requests.
func (s *Store) StartQueueNotifications(ctx context.Context) {
	go func() {
		backoff := time.Second
		for ctx.Err() == nil {
			conn, err := pgx.ConnectConfig(ctx, s.Pool.Config().ConnConfig.Copy())
			if err == nil {
				_, err = conn.Exec(ctx, "LISTEN "+queueNotifyChannel)
			}
			if err == nil {
				backoff = time.Second
				for ctx.Err() == nil {
					if _, err = conn.WaitForNotification(ctx); err != nil {
						break
					}
					s.wakeQueueWaiters()
				}
			}
			if conn != nil {
				_ = conn.Close(context.Background())
			}
			if ctx.Err() != nil {
				return
			}
			select {
			case <-ctx.Done():
			case <-time.After(backoff):
			}
			if backoff < 30*time.Second {
				backoff *= 2
				if backoff > 30*time.Second {
					backoff = 30 * time.Second
				}
			}
		}
	}()
}

func (s *Store) WaitForQueuedWork(ctx context.Context, maxWait time.Duration, maxConcurrent int, allowSecretDelivery bool) error {
	if maxWait <= 0 {
		return nil
	}
	waitCtx, cancel := context.WithTimeout(ctx, maxWait)
	defer cancel()
	wake := make(chan struct{}, 1)
	s.subscribeQueueWaiter(wake)
	defer s.unsubscribeQueueWaiter(wake)
	if maxConcurrent < 1 {
		maxConcurrent = 1
	}
	var workAvailable bool
	err := s.Pool.QueryRow(waitCtx, `SELECT
		(SELECT count(*) FROM execution_attempts WHERE state IN ('running','cancel_requested')) < $1
		AND EXISTS (
			SELECT 1 FROM execution_attempts e
			WHERE e.state='queued'
			AND ($2 OR e.workflow_task_run_id IS NULL OR NOT EXISTS (
				SELECT 1 FROM workflow_task_runs t WHERE t.id=e.workflow_task_run_id AND t.secret_refs <> '{}'::jsonb
			))
		)`, maxConcurrent, allowSecretDelivery).Scan(&workAvailable)
	if err != nil {
		return err
	}
	if workAvailable {
		return nil
	}
	select {
	case <-wake:
		return nil
	case <-waitCtx.Done():
		if errors.Is(waitCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
			return nil
		}
		return waitCtx.Err()
	}
}

func (s *Store) subscribeQueueWaiter(wake chan struct{}) {
	s.queueMu.Lock()
	if s.queueWaiters == nil {
		s.queueWaiters = make(map[chan struct{}]struct{})
	}
	s.queueWaiters[wake] = struct{}{}
	s.queueMu.Unlock()
}

func (s *Store) unsubscribeQueueWaiter(wake chan struct{}) {
	s.queueMu.Lock()
	delete(s.queueWaiters, wake)
	s.queueMu.Unlock()
}

func (s *Store) wakeQueueWaiters() {
	s.queueMu.Lock()
	for wake := range s.queueWaiters {
		select {
		case wake <- struct{}{}:
		default:
		}
	}
	s.queueMu.Unlock()
}
