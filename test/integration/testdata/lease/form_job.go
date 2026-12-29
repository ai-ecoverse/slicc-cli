package lease

import (
	"encoding/json"
	"testing"
)

func TestJobRelaysOnlyTheFormActions(t *testing.T) {
	h, e := NewHolder([]Rule{{Kind: "origin", URL: "https://example.test"}}, 60)
	if e != nil {
		t.Fatal(e)
	}
	for _, row := range []struct{ op, args, want string }{
		{"snapshot", `{}`, "E_PENDING"},
		{"click", `{"ref":"e2"}`, "E_PENDING"},
		{"fill", `{"ref":"e1","value":"note"}`, "E_PENDING"},
		{"goto", `{"url":"https://other.test/"}`, "E_SCOPE"},
		{"fill", `{"ref":"e1","text":"note"}`, "E_UNSUPPORTED"},
		{"fill", `{"ref":"e1","value":"note","text":"other"}`, "E_UNSUPPORTED"},
		{"click", `{"ref":"e2","button":"right"}`, "E_UNSUPPORTED"},
		{"click", `{"x":1,"y":2}`, "E_UNSUPPORTED"},
		{"type", `{"text":"note"}`, "E_UNSUPPORTED"},
		{"press", `{"key":"Enter"}`, "E_UNSUPPORTED"},
		{"select", `{"ref":"e1","value":"a"}`, "E_UNSUPPORTED"},
		{"check", `{"ref":"e1"}`, "E_UNSUPPORTED"},
		{"scroll", `{"dx":0,"dy":1}`, "E_UNSUPPORTED"},
		{"eval", `{"expression":"1"}`, "E_UNSUPPORTED"},
		{"cookies", `{}`, "E_UNSUPPORTED"},
		{"storage", `{"area":"local"}`, "E_UNSUPPORTED"},
		{"reload", `{}`, "E_UNSUPPORTED"},
		{"expand", `{"can":["interact"]}`, "E_UNSUPPORTED"},
	} {
		var reply struct {
			Error struct{ Data struct{ Reason string } }
		}
		out := h.Answer(t.Context(), []byte(`{"id":1,"method":"Slicc.leaseAction","params":{"lease":"L1","op":"`+row.op+`","args":`+row.args+`}}`))
		if e := json.Unmarshal(out, &reply); e != nil || reply.Error.Data.Reason != row.want {
			t.Errorf("%s %s: %s, want %s", row.op, row.args, out, row.want)
		}
	}
	if out, ok := brokerArgs("fill", json.RawMessage(`{"ref":"e1","value":"note"}`)); !ok || string(out) != `{"ref":"e1","text":"note"}` {
		t.Errorf("fill for the broker: %s", out)
	}
}
