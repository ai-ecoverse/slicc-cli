package cdp

import (
	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

const refusedFrameScope = "this operation cannot be scoped to the parent document without including a protected iframe"

type parentDOMCall struct {
	page     *target
	revision uint64
	epoch    uint64
}

type parentDOMRequest struct {
	parentDOMCall
	childGeneration uint64
}

type parentDOMView struct {
	call       parentDOMCall
	nodes      map[int64]bool
	children   map[string]*childDocument
	inheriting map[string]bool
	generation uint64
}

type parentDOMSnapshot struct {
	call       parentDOMCall
	blocked    map[string]bool
	documents  map[string]*childDocument
	generation uint64
	mixed      bool
}

func (g *guard) parentDocumentLocked(session string) (*session, *target) {
	s := g.sessions[session]
	if s == nil || s.typ != "page" || s.refused {
		return nil, nil
	}
	nt := g.navTargets[s.target]
	if nt == nil || !nt.done || nt.failed || nt.historyLocked || nt.confirm != nil && (!nt.confirm.done || nt.confirm.failed) {
		return nil, nil
	}
	t := g.targets[s.target]
	if t == nil || t.gone || t.protected || g.targetLoadedLocked(t) || protect.Inheriting(t.url) || chromeErrorDocument(t.url) {
		return nil, nil
	}
	return s, t
}

func invalidatesParentNodes(method string) bool {
	switch method {
	case "DOM.documentUpdated", "DOM.childNodeRemoved", "DOM.childNodeInserted", "DOM.setChildNodes", "DOM.shadowRootPopped", "DOM.shadowRootPushed", "DOM.distributedNodesUpdated", "DOM.pseudoElementRemoved":
		return true
	}
	return false
}

func (g *guard) resetParentDOMLocked(session string) {
	if s := g.sessions[session]; s != nil {
		s.domGen++
		s.parentDOM = nil
	}
}

func (g *guard) noteParentDOMCallLocked(c *command) {
	if c.method == "DOM.disable" {
		g.resetParentDOMLocked(c.session)
	}
	if c.method != "DOM.getDocument" {
		return
	}
	s, page := g.parentDocumentLocked(c.session)
	if s == nil {
		return
	}
	if s.parentCalls == nil {
		s.parentCalls = map[int64]parentDOMRequest{}
	}
	s.parentCalls[c.id] = parentDOMRequest{parentDOMCall{page, page.documentRevision, s.domGen}, page.childGeneration}
}

func (g *guard) parentDOMSnapshotLocked(session string, id int64) *parentDOMSnapshot {
	s, page := g.parentDocumentLocked(session)
	if s == nil {
		return nil
	}
	call, ok := s.parentCalls[id]
	if !ok {
		return nil
	}
	docs := make(map[string]*childDocument, len(page.childDocuments))
	for id, document := range page.childDocuments {
		docs[id] = document
	}
	return &parentDOMSnapshot{call: call.parentDOMCall, blocked: g.protectedFrameIDsLocked(page.id), documents: docs, generation: page.childGeneration, mixed: g.framesProtectedLocked(page.id)}
}

func parentDOMAdmittedNode(c *command) bool {
	if _, ok := c.params["nodeId"]; !ok {
		return false
	}
	switch c.method {
	case "DOM.focus", "DOM.getAttributes", "DOM.getBoxModel", "DOM.getContentQuads", "DOM.scrollIntoViewIfNeeded":
		return len(c.params) == 1
	case "DOM.querySelector", "DOM.querySelectorAll":
		_, ok := c.params["selector"].(string)
		return ok && len(c.params) == 2
	case "DOM.setAttributeValue":
		_, name := c.params["name"].(string)
		_, value := c.params["value"].(string)
		return name && value && len(c.params) == 3
	case "DOM.removeAttribute":
		_, ok := c.params["name"].(string)
		return ok && len(c.params) == 2
	}
	return false
}

func (g *guard) parentDOMAdmittedLocked(c *command) bool {
	s, page := g.parentDocumentLocked(c.session)
	if s == nil {
		return false
	}
	if c.method == "DOM.getDocument" {
		return true
	}
	v := s.parentDOM
	if v == nil || v.call != (parentDOMCall{page, page.documentRevision, s.domGen}) || !parentDOMAdmittedNode(c) {
		return false
	}
	id, ok := childDocMessageID(c.params["nodeId"])
	return ok && v.nodes[id]
}

func (g *guard) parentEventAttributedLocked(m *message) bool {
	s, page := g.parentDocumentLocked(m.SessionID)
	if s == nil || s.parentDOM == nil || s.parentDOM.call != (parentDOMCall{page, page.documentRevision, s.domGen}) {
		return false
	}
	p, ok := decodeObject(m.Params)
	if !ok {
		return false
	}
	id, ok := childDocMessageID(p["nodeId"])
	if !ok || !s.parentDOM.nodes[id] {
		return false
	}
	switch m.Method {
	case "DOM.characterDataModified":
		_, value := p["characterData"].(string)
		return len(p) == 2 && value
	case "DOM.attributeModified":
		_, name := p["name"].(string)
		_, value := p["value"].(string)
		return len(p) == 3 && name && value
	case "DOM.attributeRemoved":
		_, name := p["name"].(string)
		return len(p) == 2 && name
	case "DOM.childNodeCountUpdated":
		_, count := childDocMessageID(p["childNodeCount"])
		return len(p) == 2 && count
	default:
		return false
	}
}

func (g *guard) acceptParentDOMLocked(m *message, st *childDocStripState) bool {
	s := g.sessions[m.SessionID]
	if s == nil || m.ID == nil {
		return true
	}
	call, ok := s.parentCalls[*m.ID]
	if !ok {
		return true
	}
	delete(s.parentCalls, *m.ID)
	page := g.targets[s.target]
	if page != call.page || page.gone || page.documentRevision != call.revision || s.domGen != call.epoch || page.childGeneration != call.childGeneration || page.childEvidenceFull {
		return false
	}
	if st == nil || st.parentResult == nil {
		s.parentDOM = nil
		return !g.framesProtectedLocked(s.target)
	}
	view := st.parentResult
	if !g.parentViewCurrentLocked(m.SessionID, view) {
		return false
	}
	s.parentDOM = view
	return true
}

func (g *guard) parentViewCurrentLocked(session string, v *parentDOMView) bool {
	s, page := g.parentDocumentLocked(session)
	if s == nil || v.call != (parentDOMCall{page, page.documentRevision, s.domGen}) {
		return false
	}
	blocked := g.protectedFrameIDsLocked(s.target)
	mixed := g.framesProtectedLocked(s.target)
	for id, witness := range v.children {
		if blocked[id] || page.childDocuments[id] != witness || witness == nil && page.childGeneration != v.generation || mixed && (id == "" || v.inheriting[id] && (witness == nil || !witness.ordinary)) {
			return false
		}
	}
	return true
}
