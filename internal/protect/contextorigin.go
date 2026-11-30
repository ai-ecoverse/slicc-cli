package protect

import "strings"

func AboutLookalike(origin string) bool {
	return strings.HasPrefix(strings.ToLower(origin), "about:") && origin != "about://"
}

func (o *Origins) TargetWith(raw, typ string, previous bool, opener Opener, ev Evidence) bool {
	return o.target(raw, typ, previous, opener, ev)
}

func OpaqueContextOrigin(origin string) bool {
	return origin == "://" || origin == "about://"
}
