package cdp

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/protect"

	"github.com/ai-ecoverse/slicc-cli/internal/link"
)

const (
	refusedTarget       = "target is on seven's origin"
	refusedAncestry     = "unresolved ancestry"
	refusedCookies      = "cookies on seven's origin"
	refusedLost         = "slicc lost track of the browser's targets"
	refusedPaused       = "slicc didn't pass this paused request to the page, so it could be seven's"
	refusedRedirect     = "that URL redirects to seven's origin"
	refusedReplayXHR    = "Network.replayXHR follows redirects inside the browser, so it could send a request to seven's pages or the vault"
	refusedLoadResource = "Network.loadNetworkResource follows redirects inside the browser, so it could load seven's pages"
	LostGrace           = 2 * time.Second
	maxTombstones       = 4096
	maxOpenedSeen       = 4096
	OpenedSeenBoundEnv  = "SLICC_CDP_OPENED_SEEN"
	maxRefused          = 4096
	maxMarked           = 65536
	relayIDBase         = 1879048192
	maxRetiredCalls     = 4096
	retiredCallAge      = time.Minute
)

var refusedParse = strings.TrimPrefix(protect.UnparseableRefusal(), "slicc: refused: ")

const refusedDeep = "its parameters are nested too deeply to check"

type callKey struct {
	session string
	id      int64
}

func admittedScriptKey(session, identifier string) string {
	return session + "\x00" + identifier
}

type callKind int

const (
	kindPlain callKind = iota
	kindTargets
	kindTargetInfo
	kindCookies
	kindBrowserSession
	kindCreate
	kindAttach
	kindStreams
	kindPaint
	kindScript
	kindTrustTokens
	kindAffectedURLs
	kindHistory
	kindDispose
	kindStorageKey
	kindCacheNames
	kindScriptSource
	kindPauseSetting
	kindNavigate
)

type relayCall struct {
	window *windowLookup
	ch     chan message
	fn     func(m message) [][]byte
}

type target struct {
	coverage           coverageNetwork
	inlineDocs         map[string]*inlineDocument
	id                 string
	typ                string
	url                string
	opener             string
	parentFrame        string
	openerFrame        string
	ctx                string
	protected          bool
	shown              bool
	gone               bool
	document           string
	documentRevision   uint64
	sealEpoch          uint64
	replaced           uint64
	sealGen            uint64
	sealIdentity       confirmFrame
	sealWitness        string
	opaqueDocument     documentStamp
	cacheLayout        uint64
	ordinaryDocument   documentStamp
	attachedRoot       attachedRoot
	bindingChildren    map[string]*bindingChild
	bindingGeneration  uint64
	console            consoleFrames
	ownMarked          bool
	executingProtected bool
	sealedURL          string
	sealCandidate      bool
	eventConfirm       *navTarget
	eventStamp         documentStamp
	attachSeal         *attachSealRead
	sealedURLWait      *sealedURLWait
	reports            int
	sealReports        int
	popupVerdict       popupVerdict
	popupRead          *popupRead
	ownMarkedContext   *contextMark
	workerWitness      *workerWitness
	workerOwnProtected bool
	attachingOrigin    string
	workerNeedsWitness bool
	framePage          *target
	frameDocument      string
	frameOwner         *frameOwnership
	originProbe        *iframeOriginProbe
	originWitness      *iframeOriginProbe
	iframeEvents       map[string]iframeDiscovery
	committedFrameURL  string
	frameRemoved       bool
	originChecked      bool
	originUnreadable   bool
	verdict            urlVerdict
	contextMark        *contextMark
	childDocDOMBlocked bool
}

type urlVerdict struct {
	url            string
	known          bool
	protected      bool
	unparseable    bool
	extensionFrame bool
}

func (v urlVerdict) loaded() bool {
	return v.protected || v.unparseable
}

func (g *guard) urlVerdict(raw string) urlVerdict {
	protected, unparseable, extension := g.o.URLVerdict(raw)
	return urlVerdict{url: raw, known: true, protected: protected, unparseable: unparseable || protect.Unverified(raw), extensionFrame: extension}
}

func (g *guard) targetVerdictLocked(t *target) urlVerdict {
	if !t.verdict.known || t.verdict.url != t.url {
		t.verdict = g.urlVerdict(t.url)
	}
	return t.verdict
}

func (g *guard) targetLoadedLocked(t *target) bool {
	return g.targetVerdictLocked(t).loaded()
}

func (g *guard) infoVerdictLocked(info targetInfo) urlVerdict {
	if t := g.targets[info.TargetID]; t != nil && t.url == info.URL {
		return g.targetVerdictLocked(t)
	}
	return g.urlVerdict(info.URL)
}

type session struct {
	publication     attachmentPublication
	id              string
	target          string
	parent          string
	typ             string
	refused         bool
	waiting         bool
	emptyAtAnnounce bool
	bindingWorlds   map[bindingWorld]*bindingRequest
	worldCalls      map[int64]bool
	createdWorlds   map[string]bool
	cookieLossFull  bool
	eventLoader     string
	eventUnique     string
	at              time.Time
}

