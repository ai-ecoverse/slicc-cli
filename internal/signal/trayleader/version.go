package trayleader

import (
	"regexp"
	"strconv"
)

const MinFollower = "1.70.22"

var releaseVersion = regexp.MustCompile(`^(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})$`)

func parseRelease(v string) ([3]int, bool) {
	m := releaseVersion.FindStringSubmatch(v)
	if m == nil {
		return [3]int{}, false
	}
	var out [3]int
	for i := range out {
		n, err := strconv.Atoi(m[i+1])
		if err != nil {
			return [3]int{}, false
		}
		out[i] = n
	}
	return out, true
}

func releasedAtLeast(v, floor string) bool {
	got, ok := parseRelease(v)
	min, okMin := parseRelease(floor)
	if !ok || !okMin {
		return false
	}
	for i := range got {
		if got[i] != min[i] {
			return got[i] > min[i]
		}
	}
	return true
}
