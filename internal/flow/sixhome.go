package flow

import (
	"slices"

	"github.com/ai-ecoverse/slicc-cli/internal/browser"
)

const SixHomeNotice = "SLICC six's Chrome profile holds six's data, so seven opens there, on " + SixPage + ", where six moves into seven in place (as with --profile six). Use --profile or --cdp to choose another."

const SixUnknownNotice = "couldn't tell whether SLICC six's Chrome profile holds six's data, so seven opens as usual; to move six into seven in place, run slicc --profile six"

const SixLocalNotice = "SLICC six's Chrome profile also holds data from six before June 2026, on http://localhost:5710; seven can't move it, so it stays in six's profile as it is."

func SixHomeWins(o browser.Options, entries []browser.Entry) bool {
	return nothingToHost(o, entries, true)
}

func SixHome(d browser.SixData, o browser.Options, entries []browser.Entry) bool {
	return d.Found && d.WWW && !d.Unknown && SixHomeWins(o, entries)
}

func SixNotices(d browser.SixData, home bool) []string {
	var out []string
	if home {
		out = append(out, SixHomeNotice)
	}
	if d.Unknown {
		out = append(out, SixUnknownNotice)
	}
	if d.Local {
		out = append(out, SixLocalNotice)
	}
	return out
}

func IsSixHome(e browser.Entry) bool {
	return e.Six != nil && e.Six.Home
}

func WithSixHome(entries []browser.Entry, six browser.Six) []browser.Entry {
	home := six
	home.Home = true
	var out []browser.Entry
	at := -1
	for _, e := range entries {
		switch {
		case e.Kind == browser.KindSix && e.Six != nil && at < 0 && browser.SameFile(e.Six.Dir, six.Dir):
			h := home
			e.Six = &h
			at = len(out)
		case e.Kind == browser.KindSix && e.ID == home.Label:
			continue
		}
		out = append(out, e)
	}
	if at < 0 {
		row, _ := sixEntry(home, entries, "")
		h := home
		row.Six = &h
		out = append(out, row)
	}
	return out
}

func PickerEntries(o browser.Options, entries []browser.Entry, d browser.SixData, pair bool) []browser.Entry {
	out := slices.Clone(entries)
	if pair {
		out = WithPair(o, out)
	}
	out = WithSixRows(o, out)
	if SixHome(d, o, out) {
		out = WithSixHome(out, d.Six)
	}
	return out
}