type guard struct {
	reserveHold       func([]byte) (*link.Reservation, bool)
	reserveCompletion func([]byte) (*link.Reservation, bool)
	reserveBytes      func(int) (*link.Reservation, bool)
	tryReserveBytes   func(int) *link.Reservation
	pendingRelease    []*link.Reservation
	mu                sync.Mutex
	o                 *protect.Origins
	logf              func(format string, args ...any)
	scheduleInitial   func(*navTarget)

	relaySession          string
	root                  browserRoot
	leaseFrameReads       bool
	documentsOnly         bool
	verifiesInput         bool
	lost                  bool
	hostTarget            func() string
	targets               map[string]*target
	tombstones            []string
	opened                map[string]bool
	openedOrder           []string
	listed                map[string]bool
	touchSeq              int
	touchedAt             map[string]int
	pendingTouch          map[callKey]touchReservation
	touchedOrder          []string
	openedSeenAt          map[string]int
	openedSeenOrder       []string
	openedIneligible      map[string]bool
	openedWait            map[string]string
	sessions              map[string]*session
	hidden                map[string]bool
	hiddenOwner           map[string]string
	attachParent          string
	refused               map[string]bool
	refusedOrder          []string
	attachCut             map[string]bool
	attachCutOrder        []string
	browserSessions       map[string]bool
	contexts              browserContexts
	cookieReads           map[callKey]cookieRead
	pending               map[callKey]callKind
	bindingRequests       map[callKey]*bindingRequest
	bindingPending        map[*bindingInstall]bool
	relayCalls            map[callKey]*relayCall
	retiredCalls          map[callKey]time.Time
	nextID                int64
	marked                map[string]map[string]bool
	sealedTabs            map[string]*sealedTab
	attachSealReads       int
	recoverySignals       []*recoverySignal
	sealedRequests        map[requestKey]bool
	sealedFull            bool
	sealedAcks            map[callKey]bool
	netSettings           map[string]map[string]bool
	fetchSessions         map[string]bool
	recoveryReplies       map[callKey]int
	recoveryPauses        map[requestKey]*recoveryPause
	recoveryRequests      map[requestKey]*recoveryNetwork
	recoveryNetworkPauses map[requestKey]*recoveryPause
	recoveryExempt        map[recoveryExempt]bool
	documentPauses        map[requestKey]documentPause
	fulfilledDocuments    map[fulfilledFrame]fulfilledDocument
	pauseAnswers          map[callKey]pauseAnswer
	fetchDisables         map[callKey]string
	fulfilledSaturated    map[string]bool
	markedCount           int
	saturated             map[string]bool
	swProtected           map[string]bool
	navTargets            map[string]*navTarget
	navSessions           map[string]*navTarget
	unknown               map[string]*navTarget
	watchStopped          bool
	heldWaits             map[string]*heldWait
	parkedAnswers         map[callKey]bool
	keptURLLatch          map[string]bool
	errorProof            map[string]errorProofState
	errorProofGen         map[string]int
	errorTitles           map[string]string
	gone                  map[string]bool
	goneOrder             []string
	held                  map[string]*heldSession
	confirmSeq            int64
	confirmSecondReads    int
	holdResumed           map[string]bool
	holdResumedOrder      []string
	contextSettlePage     [][]byte
	contextSettleSend     [][]byte
	treeCalls             map[callKey]bool
	framedTrees           map[callKey]bool
	cacheNamesEpoch       uint64
	cacheNamesCalls       map[callKey]*cacheNamesCall
	sealedTrees           map[callKey]sealedTreeCall
	lockedTrees           map[callKey]lockedTreeCall
	projectedTrees        map[callKey][]byte
	openedReports         map[string]uint64
	sealedTreeHolds       map[callKey]heldSealedTree
	pendingMethods        map[callKey]string
	childDocMeasureLogged map[string]map[string]bool
	childFrames           map[string]string
	opaqueFrames          map[string]bool
	failedFrameURLs       map[string]bool
	ownFrames             map[string]frameOrigin
	eventFrames           map[string]*target
	ordinaryRemovals      map[string]bool
	frameAttaches         map[frameAttachKey]*heldFrameAttach
	frameCompletions      map[string]*frameCompletion
	frameParents          map[string]string
	blockedChildren       map[string]string
	explicit              map[string]int
	attachCalls           map[callKey]string
	docInflight           map[string]*docConfirm
	docFailed             map[string]bool
	docPassed             map[string]bool
	docIdentityTaint      map[string]uint64
	docIdentitySeq        uint64
	docChromeErrorSeq     map[string]uint64
	docChromeErrorPlace   map[string]uint64
	docChromeErrorFailed  map[string]string
	docPlaceSeq           map[string]uint64
	docPlaceURL           map[string]string
	docIdentityCalls      map[callKey]docIdentityAdmit
	docIdentityHolds      map[callKey]*docIdentityHold
	docIdentityAsks       map[string]*docIdentityAsk
	docObservePath        map[string]string
	docObserveWant        map[string]bool
	docObserveAnnounce    map[string]string
	docObserveTyp         map[string]string
	docObserveDone        map[string]bool
	flushAsync            func(send, page [][]byte)
	patterns              []any
	heldExtras            map[requestKey][]heldExtra
	heldExtraCount        int
	seen                  map[requestKey]reqLevel
	seenOrder             []requestKey
	urlSeen               map[requestKey]*requestEvidence
	urlSeenOrder          []requestKey
	cookieLoss            map[requestKey]bool
	cookieLossFull        bool
	deliveryMu            sync.Mutex
	windowWork            map[callKey]*windowLookup
	heldRecorded          map[requestKey]*recordedQueue
	heldRecordedCount     int
	handed                map[requestKey]int
	handedOrder           []handedPause
	pauses                int
	pauseURLs             map[requestKey]string
	pauseLinks            map[requestKey]requestKey
	clientRequests        map[requestKey]*clientRequestState
	clientCalls           map[callKey]clientMark
	continues             map[callKey]handedPause
	bodyCalls             map[callKey]bodyCall
	heldAnswers           map[callKey]*heldAnswer
	streams               map[string]bool
	streamOrder           []string
	bounds                guardBounds
	reads                 readClock
	frameProbeAttempts    map[string]int
	frameProbed           map[string]bool
	originProbeCount      int
	iframeEventCount      int
	iframeWitnessCount    int
	iframePacketCount     int
	iframePacketBytes     int
	iframeReplay          []iframePacket
	iframeReaders         map[string]*target
	popupReads            int
	paintOverlap          map[callKey]bool
	popupOpening          int
	popupReaders          map[string]*target
	frames                map[string]map[string]bool
	worlds                map[string]*worldSet
	worldUniques          map[string]string
	shown                 map[string]*shownSet
	shownUniques          map[string]string
	worldRequests         map[requestKey]bool
	worldRequestCount     map[string]int
	worldRequestsFull     map[string]bool
	navSeen               map[requestKey]bool
	navSeenOrder          []requestKey
	navChains             map[requestKey][]string
	knownRedirects        map[string]*assetSet
	tainted               map[string]*assetSet
	sheetTainted          map[string]*assetSet
	clean                 map[string]*assetSet
	assets                map[string]*assetSet
	redirected            map[string]*assetSet
	cutSheets             map[string]*assetSet
	heldPauses            map[requestKey][]heldPause
	heldPauseCount        int
	commitMarks           map[callKey]commitMark
	maxWorlds             int
	casting               map[string]bool
	castCut               map[string]bool
	domEnabled            map[string]bool
	axEnabled             map[string]bool
	historySetupProbe     map[string]bool
	softLatched           map[string]bool
	debuggers             map[string]*debuggerState
	debuggerReplies       map[callKey]debuggerReply
	debuggerBytes         int
	debuggerLimit         int
	heldExtensionPaints   map[callKey]*heldExtensionPaint
	pendingPage           [][]byte
	answeredHeld          [][]byte
	armReplies            []armReply
	frameReplyMethods     map[callKey]string
	extensionShownCleared bool
	extensionProbeWorlds  map[string]bool
	extensionProbeCache   map[extensionWorldKey]*extensionProbeWorld
	extensionProbePending map[extensionWorldKey]*extensionWorldPending
	extensionFrameURLs    map[string]map[string]string
	extensionCaptureDirty map[callKey]bool
	extensionOwnerCalls   map[callKey]string
	extensionOwnerReplies map[callKey]int
	extensionMarkCalls    map[callKey]string
	extensionMarkReplies  map[callKey]string
	extensionPaintGen     uint64
	versionCalls          map[callKey]bool
	versionReplies        map[callKey]int
	scripts               map[string]bool
	startup               startupState
	placement             placementState
	consoleCheck          string
}

