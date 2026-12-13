package integration

import (
	"context"
	"io"
	"net/http"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/ai-ecoverse/slicc-cli/internal/browser"
	capcdp "github.com/ai-ecoverse/slicc-cli/internal/caps/cdp"
	"github.com/ai-ecoverse/slicc-cli/internal/policy"
)

type defaultPortCDP struct {
	mu    sync.Mutex
	hosts []string
	ws    string
}

func (f *defaultPortCDP) RoundTrip(req *http.Request) (*http.Response, error) {
	f.mu.Lock()
	f.hosts = append(f.hosts, req.URL.Host)
	f.mu.Unlock()
	body := "[]"
	if strings.HasSuffix(req.URL.Path, "/json/version") {
		body = `{"Browser":"Chrome/150.0.0.0","User-Agent":"Mozilla/5.0 Chrome/150.0.0.0","webSocketDebuggerUrl":"` + f.ws + `"}`
	}
	return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
}

func TestCDPURLWithASchemeUsesItsDefaultPort(t *testing.T) {
	for raw, want := range map[string][2]string{
		"wss://127.0.0.1/devtools/browser/x": {"https://127.0.0.1:443", "/devtools/browser/x"},
		"ws://127.0.0.1/devtools/browser/x":  {"http://127.0.0.1:80", "/devtools/browser/x"},
		"https://127.0.0.1":                  {"https://127.0.0.1:443", ""},
		"http://cdp.example.test/token/json": {"http://cdp.example.test:80/token", ""},
		"ws://[::1]/devtools/browser/y":      {"http://[::1]:80", "/devtools/browser/y"},
		"http://127.0.0.1:9222":              {"http://127.0.0.1:9222", ""},
		"127.0.0.1:9222":                     {"http://127.0.0.1:9222", ""},
		"9222":                               {"http://127.0.0.1:9222", ""},
	} {
		base, ws, err := browser.NormalizeCDPURL(raw)
		if err != nil || base != want[0] || ws != want[1] {
			t.Errorf("%s: base %q, ws %q, err %v; want %q, %q", raw, base, ws, err, want[0], want[1])
		}
	}
	for _, raw := range []string{"127.0.0.1", "localhost", "cdp.example.test"} {
		if base, _, err := browser.NormalizeCDPURL(raw); err == nil || !strings.Contains(err.Error(), "no port") {
			t.Errorf("%s without a scheme: base %q, err %v; want no port", raw, base, err)
		}
	}
	if key := browser.EndpointKey("wss://localhost/devtools/browser/x"); key != "127.0.0.1:443" {
		t.Errorf("endpoint key %q", key)
	}
}

func TestCDPURLDefaultPortIsDeniedToNet(t *testing.T) {
	for _, c := range []struct{ raw, ws, host string }{
		{"wss://203.0.113.7/devtools/browser/x", "wss://203.0.113.7/devtools/browser/x", "203.0.113.7:443"},
		{"https://203.0.113.8", "wss://203.0.113.8/devtools/browser/y", "203.0.113.8:443"},
		{"http://203.0.113.9", "ws://203.0.113.9/devtools/browser/z", "203.0.113.9:80"},
	} {
		f := &defaultPortCDP{ws: c.ws}
		ep, err := browser.ProbeEndpoint(context.Background(), c.raw, browser.Options{NoProbe: true, Transport: f})
		if err != nil {
			t.Fatalf("%s: %v", c.raw, err)
		}
		if len(f.hosts) == 0 || slices.ContainsFunc(f.hosts, func(h string) bool { return h != c.host }) {
			t.Fatalf("%s: asked %v, want only %s", c.raw, f.hosts, c.host)
		}
		hostports, err := capcdp.HostPorts(c.raw, ep)
		if err != nil || !slices.Contains(hostports, c.host) {
			t.Fatalf("%s: hostports %v, err %v; want %s", c.raw, hostports, err, c.host)
		}
		ap := netip.MustParseAddrPort(c.host)
		allow, err := policy.ParseRules([]string{ap.Addr().String() + "/32"})
		if err != nil {
			t.Fatal(err)
		}
		pol := policy.Remote().With(allow, nil)
		if err := pol.Check(ap.Addr(), ap.Port()); err != nil {
			t.Fatalf("%s before the browser is listed: %v", c.host, err)
		}
		if err := pol.ProtectBrowser(context.Background(), "b1", hostports, nil); err != nil {
			t.Fatalf("%s: %v", c.raw, err)
		}
		if err := pol.Check(ap.Addr(), ap.Port()); err == nil || !strings.Contains(err.Error(), "a cdp browser endpoint") {
			t.Fatalf("%s after the browser is listed: %v", c.host, err)
		}
	}
	for _, ws := range []string{"ftp://203.0.113.7/devtools/browser/x", "ws:///devtools/browser/x"} {
		ep := browser.Endpoint{CDP: "https://203.0.113.7:443", WebSocketURL: ws}
		if hostports, err := capcdp.HostPorts("https://203.0.113.7", ep); err == nil {
			t.Errorf("%s: hostports %v, want an error", ws, hostports)
		}
	}
}

func TestCDPURLDefaultPortIsAGivenDebuggingPort(t *testing.T) {
	d := newDebugPorts(t)
	for raw, port := range map[string]string{
		"https://127.0.0.1":                 "443",
		"ws://127.0.0.1/devtools/browser/x": "80",
	} {
		_, errOut, code := runWithEnv(t, d.env(os.Environ()), "attach", "--signal", "stdio", "--no-kernel", "--no-jerk", "--cdp-extra", raw, "--expose-debug-port", port)
		if want := "--expose-debug-port " + port + ": slicc drives that browser"; code != 1 || !strings.Contains(errOut, want) {
			t.Errorf("%s: code %d, stderr %q; want %q", raw, code, errOut, want)
		}
	}
	_, errOut, code := runWithEnv(t, d.env(os.Environ()), "attach", "--signal", "stdio", "--no-kernel", "--no-jerk", "--cdp-extra", "127.0.0.1")
	if code != 1 || !strings.Contains(errOut, "no port") {
		t.Errorf("a bare host: code %d, stderr %q", code, errOut)
	}
}

func TestBrowsersTakesASchemeURLWithoutAPort(t *testing.T) {
	h := newFakeHome(t)
	r, errOut := browsersJSON(t, h.env, "--cdp", "wss://127.0.0.1/devtools/browser/x")
	if strings.Contains(errOut, "no port") {
		t.Fatalf("stderr %q", errOut)
	}
	listed := slices.ContainsFunc(r.Entries, func(e browser.Entry) bool { return e.ID == "cdp:127.0.0.1:443" })
	if !listed && !strings.Contains(errOut, "127.0.0.1:443") {
		t.Fatalf("neither listed nor reported on stderr: %q", errOut)
	}
	_, errOut = browsersJSON(t, h.env, "--cdp", "localhost")
	if !strings.Contains(errOut, "no port") {
		t.Fatalf("a bare host: stderr %q", errOut)
	}
}
