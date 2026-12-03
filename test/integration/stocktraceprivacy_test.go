package integration

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestStockAttachDiagnosticsAreMetadataOnly(t *testing.T) {
	trace := newStockGateTrace()
	page, tab, sid := strings.Repeat("A", 32), strings.Repeat("B", 32), strings.Repeat("C", 32)
	const marker = "private-stock-test-marker"
	trace.record(1, false, true, false, []byte(`{"id":5,"method":"Target.attachToTarget","params":{"targetId":"`+page+`","title":"`+marker+`"}}`))
	trace.record(2, true, false, false, []byte(`{"id":5,"result":{"sessionId":"`+sid+`"}}`))
	trace.record(1, false, false, false, []byte(`{"id":5,"result":{"sessionId":"`+sid+`","text":"`+marker+`"}}`))
	trace.record(1, false, false, true, []byte(`{"sessionId":"`+sid+`","method":"Page.frameNavigated","params":{"frame":{"id":"`+page+`","url":"chrome-error://chromewebdata/","unreachableUrl":"`+marker+`"}}}`))
	trace.record(1, false, false, false, []byte(`{"method":"Runtime.consoleAPICalled","params":{"args":["`+marker+`"]}}`))
	r := guardRow{Diagnostics: json.RawMessage(`{"stockAttach":{"target":"` + page + `"}}`)}
	line := "cdp: sealed-tab phase=hold-child target=" + page + " tab=" + tab + " sid=" + sid + " at=1000000000000"
	addStockGateTrace(t, &r, trace, line+"\n"+line+marker)
	if len(trace.entries) != 3 || trace.entries[1].Child != sid || !trace.entries[2].Held || !trace.entries[2].ErrorDoc || bytes.Contains(r.Diagnostics, []byte(marker)) || strings.Count(string(r.Diagnostics), "hold-child") != 1 {
		t.Fatalf("bad stock metadata: %s", r.Diagnostics)
	}
}