func newGuard(o *protect.Origins, logf func(format string, args ...any)) *guard {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	g := &guard{
		o:                     o,
		logf:                  logf,
		knownRedirects:        map[string]*assetSet{},
		targets:               map[string]*target{},
		opened:                map[string]bool{},
		listed:                map[string]bool{},
		touchedAt:             map[string]int{},
		pendingTouch:          map[callKey]touchReservation{},
		openedSeenAt:          map[string]int{},
		openedIneligible:      map[string]bool{},
		openedWait:            map[string]string{},
		sessions:              map[string]*session{},
		hidden:                map[string]bool{},
		hiddenOwner:           map[string]string{},
		refused:               map[string]bool{},
		browserSessions:       map[string]bool{},
		pending:               map[callKey]callKind{},
		relayCalls:            map[callKey]*relayCall{},
		retiredCalls:          map[callKey]time.Time{},
		nextID:                relayIDBase,
		marked:                map[string]map[string]bool{},
		saturated:             map[string]bool{},
		swProtected:           map[string]bool{},
		navTargets:            map[string]*navTarget{},
		navSessions:           map[string]*navTarget{},
		unknown:               map[string]*navTarget{},
		heldWaits:             map[string]*heldWait{},
		parkedAnswers:         map[callKey]bool{},
		keptURLLatch:          map[string]bool{},
		errorProof:            map[string]errorProofState{},
		errorProofGen:         map[string]int{},
		errorTitles:           map[string]string{},
		gone:                  map[string]bool{},
		held:                  map[string]*heldSession{},
		holdResumed:           map[string]bool{},
		treeCalls:             map[callKey]bool{},
		cacheNamesCalls:       map[callKey]*cacheNamesCall{},
		sealedTrees:           map[callKey]sealedTreeCall{},
		lockedTrees:           map[callKey]lockedTreeCall{},
		projectedTrees:        map[callKey][]byte{},
		openedReports:         map[string]uint64{},
		sealedTreeHolds:       map[callKey]heldSealedTree{},
		pendingMethods:        map[callKey]string{},
		childDocMeasureLogged: map[string]map[string]bool{},
		childFrames:           map[string]string{},
		frameParents:          map[string]string{},
		blockedChildren:       map[string]string{},
		explicit:              map[string]int{},
		attachCalls:           map[callKey]string{},
		docInflight:           map[string]*docConfirm{},
		docFailed:             map[string]bool{},
		docPassed:             map[string]bool{},
		docIdentityTaint:      map[string]uint64{},
		docChromeErrorSeq:     map[string]uint64{},
		docChromeErrorPlace:   map[string]uint64{},
		docChromeErrorFailed:  map[string]string{},
		docPlaceSeq:           map[string]uint64{},
		docPlaceURL:           map[string]string{},
		docIdentityCalls:      map[callKey]docIdentityAdmit{},
		docIdentityHolds:      map[callKey]*docIdentityHold{},
		docIdentityAsks:       map[string]*docIdentityAsk{},
		docObservePath:        map[string]string{},
		docObserveWant:        map[string]bool{},
		docObserveAnnounce:    map[string]string{},
		docObserveTyp:         map[string]string{},
		docObserveDone:        map[string]bool{},
		heldExtras:            map[requestKey][]heldExtra{},
		seen:                  map[requestKey]reqLevel{},
		handed:                map[requestKey]int{},
		pauseURLs:             map[requestKey]string{},
		pauseLinks:            map[requestKey]requestKey{},
		clientRequests:        map[requestKey]*clientRequestState{},
		clientCalls:           map[callKey]clientMark{},
		continues:             map[callKey]handedPause{},
		bodyCalls:             map[callKey]bodyCall{},
		heldAnswers:           map[callKey]*heldAnswer{},
		streams:               map[string]bool{},
		frameProbeAttempts:    map[string]int{},
		frameProbed:           map[string]bool{},
		frames:                map[string]map[string]bool{},
		worlds:                map[string]*worldSet{},
		worldUniques:          map[string]string{},
		shown:                 map[string]*shownSet{},
		shownUniques:          map[string]string{},
		worldRequests:         map[requestKey]bool{},
		worldRequestCount:     map[string]int{},
		worldRequestsFull:     map[string]bool{},
		navSeen:               map[requestKey]bool{},
		navChains:             map[requestKey][]string{},
		tainted:               map[string]*assetSet{},
		sheetTainted:          map[string]*assetSet{},
		clean:                 map[string]*assetSet{},
		assets:                map[string]*assetSet{},
		redirected:            map[string]*assetSet{},
		cutSheets:             map[string]*assetSet{},
		heldPauses:            map[requestKey][]heldPause{},
		commitMarks:           map[callKey]commitMark{},
		casting:               map[string]bool{},
		castCut:               map[string]bool{},
		domEnabled:            map[string]bool{},
		axEnabled:             map[string]bool{},
		softLatched:           map[string]bool{},
		debuggers:             map[string]*debuggerState{},
		debuggerReplies:       map[callKey]debuggerReply{},
		debuggerLimit:         debuggerBudgetFromEnv(),
		frameReplyMethods:     map[callKey]string{},
		heldExtensionPaints:   map[callKey]*heldExtensionPaint{},
		extensionProbeCache:   map[extensionWorldKey]*extensionProbeWorld{},
		extensionProbePending: map[extensionWorldKey]*extensionWorldPending{},
		extensionCaptureDirty: map[callKey]bool{},
		scripts:               map[string]bool{},
		maxWorlds:             maxWorlds,
		bounds:                boundsFromEnv(),
	}
	g.patterns = g.protectedRequestPatterns()
	return g
}

type message struct {
	ID        *int64          `json:"id,omitempty"`
	Method    string          `json:"method,omitempty"`
	SessionID string          `json:"sessionId,omitempty"`
	Params    json.RawMessage `json:"params,omitempty"`
	Result    json.RawMessage `json:"result,omitempty"`
	Error     json.RawMessage `json:"error,omitempty"`
}

type targetInfo struct {
	TargetID         string `json:"targetId"`
	Type             string `json:"type"`
	URL              string `json:"url"`
	SecurityOrigin   string `json:"securityOrigin"`
	ContextOrigin    string `json:"contextOrigin"`
	OpenerID         string `json:"openerId"`
	ParentFrameID    string `json:"parentFrameId"`
	ParentID         string `json:"parentId"`
	OpenerFrameID    string `json:"openerFrameId"`
	BrowserContextID string `json:"browserContextId"`
}

func encode(v any) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return bytes.TrimRight(b.Bytes(), "\n")
}

func refusal(id int64, sessionID, reason string) []byte {
	m := map[string]any{"id": id, "error": map[string]any{"code": -32000, "message": "slicc: refused: " + reason}}
	if sessionID != "" {
		m["sessionId"] = sessionID
	}
	return encode(m)
}

func missingSession(id int64, sessionID string) []byte {
	m := map[string]any{"id": id, "error": map[string]any{"code": -32001, "message": missingSessionMessage}}
	if sessionID != "" {
		m["sessionId"] = sessionID
	}
	return encode(m)
}

func missingTarget(id int64, sessionID string) []byte {
	m := map[string]any{"id": id, "error": map[string]any{"code": -32602, "message": "No target with given id found"}}
	if sessionID != "" {
		m["sessionId"] = sessionID
	}
	return encode(m)
}

func (g *guard) newCallLocked(sessionID, method string, params any, wait bool) ([]byte, *relayCall) {
	for {
		g.nextID++
		k := callKey{sessionID, g.nextID}
		if _, busy := g.pending[k]; busy {
			continue
		}
		c := &relayCall{}
		if wait {
			c.ch = make(chan message, 1)
		}
		g.relayCalls[k] = c
		m := map[string]any{"id": g.nextID, "method": method}
		if params != nil {
			m["params"] = params
		}
		if sessionID != "" {
			m["sessionId"] = sessionID
		}
		return encode(m), c
	}
}

func (g *guard) call(sessionID, method string, params any) ([]byte, *relayCall) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.newCallLocked(sessionID, method, params, true)
}

func (g *guard) cancel(c *relayCall) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for k, v := range g.relayCalls {
		if v == c {
			delete(g.relayCalls, k)
			g.retireCallLocked(k, time.Now())
		}
	}
}

func (g *guard) expireRetiredLocked(now time.Time) {
	for k, at := range g.retiredCalls {
		if now.Sub(at) >= retiredCallAge {
			delete(g.retiredCalls, k)
		}
	}
}

