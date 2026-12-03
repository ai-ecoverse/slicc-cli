package flow

import (
	"slices"

	"github.com/ai-ecoverse/slicc-cli/internal/browser"
)

const SixHomeNotice = "SLICC six's Chrome profile holds six's data, so seven opens there, on " + SixPage + ", where six moves into seven in place (as with --profile six). Use --profile or --cdp to choose another."

const SixUnknownNotice = "couldn't tell whether SLICC six's Chrome profile holds six's data; to move six into seven in place, run slicc --profile six"

const SixLocalNotice = "SLICC six's Chrome profile also holds data from six before June 2026, on http://localhost:5710; seven can't move it, so it stays in six's profile as it is."

func SixHomeWins(o browser.Options, entries []browser.Entry) bool {
	return nothingToHost(o, entries, true)
}

func SixHome(d browser.SixData, o browser.Options, entries []browser.Entry) bool {
	return d.Found && d.WWW && SixHomeWins(o, entries)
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
	out := slices.Clone(entries)
	for i, e := range out {
		if e.Kind == browser.KindSix && e.Six != nil && browser.SameDir(e.Six.Dir, six.Dir) {
			home := *e.Six
			home.Home = true
			out[i].Six = &home
			return out
		}
	}
	return out
}
