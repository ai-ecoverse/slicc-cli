package lease

import (
	"context"
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

const stale refusal = "E_STALE"
const tooLarge refusal = "E_TOO_LARGE"

const maxResult = 48 << 10

func refsJS(base int) string {
	return `const R=globalThis.__sliccRefs||(globalThis.__sliccRefs={map:new Map(),els:new WeakMap(),n:` + literal(base) + `});`
}

func snapshotJS(base int) string { return refsJS(base) + snapshotBody }

const snapshotBody = `const ref=el=>{let r=R.els.get(el);if(!r){r='e'+(++R.n);R.els.set(el,r);R.map.set(r,new WeakRef(el))}return r};` +
	`const vis=el=>el.checkVisibility({visibilityProperty:true,opacityProperty:true});` +
	`const clean=s=>(s||'').replace(/\s+/g,' ').trim().slice(0,160);` +
	`const name=el=>clean(el.getAttribute('aria-label')||(el.labels&&el.labels[0]&&el.labels[0].innerText)||el.getAttribute('title')||el.getAttribute('alt')||el.getAttribute('placeholder')||(el.localName==='input'?'':el.innerText)||el.getAttribute('name')||'');` +
	`const roleOf=el=>{const r=el.getAttribute('role');if(r)return r;const t=el.localName;if(t==='a')return el.hasAttribute('href')?'link':null;if(t==='button'||t==='summary')return 'button';if(t==='select')return 'combobox';if(t==='textarea')return 'textbox';if(t==='input'){const y=(el.type||'text').toLowerCase();if(y==='hidden')return null;if(y==='checkbox'||y==='radio')return y;if(['button','submit','reset','image'].includes(y))return 'button';if(y==='range')return 'slider';if(y==='file')return 'file';return 'textbox'}if(el.isContentEditable&&el.getAttribute('contenteditable')!==null)return 'textbox';if(/^h[1-6]$/.test(t))return 'heading';return null};` +
	`const act=new Set(['link','button','combobox','textbox','checkbox','radio','slider','file','tab','menuitem','option','switch','searchbox','spinbutton','menuitemcheckbox','menuitemradio','treeitem']);` +
	`let out=[],n=0,size=0;const push=s=>{out.push(s);size+=s.length+1};` +
	`const shown=x=>vis(x)||getComputedStyle(x).display==='contents';` +
	`const visit=(node,quiet)=>{if(n++>6000||size>30000)return;if(node.nodeType===3){if(quiet)return;const v=node.substringData(0,512).replace(/\s+/g,' ').trim();if(v)push(v);return}if(node.nodeType!==1)return;const x=node;` +
	`if(x.matches('script,style,noscript,template,object,embed')||!shown(x))return;if(x.localName==='iframe'){push('[frame]');return}` +
	`const role=roleOf(x);if(role==='heading'){if(!quiet)push('# '+clean(x.innerText));quiet=true}` +
	`if(role&&act.has(role)){let line='- '+role+' "'+name(x)+'" ['+ref(x)+']';` +
	`if(role==='link'){const h=x.getAttribute('href');if(h)line+=' '+clean(h)}` +
	`if(role==='checkbox'||role==='radio'||role==='switch')line+=x.checked||x.getAttribute('aria-checked')==='true'?' checked':'';` +
	`if(role==='textbox'||role==='combobox'||role==='slider'){const v=x.localName==='input'&&x.type==='password'?(x.value?'••••':''):clean(x.value!==undefined?String(x.value):x.innerText);if(v)line+=' value="'+v+'"'}` +
	`if(x.disabled)line+=' disabled';push(line);return}` +
	`for(const c of x.childNodes)visit(c,quiet);if(x.shadowRoot)for(const c of x.shadowRoot.childNodes)visit(c,quiet)};` +
	`visit(document.body||document.documentElement);` +
	`let text=out.join('\n');while(new TextEncoder().encode(text).length>32000)text=text.slice(0,Math.floor(text.length*0.9));return {ok:true,text,n:R.n}`

func resolveJS(ref string) string {
	return refsJS(0) + `const w=R.map.get(` + literal(ref) + `);const el=w&&w.deref();if(!el||!el.isConnected)return {ok:true,stale:true};`
}

const hitJS = `let hit=document.elementFromPoint(x,y);while(hit&&hit.shadowRoot){const inner=hit.shadowRoot.elementFromPoint(x,y);if(!inner||inner===hit)break;hit=inner}`

const embedJS = `const embed=n=>!!n&&['iframe','frame','object','embed','portal','fencedframe'].includes(n.localName);`

func scrollJS(dx, dy int) string {
	return `const x=innerWidth/2,y=innerHeight/2;` + hitJS + embedJS + `if(embed(hit)){(document.scrollingElement||document.documentElement).scrollBy(` + literal(dx) + `,` + literal(dy) + `);return {ok:true,scrolled:true}}return {ok:true,x,y}`
}

func hitGuardJS(x, y float64) string {
	return `const x=` + literal(x) + `,y=` + literal(y) + `;` + hitJS + embedJS + `return {ok:true,frame:embed(hit)}`
}

const pointJS = `const vis=x=>x.checkVisibility({visibilityProperty:true,opacityProperty:true});let t=el;if(!vis(t)&&t.labels)t=[...t.labels].find(vis)||t;if(!vis(t))return {ok:true,hidden:true};` +
	`t.scrollIntoView({block:'center',inline:'center',behavior:'instant'});const r=t.getBoundingClientRect();if(r.width<1||r.height<1)return {ok:true,hidden:true};` +
	`const x=r.left+r.width/2,y=r.top+r.height/2;` + hitJS + embedJS +
	`const inside=(a,b)=>{for(let n=b;n;n=n.parentNode||n.host)if(n===a)return true;return false};` +
	`if(embed(el)||embed(t)||embed(hit))return {ok:true,frame:true};` +
	`if(!hit||!inside(t,hit)&&!(inside(hit,t)&&hit.getBoundingClientRect().width<=r.width+1))return {ok:true,covered:true};` +
	`const role=el.getAttribute('role');const native=el.localName==='input'&&(el.type==='checkbox'||el.type==='radio');` +
	`const checkable=native||['checkbox','radio','switch','menuitemcheckbox','menuitemradio'].includes(role);` +
	`const radio=native?el.type==='radio':role==='radio'||role==='menuitemradio';` +
	`return {ok:true,x,y,checkable,radio,checked:native?!!el.checked:el.getAttribute('aria-checked')==='true',disabled:!!el.disabled||el.getAttribute('aria-disabled')==='true'}`

type point struct {
	OK, Stale, Hidden, Covered, Wrong, Missing, Checked, Disabled, Checkable, Radio, Frame, Scrolled bool
	X, Y                                                                                             float64
}

func (p point) refusal() error {
	switch {
	case p.Frame:
		return denied
	case p.Stale:
		return stale
	case p.Hidden, p.Covered, p.Disabled, p.Wrong, p.Missing:
		return refusal("E_NOT_ACTIONABLE")
	}
	return nil
}

func (bs *browserSession) settle(ctx context.Context, t *tab, c claims, o *protect.Origins, st stamp, result map[string]any) (map[string]any, stamp, error) {
	bs.mu.Lock()
	changed, gen := t.changed, t.generation
	bs.mu.Unlock()
	if gen == st.gen {
		select {
		case <-changed:
		case <-time.After(300 * time.Millisecond):
		case <-ctx.Done():
		}
	}
	bs.mu.Lock()
	gen = t.generation
	bs.mu.Unlock()
	if gen == st.gen {
		return result, st, nil
	}
	_, now, e := bs.arrival(ctx, t, c, o, st, func(now stamp) bool {
		return now.within != st.within && now.started == st.started && now.f.LoaderID == st.f.LoaderID
	})
	if e != nil {
		return nil, stamp{}, e
	}
	return result, now, nil
}

const focusJS = `let a=document.activeElement;while(a&&a.shadowRoot&&a.shadowRoot.activeElement)a=a.shadowRoot.activeElement;return {ok:true,frame:!!a&&['iframe','frame','object','embed','portal','fencedframe'].includes(a.localName)}`

func (bs *browserSession) focusGuard(ctx context.Context, t *tab, c claims, live func() bool) func(stamp) error {
	return func(st stamp) error {
		var f struct{ OK, Frame bool }
		if e := bs.isolated(ctx, t, c, st, focusJS, &f, live); e != nil {
			return e
		}
		if f.Frame {
			return denied
		}
		return nil
	}
}

var releases = map[string]string{"keyDown": "keyUp", "rawKeyDown": "keyUp", "mousePressed": "mouseReleased"}

func inputType(c [2]any) string {
	p, _ := c[1].(map[string]any)
	k, _ := p["type"].(string)
	return k
}

type gesture struct {
	held    map[string]int
	pressed bool
	armed   uint64
}

func (g *gesture) sent(kind string, gen uint64) {
	if r, ok := releases[kind]; ok {
		if !g.pressed {
			g.pressed, g.armed = true, gen
		}
		g.held[r]++
	} else if g.held[kind] > 0 {
		g.held[kind]--
	}
}

func (bs *browserSession) recheck(ctx context.Context, t *tab, st, now stamp, g *gesture, live func() bool, guard func(stamp) error) (stamp, bool, error) {
	bs.mu.Lock()
	same := t.generation == now.gen
	bs.mu.Unlock()
	if !same {
		next, e := bs.stamp(ctx, t)
		if e != nil || next.f != st.f {
			if !g.pressed {
				return now, false, denied
			}
			return now, false, nil
		}
		now = next
	}
	if guard == nil {
		return now, true, nil
	}
	e := guard(now)
	if e == nil {
		return now, true, nil
	}
	bs.mu.Lock()
	gone := t.generation != now.gen && !t.lost
	bs.mu.Unlock()
	if g.pressed && gone && live() {
		return now, false, nil
	}
	return now, false, e
}

func (bs *browserSession) dispatch(ctx context.Context, t *tab, st stamp, live func() bool, guard func(stamp) error, calls ...[2]any) error {
	now := st
	g := &gesture{held: map[string]int{}}
	for i, c := range calls {
		bs.mu.Lock()
		same, lost := t.generation == now.gen, t.lost
		moved := g.pressed && t.generation != g.armed
		bs.mu.Unlock()
		if lost || !live() || !same && i == 0 {
			return denied
		}
		kind := inputType(c)
		if moved && g.held[kind] == 0 {
			continue
		}
		var ok bool
		var e error
		if now, ok, e = bs.recheck(ctx, t, st, now, g, live, guard); !ok {
			return e
		}
		if t.call(ctx, bs, c[0].(string), c[1], nil) != nil {
			return unsupported
		}
		g.sent(kind, now.gen)
	}
	return nil
}

func mouse(kind string, x, y float64, button string, count int) [2]any {
	p := map[string]any{"type": kind, "x": x, "y": y}
	if button != "" {
		p["button"] = button
		p["clickCount"] = count
	}
	return [2]any{"Input.dispatchMouseEvent", p}
}

func clicks(x, y float64, count int) [][2]any {
	out := [][2]any{mouse("mouseMoved", x, y, "", 0)}
	for i := 1; i <= count; i++ {
		out = append(out, mouse("mousePressed", x, y, "left", i), mouse("mouseReleased", x, y, "left", i))
	}
	return out
}

func (bs *browserSession) interact(ctx context.Context, t *tab, c claims, o *protect.Origins, st stamp, op string, k call, live func() bool) (map[string]any, stamp, error) {
	var steps [][2]any
	var guard func(stamp) error
	switch op {
	case "type":
		steps = [][2]any{{"Input.insertText", map[string]any{"text": k.Text}}}
	case "press":
		steps = keyOf(k.Key).events()
	case "scroll":
		var p point
		if e := bs.isolated(ctx, t, c, st, scrollJS(k.DX, k.DY), &p, live); e != nil {
			return nil, stamp{}, e
		}
		if p.Scrolled {
			return bs.settle(ctx, t, c, o, st, map[string]any{})
		}
		guard = bs.hitGuard(ctx, t, c, live, p.X, p.Y)
		steps = [][2]any{{"Input.dispatchMouseEvent", map[string]any{"type": "mouseWheel", "x": p.X, "y": p.Y, "deltaX": k.DX, "deltaY": k.DY}}}
	case "select":
		var p point
		body := resolveJS(k.Ref) + `if(el.localName!=='select')return {ok:true,wrong:true};const v=` + literal(k.Value) + `;const o=[...el.options].find(o=>o.value===v)||[...el.options].find(o=>o.label===v||o.textContent.trim()===v);if(!o)return {ok:true,missing:true};if(el.disabled||o.disabled)return {ok:true,disabled:true};el.focus();o.selected=true;el.dispatchEvent(new Event('input',{bubbles:true}));el.dispatchEvent(new Event('change',{bubbles:true}));return {ok:true}`
		if e := bs.isolated(ctx, t, c, st, body, &p, live); e != nil {
			return nil, stamp{}, e
		}
		if e := p.refusal(); e != nil {
			return nil, stamp{}, e
		}
		return bs.settle(ctx, t, c, o, st, map[string]any{})
	case "fill":
		var p point
		body := resolveJS(k.Ref) + `const y=(el.type||'').toLowerCase();const field=el.localName==='textarea'||el.localName==='input'&&!['checkbox','radio','file','button','submit','reset','image','hidden','range','color'].includes(y);if(['iframe','frame','object','embed','portal','fencedframe'].includes(el.localName))return {ok:true,frame:true};if(!field&&!el.isContentEditable)return {ok:true,wrong:true};if(el.disabled||el.readOnly)return {ok:true,disabled:true};el.scrollIntoView({block:'center',behavior:'instant'});el.focus();let a=document.activeElement;while(a&&a.shadowRoot&&a.shadowRoot.activeElement)a=a.shadowRoot.activeElement;if(a!==el&&!el.contains(a))return {ok:true,covered:true};if(field)el.select();else{const s=getSelection();s.removeAllRanges();const r=document.createRange();r.selectNodeContents(el);s.addRange(r)}return {ok:true}`
		if e := bs.isolated(ctx, t, c, st, body, &p, live); e != nil {
			return nil, stamp{}, e
		}
		if e := p.refusal(); e != nil {
			return nil, stamp{}, e
		}
		steps = keyOf("Delete").events()
		if k.Text != "" {
			steps = [][2]any{{"Input.insertText", map[string]any{"text": k.Text}}}
		}
	default:
		var p point
		var done bool
		var e error
		if steps, p, done, e = bs.pointer(ctx, t, c, st, op, k, live); e != nil {
			return nil, stamp{}, e
		}
		if done {
			return map[string]any{}, st, nil
		}
		guard = bs.hitGuard(ctx, t, c, live, p.X, p.Y)
	}
	if op == "type" || op == "press" || op == "fill" {
		guard = bs.focusGuard(ctx, t, c, live)
	}
	if e := bs.dispatch(ctx, t, st, live, guard, steps...); e != nil {
		return nil, stamp{}, e
	}
	return bs.settle(ctx, t, c, o, st, map[string]any{})
}

func (bs *browserSession) pointer(ctx context.Context, t *tab, c claims, st stamp, op string, k call, live func() bool) ([][2]any, point, bool, error) {
	var p point
	if e := bs.isolated(ctx, t, c, st, resolveJS(k.Ref)+pointJS, &p, live); e != nil {
		return nil, p, false, e
	}
	if e := p.refusal(); e != nil {
		return nil, p, false, e
	}
	switch op {
	case "hover":
		return [][2]any{mouse("mouseMoved", p.X, p.Y, "", 0)}, p, false, nil
	case "dblclick":
		return clicks(p.X, p.Y, 2), p, false, nil
	case "check", "uncheck":
		if !p.Checkable || op == "uncheck" && p.Radio && p.Checked {
			return nil, p, false, refusal("E_NOT_ACTIONABLE")
		}
		if p.Checked == (op == "check") {
			return nil, p, true, nil
		}
	}
	return clicks(p.X, p.Y, 1), p, false, nil
}

func (bs *browserSession) hitGuard(ctx context.Context, t *tab, c claims, live func() bool, x, y float64) func(stamp) error {
	return func(st stamp) error {
		var p point
		if e := bs.isolated(ctx, t, c, st, hitGuardJS(x, y), &p, live); e != nil {
			return e
		}
		return p.refusal()
	}
}

type entries struct {
	CurrentIndex int
	Entries      []struct {
		ID  int
		URL string
	}
}

func (bs *browserSession) history(ctx context.Context, t *tab, c claims, o *protect.Origins, st stamp, back bool) (map[string]any, stamp, error) {
	bs.mu.Lock()
	within := t.within
	bs.mu.Unlock()
	var h entries
	if t.call(ctx, bs, "Page.getNavigationHistory", map[string]any{}, &h) != nil {
		return nil, stamp{}, unsupported
	}
	i := h.CurrentIndex + 1
	if back {
		i = h.CurrentIndex - 1
	}
	if i < 0 || i >= len(h.Entries) {
		return nil, stamp{}, invalid
	}
	if !matches(c.Allow, h.Entries[i].URL, o) {
		return nil, stamp{}, denied
	}
	dest := h.Entries[i]
	if t.call(ctx, bs, "Page.navigateToHistoryEntry", map[string]any{"entryId": dest.ID}, nil) != nil {
		return nil, stamp{}, unsupported
	}
	return bs.arrival(ctx, t, c, o, st, func(now stamp) bool {
		var n entries
		if now.f.URL != dest.URL || t.call(ctx, bs, "Page.getNavigationHistory", map[string]any{}, &n) != nil || n.CurrentIndex < 0 || n.CurrentIndex >= len(n.Entries) || n.Entries[n.CurrentIndex].ID != dest.ID || n.Entries[n.CurrentIndex].URL != now.f.URL {
			return false
		}
		bs.mu.Lock()
		defer bs.mu.Unlock()
		return t.within != within && t.generation == now.gen
	})
}

func (bs *browserSession) evaluate(ctx context.Context, t *tab, c claims, o *protect.Origins, st stamp, expression string, live func() bool) (map[string]any, stamp, error) {
	bs.mu.Lock()
	main, same := t.main, t.generation == st.gen
	bs.mu.Unlock()
	if main == "" || !same || !live() {
		return nil, stamp{}, denied
	}
	expr := "(async()=>{const __slicc_v=(" + expression + "\n);return typeof __slicc_v==='function'?await __slicc_v():await __slicc_v})()"
	var r struct {
		Result struct {
			Type  string
			Value json.RawMessage
		}
		ExceptionDetails *struct {
			Text      string
			Exception struct{ Description string }
		}
	}
	if bs.c.Call(ctx, t.session, "Runtime.evaluate", map[string]any{"expression": expr, "uniqueContextId": main, "returnByValue": true, "awaitPromise": true, "timeout": 4000}, &r) != nil {
		return nil, stamp{}, denied
	}
	result := map[string]any{}
	if d := r.ExceptionDetails; d != nil {
		result["exception"] = clip(firstNonEmpty(d.Exception.Description, d.Text), 2000)
	} else if len(r.Result.Value) > 0 {
		if len(r.Result.Value) > maxResult {
			return nil, stamp{}, tooLarge
		}
		result["value"] = r.Result.Value
	} else {
		result["value"] = nil
		result["type"] = r.Result.Type
	}
	return bs.settle(ctx, t, c, o, st, result)
}

func firstNonEmpty(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}

func (bs *browserSession) cookies(ctx context.Context, t *tab, st stamp, name string, live func() bool) (map[string]any, stamp, error) {
	var r struct {
		Cookies []map[string]any
	}
	if !live() || t.call(ctx, bs, "Network.getCookies", map[string]any{"urls": []string{st.f.URL}}, &r) != nil {
		return nil, stamp{}, unsupported
	}
	out := []map[string]any{}
	size := 0
	for _, k := range r.Cookies {
		if name != "" && k["name"] != name {
			continue
		}
		v := map[string]any{}
		for _, f := range []string{"name", "value", "domain", "path", "expires", "httpOnly", "secure", "sameSite", "session"} {
			if x, ok := k[f]; ok {
				v[f] = x
			}
		}
		raw, _ := json.Marshal(v)
		if size += len(raw); size > maxResult {
			return nil, stamp{}, tooLarge
		}
		out = append(out, v)
	}
	bs.mu.Lock()
	same := t.generation == st.gen
	bs.mu.Unlock()
	if !same || !live() {
		return nil, stamp{}, denied
	}
	return map[string]any{"cookies": out}, st, nil
}

func (bs *browserSession) storage(ctx context.Context, t *tab, c claims, st stamp, k call, live func() bool) (map[string]any, stamp, error) {
	area := "localStorage"
	if k.Area == "session" {
		area = "sessionStorage"
	}
	body := `const s=` + area + `;`
	if k.Key != "" {
		body += `return {ok:true,items:{[` + literal(k.Key) + `]:s.getItem(` + literal(k.Key) + `)}}`
	} else {
		body += `const items=Object.create(null);let size=2;for(let i=0;i<s.length;i++){const key=s.key(i);const v=s.getItem(key);size+=JSON.stringify(key).length+JSON.stringify(v).length+2;if(size>` + literal(maxResult) + `)return {ok:true,tooLarge:true};items[key]=v}return {ok:true,items}`
	}
	var r struct {
		OK       bool
		TooLarge bool
		Items    map[string]*string
	}
	if e := bs.isolated(ctx, t, c, st, body, &r, live); e != nil {
		return nil, stamp{}, e
	}
	if r.TooLarge {
		return nil, stamp{}, tooLarge
	}
	raw, _ := json.Marshal(r.Items)
	if len(raw) > maxResult {
		return nil, stamp{}, tooLarge
	}
	return map[string]any{"items": r.Items}, st, nil
}

type key struct {
	key, code, text string
	keyCode, mods   int
}

var namedKeys = map[string]key{
	"Enter": {"Enter", "Enter", "\r", 13, 0}, "Tab": {"Tab", "Tab", "", 9, 0}, "Escape": {"Escape", "Escape", "", 27, 0},
	"Backspace": {"Backspace", "Backspace", "", 8, 0}, "Delete": {"Delete", "Delete", "", 46, 0},
	"ArrowUp": {"ArrowUp", "ArrowUp", "", 38, 0}, "ArrowDown": {"ArrowDown", "ArrowDown", "", 40, 0},
	"ArrowLeft": {"ArrowLeft", "ArrowLeft", "", 37, 0}, "ArrowRight": {"ArrowRight", "ArrowRight", "", 39, 0},
	"Home": {"Home", "Home", "", 36, 0}, "End": {"End", "End", "", 35, 0}, "PageUp": {"PageUp", "PageUp", "", 33, 0},
	"PageDown": {"PageDown", "PageDown", "", 34, 0}, "Space": {" ", "Space", " ", 32, 0},
}

var modifiers = map[string]int{"Alt": 1, "Control": 2, "Ctrl": 2, "Meta": 4, "Shift": 8}

func keyOf(s string) *key {
	parts := strings.Split(s, "+")
	mods := 0
	for _, m := range parts[:len(parts)-1] {
		bit, ok := modifiers[m]
		if !ok {
			return nil
		}
		mods |= bit
	}
	last := parts[len(parts)-1]
	for name, k := range namedKeys {
		if strings.EqualFold(name, last) {
			k.mods = mods
			return &k
		}
	}
	if utf8.RuneCountInString(last) != 1 {
		return nil
	}
	r, _ := utf8.DecodeRuneInString(last)
	if r < 0x20 || r == 0x7f {
		return nil
	}
	k := key{key: last, text: last, mods: mods}
	switch {
	case r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z':
		up := strings.ToUpper(last)
		k.code, k.keyCode = "Key"+up, int(up[0])
	case r >= '0' && r <= '9':
		k.code, k.keyCode = "Digit"+last, int(r)
	}
	if mods&^8 != 0 {
		k.text = ""
	}
	return &k
}

func (k key) events() [][2]any {
	down := map[string]any{"type": "rawKeyDown", "key": k.key, "code": k.code, "windowsVirtualKeyCode": k.keyCode, "modifiers": k.mods}
	if k.text != "" {
		down["type"], down["text"], down["unmodifiedText"] = "keyDown", k.text, k.text
	}
	up := map[string]any{"type": "keyUp", "key": k.key, "code": k.code, "windowsVirtualKeyCode": k.keyCode, "modifiers": k.mods}
	return [][2]any{{"Input.dispatchKeyEvent", down}, {"Input.dispatchKeyEvent", up}}
}
