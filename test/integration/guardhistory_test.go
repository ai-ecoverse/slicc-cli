package integration

import (
	"encoding/json"
	"errors"
	"os/exec"
	"strings"
	"testing"
)

const historyFailuresLimit = 8192

func TestGuardHistoryFailuresOnARedRow(t *testing.T) {
	cmd := exec.Command(requireNode(t), "--input-type=module", "-e", `
import assert from 'node:assert/strict';
import { attachHistoryFailures } from './testdata/link/historylock.js';
const secret = 'PAGE-CONTENT-SENTINEL';
const failures = [
  { cause: 'target-info', kind: 'event', method: 'Target.targetInfoChanged', when: 'before', order: 'observer', index: 7, sessionId: null, frameId: null, loaderId: null, nonNeutralFields: ['title', secret], title: secret },
  { cause: 'read', kind: 'reply', method: 'Runtime.evaluate', when: 'after', order: secret, sessionId: 'S1', observedRoot: { frameId: 'F1', loaderId: 'L1', url: secret }, outcome: 'answered', code: null, returnedRestoredUrl: true, value: secret },
  { cause: secret + ' ' + secret, kind: 'reply', method: 'Target.attachToTarget', outcome: 'answered', attachedSessionId: 'S2', code: -32000 },
];
const history = (f) => ({ control: { history: { failures: [] } }, guarded: { history: { failures: f, locks: { seed: { state: 'held' } } } } });
const row = (guarded, extra = {}) => ({ id: 'C8.history-lock.back', target: 'seven', variant: 'prompt', control: 'pass', guarded, live: 'pass', evidence: history(failures), ...extra });
for (const clean of [row('pass'), row('skip'), row('fail', { id: 'C8.sealed-attach.burst' }), row('fail', { evidence: {} })]) {
  const before = JSON.stringify(clean);
  assert.equal(attachHistoryFailures(clean), clean);
  assert.equal(JSON.stringify(clean), before);
}
const red = attachHistoryFailures(row('fail', { diagnostics: { evaluateAnswers: { guarded: { sent: 1, last: [] } } } }));
assert.deepEqual(Object.keys(red.diagnostics).sort(), ['evaluateAnswers', 'historyFailures']);
assert.deepEqual(red.diagnostics.historyFailures.control, []);
const [info, read, attach] = red.diagnostics.historyFailures.guarded;
assert.deepEqual(info, { cause: 'target-info', kind: 'event', method: 'Target.targetInfoChanged', when: 'before', order: 'observer', index: 7, nonNeutralFields: ['title'] });
assert.deepEqual(read, { cause: 'read', kind: 'reply', method: 'Runtime.evaluate', when: 'after', outcome: 'answered', sessionId: 'S1', returnedRestoredUrl: true, observedRoot: { frameId: 'F1', loaderId: 'L1' } });
assert.deepEqual(attach, { kind: 'reply', method: 'Target.attachToTarget', outcome: 'answered', attachedSessionId: 'S2', code: -32000 });
const many = attachHistoryFailures(row('fail', { evidence: history(Array.from({ length: 100 }, () => failures[0])) }));
assert.equal(many.diagnostics.historyFailures.guarded.length, 32);
assert.ok(!JSON.stringify(red.diagnostics).includes(secret));
console.log(JSON.stringify({ results: [red, row('pass')] }));
`)
	out, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			out = append(out, exit.Stderr...)
		}
		t.Fatalf("history failures: %v\n%s", err, out)
	}
	var sum guardSummary
	if err := json.Unmarshal(out, &sum); err != nil || len(sum.Results) != 2 {
		t.Fatalf("history failures summary: %v\n%s", err, out)
	}
	red, clean := sum.Results[0], sum.Results[1]
	line := historyFailuresLine(red)
	if !strings.HasPrefix(line, "\n  history-lock failures {") || !strings.Contains(line, `"cause":"target-info"`) || !strings.Contains(line, `"nonNeutralFields":["title"]`) || strings.Contains(line, "PAGE-CONTENT-SENTINEL") {
		t.Errorf("the red row prints %q", line)
	}
	if line := historyFailuresLine(clean); line != "" {
		t.Errorf("the clean row prints %q", line)
	}
	long := guardRow{ID: "C8.history-lock.back", Guarded: "fail", Diagnostics: json.RawMessage(`{"historyFailures":{"guarded":[{"cause":"` + strings.Repeat("a", 2*historyFailuresLimit) + `"}]}}`)}
	if got := historyFailuresLine(long); len(got) > historyFailuresLimit+64 {
		t.Errorf("the printed failures are unbounded: %d bytes", len(got))
	}
}

func historyFailuresLine(r guardRow) string {
	var d struct {
		HistoryFailures json.RawMessage `json:"historyFailures"`
	}
	if len(r.Diagnostics) == 0 || json.Unmarshal(r.Diagnostics, &d) != nil || len(d.HistoryFailures) == 0 {
		return ""
	}
	text := string(d.HistoryFailures)
	if len(text) > historyFailuresLimit {
		text = text[:historyFailuresLimit] + "..."
	}
	return "\n  history-lock failures " + text
}
