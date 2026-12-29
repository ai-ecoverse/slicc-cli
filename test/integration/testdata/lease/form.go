package lease

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/cdp"
	"github.com/ai-ecoverse/slicc-cli/internal/protect"
	"github.com/coder/websocket"
)

type formCDP struct {
	reply   chan []byte
	sent    chan struct{}
	release chan struct{}
	closed  chan struct{}
}

func (f *formCDP) Close(websocket.StatusCode, string) error { close(f.closed); return nil }
func (f *formCDP) Read(context.Context) (websocket.MessageType, []byte, error) {
	select {
	case data := <-f.reply:
		return websocket.MessageText, data, nil
	case <-f.closed:
		return 0, nil, context.Canceled
	}
}
func (f *formCDP) Write(_ context.Context, _ websocket.MessageType, data []byte) error {
	var q struct {
		ID     int
		Method string
	}
	if e := json.Unmarshal(data, &q); e != nil {
		return e
	}
	var result string
	switch q.Method {
	case "Page.getFrameTree":
		result = `{"frameTree":{"frame":{"id":"tab","loaderId":"doc","securityOrigin":"https://example.test","url":"https://example.test/"}}}`
	case "Runtime.evaluate":
		result = `{"result":{"value":{"status":"ok"}}}`
		close(f.sent)
	default:
		return fmt.Errorf("unexpected method %s", q.Method)
	}
	body := []byte(fmt.Sprintf(`{"id":%d,"result":%s}`, q.ID, result))
	if q.Method == "Runtime.evaluate" {
		go func() { <-f.release; f.reply <- body }()
	} else {
		f.reply <- body
	}
	return nil
}
func TestParkedFormResultCannotOutliveAuthority(t *testing.T) {
	for _, name := range []string{"revoke", "expire", "blocked-result"} {
		t.Run(name, func(t *testing.T) {
			exp := time.Now().Unix() + 120
			if name == "expire" {
				exp = time.Now().Unix() + 2
			}
			ctx, cancel := context.WithDeadline(t.Context(), time.Unix(exp, 0))
			defer cancel()
			f := &formCDP{reply: make(chan []byte, 2), sent: make(chan struct{}), release: make(chan struct{}), closed: make(chan struct{})}
			bs := &browserSession{c: cdp.NewClient(f, nil)}
			defer func() { _ = bs.c.Close() }()
			rule := Rule{Kind: "origin", URL: "https://example.test"}
			c := claims{ID: "a", Allow: []Rule{rule}, Exp: exp}
			tgt := &tab{target: "tab", session: "s", world: "ordinary", unique: "unique", context: 1}
			a := &active{claims: c, tab: tgt, ctx: ctx, cancel: cancel, form: formGrant{end: rule.URL + "/submit", refs: map[string]string{"e2": "click"}, world: "unique", at: stamp{f: frame{ID: "tab", LoaderID: "doc", URL: rule.URL + "/", SecurityOrigin: rule.URL}}}}
			a.timer = time.AfterFunc(time.Hour, func() {})
			defer a.timer.Stop()
			b := &Broker{active: map[string]*active{"a": a}, bs: bs}
			returned := make(chan bool, 1)
			done := make(chan error, 1)
			go func() {
				done <- b.action(ctx, a, "click", json.RawMessage(`{"ref":"e2"}`), func(any) bool {
					if name == "blocked-result" {
						return false
					}
					returned <- true
					return true
				})
			}()
			select {
			case <-f.sent:
			case e := <-done:
				t.Fatalf("unexpected refusal %v", e)
			case <-time.After(time.Second):
				t.Fatal("did not dispatch")
			}
			if name == "expire" {
				<-ctx.Done()
			} else if name == "revoke" {
				b.mu.Lock()
				b.retire(a.ID, true)
				b.mu.Unlock()
			}
			close(f.release)
			if e := <-done; e != unknown {
				t.Fatalf("stale result %v", e)
			}
			if !a.form.submitted {
				t.Fatal("did not consume submit budget")
			}
			select {
			case <-returned:
				t.Fatal("delivered stale success")
			default:
			}
		})
	}
}

func TestFormApprovalStaysNarrow(t *testing.T) {
	o, e := protect.New(nil)
	if e != nil {
		t.Fatal(e)
	}
	site := []Rule{{Kind: "origin", URL: "https://example.test"}}
	page := []Rule{{Kind: "exact", URL: "https://example.test/page"}}
	for name, row := range map[string]struct {
		ask  open
		end  string
		want refusal
	}{
		"interact":     {open{Allow: site, Can: []string{CanRead, CanInteract}, TTL: 60}, "https://example.test/submit", denied},
		"expansion":    {open{Allow: page, Parent: "parent"}, "https://example.test/page", denied},
		"other-site":   {open{Allow: site, TTL: 60}, "https://other.test/submit", denied},
		"outside-page": {open{Allow: page, TTL: 60}, "https://example.test/submit", denied},
		"query":        {open{Allow: site, TTL: 60}, "https://example.test/submit?to=1", denied},
		"whole-site":   {open{Allow: site, TTL: 60}, "https://example.test", denied},
		"no-address":   {open{Allow: site, TTL: 60}, "", invalid},
	} {
		t.Run(name, func(t *testing.T) {
			parent := &active{claims: claims{ID: "parent", CNF: confirmation{"holder"}, Exp: time.Now().Unix() + 60, Allow: []Rule{{Kind: "exact", URL: "https://example.test/first"}}}}
			b := &Broker{origins: o, pending: map[string]*pending{}, active: map[string]*active{"parent": parent}}
			p, e := b.register("holder", row.ask, make(chan struct{}))
			if e != nil {
				t.Fatal(e)
			}
			if id, e := b.ApproveForm(p.Request, row.end); e != row.want || id != "" {
				t.Fatalf("approved %q: %v, want %v", id, e, row.want)
			}
			if len(b.active) != 1 || b.pending[p.Request] == nil {
				t.Fatal("a refused form approval changed the request")
			}
		})
	}
}
