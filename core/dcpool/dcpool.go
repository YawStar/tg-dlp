// Package dcpool keeps one pool of MTProto connections per data center,
// like tdl does: file requests go to the DC that stores the file, over up
// to `size` connections, instead of through the single main connection.
package dcpool

import (
	"context"
	"errors"
	"sync"

	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"

	"tg-dlp/core/middlewares"
	"tg-dlp/pkg/runtime"
)

// DefaultSize is tdl's default (--pool 8).
const DefaultSize = 8

type Pool interface {
	Client(ctx context.Context, dc int) *tg.Client
	Takeout(ctx context.Context, dc int) *tg.Client
	Default(ctx context.Context) *tg.Client
	Close() error
}

type pool struct {
	api         *telegram.Client
	size        int64
	mu          sync.Mutex
	middlewares []telegram.Middleware

	invokers map[int]tg.Invoker
	closes   map[int]func() error
	takeout  int64
}

func NewPool(c *telegram.Client, size int64, mws ...telegram.Middleware) Pool {
	return &pool{
		api:         c,
		size:        size,
		middlewares: mws,
		invokers:    make(map[int]tg.Invoker),
		closes:      make(map[int]func() error),
	}
}

func chain(inv tg.Invoker, mws ...telegram.Middleware) tg.Invoker {
	for i := len(mws) - 1; i >= 0; i-- {
		inv = mws[i].Handle(inv)
	}
	return inv
}

func (p *pool) current() int { return p.api.Config().ThisDC }

func (p *pool) Client(ctx context.Context, dc int) *tg.Client {
	p.mu.Lock()
	defer p.mu.Unlock()
	return tg.NewClient(p.invoker(ctx, dc))
}

// invoker must be called with p.mu held.
func (p *pool) invoker(ctx context.Context, dc int) tg.Invoker {
	if i, ok := p.invokers[dc]; ok {
		return i
	}
	var (
		inv telegram.CloseInvoker
		err error
	)
	if dc == p.current() { // cannot "transfer" to the DC we are already on
		inv, err = p.api.Pool(p.size)
	} else {
		inv, err = p.api.DC(ctx, dc, p.size)
	}
	if err != nil {
		runtime.DebugLog("dcpool: cannot create connections for DC %d: %v (using the main connection)", dc, err)
		return p.api // degraded, but still works
	}
	p.closes[dc] = inv.Close
	p.invokers[dc] = chain(inv, p.middlewares...)
	return p.invokers[dc]
}

func (p *pool) Default(ctx context.Context) *tg.Client { return p.Client(ctx, p.current()) }

func (p *pool) Takeout(ctx context.Context, dc int) *tg.Client {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.takeout == 0 {
		id, err := middlewares.InitTakeout(ctx, p.invoker(ctx, p.current()))
		if err != nil {
			runtime.DebugLog("takeout: %v (continuing without it)", err)
			return tg.NewClient(p.invoker(ctx, dc))
		}
		p.takeout = id
	}
	return tg.NewClient(chain(p.invoker(ctx, dc), middlewares.Takeout(p.takeout)))
}

func (p *pool) Close() error {
	var errs []error
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.takeout != 0 {
		inv := chain(p.invoker(context.Background(), p.current()), middlewares.Takeout(p.takeout))
		errs = append(errs, middlewares.FinishTakeout(context.Background(), inv))
		p.takeout = 0
	}
	for _, c := range p.closes {
		errs = append(errs, c())
	}
	return errors.Join(errs...)
}
