package middlewares

import (
	"context"
	"fmt"
	"time"

	"github.com/cenkalti/backoff/v4"
	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"tg-dlp/pkg/runtime"
)

// NewBackoff builds the reconnection backoff (same shape as tdl: x1.1
// growth, max 10s between tries). timeout 0 means "retry forever".
func NewBackoff(timeout time.Duration) backoff.BackOff {
	b := backoff.NewExponentialBackOff()
	b.Multiplier = 1.1
	b.MaxElapsedTime = timeout
	b.MaxInterval = 10 * time.Second
	return b
}

type recovery struct {
	ctx     context.Context
	timeout time.Duration
}

// Recovery silently waits for the connection to come back: every request
// that fails with anything that is NOT a Telegram business error (network
// drop, reconnect in progress, ...) is retried with backoff until the
// reconnect timeout is over. rootCtx stops the waiting on Ctrl+C.
func Recovery(rootCtx context.Context, timeout time.Duration) telegram.Middleware {
	return &recovery{ctx: rootCtx, timeout: timeout}
}

func (r *recovery) Handle(next tg.Invoker) telegram.InvokeFunc {
	return func(ctx context.Context, input bin.Encoder, output bin.Decoder) error {
		// One backoff per request: ExponentialBackOff is not goroutine-safe
		// and every parallel worker needs its own timer.
		return backoff.RetryNotify(func() error {
			err := next.Invoke(ctx, input, output)
			if err == nil {
				return nil
			}
			if r.shouldRecover(ctx, err) {
				return fmt.Errorf("recover: %w", err)
			}
			return backoff.Permanent(err)
		}, NewBackoff(r.timeout), func(err error, d time.Duration) {
			runtime.DebugLog("waiting for connection recovery (%v): %v", d, err)
		})
	}
}

func (r *recovery) shouldRecover(ctx context.Context, err error) bool {
	select {
	case <-r.ctx.Done():
		return false
	case <-ctx.Done():
		return false
	default:
	}
	_, isRPC := tgerr.As(err)
	return !isRPC
}
