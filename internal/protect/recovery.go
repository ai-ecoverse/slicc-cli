package protect

import (
	"encoding/json"

	"github.com/ai-ecoverse/slicc-browsers/engine"
)

type RecoveryRoot struct {
	Session    string
	Target     string
	Loader     string
	Document   string
	Failed     string
	LiveURL    string
	Revision   string
	Attached   bool
	SignInHold bool
}

type RecoveryRequest struct {
	ID        string
	URL       string
	Stage     string
	Published bool
}

const recoveryGeneration = "g"

func (r RecoveryRoot) facts(req *RecoveryRequest, command bool) (engine.MeasuredPage, json.RawMessage, error) {
	page := engine.MeasuredPage{
		Frames:   []engine.MeasuredFrame{{ReadPageFrame: engine.ReadPageFrame{PageFrame: engine.PageFrame{ID: r.Target, LoaderID: r.Loader, URL: r.Document, UnreachableURL: r.Failed}}}},
		Revision: r.Revision,
	}
	frame := map[string]string{"sessionId": r.Session, "revision": r.Revision, "frameId": r.Target, "loaderId": r.Loader}
	addressed := map[string]any{
		"signInHold": r.SignInHold, "sessionId": r.Session, "revision": r.Revision, "level": "page", "visibility": "public",
		"boundFrames": []string{r.Target}, "frame": frame, "targetId": r.Target,
		"targetInfo": map[string]any{"targetId": r.Target, "attached": r.Attached, "type": "page", "url": r.LiveURL},
	}
	if command {
		addressed["ownFrames"] = []string{r.Target}
	}
	if req != nil {
		addressed["requestGeneration"] = recoveryGeneration
		addressed["request"] = map[string]any{
			"sessionId": r.Session, "revision": r.Revision, "frameId": r.Target, "loaderId": r.Loader,
			"requestId": req.ID, "generation": recoveryGeneration, "kind": "fetch", "resourceType": "Document",
			"stage": req.Stage, "url": req.URL, "published": req.Published,
		}
	}
	b, err := json.Marshal(addressed)
	return page, b, err
}

func (o *Origins) RecoveryCommand(root RecoveryRoot, req *RecoveryRequest, method string, params json.RawMessage) (string, bool) {
	page, addressed, err := root.facts(req, true)
	if err != nil || root.Revision == "" || root.Session == "" {
		return "", false
	}
	v, err := o.classifier().Command(engine.DispatchFacts{Method: method, Params: params, Page: page, Addressed: addressed})
	if err != nil || v.Action != "allow" {
		return "", false
	}
	return v.ReplyFilter, true
}

func (o *Origins) RecoveryPause(root RecoveryRoot, req RecoveryRequest, method string, params json.RawMessage) (json.RawMessage, bool) {
	page, context, err := root.facts(&req, false)
	if err != nil || root.Revision == "" || root.Session == "" {
		return nil, false
	}
	v, err := o.classifier().Event(engine.DispatchFacts{Method: method, Params: params, Page: page, Context: context})
	if err != nil || v.Action != "rewrite" || len(v.Params) == 0 {
		return nil, false
	}
	return v.Params, true
}
