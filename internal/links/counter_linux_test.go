package links

import (
	"io"
	"net"
	"net/netip"
	"os"
	"testing"
)

// TestCounterInTheKernel counts connections over the loopback interface,
// where every address of 127.0.0.0/8 works. It needs root.
func TestCounterInTheKernel(t *testing.T) {
	if os.Getenv("DOKFORGE_ROOT_TESTS") != "1" {
		t.Skip("set DOKFORGE_ROOT_TESTS=1, as root, to run")
	}
	c, err := NewCounter(netip.MustParsePrefix("127.66.0.0/16"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	const conns, up, down = 5, 1000, 300_000
	serve := func(addr string) net.Listener {
		l, err := net.Listen("tcp4", addr+":0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { l.Close() })
		go func() {
			for {
				conn, err := l.Accept()
				if err != nil {
					return
				}
				go func() {
					defer conn.Close()
					_, _ = io.CopyN(io.Discard, conn, up)
					_, _ = conn.Write(make([]byte, down))
				}()
			}
		}()
		return l
	}
	call := func(from string, l net.Listener) {
		d := net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP(from)}}
		conn, err := d.Dial("tcp4", l.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		_, _ = conn.Write(make([]byte, up))
		if n, err := io.Copy(io.Discard, conn); err != nil || n != down {
			t.Fatalf("read %d bytes, %v", n, err)
		}
	}
	db, outside := serve("127.66.0.2"), serve("127.77.0.2")
	for range conns {
		call("127.66.0.1", db)
		call("127.66.0.1", outside)
	}
	got, err := c.Take()
	if err != nil {
		t.Fatal(err)
	}
	web := netip.MustParseAddr("127.66.0.1")
	peer := netip.MustParseAddr("127.66.0.2")
	sent, back := got[Pair{web, peer}], got[Pair{peer, web}]
	if len(got) != 2 {
		t.Errorf("pairs %v: only addresses in the mesh count", got)
	}
	// Headers come on top.
	if sent.Opened != conns || sent.Bytes < conns*up || sent.Bytes > conns*up+100_000 {
		t.Errorf("sent %+v", sent)
	}
	if back.Opened != 0 || back.Bytes < conns*down || back.Bytes > conns*down*11/10 {
		t.Errorf("came back %+v", back)
	}
}
