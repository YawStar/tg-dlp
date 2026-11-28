package middlewares

import (
	"context"
	"fmt"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"tg-dlp/pkg/runtime"
)

// Telegram-side hiccups that are worth repeating the same request for.
var internalErrors = []string{
	"Timedout",
	"No workers running",
	"RPC_CALL_FAIL",
	"RPC_MCGET_FAIL",
	"WORKER_BUSY_TOO_LONG_RETRY",
	"memory limit exit",
}

type retry struct {
	max    int
	errors []string
}

// Retry repeats a request up to max times when Telegram answers with one of
// its internal (server side) errors.
func Retry(max int, extra ...string) telegram.Middleware {
	return retry{max: max, errors: append(append([]string{}, extra...), internalErrors...)}
}

func (r retry) Handle(next tg.Invoker) telegram.InvokeFunc {
	return func(ctx context.Context, input bin.Encoder, output bin.Decoder) error {
		var last error
		for i := 0; i < r.max; i++ {
			err := next.Invoke(ctx, input, output)
			if err == nil {
				return nil
			}
			if !tgerr.Is(err, r.errors...) {
				return err
			}
			last = err
			runtime.DebugLog("retry middleware (%d/%d): %v", i+1, r.max, err)
		}
		return fmt.Errorf("retry limit reached after %d attempts: %w", r.max, last)
	}
}
