package transport

import (
	"bytes"
	"net"
	"testing"
	"time"
)

// stringAddr is a non-UDP Addr for the reject path.
type stringAddr string

func (s stringAddr) String() string { return string(s) }

// readWithDeadline reads one datagram without risking a hung test.
func readWithDeadline(t *testing.T, u *UDP) Datagram {
	t.Helper()
	_ = u.conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	d, err := u.ReadDatagram()
	if err != nil {
		t.Fatalf("ReadDatagram: %v", err)
	}
	return d
}

// TestUDPSendReceiveAndStats: two sockets exchange datagrams and both sides
// accumulate byte/packet counters.
func TestUDPSendReceiveAndStats(t *testing.T) {
	server, err := ListenUDP("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	client, err := ListenUDP("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })

	payload := []byte("hello-tickfire")
	if err := client.Send(UDPAddr{A: server.LocalAddr()}, payload); err != nil {
		t.Fatalf("Send: %v", err)
	}
	d := readWithDeadline(t, server)
	if d.From.String() != client.LocalAddr().String() {
		t.Fatalf("from = %s, want %s", d.From, client.LocalAddr())
	}
	if !bytes.Equal(d.Data, payload) {
		t.Fatalf("data = %q, want %q", d.Data, payload)
	}
	if d.At.IsZero() {
		t.Fatal("receive timestamp not set")
	}
	if st := server.Stats(); st.BytesIn != uint64(len(payload)) || st.PacketsIn != 1 {
		t.Fatalf("server stats = %+v, want 1 packet / %d bytes in", st, len(payload))
	}
	if st := client.Stats(); st.BytesOut != uint64(len(payload)) || st.PacketsOut != 1 {
		t.Fatalf("client stats = %+v, want 1 packet / %d bytes out", st, len(payload))
	}

	// Reply in the other direction.
	if err := server.Send(d.From, []byte("pong!")); err != nil {
		t.Fatalf("reply Send: %v", err)
	}
	_ = client.conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	back, err := client.ReadDatagram()
	if err != nil {
		t.Fatalf("client ReadDatagram: %v", err)
	}
	if string(back.Data) != "pong!" {
		t.Fatalf("reply = %q", back.Data)
	}
	if st := client.Stats(); st.BytesIn != 5 || st.PacketsIn != 1 {
		t.Fatalf("client stats after reply = %+v", st)
	}
	if st := server.Stats(); st.BytesOut != 5 || st.PacketsOut != 1 {
		t.Fatalf("server stats after reply = %+v", st)
	}
}

// TestUDPCloseWakesBlockedReader: Close interrupts a blocked ReadDatagram
// with ErrClosed within the deadline, is idempotent, and closes Send too.
func TestUDPCloseWakesBlockedReader(t *testing.T) {
	u, err := ListenUDP("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	blocked := make(chan error, 1)
	go func() {
		_, err := u.ReadDatagram()
		blocked <- err
	}()
	time.Sleep(20 * time.Millisecond) // let the read block in the syscall

	if err := u.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	select {
	case err := <-blocked:
		if err != ErrClosed {
			t.Fatalf("blocked read returned %v, want ErrClosed", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Close did not wake the blocked reader")
	}
	if err := u.Close(); err != nil {
		t.Fatalf("second Close = %v, want nil", err)
	}
	to := UDPAddr{A: &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1}}
	if err := u.Send(to, []byte("x")); err != ErrClosed {
		t.Fatalf("Send after Close = %v, want ErrClosed", err)
	}
}

// TestUDPSendRejectsBadAddress: a non-UDP Addr fails the send and bumps the
// SendErrors counter instead of panicking.
func TestUDPSendRejectsBadAddress(t *testing.T) {
	u, err := ListenUDP("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = u.Close() })
	if err := u.Send(stringAddr("not-a-udp-addr"), []byte("x")); err == nil {
		t.Fatal("Send with a non-UDP addr must fail")
	}
	if st := u.Stats(); st.SendErrors != 1 {
		t.Fatalf("SendErrors = %d, want 1", st.SendErrors)
	}
}