func (g *guard) retireCallLocked(k callKey, now time.Time) {
	g.expireRetiredLocked(now)
	if len(g.retiredCalls) >= maxRetiredCalls {
		var oldest callKey
		var at time.Time
		for key, retired := range g.retiredCalls {
			if at.IsZero() || retired.Before(at) {
				oldest, at = key, retired
			}
		}
		delete(g.retiredCalls, oldest)
	}
	g.retiredCalls[k] = now
}

func (g *guard) setRelaySession(id string) {
	g.mu.Lock()
	g.relaySession = id
	g.mu.Unlock()
}

func (g *guard) setHostTarget(fn func() string) {
	g.mu.Lock()
	g.hostTarget = fn
	g.mu.Unlock()
}

func (g *guard) hostTargetLocked(id string) bool {
	if id == "" || g.hostTarget == nil {
		return false
	}
	return g.hostTarget() == id
}

func (g *guard) openerState(t *target) protect.Opener {
	if t.typ == "iframe" {
		return protect.NoOpener
	}
	if t.openerFrame != "" {
		if f, ok := g.targets[t.openerFrame]; ok && f.protected {
			return protect.OpenerProtected
		}
	}
	if t.opener == "" {
		return protect.NoOpener
	}
	op, ok := g.targets[t.opener]
	switch {
	case !ok:
		return protect.OpenerUnknown
	case op.protected:
		return protect.OpenerProtected
	default:
		return protect.OpenerUnprotected
	}
}

func (g *guard) decide(t *target, previous bool) bool {
	protected, reason := g.decideReasonLocked(t, previous)
	if protected && !previous {
		g.logf("cdp: protecting target=%s type=%s reason=%s", t.id, t.typ, reason)
	}
	return protected
}

func (g *guard) decideReasonLocked(t *target, previous bool) (bool, string) {
	if t.typ == "browser" {
		return false, ""
	}
	if g.sealedLocked(t.id) {
		return false, ""
	}
	if t.contextMark != nil {
		return true, "default-context-origin"
	}
	if t.executingProtected {
		return true, "executing-frame"
	}
	if workerTypes[t.typ] && t.workerOwnProtected {
		return true, "worker-own-origin"
	}
	if t.typ != "iframe" && g.verifiedOwnOrdinaryLocked(t) {
		return false, ""
	}
	if (workerTypes[t.typ] || t.typ == "iframe") && previous {
		return true, "sticky"
	}
	if t.typ == "iframe" && (g.stickyFrameLocked(t.id) || g.o.Loaded(g.childFrames[t.id])) {
		return true, "frame-origin"
	}
	if g.workerFromProtectedCreatorLocked(t) {
		return true, "worker-creator-protected"
	}
	opener := g.openerState(t)
	ev := g.evidenceLocked(t)
	if g.o.TargetWith(t.url, t.typ, previous, opener, ev) {
		switch {
		case protect.HiddenType(t.typ):
			return true, "hidden-type"
		case protect.Inheriting(t.url) && (previous || opener == protect.OpenerProtected):
			return true, "inheriting-opener"
		case protect.Inheriting(t.url) && protect.AboutLookalike(ev.ContextOrigin):
			return true, "inheriting-context-origin"
		default:
			return true, "url"
		}
	}
	return false, ""
}

const maxFrameAncestors = 64

func (g *guard) frameParentOfLocked(id string) string {
	if id == "" {
		return ""
	}
	if t := g.targets[id]; t != nil && t.parentFrame != "" {
		return t.parentFrame
	}
	return g.frameParents[id]
}

func (g *guard) noteFrameParentLocked(id, parent string) [][]byte {
	if id == "" || parent == "" || id == parent {
		return nil
	}
	if _, ok := g.frameParents[id]; ok || len(g.frameParents) >= 4096 {
		return nil
	}
	g.frameParents[id] = parent
	g.frameEdit()
	if t := g.targets[id]; t != nil && t.parentFrame == "" {
		t.parentFrame = parent
		g.invalidatePlacement()
	}
	return g.redecideAfterFrameParentLocked(id)
}

func (g *guard) redecideAfterFrameParentLocked(frame string) [][]byte {
	if frame == "" {
		return nil
	}
	var send [][]byte
	if t := g.targets[frame]; t != nil && t.typ == "iframe" {
		prev := t.protected
		t.protected = g.decide(t, prev)
		g.invalidatePlacement()
		if t.protected && !prev {
			send = append(send, g.protectLocked(t)...)
		}
	}
	return append(send, g.redecideWorkersLocked(frame)...)
}

func (g *guard) forgetFrameParentLocked(id string) {
	if id == "" {
		return
	}
	delete(g.frameParents, id)
	g.frameEdit()
}

func (g *guard) pruneFrameParentsLocked(id string) {
	if id == "" {
		return
	}
	var drop []string
	for child, parent := range g.frameParents {
		if child == id || parent == id {
			drop = append(drop, child)
		}
	}
	for _, child := range drop {
		g.forgetFrameParentLocked(child)
	}
}

func (g *guard) iframeAncestorStartLocked(t *target) string {
	if t == nil {
		return ""
	}
	if t.parentFrame != "" {
		return t.parentFrame
	}
	return g.frameParents[t.id]
}

func (g *guard) pageUnderTabLocked(tab *target) *target {
	if tab == nil || tab.gone || tab.typ != "tab" {
		return nil
	}
	var match *target
	for _, t := range g.targets {
		if t == nil || t.gone || t.typ != "page" {
			continue
		}
		sameCtx := tab.ctx != "" && t.ctx == tab.ctx
		sameURL := tab.ctx == "" && tab.url != "" && t.url == tab.url
		if !sameCtx && !sameURL {
			continue
		}
		if match != nil && match != t {
			return nil
		}
		match = t
	}
	return match
}

func (g *guard) attachOwnerFrameLocked(owner *target) string {
	switch {
	case owner == nil || owner.typ == "browser":
		return ""
	case owner.typ == "tab":
		if page := g.pageUnderTabLocked(owner); page != nil {
			return page.id
		}
	}
	return owner.id
}

func (g *guard) noteIframeAttachParentLocked(info targetInfo) [][]byte {
	owner := g.sessionOwnerLocked(g.attachParent)
	if owner == nil {
		return nil
	}
	ownerID := g.attachOwnerFrameLocked(owner)
	var send [][]byte
	pf := parentFrameOf(info)
	if pf != "" && ownerID != "" && pf != ownerID {
		if _, ok := g.frameParents[pf]; !ok {
			part := g.noteFrameParentLocked(pf, ownerID)
			send = append(send, part...)
		}
	}
	parent := pf
	if parent == "" {
		parent = ownerID
	}
	if parent == "" {
		return send
	}
	part := g.noteFrameParentLocked(info.TargetID, parent)
	return append(send, part...)
}

func (g *guard) iframeParentFromFramesLocked(t *target) *target {
	if t == nil || t.id == "" {
		return nil
	}
	for pageID, frames := range g.frames {
		if frames == nil || !frames[t.id] {
			continue
		}
		if p := g.targets[pageID]; p != nil && !p.gone && (p.typ == "page" || p.typ == "tab" || p.typ == "iframe") {
			return p
		}
	}
	return nil
}

