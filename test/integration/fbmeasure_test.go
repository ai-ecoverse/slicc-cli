package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/cdp"
)

type fbmRec struct {
	Host, Path, Tag, Method, Cookie, Origin, Referer, Site, Mode, Dest string
}

type fbmLog struct {
	mu    sync.Mutex
	lines []string
	recs  []fbmRec
}

func (l *fbmLog) add(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func fbmServer(t *testing.T, log *fbmLog) (*httptest.Server, *httptest.Server) {
	t.Helper()
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, _ := strings.Cut(r.Host, ":")
		q := r.URL.Query()
		tag := q.Get("tag")
		if r.URL.Path != "/favicon.ico" {
			log.mu.Lock()
			log.recs = append(log.recs, fbmRec{host, r.URL.Path, tag, r.Method, r.Header.Get("Cookie"), r.Header.Get("Origin"), r.Header.Get("Referer"), r.Header.Get("Sec-Fetch-Site"), r.Header.Get("Sec-Fetch-Mode"), r.Header.Get("Sec-Fetch-Dest")})
			log.mu.Unlock()
		}
		if o := r.Header.Get("Origin"); o != "" {
			w.Header().Set("Access-Control-Allow-Origin", o)
			w.Header().Set("Access-Control-Allow-Credentials", "true")
		}
		w.Header().Set("Cross-Origin-Resource-Policy", "cross-origin")
		if strings.HasPrefix(host, "seven.") {
			w.Header().Set("Content-Type", "text/html")
			w.Header().Set("Cross-Origin-Embedder-Policy", "require-corp")
			w.Header().Set("Cross-Origin-Opener-Policy", "same-origin")
			_, _ = fmt.Fprint(w, `<!doctype html><body>seven`)
			return
		}
		switch r.URL.Path {
		case "/login":
			for _, c := range []string{
				"lax_host=1; Path=/; SameSite=Lax",
				"def_host=1; Path=/",
				"strict_host=1; Path=/; SameSite=Strict",
				"none_host=1; Path=/; SameSite=None; Secure",
				"none_dom=1; Path=/; Domain=other.test; SameSite=None; Secure",
				"lax_dom=1; Path=/; Domain=other.test; SameSite=Lax",
				"http_lax=1; Path=/; HttpOnly; SameSite=Lax",
				"sub_lax=1; Path=/sub; SameSite=Lax",
				"__Host-strict=1; Path=/; Secure; SameSite=Strict",
				"part=1; Path=/; SameSite=None; Secure; Partitioned",
			} {
				w.Header().Add("Set-Cookie", c)
			}
			w.Header().Set("Content-Type", "text/html")
			_, _ = fmt.Fprint(w, `<!doctype html><body><script>document.body.dataset.done='1'</script>`)
		case "/doc", "/nest":
			w.Header().Set("Content-Type", "text/html")
			w.Header().Set("Cross-Origin-Embedder-Policy", "credentialless")
			extra := ""
			if r.URL.Path == "/nest" {
				extra = `<iframe src="https://cdn.third.test` + fbmPort(r.Host) + `/nestee?tag=p-nestee"></iframe>`
			}
			_, _ = fmt.Fprintf(w, `<!doctype html><body><p id="t">%s</p>%s`, tag, extra)
		case "/nestee":
			w.Header().Set("Content-Type", "text/html")
			w.Header().Set("Cross-Origin-Embedder-Policy", "credentialless")
			_, _ = fmt.Fprint(w, `<!doctype html><body>nestee`)
		case "/redir":
			http.Redirect(w, r, q.Get("to"), http.StatusFound)
		case "/setc":
			for _, c := range []string{"sc_lax=1; Path=/; SameSite=Lax", "sc_def=1; Path=/", "sc_strict=1; Path=/; SameSite=Strict; HttpOnly", "sc_none=1; Path=/; SameSite=None; Secure"} {
				w.Header().Add("Set-Cookie", c)
			}
			w.Header().Set("Content-Type", "text/plain")
			_, _ = fmt.Fprint(w, "ok")
		default:
			w.Header().Set("Content-Type", "image/gif")
			_, _ = fmt.Fprint(w, gif)
		}
	})
	plain := httptest.NewServer(handler)
	t.Cleanup(plain.Close)
	secure := httptest.NewTLSServer(handler)
	t.Cleanup(secure.Close)
	return plain, secure
}

