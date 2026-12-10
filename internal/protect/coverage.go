package protect

import (
	"encoding/json"

	"github.com/ai-ecoverse/slicc-browsers/engine"
)

const ScriptSource = "Debugger.getScriptSource"

type ScriptFacts struct {
	Session, ID, URL, Embedder, Final string
	Frame                             engine.PageFrame
	Context                           int64
	Symbols                           json.RawMessage
	Inline                            bool
}

func (o *Origins) PublicScript(page engine.MeasuredPage, s ScriptFacts) bool {
	owner := func(f engine.PageFrame) map[string]any {
		return map[string]any{"revision": page.Revision, "sessionId": s.Session, "frameId": f.ID, "loaderId": f.LoaderID}
	}
	record := owner(s.Frame)
	record["visibility"], record["executionContextId"], record["url"], record["embedderName"] = "public", s.Context, s.URL, s.Embedder
	if s.Symbols != nil {
		record["debugSymbols"] = s.Symbols
	}
	if s.Final != "" {
		record["finalURL"] = s.Final
	}
	root := page.Frames[0].PageFrame
	facts := map[string]any{"level": "page", "sessionId": s.Session, "visibility": "public", "revision": page.Revision, "boundFrames": []string{root.ID, s.Frame.ID}, "frame": owner(root), "scripts": map[string]any{s.ID: record}}
	if s.Inline {
		commit, proof := owner(s.Frame), owner(s.Frame)
		commit["url"] = s.Frame.URL
		proof["documentURL"], proof["networkFromBeforeCommit"], proof["scriptRequestObserved"] = s.Embedder, true, false
		record["inlineProof"] = proof
		facts["documentCommits"] = map[string]any{s.Frame.ID: commit}
	}
	addressed, err := json.Marshal(facts)
	if err != nil {
		return false
	}
	params, err := json.Marshal(map[string]string{"scriptId": s.ID})
	if err != nil {
		return false
	}
	decision, err := o.classifier().Command(engine.DispatchFacts{Page: page, Addressed: addressed, Method: ScriptSource, Params: params})
	return err == nil && decision.Action == "allow" && decision.ReplyFilter == "publicScriptSource"
}
