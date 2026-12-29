package lease

import (
	"context"
	_ "embed"
	"strings"
	"time"
	"unicode"

	guarded "github.com/ai-ecoverse/slicc-cli/internal/caps/cdp"
	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

const FormOffer = "ordinary-forms-v1"

const unknown refusal = "E_OUTCOME_UNKNOWN"

const (
	formUsed    = "This lease has used its one submit."
	formMissing = "This lease's form can't be used here right now. It has to be on this page, fully visible, in the focused browser window."
)

//go:embed ordinary-form.js
var formHelper string

func FormEndpoint(raw string, allow []Rule, o *protect.Origins) bool {
	return !strings.ContainsAny(raw, "?#") && (Rule{Kind: "exact", URL: raw}).Valid(o) && matches(allow, raw, o)
}

type formGrant struct {
	end, tag  string
	submitted bool
	refs      map[string]string
	world     string
	filled    string
	at        stamp
}

func (f *formGrant) forget() { f.refs, f.world, f.at = nil, "", stamp{} }

func (a *active) formOp(op string) bool {
	return a.form.end != "" && (op == "fill" || op == "click")
}

type formParams struct {
	Op       string `json:"op"`
	URL      string `json:"url"`
	Origin   string `json:"origin"`
	End      string `json:"end"`
	Tag      string `json:"tag"`
	Deadline int64  `json:"deadline"`
	Ref      string `json:"ref,omitempty"`
	Text     string `json:"text,omitempty"`
}

type formResult struct {
	Status string
	Forms  []struct{ Field, Button string }
}

func (bs *browserSession) callForm(ctx context.Context, t *tab, world string, st stamp, p formParams) (formResult, error) {
	p.URL, p.Origin = st.f.URL, st.f.SecurityOrigin
	var reply struct{ Result struct{ Value formResult } }
	ctx = guarded.FormDispatch(ctx, st.f.ID, t.session, world, st.f.LoaderID)
	e := bs.c.Call(ctx, t.session, "Runtime.evaluate", map[string]any{"expression": "(()=>{const p=" + literal(p) + ";return " + formHelper + "})()", "uniqueContextId": world, "returnByValue": true, "timeout": 1000}, &reply)
	return reply.Result.Value, e
}

func (bs *browserSession) sameWorld(t *tab, world string) bool {
	bs.mu.Lock()
	defer bs.mu.Unlock()
	return world != "" && t.unique == world
}

func (bs *browserSession) formAction(ctx context.Context, a *active, c claims, o *protect.Origins, op string, k call, live func() bool) (map[string]any, stamp, error) {
	f, t := &a.form, a.tab
	if op == "fill" && (k.Text == "" || len(k.Text) > 512 || strings.ContainsFunc(k.Text, unicode.IsControl)) {
		return nil, stamp{}, invalid
	}
	refs, world, at := f.refs, f.world, f.at
	f.forget()
	if f.submitted || refs != nil && refs[k.Ref] != op {
		return nil, stamp{}, denied
	}
	if refs == nil {
		return nil, stamp{}, stale
	}
	st, e := bs.stamp(ctx, t)
	if e != nil || !st.allowed(c, o) {
		return nil, stamp{}, denied
	}
	if st != at || !bs.sameWorld(t, world) {
		return nil, stamp{}, stale
	}
	if ctx.Err() != nil || !live() {
		return nil, stamp{}, denied
	}
	if op == "click" {
		f.submitted = true
	}
	r, e := bs.callForm(ctx, t, world, st, formParams{Op: op, End: f.end, Tag: f.tag, Deadline: min(c.Exp*1000, time.Now().Add(time.Second).UnixMilli()), Ref: k.Ref, Text: k.Text})
	if e == nil && r.Status == "stale" {
		return nil, stamp{}, stale
	}
	if e != nil || r.Status != "ok" {
		return nil, stamp{}, unknown
	}
	if op == "click" {
		out, now, e := bs.settle(ctx, t, c, o, st, map[string]any{})
		if e != nil {
			return nil, stamp{}, unknown
		}
		return out, now, nil
	}
	if now, e := bs.stamp(ctx, t); e != nil || now != st || !bs.sameWorld(t, world) {
		return nil, stamp{}, unknown
	}
	f.filled = world + " " + k.Ref
	return map[string]any{}, st, nil
}

func (bs *browserSession) formSnapshot(ctx context.Context, a *active, c claims, o *protect.Origins, k call, live func() bool) (map[string]any, stamp, error) {
	f, t := &a.form, a.tab
	f.forget()
	out, st, e := bs.action(ctx, t, c, o, "snapshot", k, live)
	if e != nil {
		return nil, stamp{}, e
	}
	note := []string{formUsed}
	if !f.submitted {
		world, e := bs.world(ctx, t)
		if e != nil {
			return nil, stamp{}, e
		}
		r, failed := bs.callForm(ctx, t, world, st, formParams{Op: "snapshot", End: f.end, Tag: f.tag, Deadline: c.Exp * 1000})
		if now, e := bs.stamp(ctx, t); e != nil || now != st || !bs.sameWorld(t, world) || !live() {
			return nil, stamp{}, denied
		}
		refs := map[string]string{}
		note = nil
		if failed == nil && r.Status == "ok" && len(r.Forms) <= 16 {
			for _, m := range r.Forms {
				if validRef(m.Field) && validRef(m.Button) {
					refs[m.Field] = "fill"
					next := "fill " + m.Field + ", then take a new snapshot to submit it."
					if f.filled == world+" "+m.Field {
						refs[m.Button] = "click"
						next = "click " + m.Button + " to submit it once, or fill " + m.Field + " again."
					}
					note = append(note, "This lease's form: "+next)
				}
			}
		}
		if note == nil {
			note = []string{formMissing}
		}
		f.refs, f.world, f.at = refs, world, st
	}
	text, _ := out["text"].(string)
	return map[string]any{"text": strings.TrimSpace(text + "\n" + strings.Join(note, "\n"))}, st, nil
}
