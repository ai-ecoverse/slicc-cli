package flow

import (
	"slices"

	"github.com/ai-ecoverse/slicc-cli/internal/browser"
)

const SixHomeNotice = "SLICC six's Chrome profile holds six's data, so seven opens there, on " + SixPage + ", where six moves into seven in place (as with --profile six). Use --profile or --cdp to choose another."

const SixUnknownNotice = "couldn't tell for sure that SLICC six's Chrome profile holds six's data, so seven opens as usual; to move six into seven in place, run slicc --profile six"

const SixLocalNotice = "SLICC six's Chrome profile also holds data from six before June 2026, on http://localhost:5710; seven can't move it, so it stays in six's profile as it is."

func SixHomeWins(o browser.Options, entries []browser.Entry) bool {
	return nothingToHost(o, entries, true)
}

func DecideSix(d browser.SixData, o browser.Options, entries []browser.Entry) browser.SixData {
	d.Chosen = false
	if !d.Found || !d.WWW || d.Unknown || !SixHomeWins(o, entries) {
		return d
	}
	if slices.ContainsFunc(entries, conflicted) || !onlyRow(o, d.Six) {
		d.Unknown = true
		return d
	}
	d.Chosen = true
	return d
}

func conflicted(e browser.Entry) bool {
	return e.Endpoint != nil && e.Endpoint.Conflict
}

func onlyRow(o browser.Options, six browser.Six) bool {
	n, same := 0, false
	for _, row := range browser.FindSixProfiles(o) {
		if row.Label == browser.SixProfile {
			n++
			same = browser.SameFile(row.Dir, six.Dir)
		}
	}
	return n == 1 && same
}

func SixNotices(d browser.SixData) []string {
	var out []string
	if d.Chosen {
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

func PickerEntries(o browser.Options, entries []browser.Entry, d browser.SixData, pair bool) ([]browser.Entry, browser.SixData) {
	out := slices.Clone(entries)
	if pair {
		out = WithPair(o, out)
	}
	d = DecideSix(d, o, out)
	out = WithSixRows(o, out)
	if !d.Chosen {
		return out, d
	}
	for i, e := range out {
		if e.Kind == browser.KindSix && e.Six != nil && e.Six.Label == browser.SixProfile {
			home := *e.Six
			home.Home = true
			out[i].Six = &home
		}
	}
	return out, d
}
