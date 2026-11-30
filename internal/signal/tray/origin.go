package tray

import (
	"errors"
	"net/url"
	"strings"
)

var ErrHubCapability = errors.New("the hub sent an address that is not on its own origin")

func SameHub(hub, raw string, websocket bool) (*url.URL, error) {
	h, err := url.Parse(hub)
	if err != nil || h.Host == "" || h.Scheme != "https" && h.Scheme != "http" {
		return nil, ErrHubCapability
	}
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.User != nil || u.Fragment != "" || u.RawFragment != "" || strings.Contains(raw, "#") || u.Host == "" || strings.HasSuffix(u.Host, ":") {
		return nil, ErrHubCapability
	}
	m, ok := mappedScheme(u, websocket)
	if !ok || !plainHost(m.Hostname()) || !sameOrigin(h, m) || hubKey(h) != hubKey(m) {
		return nil, ErrHubCapability
	}
	return u, nil
}

func mappedScheme(u *url.URL, websocket bool) (*url.URL, bool) {
	m := *u
	switch {
	case websocket && u.Scheme == "wss":
		m.Scheme = "https"
	case websocket && u.Scheme == "ws":
		m.Scheme = "http"
	case !websocket && (u.Scheme == "https" || u.Scheme == "http"):
	default:
		return nil, false
	}
	return &m, true
}

func plainHost(host string) bool {
	return host != "" && host == strings.ToLower(host) && !strings.HasSuffix(host, ".") && !strings.Contains(host, "%") && asciiHost(host)
}

func hubKey(u *url.URL) string {
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Hostname()) + ":" + effectivePort(u)
}

func asciiHost(host string) bool {
	for i := 0; i < len(host); i++ {
		if host[i] < 0x21 || host[i] > 0x7e {
			return false
		}
	}
	return true
}
