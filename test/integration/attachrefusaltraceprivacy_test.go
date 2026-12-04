package integration

import (
	"strings"
	"testing"
)

func TestAttachRefusalSightingsAreMetadataOnly(t *testing.T) {
	const marker = "private-sighting-marker"
	vault := "http://vault.sliccy.ai:4000"
	s := newAttachSightings(vault)
	page, sid := strings.Repeat("A", 32), strings.Repeat("C", 32)
	s.record(1, true, true, []byte(`{"id":3,"method":"Target.attachToTarget","params":{"targetId":"`+page+`","flatten":true}}`))
	s.record(1, true, false, []byte(`{"id":3,"result":{"sessionId":"`+sid+`"}}`))
	s.record(2, false, false, []byte(`{"method":"Target.targetCreated","params":{"targetInfo":{"targetId":"`+page+`","url":"`+vault+`/doc?`+marker+`","title":"`+marker+`"}}}`))
	s.record(1, true, true, []byte(`{"id":4,"sessionId":"`+sid+`","method":"Page.navigate","params":{"url":"data:text/html,`+marker+`"}}`))
	s.record(1, true, true, []byte(`{"id":6,"sessionId":"`+sid+`","method":"Page.getFrameTree"}`))
	s.record(1, true, true, []byte(`{"id":7,"sessionId":"`+sid+`","method":"Runtime.evaluate","params":{"expression":"`+marker+`"}}`))
	s.record(2, false, false, []byte(`{"method":"Target.targetInfoChanged","params":{"targetInfo":{"targetId":"`+page+`","url":"data:text/html,`+marker+`"}}}`))
	s.record(2, false, true, []byte(`{"id":9,"method":"Target.attachToTarget","params":{"targetId":"`+page+`"}}`))
	s.record(2, false, false, []byte(`{"id":9,"error":{"message":"`+marker+`"}}`))
	s.record(1, true, true, []byte(`{"id":5,"method":"Target.closeTarget","params":{"targetId":"`+page+`"}}`))
	lines := s.lines()
	if len(lines) != 1 {
		t.Fatalf("lines %q", lines)
	}
	line := lines[0]
	for _, want := range []string{page + ": ", "runner1:attach@", "runner1:attached@", "slicc2:targetCreated>protected@", "runner1:navigate>data@+0ms", "runner1:read@", "slicc2:targetInfoChanged>data@", "slicc2:attach@", "slicc2:attach-error@", "runner1:closeTarget@"} {
		if !strings.Contains(line, want) {
			t.Errorf("missing %q in %s", want, line)
		}
	}
	if strings.Count(line, "runner1:read@") != 1 || strings.Contains(line, marker) || strings.Contains(line, "vault.sliccy.ai") || strings.Contains(line, sid) {
		t.Errorf("sightings leak content: %s", line)
	}
}
