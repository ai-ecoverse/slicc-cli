package integration

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

var (
	plRawTimer     = regexp.MustCompile(`\btime\.AfterFunc\(`)
	plPlacementMut = regexp.MustCompile(`^\s*(g\.(sessions|held|frameAttaches|frameCompletions|sealedTreeHolds|docIdentityHolds|heldWaits)\[[^\]]*\] = |delete\(g\.(sessions|held|frameAttaches|frameCompletions|sealedTreeHolds|docIdentityHolds|heldWaits),)`)
	plFrameMut     = regexp.MustCompile(`^\s*(g\.(eventFrames|frameParents|ownFrames|blockedChildren|childFrames)(\[[^\]]*\])? = |delete\(g\.(eventFrames|frameParents|ownFrames|blockedChildren|childFrames),)`)
	plPageWrite    = regexp.MustCompile(`\brl\.s\.(Write|TryWrite)\(`)
)

func TestCDPPlacementSources(t *testing.T) {
	dir := filepath.Join("..", "..", "internal", "caps", "cdp")
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no sources in %s: %v", dir, err)
	}
	checked := map[string]int{}
	for _, file := range files {
		base := filepath.Base(file)
		if strings.HasSuffix(base, "_test.go") {
			continue
		}
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(string(raw), "\n")
		for i, line := range lines {
			next := ""
			if i+1 < len(lines) {
				next = strings.TrimSpace(lines[i+1])
			}
			at := base + ":" + strconv.Itoa(i+1)
			if plRawTimer.MatchString(line) && base != "placement.go" {
				t.Errorf("%s: a timer outside the placement helper: %s", at, strings.TrimSpace(line))
			}
			if plRawTimer.MatchString(line) {
				checked["timer-helper"]++
			}
			if plPlacementMut.MatchString(line) {
				checked["placement-mutation"]++
				if next != "g.invalidatePlacement()" {
					t.Errorf("%s: a session or hold change without an invalidation: %s", at, strings.TrimSpace(line))
				}
			}
			if plFrameMut.MatchString(line) {
				checked["frame-mutation"]++
				if next != "g.frameEdit()" {
					t.Errorf("%s: a frame map change without a frame edit: %s", at, strings.TrimSpace(line))
				}
			}
			if plPageWrite.MatchString(line) {
				checked["page-write"]++
				if base != "placementwrite.go" && base != "debugger.go" {
					t.Errorf("%s: a page-bound write outside the stamped writer: %s", at, strings.TrimSpace(line))
				}
			}
			if strings.Contains(line, "g.afterFunc(") {
				checked["wrapped-timer"]++
			}
		}
	}
	t.Logf("ci-receipt sources %v", checked)
	if checked["timer-helper"] != 1 || checked["wrapped-timer"] < 30 || checked["placement-mutation"] < 40 || checked["frame-mutation"] < 20 || checked["page-write"] != 3 {
		t.Fatalf("source shape changed: %v", checked)
	}
}
