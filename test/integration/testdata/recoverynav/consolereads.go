package cdp

import "testing"

func (c *rnChrome) crRaceReads(nt *navTarget) int {
	c.t.Helper()
	reads := 0
	for round := 0; len(c.held) > 0 && round <= 2*maxConsoleTreeReads; round++ {
		id := c.held[0]
		c.held = c.held[1:]
		c.feed(rnEvent(rnNav, "Page.frameAttached", map[string]any{"frameId": "CHILD-1", "parentFrameId": rnTarget}))
		before := len(c.held)
		c.feed(c.ccTree(id))
		reads += len(c.held) - before
		if reads > maxConsoleTreeReads {
			c.t.Fatalf("read again %d times", reads)
		}
	}
	return reads
}

func (c *rnChrome) crUnrecordRoot() {
	c.feed(rnEvent(rnNav, "Page.frameDetached", map[string]any{"frameId": rnTarget, "reason": "swap"}))
	if c.g.targets[rnTarget].console.frames[rnTarget] != nil {
		c.t.Fatal("root still recorded")
	}
}

func TestConsoleReadBudget(t *testing.T) {
	for _, row := range []string{"exhausted", "replaced", "verified"} {
		t.Run(row, func(t *testing.T) {
			c := rnNewChrome(t)
			c.attach()
			c.hold = true
			g := c.g
			nt := g.navTargets[rnTarget]
			read := func() { c.outbound(g.sampleConsoleTreeLocked(nt)) }
			client := func() { c.ccContext(rnClient, 7, "ROOT", rnTarget, ccOrigin) }
			c.ccContext(rnNav, 7, "ROOT", rnTarget, ccOrigin)
			c.ccChildren()
			client()
			read()
			if n := c.crRaceReads(nt); n != maxConsoleTreeReads {
				t.Fatalf("read again %d times before the budget ran out", n)
			}
			c.ccOutput(false)
			switch row {
			case "exhausted":
				read()
				c.ccAnswerReads()
				c.ccOutput(true)
				return
			case "replaced":
				c.clientCommit()
			case "verified":
				read()
				c.ccAnswerReads()
				c.ccOutput(true)
			}
			c.crUnrecordRoot()
			client()
			read()
			if len(c.held) != 1 {
				t.Fatalf("held reads %d", len(c.held))
			}
			id := c.held[0]
			c.held = nil
			c.feed(rnEvent(rnNav, "Page.frameAttached", map[string]any{"frameId": "CHILD-2", "parentFrameId": rnTarget}))
			c.feed(c.ccTree(id))
			if len(c.held) != 1 {
				t.Fatalf("a raced read after the root was %s was not read again", row)
			}
			c.ccOutput(false)
			c.ccAnswerReads()
			c.ccOutput(true)
		})
	}
}
