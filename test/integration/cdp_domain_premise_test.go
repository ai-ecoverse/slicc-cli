package integration

import (
	"strings"
	"testing"

	sliccbrowsers "github.com/ai-ecoverse/slicc-browsers"
	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

func TestCDPDomainPremiseHasNoOrdinaryOrigin(t *testing.T) {
	vectors, err := sliccbrowsers.Protected()
	if err != nil {
		t.Fatal(err)
	}
	origins, err := protect.New(vectors.Origins)
	if err != nil {
		t.Fatal(err)
	}
	count, apex := 0, 0
	for _, item := range vectors.URLs {
		if !strings.HasSuffix(item.URL, "/cdp-premise") {
			continue
		}
		if !item.Protected && protect.Host(item.URL) == "sliccy.ai" {
			apex++
			if origins.Loaded(item.URL) || origins.TargetWith(item.URL, "page", false, protect.NoOpener, protect.Evidence{}) {
				t.Errorf("the unprotected apex in the premise is refused: %s", item.URL)
			}
			continue
		}
		count++
		if !item.Protected || !origins.Loaded(item.URL) || !origins.TargetWith(item.URL, "page", false, protect.NoOpener, protect.Evidence{}) {
			t.Errorf("ordinary origin or target in protected premise: %s", item.URL)
		}
	}
	if count != 10 || apex != 2 {
		t.Fatalf("protected premise has %d cases and %d apex cases, want 10 and 2", count, apex)
	}
}
