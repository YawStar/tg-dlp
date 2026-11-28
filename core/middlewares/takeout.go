package middlewares

import (
	"context"
	"errors"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
)

type nopDecoder struct{ bin.Encoder }

func (nopDecoder) Decode(*bin.Buffer) error {
	return errors.New("bin.Decoder is not implemented")
}

type takeout struct{ id int64 }

// Takeout wraps every request into invokeWithTakeout(id).
func Takeout(id int64) telegram.Middleware { return takeout{id: id} }

func (t takeout) Handle(next tg.Invoker) telegram.InvokeFunc {
	return func(ctx context.Context, input bin.Encoder, output bin.Decoder) error {
		return next.Invoke(ctx, &tg.InvokeWithTakeoutRequest{
			TakeoutID: t.id,
			Query:     nopDecoder{input},
		}, output)
	}
}

// InitTakeout opens a takeout session.
func InitTakeout(ctx context.Context, inv tg.Invoker) (int64, error) {
	req := &tg.AccountInitTakeoutSessionRequest{
		Contacts:          true,
		MessageUsers:      true,
		MessageChats:      true,
		MessageMegagroups: true,
		MessageChannels:   true,
		Files:             true,
		FileMaxSize:       4000 * 1024 * 1024,
	}
	req.SetFlags()
	s, err := tg.NewClient(inv).AccountInitTakeoutSession(ctx, req)
	if err != nil {
		return 0, err
	}
	return s.ID, nil
}

// FinishTakeout must be called with a takeout-wrapped invoker.
func FinishTakeout(ctx context.Context, inv tg.Invoker) error {
	req := &tg.AccountFinishTakeoutSessionRequest{Success: true}
	req.SetFlags()
	_, err := tg.NewClient(inv).AccountFinishTakeoutSession(ctx, req)
	return err
}
