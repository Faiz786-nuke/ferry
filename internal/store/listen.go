package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

const changedChannel = "ferry_changed"

// Listen calls changed whenever a migration changes, as soon as the change is
// committed, and live when it starts or stops being able to. It runs until the
// context ends, and connects again by itself.
func (s *Store) Listen(ctx context.Context, live func(bool), changed func()) {
	for ctx.Err() == nil {
		_ = s.listen(ctx, live, changed)
		live(false)
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
}

func (s *Store) listen(ctx context.Context, live func(bool), changed func()) error {
	// A connection of its own, because this one is never given back.
	c, err := pgx.ConnectConfig(ctx, s.db.Config().ConnConfig.Copy())
	if err != nil {
		return err
	}
	defer func() {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		_ = c.Close(cctx)
	}()
	if _, err := c.Exec(ctx, "LISTEN "+changedChannel); err != nil {
		return err
	}
	live(true)
	for {
		wctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		_, err := c.WaitForNotification(wctx)
		quiet := wctx.Err() != nil && ctx.Err() == nil
		cancel()
		switch {
		case err == nil:
			changed()
		case !quiet:
			return err
		default: // is anybody still there?
			pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
			err := c.Ping(pctx)
			cancel()
			if err != nil {
				return err
			}
		}
	}
}
