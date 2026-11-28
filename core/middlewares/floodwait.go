package middlewares

import (
	"context"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"

	tgx "tg-dlp/pkg/telegram"
)

const floodMaxRetries = 5

type floodWait struct{ max int }

// FloodWait is the equivalent of tdl's floodwait.NewSimpleWaiter(): the
// request that received FLOOD_WAIT sleeps for the requested time and is
// sent again. It is deliberately per request - every parallel worker waits
// on its own, nothing is paused globally. With --skip-flood the error is
// passed through untouched.
func FloodWait() telegram.Middleware { return floodWait{max: floodMaxRetries} }

func (f floodWait) Handle(next tg.Invoker) telegram.InvokeFunc {
	return func(ctx context.Context, input bin.Encoder, output bin.Decoder) error {
		for retries := 0; ; retries++ {
			err := next.Invoke(ctx, input, output)
			if err == nil || retries >= f.max {
				return err
			}
			// prints the usual "Telegram requested a wait" line, honours
			// --skip-flood and ctx cancellation
			if !tgx.HandleFloodWaitCtx(ctx, err) {
				return err
			}
		}
	}
}
