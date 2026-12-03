//go:build !wasip1

package main

import (
	"fmt"
	"io"

	"github.com/ai-ecoverse/slicc-cli/internal/browser"
	"github.com/ai-ecoverse/slicc-cli/internal/flow"
)

var sixHomeOptOuts = map[string]bool{"browser": true, "cdp": true, "profile": true, "page": true, "default-browser": true}

func (f defaultFlags) sixData(o browser.Options) browser.SixData {
	switch {
	case !f.chose:
		return browser.FindSixHome(o)
	case f.six != nil:
		six := browser.SixProfileFor(o, *f.six)
		return browser.SixData{Six: six, Local: browser.SixLocalIn(six.Dir)}
	}
	return browser.SixData{}
}

func printSixNotices(w io.Writer, d browser.SixData) {
	for _, n := range flow.SixNotices(d) {
		fmt.Fprintf(w, "slicc: %s\n", n)
	}
}
