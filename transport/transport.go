// Package transport abstracts the datagram transport used by a zone.
//
// The first implementation wraps a plain UDP socket (net.PacketConn). The
// interface exists so tests can run the simulation without real sockets and so
// a different transport can be swapped in without touching zone code.
package transport

import (
	"errors"
	"net"
	"sync/atomic"
	"time"
)

// Addr identifies a remote peer. It is an opaque, comparable handle the zone
// uses to route and reply; the UDP implementation wraps a UDP address string.
type Addr interface {
	String() string
}

// UDPAddr adapts *net.UDPAddr to Addr.
type UDPAddr struct {
	A *net.UDPAddr
}

func (u UDPAddr) String() string {
	if u.A == nil {
		return "<nil>"
	}
	return u.A.String()
}

// Datagram is one received packet with its source.
type Datagram struct {
	From Addr
	Data []byte
	At   time.Time
}

// Transport is the minimal datagram service a zone needs.
type Transport interface {
	// ReadDatagram blocks until the next datagram or Close. Returns
	// ErrClosed after the transport is closed.
	ReadDatagram() (Datagram, error)
	// Send queues one datagram to addr. Implementations must not block the
	// caller for long; datagrams may be dropped when the peer is unreachable.
	Send(to Addr, data []byte) error
	// Close shuts the transport down; subsequent reads return ErrClosed.
	Close() error
	// Stats reports cumulative counters.
	Stats() Stats
}

// Stats are cumulative transport counters.
type Stats struct {
	BytesIn    uint64
	BytesOut   uint64
	PacketsIn  uint64
	PacketsOut uint64
	SendErrors uint64
}

// ErrClosed is returned by ReadDatagram after Close.
var ErrClosed = errors.New("transport: closed")

// UDP is a Transport over an unconnected UDP socket.
type UDP struct {
	conn   *net.UDPConn
	closed atomic.Bool

	bytesIn    atomic.Uint64
	bytesOut   atomic.Uint64
	packetsIn  atomic.Uint64
	packetsOut atomic.Uint64
	sendErrors atomic.Uint64
}

// ListenUDP binds a UDP socket on addr (for example "127.0.0.1:24700").
func ListenUDP(addr string) (*UDP, error) {
	ua, err := net.ResolveUDPAddr("udp", addr)
	if err != nil {
		return nil, err
	}
	conn, err := net.ListenUDP("udp", ua)
	if err != nil {
		return nil, err
	}
	// Keep the receive buffer generous so short bursts do not drop locally.
	_ = conn.SetReadBuffer(1 << 20)
	_ = conn.SetWriteBuffer(1 << 20)
	return &UDP{conn: conn}, nil
}

func (u *UDP) ReadDatagram() (Datagram, error) {
	buf := make([]byte, 2048)
	for {
		n, from, err := u.conn.ReadFromUDP(buf)
		if err != nil {
			if u.closed.Load() {
				return Datagram{}, ErrClosed
			}
			return Datagram{}, err
		}
		data := make([]byte, n)
		copy(data, buf[:n])
		u.bytesIn.Add(uint64(n))
		u.packetsIn.Add(1)
		return Datagram{From: UDPAddr{A: from}, Data: data, At: time.Now()}, nil
	}
}

func (u *UDP) Send(to Addr, data []byte) error {
	if u.closed.Load() {
		return ErrClosed
	}
	ua, ok := to.(UDPAddr)
	if !ok || ua.A == nil {
		u.sendErrors.Add(1)
		return errors.New("transport: not a UDP address")
	}
	n, err := u.conn.WriteToUDP(data, ua.A)
	if err != nil {
		u.sendErrors.Add(1)
		return err
	}
	u.bytesOut.Add(uint64(n))
	u.packetsOut.Add(1)
	return nil
}

func (u *UDP) Close() error {
	if u.closed.Swap(true) {
		return nil
	}
	return u.conn.Close()
}

// LocalAddr returns the bound socket address (useful with ephemeral ports).
func (u *UDP) LocalAddr() *net.UDPAddr {
	return u.conn.LocalAddr().(*net.UDPAddr)
}

func (u *UDP) Stats() Stats {
	return Stats{
		BytesIn:    u.bytesIn.Load(),
		BytesOut:   u.bytesOut.Load(),
		PacketsIn:  u.packetsIn.Load(),
		PacketsOut: u.packetsOut.Load(),
		SendErrors: u.sendErrors.Load(),
	}
}
