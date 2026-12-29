package lease

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/protect"
	jose "github.com/go-jose/go-jose/v4"
)

type Pending struct {
	Request  string   `json:"request"`
	JKT      string   `json:"jkt"`
	Browser  string   `json:"browser"`
	Link     string   `json:"link"`
	Allow    []Rule   `json:"allow"`
	Can      []string `json:"can,omitempty"`
	TTL      int      `json:"ttlSeconds,omitempty"`
	Parent   string   `json:"parent,omitempty"`
	ReviewBy int64    `json:"reviewBy,omitempty"`
}
type Active struct {
	Form    string   `json:"ordinaryForm,omitempty"`
	Lease   string   `json:"lease"`
	JKT     string   `json:"jkt"`
	Browser string   `json:"browser"`
	Link    string   `json:"link"`
	Allow   []Rule   `json:"allow"`
	Can     []string `json:"can,omitempty"`
	Exp     int64    `json:"exp"`
	Granted int64    `json:"granted,omitempty"`
	Asks    []Ask    `json:"asks,omitempty"`
	Live    bool     `json:"live,omitempty"`
}
type Snapshot struct {
	Pending []Pending `json:"pending"`
	Active  []Active  `json:"active"`
}
type Decision struct {
	jwt string
	err error
}
type pending struct {
	Pending
	deliver chan Decision
	done    <-chan struct{}
	until   time.Time
}
type active struct {
	claims
	form    formGrant
	tab     *tab
	ctx     context.Context
	cancel  context.CancelFunc
	timer   *time.Timer
	granted int64
	live    bool
	asks    []Ask
	notify  func(Scope)
}
type Broker struct {
	retiring                               sync.WaitGroup
	mu                                     sync.Mutex
	browser, link, epoch, issuer, audience string
	public                                 verifyKey
	signer                                 jose.Signer
	origins                                *protect.Origins
	bs                                     *browserSession
	pending                                map[string]*pending
	active                                 map[string]*active
	slots                                  chan struct{}
	closed                                 bool
	history                                []Record
}

