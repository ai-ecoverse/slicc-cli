package integration

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"
)

type assetReport map[string]any

func assetReports(t *testing.T, out []byte) []assetReport {
	t.Helper()
	var reports []assetReport
	for _, line := range strings.Split(string(out), "\n") {
		body, ok := strings.CutPrefix(line, "REPORT ")
		if !ok {
			continue
		}
		var r assetReport
		if err := json.Unmarshal([]byte(body), &r); err != nil {
			t.Fatalf("report %q: %v", body, err)
		}
		reports = append(reports, r)
	}
	return reports
}

func assetAvailability(t *testing.T) []assetReport {
	t.Helper()
	mux := http.NewServeMux()
	serve := func(path, mime, body string) {
		mux.HandleFunc(path, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", mime)
			w.Header().Set("Cache-Control", "no-cache")
			_, _ = w.Write([]byte(body))
		})
	}
	page := func(css, js string) string {
		return `<!doctype html><p class="fixture">sample</p><script>
	async function loadAssets(){const src={link:` + css + `,script:` + js + `};await Promise.all(['link','script'].map(tag=>new Promise((ok,fail)=>{const el=document.createElement(tag);el.onload=ok;el.onerror=fail;if(tag==='link'){el.rel='stylesheet';el.href=src.link}else el.src=src.script;document.head.append(el)})));globalThis.loaded=true}
	addEventListener('load', ()=>{globalThis.assets=loadAssets()});
	</script>`
	}
	source := func(value string) (string, string) {
		return `.fixture{--sample:` + value + `}`, `globalThis.sample="` + value + `";globalThis.runSample=function runSample(){debugger;globalThis.ran=true}`
	}
	serve("/away", "text/html", "<!doctype html><title>away</title>")
	serve("/plain/page", "text/html", page(`'asset.css'`, `'asset.js'`))
	serve("/pwa/page", "text/html", page(`'asset.css'`, `'asset.js'`))
	dataCSS, dataJS := source("data")
	serve("/data/page", "text/html", page(`'data:text/css,'+encodeURIComponent(`+jsString(dataCSS)+`)`, `'data:text/javascript,'+encodeURIComponent(`+jsString(dataJS)+`)`))
	blobCSS, blobJS := source("blob")
	serve("/blob/page", "text/html", page(`URL.createObjectURL(new Blob([`+jsString(blobCSS)+`],{type:'text/css'}))`, `URL.createObjectURL(new Blob([`+jsString(blobJS)+`],{type:'text/javascript'}))`))
	serve("/pwa/install", "text/html", `<!doctype html><title>install</title><script>(async()=>{await navigator.serviceWorker.register('sw.js');await navigator.serviceWorker.ready;location.replace('page')})()</script>`)
	serve("/pwa/sw.js", "text/javascript", `addEventListener('fetch',e=>{const path=new URL(e.request.url).pathname;if(path.startsWith('/pwa/asset.'))e.respondWith(fetch(path.replace('/pwa/', '/files/')))})`)
	for _, sample := range []struct{ dir, value string }{{"plain", "network"}, {"pwa", "network"}, {"files", "worker"}} {
		css, js := source(sample.value)
		serve("/"+sample.dir+"/asset.css", "text/css", css)
		serve("/"+sample.dir+"/asset.js", "text/javascript", js)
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
	out, err := exec.CommandContext(ctx, requireNode(t), "testdata/assetavailability.mjs", ws, b.endpoint, worker.target, plain.target, base).CombinedOutput()
	if err != nil {
		t.Fatalf("asset availability: %v\n%s", err, out)
	}
	return assetReports(t, out)
}

func jsString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

var releasedAssetReads = map[string][]string{
	"service-worker tab loaded before attach": {"header", "text", "matched", "ruleUsage", "preciseCoverage"},
	"service-worker tab after reload":         {"header", "text", "matched", "ruleUsage", "pause", "scriptRecord", "preciseCoverage"},
	"network tab loaded before attach":        {"header", "text", "matched", "ruleUsage", "preciseCoverage"},
	"network tab after reload":                {"header", "text", "matched", "ruleUsage", "pause", "scriptRecord", "preciseCoverage"},
	"back/forward cache return":               {"header", "text", "matched", "ruleUsage", "pause", "scriptRecord", "preciseCoverage"},
	"data: assets":                            {"header", "text", "matched", "ruleUsage", "pause", "scriptRecord", "preciseCoverage"},
	"blob: assets":                            {"header", "text", "matched", "ruleUsage", "pause", "scriptRecord", "preciseCoverage"},
}

func TestCoverageOnAlreadyLoadedPages(t *testing.T) {
	reports := assetAvailability(t)
	want := []string{"service-worker tab loaded before attach", "service-worker tab after reload", "network tab loaded before attach", "network tab after reload", "back/forward cache return", "data: assets", "blob: assets"}
	if len(reports) != len(want) {
		t.Fatalf("got %d reports, want %d: %v", len(reports), len(want), reports)
	}
	for i, r := range reports {
		name, _ := r["case"].(string)
		if name != want[i] {
			t.Errorf("report %d is %q, want %q", i, name, want[i])
		}
		for _, k := range []string{"header", "text", "matched", "ruleUsage", "pause", "scriptRecord", "preciseCoverage"} {
			expected := slices.Contains(releasedAssetReads[name], k)
			if r[k] != expected {
				t.Errorf("%s: %s is %v, want %t", name, k, r[k], expected)
			}
		}
	}
}
