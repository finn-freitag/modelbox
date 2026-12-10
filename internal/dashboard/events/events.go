// Package events is the in-process publish/subscribe broker behind the SSE
// endpoint GET /api/v1/events. Each event carries a visibility predicate so
// that subscribers only receive what their principal may see. (Single
// instance; documented.)
package events

import (
	"sync"

	"github.com/finn-freitag/modelbox/internal/dashboard/authz"
)

// Event is one notification.
type Event struct {
	Type string
	Data any
	// Visible decides per subscriber; nil = everyone.
	Visible func(p *authz.Principal) bool
	// For, if set, builds the subscriber-specific payload (e.g. can_edit of
	// a deployment) instead of Data.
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
	mu   sync.Mutex
	subs map[*Sub]struct{}
}

// Sub is a subscription. C is closed when the subscription ends (Close, or
// the subscriber was too slow and got dropped).
type Sub struct {
	C         chan Event
	principal *authz.Principal
	once      sync.Once
}

// New returns a broker.
func New() *Broker { return &Broker{subs: map[*Sub]struct{}{}} }

// Subscribe registers a subscriber for principal p.
func (b *Broker) Subscribe(p *authz.Principal) *Sub {
	s := &Sub{C: make(chan Event, 256), principal: p}
	b.mu.Lock()
	b.subs[s] = struct{}{}
	b.mu.Unlock()
	return s
}

// Unsubscribe removes s and closes its channel.
func (b *Broker) Unsubscribe(s *Sub) {
	b.mu.Lock()
	delete(b.subs, s)
	b.mu.Unlock()
	s.once.Do(func() { close(s.C) })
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