func (g *guard) iframeParentTargetLocked(t *target) *target {
	if t == nil {
		return nil
	}
	if g.attachParent != "" {
		if owner := g.sessionOwnerLocked(g.attachParent); owner != nil {
			return owner
		}
	}
	for _, h := range g.held {
		if h == nil || h.target != t.id {
			continue
		}
		if owner := g.sessionOwnerLocked(h.parent); owner != nil {
			return owner
		}
	}
	if p := g.targets[t.parentFrame]; p != nil && !p.gone && (p.typ == "page" || p.typ == "tab" || p.typ == "iframe") {
		return p
	}
	if page := g.iframePageLocked(t); page != nil {
		return page
	}
	if t.framePage != nil && !t.framePage.gone {
		return t.framePage
	}
	if p := g.iframeParentFromFramesLocked(t); p != nil {
		return p
	}
	seen := map[string]bool{t.id: true}
	id := g.iframeAncestorStartLocked(t)
	for depth := 0; id != "" && depth < maxFrameAncestors; depth++ {
		if seen[id] {
			return nil
		}
		seen[id] = true
		if p := g.targets[id]; p != nil && !p.gone && (p.typ == "page" || p.typ == "tab" || p.typ == "iframe") {
			return p
		}
		id = g.frameParentOfLocked(id)
	}
	return nil
}

func (g *guard) iframePendingLocked(t *target) bool {
	return t != nil && !t.gone && t.typ == "iframe" && !t.protected && (t.originProbe != nil || g.inheritedOriginNeededLocked(t) || g.explicit[t.id] == 0 && t.url == "")
}

func (g *guard) iframeHeldLocked(id string) bool {
	for _, h := range g.held {
		if h.target == id && h.typ == "iframe" {
			return true
		}
	}
	return false
}

func (g *guard) targetHeldLocked(id string) bool {
	for _, h := range g.held {
		if h.target == id {
			return true
		}
	}
	return false
}

func (g *guard) iframeConcealedLocked(id string) bool {
	if t := g.targets[id]; t != nil && g.extensionFrameTargetLocked(t) {
		return false
	}
	return g.iframeHeldLocked(id) || iframeOriginRestricted(g.targets[id]) || g.inheritedOriginNeededLocked(g.targets[id])
}

func (g *guard) workerFromProtectedCreatorLocked(t *target) bool {
	if t == nil || !workerTypes[t.typ] {
		return false
	}
	if g.creatorProtectedLocked(t.openerFrame) || g.creatorProtectedLocked(t.opener) || g.creatorProtectedLocked(t.parentFrame) {
		return true
	}
	parent := g.attachParent
	if parent != "" && (g.hidden[parent] || g.held[parent] != nil) {
		return true
	}
	if owner := g.sessionOwnerLocked(parent); owner != nil && owner.protected {
		return true
	}
	if strings.HasPrefix(strings.ToLower(t.url), "data:") && t.opener == "" && t.openerFrame == "" && t.parentFrame == "" {
		return true
	}
	return g.workerOpaqueLocked(t) && g.workerAncestryLocked(t, g.creatorProtectedLocked)
}

func (g *guard) workerOpaqueLocked(t *target) bool {
	return strings.HasPrefix(strings.ToLower(t.url), "data:") || g.opaqueFrames[t.openerFrame] || g.opaqueFrames[t.parentFrame]
}

func (g *guard) workerAncestryLocked(t *target, match func(string) bool) bool {
	for _, id := range []string{t.openerFrame, t.parentFrame, t.opener} {
		seen := map[string]bool{}
		for depth := 0; id != "" && !seen[id] && depth < maxFrameAncestors; depth++ {
			seen[id] = true
			if match(id) {
				return true
			}
			id = g.frameParentOfLocked(id)
		}
	}
	return false
}

func parentFrameOf(info targetInfo) string {
	if info.ParentFrameID != "" {
		return info.ParentFrameID
	}
	return info.ParentID
}

func (g *guard) frameEvidenceURL(url, origin, unreachable string) string {
	for _, raw := range []string{url, origin, unreachable} {
		if g.o.Loaded(raw) {
			return raw
		}
	}
	if protect.Inheriting(url) {
		return origin
	}
	return url
}

func (g *guard) noteChildFrameLocked(id, raw string) [][]byte {
	if id == "" || protect.Inheriting(raw) {
		return nil
	}
	if raw == "null" || raw == "://" {
		if g.opaqueFrames[id] || len(g.opaqueFrames) >= 4096 {
			return nil
		}
		if g.opaqueFrames == nil {
			g.opaqueFrames = map[string]bool{}
		}
		g.opaqueFrames[id] = true
		g.frameEdit()
		return g.redecideWorkersLocked(id)
	}
	var send [][]byte
	if t := g.targets[id]; t != nil && !t.gone && t.typ == "iframe" && !t.protected && g.o.Loaded(raw) {
		send = g.markLocked(t)
	}
	if prev, ok := g.childFrames[id]; ok {
		if g.o.Loaded(prev) && !g.o.Loaded(raw) {
			return nil
		}
	} else if len(g.childFrames) >= 4096 {
		if g.stickyFrameLocked(id) {
			g.queueContextSettleLocked()
			return append(send, g.redecideWorkersLocked(id)...)
		}
		return send
	}
	prev := g.childFrames[id]
	g.childFrames[id] = raw
	g.frameEdit()
	if g.o.Loaded(raw) && !g.o.Loaded(prev) {
		g.queueContextSettleLocked()
	}
	return append(send, g.redecideWorkersLocked(id)...)
}

func (g *guard) forgetChildFrameLocked(id string) {
	if id == "" {
		return
	}
	delete(g.eventFrames, id)
	g.frameEdit()
	delete(g.opaqueFrames, id)
	delete(g.childFrames, id)
	g.frameEdit()
	delete(g.failedFrameURLs, id)
}

func (g *guard) redecideWorkersLocked(creator string) [][]byte {
	if creator == "" {
		return nil
	}
	var send [][]byte
	for _, t := range g.targets {
		if t == nil || t.gone || !workerTypes[t.typ] {
			continue
		}
		direct := t.opener == creator || t.openerFrame == creator || t.parentFrame == creator
		if !direct && (!g.workerOpaqueLocked(t) || !g.workerAncestryLocked(t, func(id string) bool { return id == creator })) {
			continue
		}
		prev := t.protected
		t.protected = g.decide(t, prev)
		g.invalidatePlacement()
		if t.protected && !prev {
			send = append(send, g.protectLocked(t)...)
			send = append(send, g.redecideWorkersLocked(t.id)...)
		}
	}
	return send
}

func (g *guard) workerUnshownLocked(id string) bool {
	t := g.targets[id]
	return t != nil && !t.gone && workerTypes[t.typ] && !t.shown
}

func (g *guard) noteWorkerShownLocked(info targetInfo) {
	if !workerTypes[info.Type] && info.Type != "iframe" {
		return
	}
	if t := g.targets[info.TargetID]; t != nil {
		t.shown = true
	}
}

func (g *guard) iframeUnshownLocked(id string) bool {
	t := g.targets[id]
	return t != nil && !t.gone && t.typ == "iframe" && !t.shown
}

func (g *guard) creatorProtectedLocked(id string) bool {
	if id == "" {
		return false
	}
	if g.targetUnconfirmedLocked(id) || g.targetHeldLocked(id) {
		return false
	}
	if g.targetProtectedLocked(id) {
		return true
	}
	return g.creatorChildFrameProtectedLocked(id)
}

