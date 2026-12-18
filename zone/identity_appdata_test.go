package zone

import (
	"net"
	"testing"
	"time"

	"github.com/tangfire/tickfire/protocol"
	"github.com/tangfire/tickfire/transport"
)

// M6-2A §1.6 / IMPLEMENTATION_GAP §0g: independent proofs of the three
// framework gaps before v0.5.0. The slice needs verified extra data (the
// ticket's realm) to reach game.Join and the client needs the spawn's realm
// and self marker; before this release zone.Identity had nowhere to carry
// the former and the SPAWN event had no fields for the latter — these tests
// failed to compile against the old API (recorded in IMPLEMENTATION_GAP
// §0g) and pass from v0.5.0 on.

// appDataVerifier hands back a fixed, verified AppData blob — the stand-in
// for the slice's ticket realm.
type appDataVerifier struct {
	appData []byte
}

func (v appDataVerifier) Verify(ticket string, now time.Time) (Identity, uint8, error) {
	return Identity{
		UserID: "u1", CharacterID: "c-ana", CharacterName: "Ana",
		ZoneID: "test", AppData: v.appData,
	}, 0, nil
}

// TestVerifiedAppDataReachesGameJoin runs the real auth→ready path and
// asserts the game receives the verifier's bytes at Join: the framework
// transports them untouched and interprets nothing.
func TestVerifiedAppDataReachesGameJoin(t *testing.T) {
	l := &orderLog{}
	tx := newFakeTransport(l)
	g := newFakeGame(l)
	a := NewActor(Config{
		ZoneID: "appdata", Verifier: appDataVerifier{appData: []byte{0x02}},
	}, g, tx)

	from := transport.UDPAddr{A: &net.UDPAddr{IP: net.IPv4(10, 0, 0, 7), Port: 4000}}
	payload, err := protocol.EncodeAuth(protocol.Header{
		Magic: protocol.Magic, Version: protocol.Version, Type: protocol.MsgAuth,
	}, protocol.Auth{Ticket: []byte("dev:Ana"), ClientNonce: 1})
	if err != nil {
		t.Fatal(err)
	}
	a.handleAuth(ControlMessage{Kind: CtrlAuth, From: from, Payload: payload}, 10)

	var sid uint64
	for id := range a.sessions {
		sid = id
	}
	if sid == 0 {
		t.Fatal("no session after auth")
	}
	a.handleReady(sid, 11)

	g.mu.Lock()
	got := append([]byte(nil), g.lastJoin.AppData...)
	g.mu.Unlock()
	if string(got) != string([]byte{0x02}) {
		t.Fatalf("Join AppData = %v, want [2] (the verifier's verified bytes)", got)
	}
}

// TestIdentityAppDataOverLimitIsRejected pins the framework-side bound: the
// blob is optional AND length-capped, so a runaway verifier cannot inflate
// a session's identity without limit.
func TestIdentityAppDataOverLimitIsRejected(t *testing.T) {
	l := &orderLog{}
	tx := newFakeTransport(l)
	g := newFakeGame(l)
	a := NewActor(Config{
		ZoneID: "appdata",
		Verifier: appDataVerifier{
			appData: make([]byte, MaxIdentityAppData+1),
		},
	}, g, tx)

	from := transport.UDPAddr{A: &net.UDPAddr{IP: net.IPv4(10, 0, 0, 8), Port: 4000}}
	payload, err := protocol.EncodeAuth(protocol.Header{
		Magic: protocol.Magic, Version: protocol.Version, Type: protocol.MsgAuth,
	}, protocol.Auth{Ticket: []byte("dev:Ana"), ClientNonce: 1})
	if err != nil {
		t.Fatal(err)
	}
	a.handleAuth(ControlMessage{Kind: CtrlAuth, From: from, Payload: payload}, 10)

	if len(a.sessions) != 0 {
		t.Fatalf("over-limit identity created %d sessions, want 0", len(a.sessions))
	}
	rep := a.Metrics().Snapshot(time.Second)
	if rep.AuthAccepted != 0 || rep.AuthRejected != 1 {
		t.Fatalf("metrics accepted=%d rejected=%d, want 0/1",
			rep.AuthAccepted, rep.AuthRejected)
	}
	var reject *protocol.Reject
	tx.mu.Lock()
	for _, raw := range tx.raw {
		if hdr, err := protocol.DecodeHeader(raw); err == nil && hdr.Type == protocol.MsgReject {
			if _, r, err := protocol.DecodeReject(raw); err == nil {
				reject = &r
			}
		}
	}
	tx.mu.Unlock()
	if reject == nil || reject.Code != protocol.RejectBadTicket {
		t.Fatalf("reject = %+v, want code %d", reject, protocol.RejectBadTicket)
	}
}
