package events

import (
	"testing"

	"github.com/finn-freitag/modelbox/internal/dashboard/authz"
)

func TestVisibilityAndPerSubscriberPayload(t *testing.T) {
	b := New()
	admin := &authz.Principal{UserID: "a", Role: authz.RoleAdmin}
	user := &authz.Principal{UserID: "u", Role: authz.RoleUser}
	sa, su := b.Subscribe(admin), b.Subscribe(user)
	defer b.Unsubscribe(sa)
	defer b.Unsubscribe(su)

	b.Publish(Event{Type: "secret", Data: 1, Visible: func(p *authz.Principal) bool { return p.Role == authz.RoleAdmin }})
	b.Publish(Event{Type: "x", Data: "base", For: func(p *authz.Principal) any { return "for " + p.UserID }})
	b.Publish(Event{Type: "plain", Data: "same"})

	if e := <-sa.C; e.Type != "secret" {
		t.Fatalf("admin got %q first", e.Type)
	}
	for _, c := range []struct {
		s    *Sub
		p    *authz.Principal
		want string
	}{{sa, admin, "for a"}, {su, user, "for u"}} {
		e := <-c.s.C
		if e.Type != "x" || e.Payload(c.p) != c.want {
			t.Fatalf("%s: got %q %v", c.p.UserID, e.Type, e.Payload(c.p))
		}
		if e := <-c.s.C; e.Payload(c.p) != "same" {
			t.Fatalf("plain payload = %v", e.Payload(c.p))
		}
	}
	if b.Count() != 2 {
		t.Fatalf("count = %d", b.Count())
	}
}
