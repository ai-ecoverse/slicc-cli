package cdp

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	sliccbrowsers "github.com/ai-ecoverse/slicc-browsers"
	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

const (
	scopeFrame   = "SCOPE-FRAME"
	scopeFrameNV = "SCOPE-FRAME-GUARD"
	scopeChild   = "SCOPE-CHILD"
	scopeBrowser = "SCOPE-BROWSER"
	scopeScreens = "Emulation.getScreenInfos"
)

func scopeListed(t *testing.T) ([]string, int, int) {
	t.Helper()
	var c struct {
		CommandScope *struct {
			NeverForward []string `json:"neverForward"`
		} `json:"commandScope"`
	}
	if err := json.Unmarshal(sliccbrowsers.CatalogJSON(), &c); err != nil || c.CommandScope == nil || len(c.CommandScope.NeverForward) == 0 {
		t.Fatalf("the pinned catalog has no commandScope.neverForward list: %v", err)
	}
	var out []string
	methods, domains := 0, 0
	for _, entry := range c.CommandScope.NeverForward {
		domain, ok := strings.CutSuffix(entry, ".*")
		if !ok {
			methods++
			out = append(out, entry)
			continue
		}
		domains++
		for _, m := range []string{"enable", "disable", "start", "stop", "end", "scopeProbe"} {
			out = append(out, domain+"."+m)
		}
	}
	return out, methods, domains
}

func scopeChrome(t *testing.T) *rnChrome {
	t.Helper()
	c := rnNewChrome(t)
	c.attach()
	frame := map[string]any{"targetId": scopeFrame, "type": "iframe", "url": "https://ordinary.test/frame", "title": "frame", "browserContextId": "CTX", "attached": false, "parentFrameId": rnTarget}
	c.feed(rnEvent("RELAY", "Target.targetCreated", map[string]any{"targetInfo": frame}))
	ready := make(chan struct{})
	close(ready)
	nt := &navTarget{target: scopeFrame, session: scopeFrameNV, ready: ready, done: true, fetchArmed: true, documentURL: "https://ordinary.test/frame", securityOrigin: "https://ordinary.test", loaderID: "LF"}
	c.g.navTargets[scopeFrame] = nt
	c.g.navSessions[scopeFrameNV] = nt
	attached := map[string]any{}
	for k, v := range frame {
		attached[k] = v
	}
	attached["attached"] = true
	c.feed(encode(map[string]any{"method": "Target.attachedToTarget", "sessionId": rnClient, "params": map[string]any{"sessionId": scopeChild, "waitingForDebugger": false, "targetInfo": attached}}))
	if c.g.sessions[scopeChild] == nil {
		c.g.sessions[scopeChild] = &session{id: scopeChild, target: scopeFrame, parent: rnClient, typ: "iframe", at: time.Now()}
	}
	c.g.browserSessions[scopeBrowser] = true
	return c
}

func TestCommandScopeNeverForward(t *testing.T) {
	listed, methods, domains := scopeListed(t)
	surface := "refused: " + protect.SurfaceReason()
	for _, kind := range []struct{ name, session string }{{"page", rnClient}, {"child", scopeChild}, {"browser-session", scopeBrowser}, {"browser-root", ""}} {
		t.Run(kind.name, func(t *testing.T) {
			c := scopeChrome(t)
			refused, scoped := 0, 0
			for i, method := range listed {
				c.next++
				m := map[string]any{"id": c.next, "method": method, "params": map[string]any{}}
				if kind.session != "" {
					m["sessionId"] = kind.session
				}
				cmd, _, ok := parseCommand(encode(m))
				if !ok {
					t.Fatalf("listed command %d does not parse", i+1)
				}
				v := c.g.fromCommand(cmd, cmd.id, true)
				got := rnClassify(v)
				if !strings.HasPrefix(got, "refused: ") || v.forward != nil || len(v.send) != 0 {
					t.Errorf("listed command %d of %d on the %s session was not refused locally", i+1, len(listed), kind.name)
					continue
				}
				refused++
				if got == surface {
					scoped++
				}
			}
			t.Logf("%s: %d of %d listed commands refused locally (%d methods, %d domains), %d with the command-scope refusal", kind.name, refused, len(listed), methods, domains, scoped)
			t.Run("screen-infos", func(t *testing.T) {
				c := scopeChrome(t)
				c.next++
				m := map[string]any{"id": c.next, "method": scopeScreens}
				if kind.session != "" {
					m["sessionId"] = kind.session
				}
				cmd, _, ok := parseCommand(encode(m))
				if !ok {
					t.Fatal("the screen-infos command does not parse")
				}
				v := c.g.fromCommand(cmd, cmd.id, true)
				got := rnClassify(v)
				if got != "admit" || v.forward == nil {
					t.Errorf("%s on the %s session: %s, want it forwarded", scopeScreens, kind.name, got)
				}
				if kind.name == "browser-session" || kind.name == "browser-root" {
					c.next++
					other := map[string]any{"id": c.next, "method": "Emulation.setFocusEmulationEnabled", "params": map[string]any{"enabled": true}}
					if kind.session != "" {
						other["sessionId"] = kind.session
					}
					cmd, _, _ := parseCommand(encode(other))
					if got := rnClassify(c.g.fromCommand(cmd, cmd.id, true)); got != "refused: "+refusedNeedsPage {
						t.Errorf("another page-domain command on the %s session: %s, want the page-session refusal", kind.name, got)
					}
				}
			})
		})
	}
}
