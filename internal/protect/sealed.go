package protect

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/ai-ecoverse/slicc-browsers/engine"
)

func SealedCommandAllowed(method string) bool { return slices.Contains(rules.SealedAllowed, method) }

func SealedPreload(method string, params map[string]any) bool {
	if method != "Page.addScriptToEvaluateOnNewDocument" || len(params) != 2 {
		return false
	}
	world, _ := params["worldName"].(string)
	src, ok := params["source"].(string)
	return world != "" && ok && slices.Contains(rules.SealedPreloadSources, src)
}

func (o *Origins) SealedPayload(method string, params json.RawMessage) (json.RawMessage, bool) {
	f := engine.PageFrame{ID: "root", URL: "about:blank"}.WithOriginRead("failed")
	res, err := o.classifier().Event(engine.DispatchFacts{Method: method, Params: params, Page: engine.MeasuredPage{Frames: []engine.MeasuredFrame{{ReadPageFrame: f}}}})
	return res.Params, err == nil && res.Action == "rewrite"
}

func SealedContentEvent(method string) bool {
	domain, _, ok := strings.Cut(method, ".")
	return ok && (slices.Contains(rules.SealedEvents, method) || slices.Contains(rules.SealedEvents, domain+".*"))
}

func (o *Origins) DocumentClass(f engine.ReadTargetFacts) (engine.DocumentClass, error) {
	return o.classifier().TargetDocumentClass(f)
}

func (o *Origins) SealedErrorDocument(document, failed, origin string) bool {
	f := engine.TargetFacts{URL: failed, DocumentURL: document, UnreachableURL: &failed, SecurityOrigin: origin}
	c, err := o.DocumentClass(f.WithOriginRead(""))
	return err != nil || c.Sealed
}

func (o *Origins) SealedHistory(id, url, failed, read string, result json.RawMessage) (json.RawMessage, bool) {
	frame := engine.PageFrame{ID: id, URL: url, UnreachableURL: failed}.WithOriginRead(read)
	reply, err := o.classifier().ReplyRead(engine.ReadReplyFacts{Method: "Page.getNavigationHistory", Page: engine.ReadPageFacts{Frames: []engine.ReadPageFrame{frame}}, Result: result})
	return reply.Result, err == nil && reply.Action == "" && len(reply.Result) > 0
}
