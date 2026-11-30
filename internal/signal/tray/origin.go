package tray

import (
	"errors"
	"net/netip"
	"net/url"
	"strconv"
	"strings"

	"golang.org/x/net/idna"
)

var ErrHubCapability = errors.New("the hub sent an address that is not on its own origin")
var ErrTypedOrigin = errors.New("expected the hub's https origin (http only on loopback), without a path, query, fragment or user name")

type Origin struct {
	scheme, authority string
}

func ParseOrigin(raw string) (Origin, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Path != "" || strings.ContainsAny(raw, "?#") || u.String() != raw {
		return Origin{}, ErrTypedOrigin
	}
	o, ok := originOf(u, false)
	if !ok {
		return Origin{}, ErrTypedOrigin
	}
	return o, nil
}

func (o Origin) String() string { return o.scheme + "://" + o.authority }

func (o Origin) Capability(raw string, socket bool) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || strings.Contains(raw, "#") {
		return nil, ErrHubCapability
	}
	other, ok := originOf(u, socket)
	if !ok || other != o {
		return nil, ErrHubCapability
	}
	return u, nil
}

func originOf(u *url.URL, socket bool) (Origin, bool) {
	scheme := u.Scheme
	if socket {
		switch scheme {
		case "ws":
			scheme = "http"
		case "wss":
			scheme = "https"
		default:
			return Origin{}, false
		}
	}
	host, port := u.Hostname(), u.Port()
	if u.Opaque != "" || u.User != nil || host == "" || host != strings.ToLower(host) || strings.HasSuffix(host, ".") || strings.Contains(host, "%") || strings.HasSuffix(u.Host, ":") {
		return Origin{}, false
	}
	ip, err := netip.ParseAddr(host)
	if scheme != "https" && (scheme != "http" || host != "localhost" && !ip.IsLoopback()) {
		return Origin{}, false
	}
	switch {
	case err == nil && ip.Is6():
		if !strings.HasPrefix(u.Host, "[") {
			return Origin{}, false
		}
		host = "[" + ip.String() + "]"
	case strings.HasPrefix(u.Host, "["):
		return Origin{}, false
	case err != nil && !validDNSName(host):
		return Origin{}, false
	}
	suffix, ok := portSuffix(scheme, port)
	if !ok {
		return Origin{}, false
	}
	return Origin{scheme, host + suffix}, true
}

func portSuffix(scheme, port string) (string, bool) {
	if port == "" {
		return "", true
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
		return "", false
	}
	if scheme == "https" && n == 443 || scheme == "http" && n == 80 {
		return "", true
	}
	return ":" + port, true
}

func validDNSName(host string) bool {
	a, err := idna.Lookup.ToASCII(host)
	if err != nil || a != host || len(host) > 253 {
		return false
	}
	for label := range strings.SplitSeq(host, ".") {
		if len(label) == 0 || len(label) > 63 {
			return false
		}
	}
	return true
}
