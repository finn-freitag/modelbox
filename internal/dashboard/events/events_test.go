package events

import (
	"testing"

	"github.com/finn-freitag/modelbox/internal/dashboard/authz"
)

func TestVisibilityAndPerSubscriberPayload(t *testing.T) {
	b := New()
	admin := &authz.Principal{UserID: "a", Role: authz.RoleAdmin}
	user := &authz.Principal{UserID: "u", Role: authz.RoleUser}
	sa, _ := b.Subscribe(admin)
	su, _ := b.Subscribe(user)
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

// M2/L8: subscriptions are capped per user, can be closed per user/credential
// and follow principal changes.
func TestCapCloseAndPrincipalChange(t *testing.T) {
	b := New()
	b.MaxPerUser = 2
	inst := &authz.Principal{UserID: "i", Role: authz.RoleInstaller, SessionHash: "h1"}
	s1, err := b.Subscribe(inst)
	if err != nil {
		t.Fatal(err)
	}
	s2, _ := b.Subscribe(&authz.Principal{UserID: "i", Role: authz.RoleInstaller, SessionHash: "h2"})
	if _, err := b.Subscribe(inst); err != ErrTooManySubscriptions {
		t.Fatalf("third subscription: %v", err)
	}
	other, err := b.Subscribe(&authz.Principal{UserID: "x", Role: authz.RoleUser})
	if err != nil {
		t.Fatalf("other user is not affected by the cap: %v", err)
	}
	defer b.Unsubscribe(other)

	installersOnly := func(p *authz.Principal) bool { return p.Role.AtLeast(authz.RoleInstaller) }
	b.SetPrincipal(s2, &authz.Principal{UserID: "i", Role: authz.RoleUser, SessionHash: "h2"})
	b.Publish(Event{Type: "node", Visible: installersOnly})
	if e := <-s1.C; e.Type != "node" {
		t.Fatal("s1 should see the event")
	}
	select {
	case e := <-s2.C:
		t.Fatalf("demoted subscriber received %q", e.Type)
	default:
	}
	if n := b.Close(func(p *authz.Principal) bool { return p.SessionHash == "h1" }); n != 1 {
		t.Fatalf("closed %d, want 1", n)
	}
	if _, ok := <-s1.C; ok {
		t.Fatal("s1 not closed")
	}
	if n := b.CloseUser("i"); n != 1 {
		t.Fatalf("CloseUser closed %d", n)
	}
	if _, ok := <-s2.C; ok {
		t.Fatal("s2 not closed")
	}
	if b.Count() != 1 {
		t.Fatalf("count %d", b.Count())
	}
	b.Unsubscribe(s1) // idempotent after Close
}
