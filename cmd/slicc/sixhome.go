//go:build !wasip1

package main

import (
	"fmt"
	"io"
	"strings"

	"github.com/ai-ecoverse/slicc-cli/internal/browser"
	"github.com/ai-ecoverse/slicc-cli/internal/flow"
)

func (f defaultFlags) sixHomeAllowed() bool {
	return len(f.browsers) == 0 && len(f.cdp) == 0 && f.profile == "" && f.six == nil && !f.pageSet
}

func (f defaultFlags) sixData(o browser.Options) browser.SixData {
	switch {
	case f.sixHomeAllowed():
		return browser.FindSixHome(o)
	case f.six != nil && browser.SixLabel(*f.six) == browser.SixProfile:
		d := browser.SixDataIn(browser.SixProfileFor(o, *f.six))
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
		return notice
	}
	return strings.TrimSpace(strings.TrimSpace(notice) + "\n" + strings.Join(lines, "\n"))
}
