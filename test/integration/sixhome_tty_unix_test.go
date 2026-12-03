//go:build !windows

package integration

import (
	"os"
	"path/filepath"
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
	p.wait(t, 0, "choose where seven runs")
	p.wait(t, 0, "↵ Moves SLICC six into seven in place: opens https://www.sliccy.ai/7/ in SLICC profile six")
	p.wait(t, 0, strings.TrimPrefix(localLine, "slicc: "))
	mark := len(p.text())
	p.keys(t, "\r")
	p.wait(t, mark, "six's Chrome is using this profile")
}
