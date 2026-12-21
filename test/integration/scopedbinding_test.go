package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/cdp"
)

func scopedBindingFixture(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Cache-Control", "no-store")
		switch r.URL.Path {
		case "/nest":
			_, _ = fmt.Fprintf(w, `<!doctype html><title>nest</title><iframe src="%s"></iframe>`, r.URL.Query().Get("mid"))
		case "/mid":
			_, _ = fmt.Fprintf(w, `<!doctype html><title>mid</title><iframe src="%s"></iframe>`, r.URL.Query().Get("inner"))
		default:
			_, _ = fmt.Fprint(w, `<!doctype html><title>doc</title><p id="inner">inner</p>`)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

type scopedFrameTree struct {
	Frame struct {
		ID  string `json:"id"`
		URL string `json:"url"`
	} `json:"frame"`
	ChildFrames []scopedFrameTree `json:"childFrames"`
}

func scopedMiddle(t *testing.T, b *chromeProc, middle, inner string) (*cdp.Session, map[string]string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var id string
	for id == "" && ctx.Err() == nil {
		infos, err := b.client.Targets(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, info := range infos {
			if info.Type == "iframe" && info.URL == middle {
				id = info.TargetID
			}
		}
		if id == "" {
			time.Sleep(100 * time.Millisecond)
		}
	}
	if id == "" {
		t.Fatalf("the middle frame %s never became its own target", middle)
	}
	s, err := b.client.Attach(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	sub := b.client.Subscribe()
	defer sub.Close()
	if err := s.Call(ctx, "Runtime.enable", nil, nil); err != nil {
		t.Fatal(err)
	}
	var child string
	for child == "" && ctx.Err() == nil {
		var tree struct {
			FrameTree scopedFrameTree `json:"frameTree"`
		}
		if err := s.Call(ctx, "Page.getFrameTree", nil, &tree); err != nil {
			t.Fatal(err)
		}
		for _, c := range tree.FrameTree.ChildFrames {
			if c.Frame.URL == inner {
				child = c.Frame.ID
			}
		}
		if child == "" {
			time.Sleep(100 * time.Millisecond)
		}
	}
	if child == "" {
		t.Fatalf("the child %s never committed in %s", inner, middle)
	}
	realms := map[string]string{}
	for (realms["middle"] == "" || realms["child"] == "") && ctx.Err() == nil {
		select {
		case ev := <-sub.Events():
			if ev.SessionID != s.ID || ev.Method != "Runtime.executionContextCreated" {
				continue
			}
			var p struct {
				Context struct {
					UniqueID string `json:"uniqueId"`
					AuxData  struct {
						FrameID   string `json:"frameId"`
						IsDefault bool   `json:"isDefault"`
					} `json:"auxData"`
				} `json:"context"`
			}
			if json.Unmarshal(ev.Params, &p) != nil || !p.Context.AuxData.IsDefault {
				continue
			}
			switch p.Context.AuxData.FrameID {
			case id:
				realms["middle"] = p.Context.UniqueID
			case child:
				realms["child"] = p.Context.UniqueID
			}
		case <-ctx.Done():
		}
	}
	if realms["middle"] == "" || realms["child"] == "" {
		t.Fatalf("the reader never saw the middle and child realms: %v", realms)
	}
	return s, realms
}

func scopedTypeof(t *testing.T, s *cdp.Session, unique, name string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var out struct {
		Result struct {
			Value string `json:"value"`
		} `json:"result"`
	}
	if err := s.Call(ctx, "Runtime.evaluate", map[string]any{"uniqueContextId": unique, "expression": "typeof this." + name, "returnByValue": true}, &out); err != nil {
		t.Fatal(err)
	}
	return out.Result.Value
}

func TestCDPScopedRootBindingBesideAProtectedChild(t *testing.T) {
	if findChrome() == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("CI Chrome required")
		}
		t.Skip(harnessChromeNotice)
	}
	fixture := scopedBindingFixture(t)
	port := fixture.URL[strings.LastIndexByte(fixture.URL, ':')+1:]
	ordinary := "http://ordinary.test:" + port
	log := "http://log.example.test:" + port
	own := "http://client.example.test:" + port
	plain := "http://other.example.test:" + port
	b := launchBrowserOn(t, 0, "--site-per-process", "--host-resolver-rules=MAP *.test 127.0.0.1")
	srv := pageServer(t)
	env := &linkEnv{t: t, b: b, origin: srv.URL}
	env.a = startAttach(t, "--cdp", b.endpoint, "--origin", srv.URL, "--origin", own, "--name", "scoped-binding-node")
	env.p = b.openPage(t, srv.URL+"/index.html")
	env.waitUp("")
	var hello struct {
		Browsers []helloBrowser `json:"browsers"`
	}
	env.p.eval("linkTest.ready()", &hello)
	if len(hello.Browsers) != 1 {
		t.Fatalf("browsers %+v", hello.Browsers)
	}
	const name = "scopedRootBinding"
	for _, row := range []struct {
		name     string
		child    string
		guardian bool
	}{{"ordinary-child", plain, false}, {"protected-child", own, false}, {"protected-child-guardian", own, true}} {
		t.Run(row.name, func(t *testing.T) {
			inner := row.child + "/doc?n=" + row.name
			middle := log + "/mid?inner=" + url.QueryEscape(inner)
			parent := ordinary + "/nest?mid=" + url.QueryEscape(middle)
			reader := b.openTarget(t, "about:blank")
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if err := reader.session.Call(ctx, "Page.navigate", map[string]any{"url": parent}, nil); err != nil {
				t.Fatal(err)
			}
			mid, realms := scopedMiddle(t, b, middle, inner)
			defer func() {
				var closed any
				env.p.eval("linkTest.closeScopedRootBinding()", &closed)
			}()
			var raw json.RawMessage
			env.p.evalWithin("linkTest.scopedRootBinding("+jsArgs(map[string]any{"browser": hello.Browsers[0].ID, "target": reader.target, "name": name, "guardian": row.guardian})+")", &raw, 90*time.Second)
			var got struct {
				Bound   map[string]any `json:"bound"`
				Context struct {
					FrameID string `json:"frameId"`
					Origin  string `json:"origin"`
				} `json:"context"`
				Steps map[string]struct {
					OK     bool            `json:"ok"`
					Error  string          `json:"error"`
					Result json.RawMessage `json:"result"`
				} `json:"steps"`
			}
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			if got.Bound == nil || len(got.Bound) != 0 || got.Context.FrameID != reader.target || got.Context.Origin != ordinary {
				t.Fatalf("the scoped root binding wasn't acknowledged: %s\nguard:\n%s", raw, guardLines(env.a))
			}
			var present struct {
				Result struct {
					Value any `json:"value"`
				} `json:"result"`
			}
			if json.Unmarshal(got.Steps["present"].Result, &present) != nil || present.Result.Value != "function" || !got.Steps["called"].OK {
				t.Fatalf("the acknowledged binding isn't live in the root: %s", raw)
			}
			for _, realm := range []string{"middle", "child"} {
				if v := scopedTypeof(t, mid, realms[realm], name); v != "undefined" {
					t.Errorf("the %s frame sees the root's binding as %q", realm, v)
				}
			}
		})
	}
}
