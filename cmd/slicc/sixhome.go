//go:build !wasip1

package main

import (
	"fmt"
	"io"
	"strings"

	"github.com/ai-ecoverse/slicc-cli/internal/browser"
	"github.com/ai-ecoverse/slicc-cli/internal/flow"
)

var sixHomeOptOuts = map[string]bool{"browser": true, "cdp": true, "profile": true, "page": true, "default-browser": true}

func (f defaultFlags) sixHomeAllowed() bool {
	return !f.chose && len(f.browsers) == 0 && len(f.cdp) == 0 && f.profile == "" && f.six == nil && !f.pageSet
}

func (f defaultFlags) sixData(o browser.Options) browser.SixData {
	switch {
	case f.sixHomeAllowed():
		return browser.FindSixHome(o)
	case f.six != nil:
		chosen, home := browser.SixProfileFor(o, *f.six), browser.SixProfileFor(o, 0)
		if !browser.SameFile(chosen.Dir, home.Dir) {
			return browser.SixData{}
		}
		d := browser.SixDataIn(chosen)
		d.WWW, d.Unknown = false, false
		return d
	}
	return browser.SixData{}
}

func printSixNotices(w io.Writer, d browser.SixData, home bool) {
	for _, n := range flow.SixNotices(d, home) {
		fmt.Fprintf(w, "slicc: %s\n", n)
	}
}

func withSixNotices(notice string, d browser.SixData) string {
	lines := flow.SixNotices(d, false)
	if len(lines) == 0 {
		return strings.TrimSpace(notice)
	}
	return strings.TrimSpace(strings.TrimSpace(notice) + "\n" + strings.Join(lines, "\n"))
}
