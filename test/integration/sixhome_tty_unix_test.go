//go:build !windows

package integration

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestSixHomePickerShowsItsNoticesBeforeEnter(t *testing.T) {
	h := newFakeHome(t)
	dir := filepath.Join(sixRootIn(h), "browser-coding-agent-chrome")
	makeSixTree(t, dir, staleActivePort(t))
	markSixData(t, dir, wwwMarker, localMarker)
	holdSixLock(t, dir, os.Getpid())
	p := startTTY(t, sixEnv(h, "home"))
	p.wait(t, 0, "choose where SLICC runs")
	p.wait(t, 0, "↵ Moves SLICC six into SLICC 7 in place: opens https://www.sliccy.ai/7/ in SLICC profile six")
	p.wait(t, 0, strings.TrimPrefix(localLine, "slicc: "))
	mark := len(p.text())
	p.keys(t, "\r")
	p.wait(t, mark, "six's Chrome is using this profile")
}

func TestTUIResumeSkipsAnEndpointDiscoveryMarkedConflict(t *testing.T) {
	h := newFakeHome(t)
	shared := newFakeCDP(t, "Chrome/156.0.8078.48", nil)
	writeFile(t, filepath.Join(h.chromeDataDir(), "DevToolsActivePort"), shared.activePort())
	dir := filepath.Join(sixRootIn(h), "browser-coding-agent-chrome")
	makeSixTree(t, dir, shared.activePort())
	env := overrideEnv(sixEnv(h, "home"), map[string]string{"SLICC_RESUME": `{"v":1,"browsers":[{"cdp":"` + shared.URL + `"}]}`})
	p := startTTY(t, env)
	s := p.wait(t, 0, "choose where SLICC runs")
	if port := ":" + strconv.Itoa(shared.port); strings.Contains(s, port) {
		t.Fatalf("the picker lists %s, which discovery marked conflict:\n%s", port, s)
	}
}
