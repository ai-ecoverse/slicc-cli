package protect

import (
	"encoding/json"

	"github.com/ai-ecoverse/slicc-browsers/engine"
)

type LockedTreeRoot struct {
	Session  string
	Target   string
	Loader   string
	Revision string
	Observed string
}

func (o *Origins) LockedTree(method string, root LockedTreeRoot, frames []engine.MeasuredFrame, result json.RawMessage) (json.RawMessage, bool) {
	if !SealedTreeRead(method) || root.Session == "" || root.Target == "" || root.Loader == "" || root.Revision == "" || root.Observed == "" || len(frames) == 0 {
		return nil, false
	}
	e := o.classifier()
	page := engine.MeasuredPage{Frames: frames, Revision: root.Revision}
	placed, err := e.PageMeasured(page)
	if err != nil {
		return nil, false
	}
	addressed, err := json.Marshal(map[string]any{
		"documentLocked": true, "sessionId": root.Session, "revision": root.Revision, "level": "page", "visibility": "public",
		"targetId": root.Target, "boundFrames": []string{root.Target},
		"frame": map[string]string{"sessionId": root.Session, "revision": root.Revision, "frameId": root.Target, "loaderId": root.Loader},
	})
	if err != nil {
		return nil, false
	}
	r, err := e.ReplyMeasured(engine.MeasuredReply{
		Method: method, Params: json.RawMessage("{}"), Page: page, Addressed: addressed, Result: result,
		Observed: &engine.Observation{Revision: root.Observed, Mixed: placed.Mixed},
	})
	return r.Result, err == nil && r.Action == "" && len(r.Result) > 0 && len(r.BackendError) == 0
}