func (g *guard) creatorChildFrameProtectedLocked(id string) bool {
	if g.stickyFrameLocked(id) {
		return true
	}
	raw := g.childFrames[id]
	if !g.o.Loaded(raw) {
		return false
	}
	if protect.Scheme(raw) == "chrome-extension" {
		if t := g.targets[id]; t != nil && !t.gone && !g.targetLoadedLocked(t) {
			return false
		}
	}
	return true
}

func (g *guard) creatorClassifiedLocked(id string) bool {
	if id == "" {
		return false
	}
	if t := g.targets[id]; t != nil && !t.gone && (t.protected || !protect.Inheriting(t.url)) {
		return true
	}
	raw := g.childFrames[id]
	return g.stickyFrameLocked(id) || g.opaqueFrames[id] || raw != "" && !protect.Inheriting(raw)
}

func (g *guard) workerCreatorClassifiedLocked(t *target) bool {
	if t == nil {
		return false
	}
	if t.openerFrame != "" {
		return g.creatorClassifiedLocked(t.openerFrame)
	}
	if t.parentFrame != "" {
		return g.creatorClassifiedLocked(t.parentFrame)
	}
	return t.opener != "" && g.creatorClassifiedLocked(t.opener)
}

func (g *guard) workerUnresolvedLocked(t *target) bool {
	if g.awaitingWorkerWitnessLocked(t) {
		return true
	}
	if t == nil || t.gone || !workerTypes[t.typ] || t.protected || g.currentWorkerWitnessLocked(t) || g.explicit[t.id] > 0 {
		return false
	}
	if g.targetLoadedLocked(t) || t.typ == "worker" && t.url == "" && t.attachingOrigin != "" {
		return false
	}
	if t.openerFrame != "" && !g.creatorClassifiedLocked(t.openerFrame) {
		return true
	}
	if t.parentFrame != "" && !g.creatorClassifiedLocked(t.parentFrame) {
		return true
	}
	if t.opener != "" && !g.creatorClassifiedLocked(t.opener) {
		return true
	}
	return protect.Inheriting(t.url) && !g.workerCreatorClassifiedLocked(t)
}

func (g *guard) workerHeldLocked(id string) bool {
	for _, h := range g.held {
		if h.target == id && workerTypes[h.typ] {
			return true
		}
	}
	return false
}

func (g *guard) workerConcealedLocked(id string) bool {
	t := g.targets[id]
	if t != nil && !workerTypes[t.typ] && !g.workerHeldLocked(id) {
		return false
	}
	if t == nil && !g.workerHeldLocked(id) {
		return false
	}
	return g.workerHeldLocked(id) || g.workerUnresolvedLocked(t)
}

func (g *guard) sessionOwnerLocked(id string) *target {
	if id == "" {
		return nil
	}
	if s := g.sessions[id]; s != nil {
		return g.targets[s.target]
	}
	if h := g.held[id]; h != nil {
		return g.targets[h.target]
	}
	return g.targets[g.hiddenOwner[id]]
}

func (g *guard) record(info targetInfo) (*target, [][]byte) {
	g.noteRootRecordLocked(info)
	var send [][]byte
	t, ok := g.targets[info.TargetID]
	if !ok {
		t = &target{id: info.TargetID}
		g.targets[info.TargetID] = t
		g.invalidatePlacement()
	}
	if !t.gone && t.typ != "" && info.Type != "" && (t.typ == "browser") != (info.Type == "browser") {
		g.logf("cdp: kept the type of a live target the browser reported with another type target=%s", t.id)
		info.Type = t.typ
	}
	g.invalidateSealedTabLocked(t, info)
	if nt := g.navTargets[t.id]; nt != nil && (t.url != info.URL || t.typ != info.Type) {
		nt.revision++
		g.invalidatePlacement()
	}
	if t.url != info.URL {
		t.console.revision++
		keepFrames := g.keepHistoryFramesLocked(t, info)
		send = g.changedAttachSealLocked(t, info)
		if !chromeErrorDocument(info.URL) {
			t.sealedURL = ""
			g.invalidatePlacement()
		}
		if t.opaqueDocument.url != info.URL {
			t.opaqueDocument = documentStamp{}
		}
		if t.ordinaryDocument.url != info.URL {
			t.ordinaryDocument = documentStamp{}
		}
		t.workerWitness = nil
		g.invalidatePlacement()
		t.frameOwner = nil
		delete(g.frameProbeAttempts, t.id)
		delete(g.frameProbed, t.id)
		if !keepFrames {
			delete(g.frames, t.id)
			g.invalidatePlacement()
		}
	}
	parent := parentFrameOf(info)
	if parent == "" {
		parent = t.parentFrame
	}
	if parent == "" {
		parent = g.frameParents[info.TargetID]
	}
	if parent != "" {
		part := g.noteFrameParentLocked(info.TargetID, parent)
		send = append(send, part...)
	}
	if info.Type == "iframe" && (t.parentFrame != parent || t.url != info.URL) {
		for id, page := range g.targets {
			if page.typ == "page" && page.ctx == info.BrowserContextID {
				delete(g.frameProbeAttempts, id)
				delete(g.frameProbed, id)
			}
		}
	}
	g.invalidatePopupInfoLocked(t, info)
	g.invalidateIframeInfoLocked(t, info, parent)
	if t.parentFrame != parent || t.ctx != info.BrowserContextID {
		t.framePage, t.frameDocument, t.frameOwner = nil, "", nil
		g.invalidatePlacement()
	}
	t.parentFrame = parent
	g.invalidatePlacement()
	t.typ, t.url, t.opener, t.openerFrame, t.ctx = info.Type, info.URL, info.OpenerID, info.OpenerFrameID, info.BrowserContextID
	g.invalidatePlacement()
	g.reportedSealedURLLocked(t)
	g.recordOwnTargetInfoLocked(t, info)
	g.bindIframeDocumentLocked(t)
	g.noteTargetFrameOriginLocked(t)
	return t, send
}

func (g *guard) observeLocked(info targetInfo) [][]byte {
	if info.TargetID == "" {
		return nil
	}
	wasSealed := g.sealedLocked(info.TargetID)
	prevURL := ""
	if existing := g.targets[info.TargetID]; existing != nil {
		prevURL = existing.url
	}
	t, send := g.record(info)
	t.gone = false
	g.invalidatePlacement()
	prev := t.protected
	v := g.targetVerdictLocked(t)
	g.noteSetupProtectedFromTargetLocked(g.navTargets[t.id], t, v)
	if nt := g.navTargets[t.id]; !prev && navTypes[t.typ] && nt != nil && !nt.failed && !g.sealedLocked(t.id) && (v.loaded() || wasSealed && t.url != prevURL) {
		if v.loaded() {
			nt.keepBlockedURL(t.url)
		}
		nt.historyLocked = nt.historyLocked || v.loaded()
		g.beginConfirmLocked(nt)
		nt.confirm.targetHint = true
		g.noteOrdinaryDocIdentityFromTargetLocked(t)
		return append(send, g.confirmTargetLocked(nt)...)
	}
	t.protected = g.decide(t, prev)
	g.invalidatePlacement()
	if t.protected && !prev {
		send = append(send, g.protectLocked(t)...)
	}
	g.noteOrdinaryDocIdentityFromTargetLocked(t)
	if (t.typ == "page" || t.typ == "tab") && prevURL != "" && prevURL != t.url && g.errorProofOfLocked(t.id) != errorProofNone {
		g.resetFailedLoadProofLocked(t.id)
	}
	if chromeErrorDocument(t.url) && (t.typ == "page" || t.typ == "tab") {
		send = append(send, g.armFailedLoadProofLocked(t)...)
	}
	send = append(send, g.redecideWorkersLocked(t.id)...)
	if g.extensionFrameTargetLocked(t) {
		if page := g.iframePageLocked(t); page != nil {
			send = append(send, g.cutCastsLocked(page.id)...)
		}
		send = append(send, g.cutFrameCastsLocked()...)
	}
	return send
}

