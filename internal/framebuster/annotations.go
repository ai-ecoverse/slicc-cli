package framebuster

import (
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"sync"

	"github.com/ai-ecoverse/slicc-cli/internal/cdp"
)

const (
	AnnotationsWorld = "slicc-framebuster-annotations"
	BatchType        = "slicc-framebuster:batch"
	maxBatch         = 200
)

//go:embed annotations.json
var annotationsJSON []byte

type Annotations struct {
	Mcpcat             string   `json:"mcpcat"`
	AnnotationsVersion int      `json:"annotationsVersion"`
	Bytes              int      `json:"bytes"`
	Keys               []string `json:"keys"`
	API                string   `json:"api"`
	Editor             string   `json:"editor"`
	Accept             string   `json:"accept"`
}

var bundled = sync.OnceValue(func() Annotations {
	var a Annotations
	if err := json.Unmarshal(annotationsJSON, &a); err != nil {
		panic("framebuster: annotations.json: " + err.Error())
	}
	return a
})

func Bundled() Annotations { return bundled() }

const gate = `if (window.top === window || window.parent !== window.top) return;
  const seven = location.ancestorOrigins && location.ancestorOrigins[0];
  if (!seven || seven === location.origin) return;`

func AnnotationScripts(channel string) (api, editor string) {
	a := bundled()
	ch := strconv.Quote(channel)
	keys, _ := json.Marshal(a.Keys)
	api = "(() => {\n  " + gate + "\n  (" + a.API + ")(" + ch + ");\n})();"
	editor = `(() => {
  ` + gate + `
  const ANNOTATION_BYTES = ` + strconv.Itoa(a.Bytes) + `;
  const ANNOTATION_KEYS = ` + string(keys) + `;
  const accept = (` + a.Accept + `);
  const plain = (value) => JSON.parse(JSON.stringify(value));
  const stored = new Map();
  const ids = (payload) => (Array.isArray(payload.ids) ? payload.ids.filter((id) => typeof id === 'string') : []);
  const send = (payload) => {
    if (!payload || typeof payload !== 'object') return;
    if (payload.type === 'annotation') {
      const annotation = accept(payload.annotation);
      if (!annotation) return;
      stored.delete(annotation.id);
      stored.set(annotation.id, plain(annotation));
      if (stored.size > ` + strconv.Itoa(maxBatch) + `) stored.delete(stored.keys().next().value);
      return;
    }
    if (payload.type === 'discard') {
      for (const id of ids(payload)) stored.delete(id);
      return;
    }
    if (payload.type !== 'submit') return;
    const annotations = [];
    for (const id of ids(payload)) {
      const annotation = stored.get(id);
      if (!annotation) continue;
      stored.delete(id);
      if (annotations.length < ` + strconv.Itoa(maxBatch) + `) annotations.push(annotation);
    }
    if (annotations.length) parent.postMessage(plain({ type: ` + strconv.Quote(BatchType) + `, v: 1, annotations }), seven);
  };
  (` + a.Editor + `)(` + ch + `, send);
})();`
	return api, editor
}

func channel() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return "slicc-annotations-" + hex.EncodeToString(b[:])
}

func (b *buster) annotate(ctx context.Context, s *cdp.Session) {
	api, editor := AnnotationScripts(channel())
	for _, p := range []map[string]any{
		{"source": api, "runImmediately": true},
		{"source": editor, "worldName": AnnotationsWorld, "runImmediately": true},
	} {
		if err := b.call(ctx, s, "Page.addScriptToEvaluateOnNewDocument", p, nil, lookupTimeout); err != nil {
			b.o.Logf("framebuster: add the annotation editor to a framebuster frame: %v", err)
			return
		}
	}
}
