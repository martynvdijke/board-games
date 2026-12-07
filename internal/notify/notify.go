// Package notify delivers optional, fire-and-forget notifications about
// application events. A nil Notifier means notifications are disabled.
package notify

import (
	"context"
	"errors"
)

// Notifier sends a short notification. Implementations must return quickly;
// callers invoke them from a background goroutine.
type Notifier interface {
	Notify(ctx context.Context, title, body string) error
}

// Availability is implemented by notifiers that can report whether they can
// deliver at all right now (for example, an FCM fan-out with no configuration).
type Availability interface {
	Available(ctx context.Context) bool
}

// Fanout delivers to every configured channel. Nil members are skipped, so a
// disabled channel needs no special-casing at the call site.
type Fanout []Notifier

// Available reports whether any member can deliver. A member that does not
// implement Availability is assumed to be configured.
func (f Fanout) Available(ctx context.Context) bool {
	for _, n := range f {
		if n == nil {
			continue
		}
		if a, ok := n.(Availability); ok {
			if a.Available(ctx) {
				return true
			}
			continue
		}
		return true
	}
	return false
}

// Notify implements Notifier. Every channel is attempted even when an earlier
// one fails; the errors are joined for the caller to log.
func (f Fanout) Notify(ctx context.Context, title, body string) error {
	var errs []error
	for _, n := range f {
		if n == nil {
			continue
		}
		if err := n.Notify(ctx, title, body); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
