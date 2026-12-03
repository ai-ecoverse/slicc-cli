package integration

import "testing"

func TestCDPRecordedEventsStayInOrder(t *testing.T) {
	const recorded = "internal/caps/cdp/recorded.go"
	order := func(names ...string) []string { return cookieScopeCross("TestCookieScopeRecordedOrder", names) }
	queue := func(names ...string) []string { return cookieScopeCross("TestCookieScopeRecordedQueue", names) }
	both := []string{"response-finished", "response-failed", "redirect-next-hop", "paused-finished", "data-finished", "extra-finished"}
	mutations := []cookieScopeMutation{
		{"DeadlineNotSerialized", recorded, "\tg.deliveryMu.Lock()\n\tdefer g.deliveryMu.Unlock()\n", "", queue("delivery"), nil},
		{"BrowserEventNotSerialized", "internal/caps/cdp/relay.go", "\trl.g.deliveryMu.Lock()\n\tdefer rl.g.deliveryMu.Unlock()\n\tv := rl.g.fromBrowser(data)", "\tv := rl.g.fromBrowser(data)", queue("delivery"), nil},
		{"FollowersNotQueued", recorded, "return g.queueRecordedLocked(v, k, m.Method, nil, 0)", "return v", order(both...), cookieScopeJoin(order("timeout", "count", "budget"), queue("shared-deadline", "fetch-network-id"))},
		{"FollowerFirst", recorded, "prefix = append(prefix, v.forward)", "prefix = append([][]byte{v.forward}, prefix...)", order(both...), cookieScopeJoin(order("count", "budget"), queue("fetch-network-id"))},
		{"SkipUndecidedHead", recorded, "if h.remaining != 0 && !fallback {", "if false && h.remaining != 0 && !fallback {", queue("shared-deadline"), nil},
		{"ExtendDeadline", recorded, "q.events = append(q.events, h)", "q.timer.Reset(ExtraHold); q.events = append(q.events, h)", queue("shared-deadline"), nil},
		{"LoseReadyFollowers", recorded, "if h.remaining != 0 {\n\t\treturn h.clean", "if h.remaining != 0 || h.clean == nil {\n\t\treturn h.clean", order(both...), cookieScopeJoin(order("timeout"), queue("shared-deadline", "fetch-network-id"))},
		{"WrongFetchID", recorded, "k.request = ids.NetworkID", "k.request = ids.RequestID", queue("fetch-network-id"), nil},
		{"WrongSession", recorded, "if g.heldRecorded[k] == nil {", "for existing := range g.heldRecorded { if existing.request == k.request { k = existing; break } }; if g.heldRecorded[k] == nil {", queue("other-session"), nil},
		{"UnbudgetedFollower", recorded, "if g.tryReserveBytes != nil {", "if g.tryReserveBytes != nil && remaining != 0 {", order("budget"), nil},
		{"UnlimitedFollowers", recorded, " || g.heldRecordedCount >= maxHeldExtras", " || remaining != 0 && g.heldRecordedCount >= maxHeldExtras", order("count"), nil},
	}
	cookieScopeSuite(t, "test/integration/testdata/cookiescope/recorded.go", "^TestCookieScopeRecorded(Order|Queue)$", 13, mutations)
}
