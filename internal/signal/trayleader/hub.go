package trayleader

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/signal/tray"
)

const (
	Runtime         = "slicc-lease-job/1"
	FollowerRuntime = "slicc-link/1"
	maxBody         = 64 << 10
)

var (
	ErrHub       = errors.New("trayleader: the hub refused or sent something unexpected")
	ErrOrigin    = errors.New("trayleader: the hub sent an address on another origin")
	ErrClaim     = errors.New("trayleader: the hub did not make this launcher the tray leader")
	ErrConnected = errors.New("trayleader: the hub did not confirm the leader connection")
)

var (
	trayIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
	tokenPattern  = regexp.MustCompile(`^([A-Za-z0-9_-]{1,128})\.[A-Za-z0-9_-]{8,256}$`)
	keyPattern    = regexp.MustCompile(`^[\x21-\x7e]{1,512}$`)
)

var setupBound = 20 * time.Second

func canonicalHub(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	bad := err != nil || u.Opaque != "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Path != "" || u.RawPath != ""
	if bad {
		return nil, fmt.Errorf("trayleader: %q is not a hub origin", raw)
	}
	host := u.Hostname()
	switch {
	case u.Scheme == "https":
	case u.Scheme == "http" && loopback(host):
	default:
		return nil, fmt.Errorf("trayleader: %q is not an https origin (http only on a loopback host)", raw)
	}
	if host == "" || host != strings.ToLower(host) || strings.HasSuffix(host, ".") || strings.Contains(host, "%") || !canonicalPort(u) || u.String() != raw {
		return nil, fmt.Errorf("trayleader: %q is not a canonical hub origin", raw)
	}
	return u, nil
}

func canonicalPort(u *url.URL) bool {
	p := u.Port()
	if p == "" {
		return true
	}
	n, err := strconv.Atoi(p)
	defaultPort := u.Scheme == "https" && n == 443 || u.Scheme == "http" && n == 80
	return err == nil && n >= 1 && n <= 65535 && strconv.Itoa(n) == p && !defaultPort
}

func loopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func refuseRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

func hubClient(base *http.Client) *http.Client {
	c := &http.Client{CheckRedirect: refuseRedirect, Timeout: setupBound}
	if base != nil && base.Transport != nil {
		c.Transport = base.Transport
	} else {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		tr.Proxy = nil
		c.Transport = tr
	}
	return c
}

func postJSON(ctx context.Context, c *http.Client, target string, body any, want int, out any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(raw))
	if err != nil {
		return ErrHub
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	res, err := c.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %s", ErrHub, scrubErr(err))
	}
	defer func() { _ = res.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(res.Body, maxBody+1))
	if err != nil || len(data) > maxBody {
		return fmt.Errorf("%w: unreadable response", ErrHub)
	}
	if res.StatusCode != want {
		return fmt.Errorf("%w: status %d", ErrHub, res.StatusCode)
	}
	if !strings.HasPrefix(res.Header.Get("Content-Type"), "application/json") {
		return fmt.Errorf("%w: not JSON", ErrHub)
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("%w: malformed JSON", ErrHub)
	}
	return nil
}

func scrubErr(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Op + " failed: " + ue.Err.Error()
	}
	return err.Error()
}

type capability struct {
	Token string `json:"token"`
	URL   string `json:"url"`
}

type createReply struct {
	TrayID       string                     `json:"trayId"`
	Capabilities map[string]json.RawMessage `json:"capabilities"`
}

type created struct {
	trayID     string
	join       string
	controller *url.URL
}

func createTray(ctx context.Context, c *http.Client, hub *url.URL) (*created, error) {
	var r createReply
	if err := postJSON(ctx, c, hub.String()+"/tray", map[string]any{}, http.StatusCreated, &r); err != nil {
		return nil, err
	}
	if !trayIDPattern.MatchString(r.TrayID) || len(r.Capabilities) == 0 {
		return nil, fmt.Errorf("%w: no tray", ErrHub)
	}
	caps := map[string]capability{}
	for name, raw := range r.Capabilities {
		var cp capability
		if json.Unmarshal(raw, &cp) != nil || cp.URL == "" {
			return nil, fmt.Errorf("%w: capability %q has no address", ErrHub, name)
		}
		if _, err := tray.SameHub(hub.String(), cp.URL, false); err != nil {
			return nil, ErrOrigin
		}
		caps[name] = cp
	}
	out := &created{trayID: r.TrayID}
	join, ok := caps["join"]
	if !ok || !capabilityToken(join.Token, r.TrayID) {
		return nil, fmt.Errorf("%w: no join capability", ErrHub)
	}
	ju, err := tray.ParseJoinURL(join.URL)
	if err != nil || tray.JoinToken(ju) != join.Token || ju.EscapedPath() != "/join/"+join.Token || ju.RawQuery != "" {
		return nil, fmt.Errorf("%w: the join capability does not match its token", ErrHub)
	}
	ctrl, ok := caps["controller"]
	if !ok || !capabilityToken(ctrl.Token, r.TrayID) {
		return nil, fmt.Errorf("%w: no controller capability", ErrHub)
	}
	cu, err := url.Parse(ctrl.URL)
	if err != nil || cu.EscapedPath() != "/controller/"+ctrl.Token || cu.RawQuery != "" || cu.ForceQuery {
		return nil, fmt.Errorf("%w: the controller capability does not match its token", ErrHub)
	}
	out.join, out.controller = join.URL, cu
	return out, nil
}

func capabilityToken(token, trayID string) bool {
	m := tokenPattern.FindStringSubmatch(token)
	return m != nil && m[1] == trayID
}

type claimReply struct {
	TrayID       string `json:"trayId"`
	ControllerID string `json:"controllerId"`
	Role         string `json:"role"`
	LeaderKey    string `json:"leaderKey"`
	Websocket    *struct {
		URL string `json:"url"`
	} `json:"websocket"`
}

func newControllerID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func claim(ctx context.Context, c *http.Client, hub *url.URL, t *created, controllerID string) (*url.URL, error) {
	var r claimReply
	if err := postJSON(ctx, c, t.controller.String(), map[string]string{"controllerId": controllerID, "runtime": Runtime}, http.StatusOK, &r); err != nil {
		if errors.Is(err, ErrHub) {
			return nil, fmt.Errorf("%w (%v)", ErrClaim, err)
		}
		return nil, err
	}
	if r.TrayID != t.trayID || r.ControllerID != controllerID || r.Role != "leader" || !keyPattern.MatchString(r.LeaderKey) || r.Websocket == nil {
		return nil, ErrClaim
	}
	ws, err := tray.SameHub(hub.String(), r.Websocket.URL, true)
	if err != nil {
		return nil, ErrOrigin
	}
	q, err := url.ParseQuery(ws.RawQuery)
	if err != nil || ws.EscapedPath() != t.controller.EscapedPath() || len(q) != 2 || len(q["controllerId"]) != 1 || len(q["leaderKey"]) != 1 || q.Get("controllerId") != controllerID || q.Get("leaderKey") != r.LeaderKey {
		return nil, fmt.Errorf("%w: the leader socket is not this controller's", ErrClaim)
	}
	return ws, nil
}
