// Package events is the in-process publish/subscribe broker behind the SSE
// endpoint GET /api/v1/events. Each event carries a visibility predicate so
// that subscribers only receive what their principal may see. (Single
// instance; documented.)
//
// Subscriptions are bound to a credential: the SSE handler re-validates it
// periodically and replaces the principal (SetPrincipal) so visibility always
// follows the current role, and core closes the subscriptions of a user,
// session or API key (Close) when access is revoked. The number of concurrent
// subscriptions per user is capped (MaxPerUser).
package events

import (
	"errors"
	"sync"

	"github.com/finn-freitag/modelbox/internal/dashboard/authz"
)

// DefaultMaxPerUser is the default cap on concurrent subscriptions per user.
const DefaultMaxPerUser = 8

// ErrTooManySubscriptions is returned by Subscribe when the user already has
// MaxPerUser subscriptions.
var ErrTooManySubscriptions = errors.New("too many open event streams for this user")

// Event is one notification.
type Event struct {
	Type string
	Data any
	// Visible decides per subscriber; nil = everyone.
	Visible func(p *authz.Principal) bool
	// For, if set, builds the subscriber-specific payload (e.g. can_edit of
	// a deployment, reduced views for plain users) instead of Data.
	For func(p *authz.Principal) any
}

// Payload returns what subscriber p receives for e.
func (e Event) Payload(p *authz.Principal) any {
	if e.For != nil {
		return e.For(p)
	}
	return e.Data
}

// Broker fans events out to subscribers.
type Broker struct {
	// MaxPerUser caps concurrent subscriptions per user id (0 = unlimited).
	MaxPerUser int

	mu   sync.Mutex
	subs map[*Sub]struct{}
}

// Sub is a subscription. C is closed when the subscription ends (Close,
// Unsubscribe, or the subscriber was too slow and got dropped).
type Sub struct {
	C         chan Event
	principal *authz.Principal
	once      sync.Once
}

// New returns a broker.
func New() *Broker { return &Broker{subs: map[*Sub]struct{}{}, MaxPerUser: DefaultMaxPerUser} }

// Subscribe registers a subscriber for principal p.
func (b *Broker) Subscribe(p *authz.Principal) (*Sub, error) {
	s := &Sub{C: make(chan Event, 256), principal: p}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.MaxPerUser > 0 {
		n := 0
		for o := range b.subs {
			if o.principal.UserID == p.UserID {
				n++
			}
		}
		if n >= b.MaxPerUser {
			return nil, ErrTooManySubscriptions
		}
	}
	b.subs[s] = struct{}{}
	return s, nil
}

// Principal returns the subscription's current principal.
func (b *Broker) Principal(s *Sub) *authz.Principal {
	b.mu.Lock()
	defer b.mu.Unlock()
	return s.principal
}

// SetPrincipal replaces the principal of s (fresh role/grants after a
// re-validation).
func (b *Broker) SetPrincipal(s *Sub, p *authz.Principal) {
	b.mu.Lock()
	s.principal = p
	b.mu.Unlock()
}

// Unsubscribe removes s and closes its channel.
func (b *Broker) Unsubscribe(s *Sub) {
	b.mu.Lock()
	delete(b.subs, s)
	b.mu.Unlock()
	s.once.Do(func() { close(s.C) })
}

// Close ends every subscription whose principal matches and returns how
// many were closed.
func (b *Broker) Close(match func(p *authz.Principal) bool) int {
	b.mu.Lock()
	var drop []*Sub
	for s := range b.subs {
		if match(s.principal) {
			drop = append(drop, s)
			delete(b.subs, s)
		}
	}
	b.mu.Unlock()
	for _, s := range drop {
		s.once.Do(func() { close(s.C) })
	}
	return len(drop)
}

// CloseUser ends all subscriptions of a user.
func (b *Broker) CloseUser(userID string) int {
	return b.Close(func(p *authz.Principal) bool { return p.UserID == userID })
}

// Publish delivers e to all subscribers that may see it. Slow subscribers
// whose buffer is full are dropped (their channel closes; the SSE client
// reconnects and refetches).
func (b *Broker) Publish(e Event) {
	b.mu.Lock()
	var drop []*Sub
	for s := range b.subs {
		if e.Visible != nil && !e.Visible(s.principal) {
			continue
		}
		select {
		case s.C <- e:
		default:
			drop = append(drop, s)
		}
	}
	for _, s := range drop {
		delete(b.subs, s)
	}
	b.mu.Unlock()
	for _, s := range drop {
		s.once.Do(func() { close(s.C) })
	}
}

// Count returns the number of subscribers.
func (b *Broker) Count() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.subs)
}
