package protect

import (
	"runtime"
	"strings"
	"sync"

	browsers "github.com/ai-ecoverse/slicc-browsers"
	"github.com/ai-ecoverse/slicc-browsers/engine"
)

type operation uint8

const (
	loadedOp operation = iota
	readOnlyOp
	targetOp
	unparseableOp
	cookieOp
	storageOp
	extensionOp
	sheetOriginOp
)

type input struct {
	op       operation
	raw, typ string
	previous bool
	opener   Opener
	ev       Evidence
}

const memoSize = 4096

var sharedMemo decisionMemo

type decisionMemo struct {
	mu      sync.Mutex
	entries map[input]int
	slots   []slot
	hand    int
}

type slot struct {
	key   input
	value bool
	used  bool
}

func (o *Origins) refuses(k input) bool {
	v, ok := o.decide(k)
	return !ok || v
}

func (o *Origins) decide(k input) (bool, bool) {
	defer runtime.KeepAlive(o)
	e := o.classifier()
	m := &sharedMemo
	if o != nil && o.engine != nil {
		m = &o.memo
	}
	cacheable := len(k.raw)+len(k.typ)+len(k.ev.DocumentURL)+len(k.ev.UnreachableURL)+len(k.ev.ContextOrigin) <= 2048
	if cacheable {
		if v, ok := m.get(k); ok {
			return v, true
		}
	}
	v, err := k.evaluate(e)
	if err != nil {
		return false, false
	}
	if cacheable {
		m.put(k, v)
	}
	return v, true
}

func (m *decisionMemo) get(k input) (bool, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	i, ok := m.entries[k]
	if !ok {
		return false, false
	}
	m.slots[i].used = true
	return m.slots[i].value, true
}

func (m *decisionMemo) put(k input, v bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.entries[k]; exists {
		return
	}
	k.raw, k.typ = strings.Clone(k.raw), strings.Clone(k.typ)
	k.ev.DocumentURL = strings.Clone(k.ev.DocumentURL)
	k.ev.UnreachableURL = strings.Clone(k.ev.UnreachableURL)
	k.ev.ContextOrigin = strings.Clone(k.ev.ContextOrigin)
	if m.entries == nil {
		m.entries = make(map[input]int)
	}
	if len(m.slots) < memoSize {
		m.entries[k] = len(m.slots)
		m.slots = append(m.slots, slot{k, v, true})
		return
	}
	for m.slots[m.hand].used {
		m.slots[m.hand].used = false
		m.hand = (m.hand + 1) % memoSize
	}
	delete(m.entries, m.slots[m.hand].key)
	m.entries[k] = m.hand
	m.slots[m.hand] = slot{k, v, true}
	m.hand = (m.hand + 1) % memoSize
}

func (k input) evaluate(e *engine.Engine) (bool, error) {
	switch k.op {
	case loadedOp:
		return e.URL(k.raw)
	case readOnlyOp:
		return e.URLReadOnly(k.raw)
	case targetOp:
		return k.target(e)
	case unparseableOp:
		return e.Unparseable(k.raw)
	case cookieOp:
		return e.CookieDomain(k.raw)
	case storageOp:
		s, err := e.StorageKey(k.raw)
		return s.Protected, err
	case extensionOp:
		return e.ExtensionFrame(k.raw)
	case sheetOriginOp:
		c, err := e.URLClass(k.raw)
		return c.Protected && (c.Role == engine.Seven || c.Role == engine.Slicc || c.Role == engine.Extra), err
	default:
		panic("unknown guard operation")
	}
}

func (k input) target(e *engine.Engine) (bool, error) {
	ev := k.ev
	if ev.DocumentURL == rules.ErrorPage.URL && ev.UnreachableURL == k.raw && !ev.Navigating {
		if invalid, err := e.Unparseable(k.raw); invalid || err != nil {
			return true, err
		}
	}
	facts := engine.TargetFacts{URL: k.raw, Type: k.typ, Previous: k.previous, ContextOrigin: ev.ContextOrigin, DocumentURL: ev.DocumentURL, UnreachableURL: &ev.UnreachableURL, Navigating: ev.Navigating}
	switch k.opener {
	case OpenerProtected:
		facts.Opener = browsers.OpenerProtected
	case OpenerUnprotected:
		facts.Opener = browsers.OpenerUnprotected
	case OpenerUnknown:
		facts.Opener = browsers.OpenerUnknown
	}
	return e.Target(facts)
}
