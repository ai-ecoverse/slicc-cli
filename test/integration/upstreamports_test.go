package integration

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
)

func upstreamListener(t *testing.T, offered int) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(offered))
	if err != nil {
		t.Fatal(err)
	}
	return ln
}

func upstreamUDP(t *testing.T, network, host string, offered int) *net.UDPConn {
	t.Helper()
	c, ok := udpListen(t, network, net.JoinHostPort(host, strconv.Itoa(offered)))
	if !ok {
		t.Fatalf("listen %s %s:%d failed", network, host, offered)
	}
	return c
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