func fbmPort(host string) string {
	if i := strings.LastIndexByte(host, ':'); i >= 0 {
		return host[i:]
	}
	return ""
}

func TestFbMeasureCookies(t *testing.T) {
	if findChrome() == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("CI Chrome required")
		}
		t.Skip(harnessChromeNotice)
	}
	for _, blocked := range []bool{false, true} {
		t.Run(fmt.Sprintf("blocked=%t", blocked), func(t *testing.T) { fbmMeasure(t, blocked) })
	}
}

func fbmMeasure(t *testing.T, blocked bool) {
	log := &fbmLog{}
	plain, secure := fbmServer(t, log)
	port := plain.URL[strings.LastIndexByte(plain.URL, ':')+1:]
	tport := secure.URL[strings.LastIndexByte(secure.URL, ':')+1:]
	seven := "http://seven.protected.test:" + port
	framed := "https://frame.other.test:" + tport
	site := "https://cdn.other.test:" + tport
	cross := "https://cdn.third.test:" + tport
	flags := []string{"--site-per-process", "--ignore-certificate-errors", "--disable-features=LocalNetworkAccessChecks", "--unsafely-treat-insecure-origin-as-secure=" + seven, "--host-resolver-rules=MAP *.test 127.0.0.1"}
	if blocked {
		flags = append(flags, "--test-third-party-cookie-phaseout")
	}
	b := launchBrowserOn(t, 0, flags...)
	var ver map[string]any
	ctx0, c0 := context.WithTimeout(context.Background(), 10*time.Second)
	_ = b.client.Call(ctx0, "", "Browser.getVersion", nil, &ver)
	c0()
	log.add("version %v", ver["product"])

	login := b.openTarget(t, framed+"/login")
	login.waitFor("document.body?.dataset.done", 15*time.Second)

	seven2, err := cdp.Dial(context.Background(), b.endpoint)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = seven2.Close() })

	host := b.openTarget(t, seven+"/seven")
	host.waitFor("document.readyState === 'complete'", 15*time.Second)
	call := func(s *cdp.Session, method string, params any, out any) error {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return s.Call(ctx, method, params, out)
	}
	sessions := map[string]string{host.session.ID: "tab"}
	var smu sync.Mutex
	kind := func(id string) string {
		smu.Lock()
		defer smu.Unlock()
		return sessions[id]
	}
	sub := b.client.Subscribe()
	defer sub.Close()
	sevenSub := seven2.Subscribe()
	defer sevenSub.Close()
	go func() {
		for ev := range sub.Events() {
			k := kind(ev.SessionID)
			if k == "" {
				continue
			}
			switch ev.Method {
			case "Fetch.requestPaused":
				var p struct {
					RequestID           string         `json:"requestId"`
					FrameID             string         `json:"frameId"`
					ResourceType        string         `json:"resourceType"`
					NetworkID           string         `json:"networkId"`
					RedirectedRequestID string         `json:"redirectedRequestId"`
					ResponseStatusCode  int            `json:"responseStatusCode"`
					ResponseHeaders     []fbmHeader    `json:"responseHeaders"`
					Request             map[string]any `json:"request"`
				}
				_ = json.Unmarshal(ev.Params, &p)
				u, _ := p.Request["url"].(string)
				pu, _ := url.Parse(u)
				tag := ""
				if pu != nil {
					tag = pu.Query().Get("tag")
				}
				hdrs, _ := p.Request["headers"].(map[string]any)
				names := []string{}
				for n := range hdrs {
					names = append(names, n)
				}
				sort.Strings(names)
				if p.ResponseStatusCode != 0 {
					var sc []string
					for _, h := range p.ResponseHeaders {
						if strings.EqualFold(h.Name, "set-cookie") {
							sc = append(sc, h.Value)
						}
					}
					log.add("node-pause-response %s tag=%s type=%s status=%d frame=%s setcookie=%q", k, tag, p.ResourceType, p.ResponseStatusCode, p.FrameID, sc)
					go func() {
						s := &cdp.Session{Client: b.client, ID: ev.SessionID}
						_ = call(s, "Fetch.continueRequest", map[string]any{"requestId": p.RequestID}, nil)
					}()
					continue
				}
				log.add("node-pause-request %s tag=%s type=%s method=%v frame=%s net=%s redirFrom=%s cookie=%v origin=%v referer=%v headers=%v", k, tag, p.ResourceType, p.Request["method"], p.FrameID, p.NetworkID, p.RedirectedRequestID, hdrs["Cookie"], hdrs["Origin"], hdrs["Referer"], names)
				go func() {
					s := &cdp.Session{Client: b.client, ID: ev.SessionID}
					params := map[string]any{"requestId": p.RequestID}
					if strings.HasPrefix(tag, "o-") {
						list := []map[string]string{}
						for n, v := range hdrs {
							if strings.EqualFold(n, "cookie") || strings.EqualFold(n, "referer") {
								continue
							}
							list = append(list, map[string]string{"name": n, "value": fmt.Sprint(v)})
						}
						list = append(list, map[string]string{"name": "Cookie", "value": "inj_" + tag + "=1"})
						params["headers"] = list
					}
					if err := call(s, "Fetch.continueRequest", params, nil); err != nil {
						log.add("continue %s: %v", tag, err)
					}
				}()
			case "Page.frameRequestedNavigation", "Page.frameStartedNavigating", "Page.frameNavigated":
				log.add("node-event %s %s %s", k, ev.Method, trimJSON(ev.Params))
			case "Network.requestWillBeSent":
				var p map[string]any
				_ = json.Unmarshal(ev.Params, &p)
				req, _ := p["request"].(map[string]any)
				log.add("node-rwbs %s url=%v type=%v initiator=%s headers=%s", k, req["url"], p["type"], trimJSON(fbmJSON(p["initiator"])), trimJSON(fbmJSON(req["headers"])))
			}
		}
	}()
	sevenSessions := map[string]bool{}
	var s7mu sync.Mutex
	go func() {
		for ev := range sevenSub.Events() {
			s7mu.Lock()
			own := sevenSessions[ev.SessionID]
			s7mu.Unlock()
			if !own {
				continue
			}
			switch ev.Method {
			case "Fetch.requestPaused":
				var p struct {
					RequestID string         `json:"requestId"`
					Request   map[string]any `json:"request"`
				}
				_ = json.Unmarshal(ev.Params, &p)
				hdrs, _ := p.Request["headers"].(map[string]any)
				log.add("seven-pause url=%v cookie=%v", p.Request["url"], hdrs["Cookie"])
				go func() {
					ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
					defer cancel()
					_ = seven2.Call(ctx, ev.SessionID, "Fetch.continueRequest", map[string]any{"requestId": p.RequestID}, nil)
				}()
			case "Network.requestWillBeSent":
				var p map[string]any
				_ = json.Unmarshal(ev.Params, &p)
				req, _ := p["request"].(map[string]any)
				h, _ := req["headers"].(map[string]any)
				log.add("seven-rwbs url=%v cookie=%v", req["url"], h["Cookie"])
			case "Network.requestWillBeSentExtraInfo":
				var p map[string]any
				_ = json.Unmarshal(ev.Params, &p)
				h, _ := p["headers"].(map[string]any)
				var assoc []string
				list, _ := p["associatedCookies"].([]any)
				for _, a := range list {
					m, _ := a.(map[string]any)
					c, _ := m["cookie"].(map[string]any)
					assoc = append(assoc, fmt.Sprintf("%v=%v%v", c["name"], c["value"], m["blockedReasons"]))
				}
				log.add("seven-extra id=%v cookie=%v assoc=%v", p["requestId"], h["cookie"], assoc)
			case "Network.responseReceivedExtraInfo":
				var p map[string]any
				_ = json.Unmarshal(ev.Params, &p)
				h, _ := p["headers"].(map[string]any)
				log.add("seven-respextra id=%v set-cookie=%q blocked=%s", p["requestId"], h["set-cookie"], trimJSON(fbmJSON(p["blockedCookies"])))
			}
		}
	}()

	if err := call(host.session, "Page.enable", nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := call(host.session, "Fetch.enable", map[string]any{"patterns": []map[string]string{{"resourceType": "Document", "requestStage": "Request"}, {"resourceType": "Document", "requestStage": "Response"}}}, nil); err != nil {
		t.Fatal(err)
	}
	var ok bool
	addFrame := func(id, src string) {
		host.eval(fmt.Sprintf(`(() => { const f = document.createElement('iframe'); f.id = %q; f.src = %q; document.body.appendChild(f); return true })()`, id, src), &ok)
	}
	frameTarget := func(tag string) string {
		deadline := time.Now().Add(20 * time.Second)
		for time.Now().Before(deadline) {
			ts, _ := b.client.Targets(context.Background())
			for _, ti := range ts {
				if ti.Type == "iframe" && strings.Contains(ti.URL, "tag="+tag) {
					return ti.TargetID
				}
			}
			time.Sleep(100 * time.Millisecond)
		}
		log.add("no iframe target for %s", tag)
		return ""
	}
	addFrame("a", framed+"/doc?tag=p-nav0")
	addFrame("b", framed+"/doc?tag=o-nav1")
	ta := frameTarget("p-nav0")
	frameTarget("o-nav1")
	if ta == "" {
		t.Fatalf("%s", strings.Join(log.lines, "\n"))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	fs, err := b.client.Attach(ctx, ta)
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	smu.Lock()
	sessions[fs.ID] = "frame"
	smu.Unlock()
	_ = call(fs, "Page.enable", nil, nil)
	_ = call(fs, "Network.enable", nil, nil)
	if err := call(fs, "Fetch.enable", map[string]any{"patterns": []map[string]string{{"requestStage": "Request"}, {"requestStage": "Response"}}}, nil); err != nil {
		t.Fatal(err)
	}
	var att struct {
		SessionID string `json:"sessionId"`
	}
	ctx, cancel = context.WithTimeout(context.Background(), 10*time.Second)
	if err := seven2.Call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": ta, "flatten": true}, &att); err != nil {
		t.Fatal(err)
	}
	cancel()
	s7mu.Lock()
	sevenSessions[att.SessionID] = true
	s7mu.Unlock()
	s7 := &cdp.Session{Client: seven2, ID: att.SessionID}
	_ = call(s7, "Network.enable", nil, nil)
	_ = call(s7, "Fetch.enable", map[string]any{"patterns": []map[string]string{{"requestStage": "Request"}}}, nil)

	var out any
	err = fs.Evaluate(context.Background(), fmt.Sprintf(`(async () => {
		const same = %q, site = %q, cross = %q;
		const r = {};
		const f = async (k, u, o) => { try { const x = await fetch(u, o); r[k] = x.status } catch (e) { r[k] = String(e) } };
		const img = (k, u) => new Promise((res) => { const i = new Image(); i.onload = () => { r[k] = 'ok'; res() }; i.onerror = () => { r[k] = 'error'; res() }; i.src = u });
		await f('fso-default', same + '/res?tag=o-fso-default');
		await f('fso-omit', same + '/res?tag=o-fso-omit', {credentials: 'omit'});
		await f('fso-incl', same + '/res?tag=o-fso-incl', {credentials: 'include'});
		await f('pso-default', same + '/res?tag=p-fso-default');
		await f('pso-omit', same + '/res?tag=p-fso-omit', {credentials: 'omit'});
		await f('fss-default', site + '/res?tag=o-fss-default');
		await f('fss-incl', site + '/res?tag=o-fss-incl', {credentials: 'include'});
		await f('fss-nocors', site + '/res?tag=o-fss-nocors', {mode: 'no-cors'});
		await f('pss-incl', site + '/res?tag=p-fss-incl', {credentials: 'include'});
		await f('pss-default', site + '/res?tag=p-fss-default');
		await f('post-so', same + '/res?tag=p-post-so', {method: 'POST', body: 'x'});
		await img('img-ss', site + '/res?tag=o-img-ss');
		await img('pimg-ss', site + '/res?tag=p-img-ss');
		await img('pimg-so', same + '/res?tag=p-img-so');
		await img('pimg-xs', cross + '/res?tag=p-img-xs');
		await img('oimg-xs', cross + '/res?tag=o-img-xs');
		await f('setc', same + '/setc?tag=p-setc', {credentials: 'include'});
		await f('setc-ss', site + '/setc?tag=p-setc-ss', {credentials: 'include'});
		return r;
	})()`, framed, site, cross), cdp.EvaluateOptions{AwaitPromise: true, ReturnByValue: true}, &out)
	log.add("frame-fetches %v err=%v", out, err)

	dumpCookies := func(label string, s *cdp.Session, urls ...string) {
		var res struct {
			Cookies []map[string]any `json:"cookies"`
		}
		err := call(s, "Network.getCookies", map[string]any{"urls": urls}, &res)
		var names []string
		for _, c := range res.Cookies {
			names = append(names, fmt.Sprintf("%v{dom=%v path=%v sec=%v ho=%v ss=%v sess=%v pk=%v scheme=%v port=%v exp=%v}", c["name"], c["domain"], c["path"], c["secure"], c["httpOnly"], c["sameSite"], c["session"], trimJSON(fbmJSON(c["partitionKey"])), c["sourceScheme"], c["sourcePort"], c["expires"]))
		}
		sort.Strings(names)
		log.add("cookies %s err=%v\n  %s", label, err, strings.Join(names, "\n  "))
	}
	dumpCookies("frame-getCookies-after-fetches", fs, framed+"/sub/x")
	dumpCookies("tab-getCookies", host.session, framed+"/sub/x")

	host.eval(fmt.Sprintf(`(() => { document.getElementById('a').src = %q; return true })()`, framed+"/doc?tag=o-nav2"), &ok)
	frameTarget("o-nav2")
	_ = fs.Evaluate(context.Background(), fmt.Sprintf(`location.href = %q`, framed+"/redir?tag=o-r1&to="+url.QueryEscape(cross+"/redir?tag=p-r2&to="+url.QueryEscape(framed+"/doc?tag=p-r3"))), cdp.EvaluateOptions{}, nil)
	frameTarget("p-r3")
	_ = fs.Evaluate(context.Background(), fmt.Sprintf(`location.href = %q`, framed+"/doc?tag=o-selfnav"), cdp.EvaluateOptions{}, nil)
	frameTarget("o-selfnav")
	_ = fs.Evaluate(context.Background(), fmt.Sprintf(`location.href = %q`, site+"/doc?tag=o-selfnav-ss"), cdp.EvaluateOptions{}, nil)
	frameTarget("o-selfnav-ss")
	_ = fs.Evaluate(context.Background(), fmt.Sprintf(`(() => { const f = document.createElement('form'); f.method = 'POST'; f.action = %q; document.body.appendChild(f); f.submit() })()`, framed+"/doc?tag=o-postnav"), cdp.EvaluateOptions{}, nil)
	frameTarget("o-postnav")
	_ = fs.Evaluate(context.Background(), fmt.Sprintf(`location.href = %q`, cross+"/doc?tag=p-xsnav"), cdp.EvaluateOptions{}, nil)
	frameTarget("p-xsnav")
	host.eval(fmt.Sprintf(`(() => { document.getElementById('a').src = %q; return true })()`, framed+"/nest?tag=p-nest"), &ok)
	nt := frameTarget("p-nestee")
	if nt != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		ns, err := b.client.Attach(ctx, nt)
		cancel()
		if err == nil {
			_ = ns.Evaluate(context.Background(), fmt.Sprintf(`parent.location.href = %q`, framed+"/doc?tag=p-parentnav"), cdp.EvaluateOptions{}, nil)
		} else {
			log.add("nestee attach %v", err)
		}
		frameTarget("p-parentnav")
	}

	set := func(label string, params map[string]any) {
		var res map[string]any
		err := call(fs, "Network.setCookie", params, &res)
		log.add("setCookie %s -> %v err=%v", label, res, err)
	}
	set("host-lax-nonsecure", map[string]any{"name": "m_host_lax", "value": "1", "domain": "frame.other.test", "path": "/", "secure": false, "sameSite": "Lax", "sourceScheme": "Secure", "sourcePort": fbmAtoi(tport)})
	set("dom-strict-httponly", map[string]any{"name": "m_dom_strict", "value": "1", "domain": ".other.test", "path": "/", "secure": true, "httpOnly": true, "sameSite": "Strict", "sourceScheme": "Secure", "sourcePort": fbmAtoi(tport)})
	set("url-nonsecure", map[string]any{"name": "m_url", "value": "1", "url": framed + "/", "secure": false, "sameSite": "Lax"})
	set("host-prefix-domain", map[string]any{"name": "__Host-m", "value": "1", "domain": ".other.test", "path": "/", "secure": true})
	set("host-prefix-ok", map[string]any{"name": "__Host-m2", "value": "1", "domain": "frame.other.test", "path": "/", "secure": true})
	set("secure-prefix-insecure", map[string]any{"name": "__Secure-m", "value": "1", "domain": "frame.other.test", "path": "/", "secure": false})
	set("none-insecure", map[string]any{"name": "m_none_insecure", "value": "1", "domain": "frame.other.test", "path": "/", "secure": false, "sameSite": "None"})
	set("delete-lax-host", map[string]any{"name": "lax_host", "value": "", "domain": "frame.other.test", "path": "/", "secure": false, "sameSite": "Lax", "expires": 1})
	set("delete-epoch-def", map[string]any{"name": "def_host", "value": "", "domain": "frame.other.test", "path": "/", "expires": 0})
	set("persistent", map[string]any{"name": "m_persist", "value": "1", "domain": "frame.other.test", "path": "/", "secure": true, "expires": float64(time.Now().Add(time.Hour).Unix())})
	set("far-future", map[string]any{"name": "m_far", "value": "1", "domain": "frame.other.test", "path": "/", "secure": true, "expires": float64(time.Now().Add(5 * 365 * 24 * time.Hour).Unix())})
	dumpCookies("frame-after-setCookie", fs, framed+"/sub/x")
	var all struct {
		Cookies []map[string]any `json:"cookies"`
	}
	err = call(fs, "Network.getAllCookies", nil, &all)
	log.add("getAllCookies n=%d err=%v", len(all.Cookies), err)
	err = call(fs, "Storage.getCookies", nil, &all)
	log.add("Storage.getCookies on frame n=%d err=%v", len(all.Cookies), err)

	time.Sleep(time.Second)
	log.mu.Lock()
	var b2 strings.Builder
	for _, l := range log.lines {
		b2.WriteString(l + "\n")
	}
	b2.WriteString("--- server ---\n")
	for _, r := range log.recs {
		fmt.Fprintf(&b2, "%s %s %s tag=%s cookie=%q origin=%q referer=%q sfs=%s sfm=%s sfd=%s\n", r.Method, r.Host, r.Path, r.Tag, r.Cookie, r.Origin, r.Referer, r.Site, r.Mode, r.Dest)
	}
	log.mu.Unlock()
	t.Logf("FBMEASURE blocked=%t\n%s", blocked, b2.String())
}

type fbmHeader struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

func fbmJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

func trimJSON(b json.RawMessage) string {
	s := string(b)
	if len(s) > 600 {
		return s[:600] + "…"
	}
	return s
}

func fbmAtoi(s string) int {
	n := 0
	_, _ = fmt.Sscanf(s, "%d", &n)
	return n
}
