package cdp

import (
	"net/http"
	"net/url"
	"strings"
	"time"
)

var endpointTransport = newEndpointTransport()

func newEndpointTransport() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil
	t.DisableCompression = true
	return t
}

func EndpointClient(rt http.RoundTripper, timeout time.Duration) *http.Client {
	if rt == nil {
		rt = endpointTransport
	}
	return &http.Client{
		Timeout:       timeout,
		Transport:     rt,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

var endpointClient = EndpointClient(nil, 0)

var publicRoutes = []string{"/json/version", "/json/list"}

func EndpointPath(p string) string {
	p = strings.TrimRight(p, "/")
	for _, route := range []string{"/json/version", "/json/list", "/json"} {
		if strings.HasSuffix(p, route) {
			return strings.TrimSuffix(p, route)
		}
	}
	return p
}

func Redact(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "the debugging address"
	}
	out := u.Scheme + "://" + u.Host
	if path := strings.TrimRight(u.Path, "/"); path != "" {
		for _, route := range publicRoutes {
			if strings.HasSuffix(path, route) {
				return out + route
			}
		}
		return out + "/…"
	}
	return out
}

func RedactError(err error, raw string) error {
	if err == nil {
		return nil
	}
	text := RedactText(err.Error(), raw)
	if text == err.Error() {
		return err
	}
	return &redactedError{text: text, err: err}
}

func RedactText(text, raw string) string {
	if raw == "" {
		return text
	}
	secrets := querySecrets(raw)
	u, perr := url.Parse(raw)
	if perr != nil {
		if len(secrets) == 0 {
			return text
		}
		return replaceSecrets(strings.ReplaceAll(text, raw, Redact(raw)), secrets)
	}
	shown := Redact(raw)
	text = strings.ReplaceAll(text, raw, shown)
	if s := u.String(); s != raw {
		text = strings.ReplaceAll(text, s, shown)
	}
	if strings.Trim(u.Path, "/") != "" {
		path := shown
		if origin := u.Scheme + "://" + u.Host; u.Host != "" && strings.HasPrefix(shown, origin) {
			path = strings.TrimPrefix(shown, origin)
		}
		text = strings.ReplaceAll(text, u.EscapedPath(), path)
	}
	return replaceSecrets(text, secrets)
}

func replaceSecrets(text string, secrets []string) string {
	for _, s := range secrets {
		shown := "…"
		if strings.HasPrefix(s, "?") {
			shown = "?…"
		}
		text = strings.ReplaceAll(text, s, shown)
	}
	return text
}

func querySecrets(raw string) []string {
	q := Query(raw)
	if q == "" {
		return nil
	}
	out := []string{"?" + q, q}
	if u, err := url.QueryUnescape(q); err == nil && u != q {
		out = append(out, u)
	}
	for _, part := range strings.Split(q, "&") {
		_, v, _ := strings.Cut(part, "=")
		if len(v) >= minSecret {
			out = append(out, v)
		}
		if u, err := url.QueryUnescape(v); err == nil && u != v && len(u) >= minSecret {
			out = append(out, u)
		}
	}
	return out
}

const minSecret = 4

func Query(raw string) string {
	raw, _, _ = strings.Cut(raw, "#")
	_, q, _ := strings.Cut(raw, "?")
	return q
}

func StripQuery(raw string) string {
	if i := strings.IndexAny(raw, "?#"); i >= 0 {
		return raw[:i]
	}
	return raw
}

func WithQuery(raw, query string) string {
	if query == "" {
		return raw
	}
	have := Query(raw)
	head := StripQuery(raw)
	if have == "" {
		return head + "?" + query
	}
	keys := map[string]bool{}
	for _, part := range strings.Split(have, "&") {
		keys[queryKey(part)] = true
	}
	for _, part := range strings.Split(query, "&") {
		if part != "" && !keys[queryKey(part)] {
			have += "&" + part
		}
	}
	return head + "?" + have
}

func queryKey(part string) string {
	k, _, _ := strings.Cut(part, "=")
	if u, err := url.QueryUnescape(k); err == nil {
		return u
	}
	return k
}

type redactedError struct {
	text string
	err  error
}

func (e *redactedError) Error() string { return e.text }

func (e *redactedError) Unwrap() error { return e.err }