func (g *guard) observeAll(infos []targetInfo) {
	g.mu.Lock()
	defer g.mu.Unlock()
	fresh := map[string]bool{}
	for _, info := range infos {
		if info.TargetID == "" {
			continue
		}
		if _, ok := g.targets[info.TargetID]; !ok {
			fresh[info.TargetID] = true
		}
		if !g.opened[info.TargetID] {
			g.listed[info.TargetID] = true
			g.forgetOpenedSeenLocked(info.TargetID)
		}
		g.record(info)
	}
	done := map[string]bool{}
	var resolve func(t *target)
	resolve = func(t *target) {
		if done[t.id] {
			return
		}
		done[t.id] = true
		for _, id := range []string{t.opener, t.openerFrame, t.parentFrame} {
			if op, ok := g.targets[id]; ok && fresh[op.id] {
				resolve(op)
			}
		}
		g.bindIframeDocumentLocked(t)
		t.protected = g.decide(t, t.protected)
		g.invalidatePlacement()
	}
	for id := range fresh {
		resolve(g.targets[id])
	}
}

func (g *guard) markExecutingFrameLocked(t *target) [][]byte {
	t.executingProtected = true
	return g.markLocked(t)
}

func (g *guard) markLocked(t *target) [][]byte {
	if workerTypes[t.typ] {
		t.workerOwnProtected = true
	}
	t.ownMarked, t.ownMarkedContext = true, nil
	var send [][]byte
	if !t.protected {
		t.protected = true
		g.invalidatePlacement()
		send = append(send, g.protectLocked(t)...)
	}
	send = append(send, g.redecideWorkersLocked(t.id)...)
	return append(send, g.hideHistoryHoldsForParentLocked(t.id)...)
}

func (g *guard) protectLocked(t *target) [][]byte {
	_, reason := g.decideReasonLocked(t, false)
	if reason == "" && t.protected {
		reason = "sticky"
	}
	g.logf("cdp: a target moved onto a protected origin; detaching its sessions target=%s reason=%s", t.id, reason)
	return g.detachTargetSessionsLocked(t, reason)
}

func (g *guard) cutClientSessionLocked(session, target string) [][]byte {
	if session == "" {
		return nil
	}
	s := g.sessions[session]
	if s == nil {
		g.addRefusedLocked(session)
		return nil
	}
	if s.refused {
		return nil
	}
	s.refused = true
	g.invalidatePlacement()
	g.addRefusedLocked(session)
	var out [][]byte
	if s.waiting {
		out = append(out, g.resumeLocked(session, target))
	}
	parent := s.parent
	if parent == "" {
		parent = g.attachParent
	}
	msg, _ := g.newCallLocked(parent, "Target.detachFromTarget", map[string]any{"sessionId": session}, false)
	return append(out, msg)
}

func (g *guard) detachTargetSessionsLocked(t *target, reason string) [][]byte {
	var out [][]byte
	for _, s := range g.sessions {
		if (s.target != t.id && !g.sessionBelowIframeLocked(s, t)) || s.refused {
			continue
		}
		s.refused = true
		g.invalidatePlacement()
		g.addRefusedLocked(s.id)
		g.logf("cdp: detaching a guarded session target=%s session=%s parent=%s waiting=%t reason=%s", t.id, s.id, s.parent, s.waiting, reason)
		if s.waiting {
			out = append(out, g.resumeLocked(s.id, s.target))
		}
		msg, _ := g.newCallLocked(s.parent, "Target.detachFromTarget", map[string]any{"sessionId": s.id}, false)
		out = append(out, msg)
	}
	return out
}

func (g *guard) noteAttachCutLocked(id string) {
	if !attachCutSticky() || id == "" || g.attachCut[id] {
		return
	}
	if g.attachCut == nil {
		g.attachCut = map[string]bool{}
	}
	g.attachCut[id] = true
	g.invalidatePlacement()
	g.attachCutOrder = append(g.attachCutOrder, id)
	if len(g.attachCutOrder) > maxRefused {
		delete(g.attachCut, g.attachCutOrder[0])
		g.invalidatePlacement()
		g.attachCutOrder = g.attachCutOrder[1:]
	}
}

func (g *guard) addRefusedLocked(id string) {
	if g.refused[id] {
		return
	}
	g.refused[id] = true
	g.invalidatePlacement()
	g.refusedOrder = append(g.refusedOrder, id)
	if len(g.refusedOrder) > maxRefused {
		delete(g.refused, g.refusedOrder[0])
		g.invalidatePlacement()
		g.refusedOrder = g.refusedOrder[1:]
	}
}

func (g *guard) destroyedLocked(id string) (page, send [][]byte) {
	g.retireRootLocked(id, "destroyed")
	queued := len(g.pendingPage)
	defer func() {
		if heldReplyFlushAtOnce() && len(g.pendingPage) > queued {
			page = append(page, g.pendingPage[queued:]...)
			g.pendingPage = g.pendingPage[:queued]
		}
	}()
	if t := g.targets[id]; t != nil {
		if t.attachSeal != nil {
			g.contextSettleSend = append(g.contextSettleSend, g.finishAttachSealLocked(t, t.attachSeal)...)
		}
		g.invalidatePopupReadLocked(t)
	}
	g.pruneDocConfirmTargetLocked(id)
	g.pruneDocIdentityTargetLocked(id)
	g.pruneDocConfirmObserveTargetLocked(id)
	g.clearBlockedChildrenLocked(id)
	delete(g.frameProbeAttempts, id)
	delete(g.frameProbed, id)
	delete(g.frames, id)
	g.invalidatePlacement()
	g.forgetChildFrameLocked(id)
	g.pruneFrameParentsLocked(id)
	g.forgetExtensionFrameURLLocked("", id)
	g.forgetExtensionProbeWorldsForTargetLocked(id)
	g.navForgetLocked(id)
	page, send = g.dropHeldLocked(id)
	g.forgetWorldsLocked(id)
	g.forgetWorldRequestsLocked(id)
	g.forgetOpenedSeenLocked(id)
	delete(g.errorProof, id)
	delete(g.errorProofGen, id)
	delete(g.errorTitles, id)
	delete(g.childDocMeasureLogged, id)
	t, ok := g.targets[id]
	if !ok || t.gone {
		return page, send
	}
	g.finishIframeOriginLocked(t, false)
	g.flushIframeDiscoveryLocked(t)
	t.childDocDOMBlocked = false
	t.gone = true
	g.invalidatePlacement()
	g.retireFrameOwnerLocked(t)
	t.workerWitness = nil
	g.invalidatePlacement()
	t.ordinaryDocument, t.opaqueDocument, t.attachedRoot = documentStamp{}, documentStamp{}, attachedRoot{}
	t.ownMarkedContext = nil
	t.executingProtected = false
	t.sealedURL = ""
	g.invalidatePlacement()
	forgetContextMark(t)
	g.tombstones = append(g.tombstones, id)
	for len(g.tombstones) > maxTombstones {
		old := g.tombstones[0]
		g.tombstones = g.tombstones[1:]
		if o, ok := g.targets[old]; ok && o.gone {
			delete(g.targets, old)
			g.invalidatePlacement()
		}
	}
	return page, send
}

