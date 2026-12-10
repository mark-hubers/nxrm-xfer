// Package fakesocks is a SOCKS5 proxy for tests that answers every CONNECT
// with one failure reply, the way an ssh -D tunnel does when its far end
// cannot get through. Only tests import it.
package fakesocks

import (
	"io"
	"net"
	"testing"
	"time"
)

// Replies a proxy can send, from RFC 1928 section 6, and NoReply, which is
// what an ssh -D tunnel does instead: it closes without answering.
const (
	HostUnreachable   byte = 0x04
	ConnectionRefused byte = 0x05
	NoReply           byte = 0xff
)

// Failing starts the proxy and returns its address. It stops when the test
// ends.
func Failing(t *testing.T, reply byte) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go refuse(c, reply)
		}
	}()
	return ln.Addr().String()
}

// refuse reads the greeting and the CONNECT request, then sends reply. A
// read that fails just drops the connection: the client sees that too.
func refuse(c net.Conn, reply byte) {
	defer func() { _ = c.Close() }()
	if err := c.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return
	}
	b := make([]byte, 256)
	// Greeting: VER NMETHODS METHODS. Answer "no authentication".
	if _, err := io.ReadFull(c, b[:2]); err != nil {
		return
	}
	if _, err := io.ReadFull(c, b[:b[1]]); err != nil {
		return
	}
	if _, err := c.Write([]byte{5, 0}); err != nil {
		return
	}
	// Request: VER CMD RSV ATYP, the address, then a 2-byte port.
	if _, err := io.ReadFull(c, b[:4]); err != nil {
		return
	}
	var n int
	switch b[3] {
	case 1:
		n = 4
	case 4:
		n = 16
	case 3:
		if _, err := io.ReadFull(c, b[:1]); err != nil {
			return
		}
		n = int(b[0])
	default:
		return
	}
	if _, err := io.ReadFull(c, b[:n+2]); err != nil || reply == NoReply {
		return
	}
	_, _ = c.Write([]byte{5, reply, 0, 1, 0, 0, 0, 0, 0, 0})
}
