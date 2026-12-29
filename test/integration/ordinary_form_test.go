package integration

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/cdp"
)

var (
	formFill  = regexp.MustCompile(`This lease's form: (?:fill (e\d+), then take a new snapshot to submit it\.|click e\d+ to submit it once, or fill (e\d+) again\.)`)
	formClick = regexp.MustCompile(`This lease's form: click (e\d+) to submit it once`)
	shownLink = regexp.MustCompile(`- link "[^"]*" \[(e\d+)\]`)
	shownSave = regexp.MustCompile(`- button "Save" \[(e\d+)\]`)
)

const (
	formMissing = "This lease's form can't be used here right now."
	formUsed    = "This lease has used its one submit."
)

func exerciseLeaseForm(t *testing.T, owner *chromeProc, preexisting string, site leaseSite, action func(string, any) map[string]any) {
	t.Helper()
	targets, e := owner.client.Targets(t.Context())
	if e != nil {
		t.Fatal(e)
	}
	var task string
	for _, ti := range targets {
		if ti.TargetID != preexisting && ti.Type == "page" && strings.HasPrefix(ti.URL, site.Sites.Billing+"/") {
			if task != "" {
				t.Fatal("ambiguous fixture task")
			}
			task = ti.TargetID
		}
	}
	if task == "" {
		t.Fatal("no fixture task tab")
	}
	ss, e := owner.client.Attach(t.Context(), task)
	if e != nil {
		t.Fatal(e)
	}
	eval := func(expr string, out any) {
		t.Helper()
		if e := ss.Evaluate(t.Context(), expr, cdp.EvaluateOptions{ReturnByValue: true}, out); e != nil {
			t.Fatal(e)
		}
	}
	snapshot := func() string {
		t.Helper()
		r, ok := action("snapshot", map[string]any{})["result"].(map[string]any)
		if !ok {
			t.Fatal("snapshot refused")
		}
		return fmt.Sprint(r["text"])
	}
	ref := func(re *regexp.Regexp) string {
		t.Helper()
		s := snapshot()
		m := re.FindAllStringSubmatch(s, -1)
		if len(m) != 1 {
			t.Fatalf("want one %s in %q", re, s)
		}
		return strings.Join(m[0][1:], "")
	}
	unusable := func(what string) {
		t.Helper()
		if s := snapshot(); !strings.Contains(s, formMissing) || formFill.MatchString(s) {
			t.Fatalf("%s: %q", what, s)
		}
	}
	fill := func(ref, text string) map[string]any {
		return action("fill", map[string]string{"ref": ref, "text": text})
	}
	click := func(ref string) map[string]any { return action("click", map[string]string{"ref": ref}) }
	refused := func(reason, what string, reply map[string]any) {
		t.Helper()
		if reply["reason"] != reason {
			t.Fatalf("%s: %v, want %s", what, reply, reason)
		}
	}
	ready := func() {
		t.Helper()
		for end := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			var ok bool
			e := ss.Evaluate(t.Context(), "(async()=>{if (window.invoiceReady) await window.invoiceReady;return document.readyState==='complete' && !!document.querySelector('form')})()", cdp.EvaluateOptions{AwaitPromise: true, ReturnByValue: true}, &ok)
			if e == nil && ok {
				return
			}
			if time.Now().After(end) {
				t.Fatal("fixture navigation did not settle")
			}
		}
	}
	ready()

	f := ref(formFill)
	if r := action("goto", map[string]string{"url": site.Sites.Billing + "/"}); r["type"] != "result" {
		t.Fatal(r)
	}
	ready()
	refused("E_STALE", "a ref from before goto", fill(f, "stale"))
	refused("E_SCOPE", "a link", fill(ref(shownLink), "link"))
	refused("E_SCOPE", "clicking a link", click(ref(shownLink)))
	refused("E_SCOPE", "submitting before a fill", click(ref(shownSave)))
	f = ref(formFill)
	eval(`document.querySelector('input').replaceWith(document.querySelector('input').cloneNode(true))`, nil)
	refused("E_STALE", "a replaced field", fill(f, "stale"))
	f = ref(formFill)
	eval(`document.body.insertAdjacentHTML('beforeend','<div id="shield" style="position:fixed;inset:0;z-index:999"></div>')`, nil)
	refused("E_STALE", "a covered field", fill(f, "covered"))
	unusable("a covered form")
	eval(`document.querySelector('#shield').remove()`, nil)
	f = ref(formFill)
	eval(`document.querySelector('iframe').focus()`, nil)
	refused("E_STALE", "focus in a frame", fill(f, "wrong focus"))
	eval(`document.querySelector('input').focus()`, nil)
	f = ref(formFill)
	eval(`history.replaceState(null,'','#another');history.replaceState(null,'','#paid')`, nil)
	refused("E_STALE", "a changed address", fill(f, "stale route"))
	f = ref(formFill)
	if e := ss.Call(t.Context(), "Page.navigate", map[string]string{"url": site.Sites.Billing + "/invoices/1042?new-document"}, nil); e != nil {
		t.Fatal(e)
	}
	ready()
	refused("E_STALE", "a new document", fill(f, "new loader"))
	f = ref(formFill)
	eval(`document.querySelector('input').type='password'`, nil)
	refused("E_STALE", "a field turned into a password", fill(f, "secret"))
	unusable("a password form")
	eval(`document.querySelector('input').type='file'`, nil)
	unusable("a file form")
	eval(`document.querySelector('input').type='text'`, nil)
	f = ref(formFill)
	eval(`document.querySelector('button').formAction='https://outside.invalid/'`, nil)
	refused("E_STALE", "another address on the button", fill(f, "changed form"))
	unusable("a form with another address")
	eval(`document.querySelector('button').removeAttribute('formaction');document.querySelector('form').insertAdjacentHTML('beforeend','<input type=hidden name=other>')`, nil)
	unusable("a form with a hidden field")
	eval(`document.querySelector('[name=other]').remove()`, nil)

	f = ref(formFill)
	for _, row := range []struct {
		op, want string
		args     any
	}{
		{"fill", "E_INVALID", map[string]any{"ref": f, "text": "x", "selector": "input"}},
		{"fill", "E_INVALID", map[string]any{"ref": f, "value": "x"}},
		{"fill", "E_INVALID", map[string]any{"ref": f, "text": strings.Repeat("x", 513)}},
		{"fill", "E_INVALID", map[string]any{"ref": f, "text": "two\nlines"}},
		{"click", "E_INVALID", map[string]any{"x": 10, "y": 10}},
		{"type", "E_UNSUPPORTED", map[string]any{"text": "x"}},
		{"press", "E_UNSUPPORTED", map[string]any{"key": "Enter"}},
		{"check", "E_UNSUPPORTED", map[string]any{"ref": f}},
		{"eval", "E_UNSUPPORTED", map[string]any{"expression": "document.forms[0].submit()"}},
		{"evaluate", "E_UNSUPPORTED", map[string]any{}},
	} {
		refused(row.want, row.op, action(row.op, row.args))
	}
	var empty bool
	eval(`document.querySelector('input').value===''`, &empty)
	if !empty {
		t.Fatal("a refused action changed the field")
	}
	f = ref(formFill)
	eval(`document.querySelector('input').addEventListener('input',()=>history.replaceState(null,'','#input-handler-ran'),{once:true})`, nil)
	refused("E_OUTCOME_UNKNOWN", "an input handler that changes the address", fill(f, "fixture first edit"))
	refused("E_STALE", "a repeated fill", fill(f, "no replay"))
	eval(`document.querySelector('form').after(document.querySelector('form').cloneNode(true))`, nil)
	both := formFill.FindAllStringSubmatch(snapshot(), -1)
	if len(both) != 2 {
		t.Fatalf("two forms with the approved address: %v", both)
	}
	if reply := fill(both[0][1], "first form"); reply["type"] != "result" {
		t.Fatal("fill the first of two forms", reply)
	}
	s := snapshot()
	offered, buttons := formClick.FindAllStringSubmatch(s, -1), shownSave.FindAllStringSubmatch(s, -1)
	if len(offered) != 1 || len(buttons) != 2 || offered[0][1] != buttons[0][1] {
		t.Fatalf("only the filled form can be submitted: %q", s)
	}
	refused("E_SCOPE", "the form that was not filled", click(buttons[1][1]))
	eval(`document.forms[1].remove()`, nil)
	if reply := fill(ref(formFill), "fixture note"); reply["type"] != "result" {
		t.Fatal("fill", reply)
	}
	refused("E_STALE", "a fill without a new snapshot", fill(f, "replay"))
	button := ref(formClick)
	if reply := click(button); reply["type"] != "result" && reply["reason"] != "E_OUTCOME_UNKNOWN" {
		t.Fatal("click", reply)
	}
	if site.submitted != nil {
		select {
		case v := <-site.submitted:
			if v != "note=fixture+note" {
				t.Fatalf("unexpected POST body %q", v)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("form did not post")
		}
	}
	var saved string
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end) && !strings.Contains(saved, "Fixture note saved"); time.Sleep(20 * time.Millisecond) {
		saved = fmt.Sprint(action("snapshot", map[string]any{}))
	}
	if !strings.Contains(saved, "Fixture note saved") || !strings.Contains(saved, formUsed) {
		t.Fatalf("after the submit: %s", saved)
	}
	refused("E_SCOPE", "a second submit", click(button))
	if r := action("goto", map[string]string{"url": site.Sites.Billing + "/"}); r["type"] != "result" {
		t.Fatal(r)
	}
	ready()
	if s := snapshot(); formFill.MatchString(s) || !strings.Contains(s, formUsed) {
		t.Fatalf("the form is offered again: %q", s)
	}
	refused("E_SCOPE", "a fill after the submit", fill(ref(shownSave), "again"))
	if len(site.submitted) != 0 {
		t.Fatalf("the form was posted %d more times", len(site.submitted))
	}
}
