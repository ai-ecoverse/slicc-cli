package protect

import (
	"encoding/json"

	"github.com/ai-ecoverse/slicc-browsers/engine"
)

const CacheNamesMethod = "CacheStorage.requestCacheNames"

type CacheNamesProof struct {
	facts engine.DispatchFacts
	seen  engine.Observation
}

func (o *Origins) AdmitCacheNames(page engine.MeasuredPage, session string, params json.RawMessage, requireMixed bool) (*CacheNamesProof, bool) {
	if len(page.Frames) == 0 || session == "" || page.Revision == "" {
		return nil, false
	}
	e := o.classifier()
	placed, err := e.PageMeasured(page)
	root := page.Frames[0]
	r, ok := placed.Frames[root.ID]
	if err != nil || !ok || r.Sealed || r.Protected || requireMixed && !placed.Mixed {
		return nil, false
	}
	level := "page"
	if root.ParentID != "" {
		level = "child"
	}
	addressed, err := json.Marshal(map[string]any{
		"level": level, "sessionId": session, "revision": page.Revision, "visibility": "public",
		"targetId": root.ID, "boundFrames": []string{root.ID},
		"frame": map[string]string{"sessionId": session, "revision": page.Revision, "frameId": root.ID, "loaderId": root.LoaderID},
	})
	if err != nil {
		return nil, false
	}
	facts := engine.DispatchFacts{Method: CacheNamesMethod, Params: params, Page: page, Addressed: addressed}
	verdict, err := e.Command(facts)
	filter := ""
	if placed.Mixed {
		filter = "scoped"
	}
	if err != nil || verdict.Action != "allow" || verdict.ReplyFilter != filter {
		return nil, false
	}
	return &CacheNamesProof{facts, engine.Observation{Revision: page.Revision, Mixed: placed.Mixed}}, true
}

func (o *Origins) CacheNamesReply(proof *CacheNamesProof, result, backendError json.RawMessage) (engine.ReplyDecision, bool) {
	f := proof.facts
	r, err := o.classifier().ReplyMeasured(engine.MeasuredReply{Method: f.Method, Params: f.Params, Page: f.Page, Addressed: f.Addressed, Observed: &proof.seen, Result: result, BackendError: backendError})
	return r, err == nil && r.Action == "" && len(r.Result) > 0 && len(r.BackendError) == 0
}
