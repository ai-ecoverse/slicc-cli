package integration

import (
	"runtime"
	"testing"
)

const leaseJobPublishedSlicc = "1.74.1"

func TestLeaseJobJourneyPublished(t *testing.T) {
	bin := publishedSlicc(t, leaseJobPublishedSlicc)
	client := leaseJobClient(t)
	asset := runtime.GOOS + "-" + runtime.GOARCH
	pin := publishedSliccPins[leaseJobPublishedSlicc]
	t.Logf("ci-proof journey=lease-job slicc=%s source=published sha256=%s playwright-cli=%s source=published sha256=%s platform=%s", pin.tag, pin.sha256, leaseJobClientTag, leaseJobClientPins[asset], asset)
	leaseJobJourney(t, bin, client)
}
