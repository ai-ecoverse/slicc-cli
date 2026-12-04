package integration

import (
	"strings"
	"testing"
)

func TestWasiLeaseRequester(t *testing.T) {
	const site = "https://billing.example"
	const handle = "lease-test_1"
	const pin = trayFP1
	pair := "slicc-pair-v1:" + pin + ":" + trayLeaderJU + "\n"
	cases := []wasiCase{}
	for _, row := range []struct {
		args     string
		open     map[string]any
		code     int
		out, err string
	}{
		{"start --for 2m --allow " + site, ev("op", "start", "for", "2m", "allow", site), 0, "Lease: " + handle + "\nslicc lease review --to jkt:test\n", ""},
		{"pair " + pin, ev("op", "pair", "broker", pin), 0, pair, ""},
		{"exec playwright-cli --lease " + handle + " goto " + site, ev("op", "goto", "handle", handle, "url", site), 0, "OK\n", ""},
		{"exec playwright-cli --lease " + handle + " snapshot", ev("op", "snapshot", "handle", handle), 0, "Invoice 1042\n", ""},
		{"exec playwright-cli --lease " + handle + " snapshot", ev("op", "snapshot", "handle", handle), 1, "", "{\"reason\":\"E_REVOKED\"}\n"},
		{"status", ev("op", "status"), 0, "{\"job\":\"none\"}\n", ""},
		{"stop", ev("op", "stop"), 0, "", ""},
	} {
		row.open["kind"] = "lease"
		cases = append(cases, wasiCase{Name: row.args, Argv: append([]string{"slicc", "lease"}, strings.Fields(row.args)...), Scenario: []map[string]any{opened(ev("status", row.code, "stdout", row.out, "stderr", row.err))}, check: func(t *testing.T, r wasiResult) {
			if r.Status != row.code || r.Stdout != row.out || r.Stderr != row.err {
				t.Fatalf("unexpected response: status %d, stdout %q, stderr %q", r.Status, r.Stdout, r.Stderr)
			}
			checkTrayOpen(t, trayConns(t, r, 1)[0], row.open)
		}})
	}
	for _, args := range []string{"review", "grant", "revoke x", "exec bash", "exec playwright-cli --lease x click y", "exec playwright-cli --lease x snapshot --cdp", "start --allow http://billing.example --for 2m", "start --allow https://billing.example --allow https://elsewhere.example", "pair not-a-pin"} {
		cases = append(cases, wasiCase{Name: args, Argv: append([]string{"slicc", "lease"}, strings.Fields(args)...), check: func(t *testing.T, r wasiResult) {
			wantExit(t, r, 2, "", "usage: slicc lease")
			trayConns(t, r, 0)
		}})
	}
	cases = append(cases,
		wasiCase{Name: "help offline", Argv: []string{"slicc", "lease", "--help"}, check: func(t *testing.T, r wasiResult) { wantExit(t, r, 0, "Only the native owner", ""); trayConns(t, r, 0) }},
		wasiCase{Name: "unsupported BIOS", Argv: []string{"slicc", "lease", "status"}, Scenario: []map[string]any{refused("EPROTO")}, check: func(t *testing.T, r wasiResult) { wantExit(t, r, 1, "", "update Seven BIOS"); trayConns(t, r, 1) }},
		wasiCase{Name: "facade denial", Argv: []string{"slicc", "lease", "status"}, Scenario: []map[string]any{refused("EACCES: denied")}, check: func(t *testing.T, r wasiResult) { wantExit(t, r, 3, "", "access denied"); trayConns(t, r, 1) }},
		wasiCase{Name: "missing result", Argv: []string{"slicc", "lease", "status"}, Scenario: []map[string]any{opened(ev())}, check: func(t *testing.T, r wasiResult) { wantExit(t, r, 1, "", "malformed lease reply") }},
		wasiCase{Name: "not a private reply", Argv: []string{"slicc", "lease", "pair", pin}, Scenario: []map[string]any{opened(ev("status", 0, "stdout", trayLeaderJU, "stderr", ""))}, check: func(t *testing.T, r wasiResult) {
			wantExit(t, r, 1, "", "invalid private pairing reply")
			checkNoLeak(t, r)
		}},
	)
	runWasiReal(t, wasiReal{Port: 7400}, cases)
}

func TestWasiLeaseAsyncImports(t *testing.T) {
	const body = "{\"job\":\"none\"}\n"
	runWasiReal(t, wasiReal{Port: 7400, Async: true, Users: []wasiUser{{Name: "cone", Groups: []string{"sudo"}}, {Name: "scoop"}}}, []wasiCase{
		{Name: "requester status through the async host", User: "cone", Argv: []string{"slicc", "lease", "status"}, Scenario: []map[string]any{opened(ev("status", 0, "stdout", body, "stderr", ""))}, check: func(t *testing.T, r wasiResult) {
			wantExit(t, r, 0, body, "")
			c := onlyConn(t, r)
			checkTrayOpen(t, c, ev("kind", "lease", "op", "status"))
			if c.Stamp == nil || c.Stamp.UID == 0 || c.Stamp.User != "cone" {
				t.Fatal("missing nonroot caller stamp")
			}
		}},
		{Name: "async caller denied", User: "scoop", Argv: []string{"slicc", "lease", "status"}, Scenario: []map[string]any{opened(ev())}, check: func(t *testing.T, r wasiResult) { wantExit(t, r, 3, "", "access denied") }},
	})
}