func (g *guard) forgetSessionLocked(id string) {
	g.forgetPlacementSessionLocked(id)
	g.forgetRootSessionLocked(id)
	g.forgetIframeSubscriberLocked(id)
	g.failTabRepliesLocked(g.sealedTabs[id])
	g.forgetSealedTabLocked(g.sealedTabs[id])
	g.finishRootCompletionLocked(id, false)
	if t := g.sessionTargetLocked(id); t != nil && t.workerWitness != nil && t.workerWitness.session == id {
		g.contextSettleSend = append(g.contextSettleSend, g.retireWorkerWitnessLocked(t)...)
	}
	for k := range g.frameAttaches {
		if k.session == id {
			g.discardFrameAttachLocked(k)
		}
	}
	g.pruneDocConfirmSessionLocked(id)
	g.pruneDocIdentitySessionLocked(id)
	g.goneLocked(id)
	g.forgetHoldResumedLocked(id)
	g.cancelBindingSessionLocked(id)
	g.forgetStartupSessionLocked(id)
	g.forgetWorldSessionLocked(id)
	g.forgetCastLocked(id)
	delete(g.domEnabled, id)
	delete(g.axEnabled, id)
	delete(g.historySetupProbe, id)
	g.forgetExtensionProbeWorldSessionLocked(id)
	g.forgetExtensionOwnerCallsLocked(id)
	g.forgetVersionCallsLocked(id)
	g.releaseExtensionPaintsForSessionLocked(id)
	g.forgetRecoverySessionLocked(id)
	delete(g.sessions, id)
	g.invalidatePlacement()
	delete(g.browserSessions, id)
	g.invalidatePlacement()
	g.forgetSessionContextsLocked(id)
	for k := range g.sealedRequests {
		if k.session == id {
			delete(g.sealedRequests, k)
		}
	}
	g.markedCount -= len(g.marked[id])
	delete(g.marked, id)
	delete(g.saturated, id)
	delete(g.assets, id)
	delete(g.redirected, id)
	delete(g.cutSheets, id)
	g.forgetExtrasLocked(id)
	for k := range g.pending {
		if k.session == id {
			g.clearPendingLocked(k)
			delete(g.frameReplyMethods, k)
			delete(g.paintOverlap, k)
			delete(g.commitMarks, k)
			delete(g.bodyCalls, k)
			g.attachDoneLocked(k)
			g.dropPendingTouchLocked(k)
		}
	}
	for k := range g.pendingTouch {
		if k.session == id {
			delete(g.pendingTouch, k)
		}
	}
	for k, call := range g.cacheNamesCalls {
		if k.session == id {
			call.reservation.Release()
			delete(g.cacheNamesCalls, k)
		}
	}
	for k := range g.treeCalls {
		if k.session == id {
			delete(g.treeCalls, k)
		}
	}
	for k := range g.sealedTrees {
		if k.session == id {
			delete(g.sealedTrees, k)
		}
	}
	g.forgetLockedTreesLocked(id)
	delete(g.openedReports, id)
	for k := range g.sealedTreeHolds {
		if k.session == id {
			delete(g.sealedTreeHolds, k)
		}
	}
}

func (g *guard) attachDoneLocked(k callKey) {
	t, ok := g.attachCalls[k]
	if !ok {
		return
	}
	delete(g.attachCalls, k)
	if g.explicit[t]--; g.explicit[t] <= 0 {
		delete(g.explicit, t)
	}
}

func (g *guard) markRequestLocked(sessionID, requestID string) {
	if requestID == "" {
		return
	}
	m := g.marked[sessionID]
	if m == nil {
		m = map[string]bool{}
		g.marked[sessionID] = m
	}
	if m[requestID] {
		return
	}
	if g.markedCount >= maxMarked {
		g.saturated[sessionID] = true
		return
	}
	m[requestID] = true
	g.markedCount++
}

func (g *guard) requestMarkedLocked(sessionID, requestID string) bool {
	return g.saturated[sessionID] || g.marked[sessionID][requestID] || g.worldRequestKnownLocked(g.worldTargetLocked(sessionID), requestID)
}

func (g *guard) targetProtectedLocked(id string) bool {
	t, ok := g.targets[id]
	return ok && t.protected
}

func (g *guard) sessionTargetLocked(id string) *target {
	if s, ok := g.sessions[id]; ok {
		return g.targets[s.target]
	}
	return nil
}

func itoa(n int64) string {
	return strconv.FormatInt(n, 10)
}

func releaseReservations(list []*link.Reservation) {
	for _, r := range list {
		r.Release()
	}
}

func (g *guard) holdReservation(data []byte) (*link.Reservation, bool) {
	if g.reserveHold == nil {
		return nil, true
	}
	return g.reserveHold(data)
}

func (g *guard) holdBytes(n int) (*link.Reservation, bool) {
	if g.reserveBytes == nil {
		return nil, true
	}
	return g.reserveBytes(n)
}

func (g *guard) takeReleasesLocked() []*link.Reservation {
	list := g.pendingRelease
	g.pendingRelease = nil
	return list
}

func (g *guard) releaseAllocations() {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, w := range g.windowWork {
		g.endWindowLocked(w)
	}
	for k, call := range g.cacheNamesCalls {
		call.reservation.Release()
		delete(g.cacheNamesCalls, k)
	}
	for i := range g.bindingPending {
		i.cancel(g)
	}
	for _, h := range g.recoverySignals {
		h.timer.Stop()
		h.reservation.Release()
	}
	g.recoverySignals = nil
	for _, r := range g.sealedTabs {
		g.forgetSealedTabLocked(r)
	}
	for s := range g.frameCompletions {
		g.finishRootCompletionLocked(s, false)
	}
	for k := range g.frameAttaches {
		g.discardFrameAttachLocked(k)
	}
	for _, t := range g.targets {
		g.invalidatePopupReadLocked(t)
		g.finishIframeOriginLocked(t, false)
		g.flushIframeDiscoveryLocked(t)
	}
	for _, list := range g.heldExtras {
		for _, h := range list {
			h.reservation.Release()
		}
	}
	for _, h := range g.heldAnswers {
		h.reservation.Release()
	}
	for _, list := range g.heldPauses {
		for _, h := range list {
			h.reservation.Release()
		}
	}
	for _, s := range g.debuggers {
		g.dropDebuggerLocked(s)
	}
	g.releaseHeldExtensionPaintLocked()
	for _, h := range g.docIdentityHolds {
		if h != nil && h.timer != nil {
			h.timer.Stop()
			h.timer = nil
		}
		g.releaseDocIdentityReservationLocked(h)
	}
	for k := range g.heldRecorded {
		g.discardRecordedKeyLocked(k)
	}
	clear(g.heldExtras)
	clear(g.heldAnswers)
	clear(g.heldPauses)
	clear(g.docIdentityHolds)
	clear(g.docIdentityAsks)
	clear(g.docIdentityCalls)
	g.clearPlacementAdmitsLocked()
	releaseReservations(g.takeReleasesLocked())
}
