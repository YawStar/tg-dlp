// Package middlewares holds the tdl-style request middlewares. They sit
// between the downloader and the MTProto connection, so no download code
// has to know about reconnects, server hiccups or FLOOD_WAIT.
package middlewares

import (
	"context"
	"time"

	"github.com/gotd/td/telegram"
)

const (
	DefaultReconnectTimeout = 5 * time.Minute
	internalRetries         = 5
)

// Default is tdl's stack, outermost first: recovery -> retry -> floodwait.
func Default(rootCtx context.Context, reconnectTimeout time.Duration) []telegram.Middleware {
	return []telegram.Middleware{
		Recovery(rootCtx, reconnectTimeout),
		Retry(internalRetries),
		FloodWait(),
	}
}
