package integration

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestCoverageOnAlreadyLoadedPages(t *testing.T) {
	mux := http.NewServeMux()
	serve := func(path, mime, body string) {
		mux.HandleFunc(path, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", mime)
			w.Header().Set("Cache-Control", "no-cache")
			_, _ = w.Write([]byte(body))
		})
	}
	const page = `<!doctype html><p class="fixture">sample</p><script>
	async function loadAssets(){await Promise.all(['link','script'].map(tag=>new Promise((ok,fail)=>{const el=document.createElement(tag);el.onload=ok;el.onerror=fail;if(tag==='link'){el.rel='stylesheet';el.href='asset.css'}else el.src='asset.js';document.head.append(el)})));globalThis.loaded=true}
	addEventListener('load', ()=>{globalThis.assets=loadAssets()});
	</script>`
	serve("/away", "text/html", "<!doctype html><title>away</title>")
	serve("/plain/page", "text/html", page)
	serve("/pwa/page", "text/html", page)
	serve("/pwa/install", "text/html", `<!doctype html><title>install</title><script>(async()=>{await navigator.serviceWorker.register('sw.js');await navigator.serviceWorker.ready;location.replace('page')})()</script>`)
	serve("/pwa/sw.js", "text/javascript", `addEventListener('fetch',e=>{const path=new URL(e.request.url).pathname;if(path.startsWith('/pwa/asset.'))e.respondWith(fetch(path.replace('/pwa/', '/files/')))})`)
	for _, sample := range []struct{ dir, value string }{{"plain", "network"}, {"pwa", "network"}, {"files", "worker"}} {
		serve("/"+sample.dir+"/asset.css", "text/css", `.fixture{--sample:`+sample.value+`}`)
		serve("/"+sample.dir+"/asset.js", "text/javascript", `globalThis.sample="`+sample.value+`";globalThis.runSample=function runSample(){debugger;globalThis.ran=true}`)
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	base := strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)
	b := launchBrowser(t)
	worker := b.openTarget(t, base+"/pwa/install")
	worker.waitFor(`globalThis.loaded && sample==='worker' && getComputedStyle(document.querySelector('p')).getPropertyValue('--sample')==='worker'`, 15*time.Second)
	plain := b.openTarget(t, base+"/plain/page")
	plain.waitFor(`globalThis.loaded && sample==='network'`, 15*time.Second)
	env := setupProtectOn(t, b)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	ws := linkGuardUpstream(ctx, t, env)
	cmd := exec.CommandContext(ctx, requireNode(t), "testdata/assetavailability.mjs", ws, b.endpoint, worker.target, plain.target)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("asset availability: %v\n%s", err, out)
	}
}