func New(ctx context.Context, browser, label string, protected []string) (*Broker, error) {
	o, e := protect.New(protected)
	if e != nil {
		return nil, e
	}
	pub, priv, e := ed25519.GenerateKey(rand.Reader)
	if e != nil {
		return nil, e
	}
	signer, e := jose.NewSigner(jose.SigningKey{Algorithm: alg, Key: signingKey{priv}}, (&jose.SignerOptions{}).WithType(typ))
	if e != nil {
		return nil, e
	}
	bs, e := openBrowser(ctx, browser, o)
	if e != nil {
		return nil, e
	}
	i := id()
	b := &Broker{browser: browser, link: label, epoch: id(), issuer: "urn:slicc:broker:" + i, audience: "urn:slicc:cdp-lease:" + i, public: verifyKey{pub}, signer: signer, origins: o, bs: bs, pending: map[string]*pending{}, active: map[string]*active{}, slots: make(chan struct{}, 16)}
	go func() { <-bs.c.Done(); b.Close() }()
	return b, nil
}
func (b *Broker) Done() <-chan struct{} { return b.bs.c.Done() }
func (b *Broker) Close() {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.closed = true
	for id := range b.active {
		b.retire(id, false)
	}
	for id := range b.pending {
		b.reject(id, retired)
	}
	b.mu.Unlock()
	done := make(chan struct{})
	go func() {
		b.retiring.Wait()
		b.bs.stopCleanup()
		b.bs.cleanup.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		b.bs.stopCleanup()
	}
	_ = b.bs.c.Close()
	select {
	case <-done:
	case <-time.After(250 * time.Millisecond):
	}
}
func (b *Broker) reject(id string, e error) {
	if p := b.pending[id]; p != nil {
		delete(b.pending, id)
		p.deliver <- Decision{err: e}
	}
}
func (b *Broker) retire(id string, keepTab bool) {
	a := b.active[id]
	if a == nil {
		return
	}
	delete(b.active, id)
	a.timer.Stop()
	a.cancel()
	if !keepTab {
		b.retiring.Go(func() { b.bs.discard(a.tab) })
	}
	for k, p := range b.pending {
		if p.Parent == id {
			b.reject(k, retired)
		}
	}
}
func (p *pending) stale() bool {
	select {
	case <-p.done:
		return true
	default:
		return !time.Now().Before(p.until)
	}
}
func (b *Broker) register(jkt string, o open, done <-chan struct{}) (*pending, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil, retired
	}
	if len(b.pending) >= 16 {
		return nil, busy
	}
	for _, p := range b.pending {
		if !p.stale() && p.JKT == jkt && p.Parent == o.Parent {
			return nil, busy
		}
	}
	if o.Parent != "" {
		a := b.active[o.Parent]
		if a == nil || a.CNF.JKT != jkt || a.Exp <= time.Now().Unix() {
			return nil, retired
		}
		if len(o.Allow)+len(a.Allow) > 8 || o.Can != nil && !slices.Equal(o.Can, effective(a.Can)) {
			return nil, invalid
		}
		for _, r := range o.Allow {
			if r.Kind != "exact" || slices.Contains(a.Allow, r) {
				return nil, invalid
			}
		}
	}
	until := time.Now().Add(5 * time.Minute)
	p := &pending{Pending: Pending{Request: id(), JKT: jkt, Browser: b.browser, Link: b.link, Allow: slices.Clone(o.Allow), Can: slices.Clone(o.Can), TTL: o.TTL, Parent: o.Parent, ReviewBy: until.Unix()}, deliver: make(chan Decision, 1), done: done, until: until}
	b.pending[p.Request] = p
	return p, nil
}
func (b *Broker) List() Snapshot {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := Snapshot{Pending: []Pending{}, Active: []Active{}}
	for _, p := range b.pending {
		if !p.stale() {
			s.Pending = append(s.Pending, p.Pending)
		}
	}
	for _, a := range b.active {
		if time.Now().Unix() < a.Exp {
			s.Active = append(s.Active, Active{Form: a.form.end, Lease: a.ID, JKT: a.CNF.JKT, Browser: b.browser, Link: b.link, Allow: slices.Clone(a.Allow), Can: slices.Clone(a.Can), Exp: a.Exp, Granted: a.granted, Asks: slices.Clone(a.asks), Live: a.live})
		}
	}
	sort.Slice(s.Pending, func(i, j int) bool { return s.Pending[i].Request < s.Pending[j].Request })
	sort.Slice(s.Active, func(i, j int) bool { return s.Active[i].Lease < s.Active[j].Lease })
	return s
}
func (b *Broker) Deny(id string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pending[id] == nil {
		return retired
	}
	b.reject(id, rejected)
	return nil
}
func (b *Broker) Revoke(id string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.active[id] == nil {
		return retired
	}
	b.retire(id, false)
	return nil
}
func (b *Broker) Approve(id_ string) error {
	_, err := b.ApproveID(id_)
	return err
}
func (b *Broker) ApproveID(id_ string) (string, error) {
	return b.ApproveScope(id_, nil, nil)
}
func (b *Broker) ApproveScope(id_ string, allow []Rule, can []string) (string, error) {
	return b.approve(id_, allow, can, "")
}
func (b *Broker) ApproveForm(id_, end string) (string, error) {
	if end == "" {
		return "", invalid
	}
	return b.approve(id_, nil, nil, end)
}
func (b *Broker) approvable(p *pending, allow []Rule, can []string, form string) error {
	if allow != nil && (p.Parent != "" || len(allow) == 0 || !subset(allow, p.Allow) || !ValidRules(allow, b.origins)) {
		return invalid
	}
	if can != nil && (p.Parent != "" || !ValidCan(can) || !subset(can, effective(p.Can))) {
		return invalid
	}
	if form != "" && (p.Parent != "" || !slices.Equal(effective(p.Can), []string{CanRead}) || !FormEndpoint(form, p.Allow, b.origins)) {
		return denied
	}
	return nil
}
func (b *Broker) approve(id_ string, allow []Rule, can []string, form string) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	p := b.pending[id_]
	if b.closed || p == nil || p.stale() {
		return "", retired
	}
	if e := b.approvable(p, allow, can, form); e != nil {
		return "", e
	}
	if len(b.active) >= 4 && p.Parent == "" {
		return "", busy
	}
	end := time.Now().Unix() + int64(p.TTL)
	rules := slices.Clone(p.Allow)
	if allow != nil {
		rules = slices.DeleteFunc(rules, func(r Rule) bool { return !slices.Contains(allow, r) })
	}
	grantCan := slices.Clone(p.Can)
	if can != nil && p.Can != nil {
		grantCan = slices.DeleteFunc(grantCan, func(c string) bool { return !slices.Contains(can, c) })
	}
	t := new(tab)
	if p.Parent != "" {
		a := b.active[p.Parent]
		if a == nil || a.Exp <= time.Now().Unix() || a.CNF.JKT != p.JKT {
			return "", retired
		}
		t = a.tab
		rules = append(slices.Clone(a.Allow), rules...)
		end = a.Exp
		grantCan = slices.Clone(a.Can)
	}
	c := claims{Iss: b.issuer, Aud: b.audience, ID: id(), Exp: end, CNF: confirmation{p.JKT}, Epoch: b.epoch, Allow: rules, Can: grantCan}
	jwt, e := b.sign(c)
	if e != nil {
		return "", e
	}
	if c.Exp <= time.Now().Unix() {
		return "", expired
	}
	delete(b.pending, id_)
	if p.Parent != "" {
		b.retire(p.Parent, true)
	}
	ctx, cancel := context.WithCancel(context.Background())
	a := &active{claims: c, ctx: ctx, cancel: cancel, tab: t, granted: time.Now().Unix(), form: formGrant{end: form, tag: id()}}
	a.timer = time.AfterFunc(time.Until(time.Unix(end, 0)), func() { b.expire(a) })
	b.active[c.ID] = a
	p.deliver <- Decision{jwt: jwt}
	return c.ID, nil
}
func (b *Broker) current(c claims) (*active, error) { return b.currentAt(c, time.Now()) }
func (b *Broker) currentAt(c claims, now time.Time) (*active, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if now.Unix() >= c.Exp {
		return nil, expired
	}
	a := b.active[c.ID]
	if a == nil || b.closed || a.ctx.Err() != nil || a.CNF != c.CNF || a.Exp != c.Exp || !slices.Equal(a.Allow, c.Allow) || !slices.Equal(a.Can, c.Can) {
		return nil, retired
	}
	return a, nil
}
func (b *Broker) liveLocked(a *active) (claims, error) {
	if b.closed || b.active[a.ID] != a || a.ctx.Err() != nil {
		return claims{}, retired
	}
	if time.Now().Unix() >= a.Exp {
		return claims{}, expired
	}
	c := a.claims
	c.Allow, c.Can = slices.Clone(a.Allow), slices.Clone(a.Can)
	return c, nil
}
func (b *Broker) permits(a *active, then claims, op, doc string) error {
	cur, e := b.liveLocked(a)
	if e != nil {
		return e
	}
	if !a.formOp(op) && !slices.Contains(effective(cur.Can), opCan[op]) || !subset(then.Allow, cur.Allow) {
		return denied
	}
	if doc != "" && doc != "about:blank" && !matches(cur.Allow, doc, b.origins) {
		return denied
	}
	return nil
}
func (b *Broker) live(a *active) (claims, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.liveLocked(a)
}
func (b *Broker) record(r Record) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.history = append(b.history, r)
	if len(b.history) > 256 {
		b.history = slices.Clone(b.history[len(b.history)-256:])
	}
}
func (b *Broker) History() []Record {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.history)
}
func (b *Broker) changed(a *active) {
	if a.notify != nil {
		a.notify(Scope{Allow: slices.Clone(a.Allow), Can: effective(slices.Clone(a.Can)), Exp: a.Exp})
	}
}
func (b *Broker) mutable(lease string) (*active, error) {
	a := b.active[lease]
	if b.closed || a == nil || a.ctx.Err() != nil || time.Now().Unix() >= a.Exp {
		return nil, retired
	}
	if !a.live {
		return nil, unsupported
	}
	return a, nil
}
func (b *Broker) expire(a *active) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.active[a.ID] != a {
		return
	}
	if left := time.Until(time.Unix(a.Exp, 0)); left > 0 {
		a.timer.Reset(left)
		return
	}
	b.retire(a.ID, false)
}
func (b *Broker) Extend(lease string, d time.Duration) (int64, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	a, e := b.mutable(lease)
	if e != nil {
		return 0, e
	}
	now := time.Now().Unix()
	end := min(a.Exp+int64(d/time.Second), now+MaxTTL)
	if d <= 0 || end <= a.Exp {
		return a.Exp, invalid
	}
	a.Exp = end
	a.timer.Reset(time.Until(time.Unix(end, 0)))
	b.changed(a)
	return end, nil
}
func (b *Broker) SetCan(lease string, can []string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	a, e := b.mutable(lease)
	if e != nil {
		return e
	}
	if !ValidCan(can) || can == nil {
		return invalid
	}
	a.Can = slices.Clone(can)
	b.changed(a)
	return nil
}
func (b *Broker) SetAllow(lease string, allow []Rule) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	a, e := b.mutable(lease)
	if e != nil {
		return e
	}
	if !ValidRules(allow, b.origins) {
		return invalid
	}
	a.Allow = slices.Clone(allow)
	b.changed(a)
	return nil
}
func (b *Broker) ask(a *active, c expandArgs) (map[string]any, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, e := b.liveLocked(a); e != nil {
		return nil, e
	}
	var rules []Rule
	for _, r := range c.Allow {
		if !slices.Contains(a.Allow, r) && !slices.Contains(rules, r) {
			rules = append(rules, r)
		}
	}
	var can []string
	for _, x := range c.Can {
		if !slices.Contains(effective(a.Can), x) && !slices.Contains(can, x) {
			can = append(can, x)
		}
	}
	if len(rules) == 0 && len(can) == 0 {
		return map[string]any{"granted": true}, nil
	}
	if len(a.asks) >= 4 || len(rules)+len(a.Allow) > 8 || len(rules) > 0 && !ValidRules(append(slices.Clone(a.Allow), rules...), b.origins) {
		return nil, busy
	}
	k := Ask{ID: id(), Allow: rules, Can: can, At: time.Now().Unix()}
	a.asks = append(a.asks, k)
	return map[string]any{"queued": true, "ask": k.ID}, nil
}
func (b *Broker) AnswerAsk(lease, ask string, approve bool) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	a, e := b.mutable(lease)
	if e != nil {
		return e
	}
	i := slices.IndexFunc(a.asks, func(k Ask) bool { return k.ID == ask })
	if i < 0 {
		return retired
	}
	k := a.asks[i]
	a.asks = slices.Delete(a.asks, i, i+1)
	if !approve {
		return nil
	}
	allow := append(slices.Clone(a.Allow), k.Allow...)
	can := CanonicalCan(append(effective(slices.Clone(a.Can)), k.Can...))
	if !ValidRules(allow, b.origins) || !ValidCan(can) {
		return invalid
	}
	a.Allow, a.Can = allow, can
	b.changed(a)
	return nil
}
func (b *Broker) action(parent context.Context, a *active, op string, args json.RawMessage, send func(any) bool) (err error) {
	c, ok := parseCall(op, args)
	start := time.Now()
	size, outcome := 0, ""
	defer func() {
		out := "ok"
		if err != nil {
			out = err.Error()
		} else if outcome != "" {
			out = outcome
		}
		b.record(Record{At: start, Lease: a.ID, Op: op, Detail: c.detail(op), Outcome: out, Size: size})
	}()
	if _, known := callFields[op]; !known {
		return unsupported
	}
	if !ok {
		return invalid
	}
	now, e := b.live(a)
	if e != nil {
		return e
	}
	if !a.formOp(op) {
		if now.Can == nil && op != "goto" && op != "snapshot" {
			return unsupported
		}
		if !slices.Contains(effective(now.Can), opCan[op]) {
			return denied
		}
	}
	if op == "goto" && !matches(now.Allow, c.URL, b.origins) {
		return denied
	}
	if !a.tab.gate.TryLock() {
		return busy
	}
	defer a.tab.gate.Unlock()
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	live := func() bool {
		b.mu.Lock()
		defer b.mu.Unlock()
		return b.permits(a, now, op, "") == nil
	}
	result, st, e := b.dispatch(ctx, a, now, op, c, live)
	if e != nil {
		return e
	}
	withheld := func(e error) error {
		if a.formOp(op) {
			return unknown
		}
		return e
	}
	b.bs.mu.Lock()
	defer b.bs.mu.Unlock()
	b.mu.Lock()
	defer b.mu.Unlock()
	if e := b.permits(a, now, op, st.f.URL); e != nil {
		return withheld(e)
	}
	if a.tab.generation != st.gen {
		return withheld(denied)
	}
	if _, thrown := result["exception"]; thrown {
		outcome = "exception"
	}
	if raw, e := json.Marshal(result); e == nil && len(result) > 0 {
		size = len(raw)
	}
	if !send(result) {
		return withheld(busy)
	}
	return nil
}
func (b *Broker) dispatch(ctx context.Context, a *active, c claims, op string, k call, live func() bool) (map[string]any, stamp, error) {
	switch {
	case a.formOp(op):
		return b.bs.formAction(ctx, a, c, b.origins, op, k, live)
	case a.form.end != "" && op == "snapshot":
		return b.bs.formSnapshot(ctx, a, c, b.origins, k, live)
	}
	a.form.forget()
	return b.bs.action(ctx, a.tab, c, b.origins, op, k, live)
}
