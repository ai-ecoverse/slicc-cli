package integration

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
)

type portBook struct {
	mu    sync.Mutex
	ports map[int]bool
}

func (b *portBook) add(port int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.ports == nil {
		b.ports = map[int]bool{}
	}
	b.ports[port] = true
}

func (b *portBook) has(port int) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.ports[port]
}

var debugBook, upstreamBook = portsFrom(9222, 9229), &portBook{}

func portsFrom(first, last int) *portBook {
	b := &portBook{}
	for p := first; p <= last; p++ {
		b.add(p)
	}
	return b
}

func releasedPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func debugPort(t *testing.T) int {
	t.Helper()
	for try := 0; try < 50; try++ {
		if port := releasedPort(t); !upstreamBook.has(port) {
			debugBook.add(port)
			return port
		}
	}
	t.Fatal("no free port clear of the upstreams")
	return 0
}

func upstreamListener(t *testing.T, offered int) net.Listener {
	t.Helper()
	for try := 0; try < 50; try++ {
		ln, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(offered))
		offered = 0
		if err != nil {
			continue
		}
		if port := ln.Addr().(*net.TCPAddr).Port; !debugBook.has(port) {
			upstreamBook.add(port)
			return ln
		}
		_ = ln.Close()
	}
	t.Fatal("no upstream port clear of the debugging ports")
	return nil
}

func upstreamUDP(t *testing.T, network, host string, offered int) *net.UDPConn {
	t.Helper()
	for try := 0; try < 50; try++ {
		c, ok := udpListen(t, network, net.JoinHostPort(host, strconv.Itoa(offered)))
		offered = 0
		if !ok {
			continue
		}
		port := c.LocalAddr().(*net.UDPAddr).Port
		if !debugBook.has(port) {
			if twin, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(port)); err == nil {
				t.Cleanup(func() { _ = twin.Close() })
				upstreamBook.add(port)
				return c
			}
		}
		_ = c.Close()
	}
	t.Fatalf("no %s upstream port on %s clear of the debugging ports", network, host)
	return nil
}

func upstreamHTTP(t *testing.T, h http.Handler, offered int) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(h)
	_ = srv.Listener.Close()
	srv.Listener = upstreamListener(t, offered)
	srv.Start()
	t.Cleanup(srv.Close)
	return srv
}
