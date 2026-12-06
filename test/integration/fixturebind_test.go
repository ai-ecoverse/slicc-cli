package integration

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestCDPFixtureBindingFakeBackend(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(map[string]any{"Replace": map[string]string{
		filepath.Join(root, "internal/caps/cdp/fixture_bind_test.go"): filepath.Join(root, "test/integration/testdata/fixturebind/regression.go"),
	}})
	if err != nil {
		t.Fatal(err)
	}
	overlay := filepath.Join(t.TempDir(), "overlay.json")
	if err := os.WriteFile(overlay, data, 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 240*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "go", "test", "-count=1", "-v", "-overlay", overlay, "-run", "^TestFixtureBind", "./internal/caps/cdp")
	command.Dir = root
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
	for _, name := range []string{"TestFixtureBindAcceptedReceipts", "TestFixtureBindChallengeIDs", "TestFixtureBindNonceValidation", "TestFixtureBindUntouchedStreams", "TestFixtureBindRefusals", "TestFixtureBindLookupAllocation", "TestFixtureBindParse"} {
		if !strings.Contains(string(output), "--- PASS: "+name+" ") {
			t.Fatalf("%s did not pass:\n%s", name, output)
		}
	}
}

type fixtureEnvCase struct {
	name     string
	bind     string
	bindSet  bool
	key      string
	keySet   bool
	code     int
	refusal  string
	browsers bool
}

func fixtureEnv(c fixtureEnvCase) []string {
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool {
		return strings.HasPrefix(kv, "SLICC_CDP_BIND=") || strings.HasPrefix(kv, "SLICC_CDP_RECEIPT_KEY=")
	})
	if c.bindSet {
		env = append(env, "SLICC_CDP_BIND="+c.bind)
	}
	if c.keySet {
		env = append(env, "SLICC_CDP_RECEIPT_KEY="+c.key)
	}
	return env
}

func TestAttachFixtureBindEnv(t *testing.T) {
	closed := closedAddr(t)
	_, port, _ := strings.Cut(closed, ":")
	id := "FIXTURE-ROOT-5c1d"
	key := strings.Repeat("a1", 32)
	pair := "SLICC_CDP_BIND and SLICC_CDP_RECEIPT_KEY go together"
	shape := "SLICC_CDP_BIND must be <host:port>=<target id>"
	hexKey := "SLICC_CDP_RECEIPT_KEY must be 64 hex digits"
	cases := []fixtureEnvCase{
		{name: "neither", code: 1, browsers: true},
		{name: "both", bind: closed + "=" + id, bindSet: true, key: key, keySet: true, code: 1, browsers: true},
		{name: "localhost", bind: "localhost:" + port + "=" + id, bindSet: true, key: key, keySet: true, code: 1, browsers: true},
		{name: "both empty", bindSet: true, keySet: true, code: 2, refusal: shape},
		{name: "bind empty, key absent", bindSet: true, code: 2, refusal: pair},
		{name: "key empty, bind absent", keySet: true, code: 2, refusal: pair},
		{name: "bind empty, key set", bindSet: true, key: key, keySet: true, code: 2, refusal: shape},
		{name: "key empty, bind set", bind: closed + "=" + id, bindSet: true, keySet: true, code: 2, refusal: hexKey},
		{name: "bind only", bind: closed + "=" + id, bindSet: true, code: 2, refusal: pair},
		{name: "key only", key: key, keySet: true, code: 2, refusal: pair},
		{name: "no target", bind: closed + "=", bindSet: true, key: key, keySet: true, code: 2, refusal: shape},
		{name: "no equals", bind: closed, bindSet: true, key: key, keySet: true, code: 2, refusal: shape},
		{name: "bad target", bind: closed + "=" + id + "/x", bindSet: true, key: key, keySet: true, code: 2, refusal: shape},
		{name: "long target", bind: closed + "=" + strings.Repeat("A", 129), bindSet: true, key: key, keySet: true, code: 2, refusal: shape},
		{name: "short key", bind: closed + "=" + id, bindSet: true, key: key[:62], keySet: true, code: 2, refusal: hexKey},
		{name: "odd key", bind: closed + "=" + id, bindSet: true, key: "zz" + key[2:], keySet: true, code: 2, refusal: hexKey},
		{name: "url", bind: "http://" + closed + "=" + id, bindSet: true, key: key, keySet: true, code: 2, refusal: shape},
		{name: "not an extra", bind: "127.0.0.1:1=" + id, bindSet: true, key: key, keySet: true, code: 2, refusal: "SLICC_CDP_BIND names no --cdp-extra endpoint"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out, errOut, code := runWithEnv(t, fixtureEnv(c), "attach", "--signal", "stdio", "--cdp-extra", "http://"+closed)
			if code != c.code {
				t.Fatalf("exit %d, want %d", code, c.code)
			}
			for name, text := range map[string]string{"stdout": out, "stderr": errOut} {
				if strings.Contains(text, id) || strings.Contains(text, "a1a1a1") || strings.Contains(text, "AAAA") {
					t.Fatalf("%s echoes the binding", name)
				}
			}
			if c.refusal != "" && !strings.Contains(errOut, c.refusal) {
				t.Fatalf("stderr lacks %q", c.refusal)
			}
			if c.browsers != strings.Contains(errOut, "browser http://"+closed) {
				t.Fatalf("reached the browsers: %v, want %v", !c.browsers, c.browsers)
			}
		})
	}
}

func TestAttachFixtureBindKeepsEnvFromRunner(t *testing.T) {
	requireBinary(t, "ssh")
	b := launchBrowser(t)
	srv := pageServer(t)
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	env := append(homeEnv(home), "SLICC_CDP_BIND=127.0.0.1:"+strconv.Itoa(b.port)+"=FIXTURE-ROOT-runner", "SLICC_CDP_RECEIPT_KEY="+hex.EncodeToString(raw[:]), "SLICC_IT_RUNNER_MARKER=present")
	n := startSSHNodeEnv(t, b, srv, home, env, append([]string{"--cdp-extra", b.endpoint}, runnerArgs()...)...)
	n.a.waitStderr(t, "slicc: ssh: runner ", 5*time.Second)
	f := n.fixture(t)
	read := func(name string) string {
		t.Helper()
		out, _, code := systemSSH(t, f, n.hello.SSHHostKey, "", "env "+name)
		if code != 0 {
			t.Fatalf("reading %s in the runner: exit %d", name, code)
		}
		return strings.ReplaceAll(out, "\r", "")
	}
	if read("SLICC_IT_RUNNER_MARKER") != "present\n" {
		t.Fatal("the runner does not see the attach process's environment")
	}
	for _, name := range []string{"SLICC_CDP_BIND", "SLICC_CDP_RECEIPT_KEY"} {
		if read(name) != "\n" {
			t.Fatalf("%s reached the runner", name)
		}
	}
}

func fixtureReceipt(key []byte, public, target, nonce string) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("slicc-cdp-open-v1\x00" + public + "\x00" + target + "\x00" + nonce))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

type fixtureSteps struct {
	Results    []map[string]any `json:"results"`
	Transcript string           `json:"transcript"`
	Reset      string           `json:"reset"`
	Detail     string           `json:"detail"`
	Error      string           `json:"error"`
}

func TestCDPFixtureBindingRealChrome(t *testing.T) {
	port := debugPort(t)
	pipe := newBrowserPipe(t)
	first := launchBrowserWith(t, port, pipe.prep(t))
	var own struct {
		TargetInfo struct {
			TargetID string `json:"targetId"`
			Type     string `json:"type"`
		} `json:"targetInfo"`
	}
	pipe.call(t, "Target.getTargetInfo", map[string]any{}, &own)
	rootID := own.TargetInfo.TargetID
	if own.TargetInfo.Type != "browser" || rootID == "" {
		t.Fatalf("the launcher's pipe root: type %q, id of %d characters", own.TargetInfo.Type, len(rootID))
	}
	t.Logf("pipe root: type %s, id of %d characters", own.TargetInfo.Type, len(rootID))
	v, err := getVersion(first.endpoint)
	if err != nil {
		t.Fatal(err)
	}
	wsURL, _ := v["webSocketDebuggerUrl"].(string)
	ws, err := dialCDP(wsURL)
	if err != nil {
		t.Fatal(err)
	}
	socket, err := ws.call("Target.getTargetInfo", map[string]any{})
	if err != nil {
		t.Fatalf("untargeted Target.getTargetInfo on a browser websocket: %v", err)
	}
	var socketInfo struct {
		TargetInfo struct {
			TargetID string `json:"targetId"`
			Type     string `json:"type"`
		} `json:"targetInfo"`
	}
	_ = json.Unmarshal(socket, &socketInfo)
	t.Logf("browser websocket: untargeted Target.getTargetInfo type %s, same id as the pipe root: %v", socketInfo.TargetInfo.Type, socketInfo.TargetInfo.TargetID == rootID)
	looked, err := ws.call("Target.getTargetInfo", map[string]any{"targetId": rootID})
	if err != nil {
		t.Fatalf("real Chrome did not answer the targeted lookup of the pipe root from a browser websocket: %s", fixtureRedact(err.Error(), rootID))
	}
	var lookedInfo struct {
		TargetInfo struct {
			TargetID string `json:"targetId"`
			Type     string `json:"type"`
		} `json:"targetInfo"`
	}
	if err := json.Unmarshal(looked, &lookedInfo); err != nil || lookedInfo.TargetInfo.TargetID != rootID || lookedInfo.TargetInfo.Type != "browser" {
		t.Fatalf("real Chrome answered the targeted lookup of the pipe root with another target: type %q, same id %v, decoded %v", lookedInfo.TargetInfo.Type, lookedInfo.TargetInfo.TargetID == rootID, err == nil)
	}
	t.Logf("targeted Target.getTargetInfo of the pipe root from a browser websocket: type %s, same id: true", lookedInfo.TargetInfo.Type)
	ws.close()

	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		t.Fatal(err)
	}
	key := raw[:]
	keyHex := hex.EncodeToString(key)
	redact := func(v any) string {
		b, _ := json.Marshal(v)
		return fixtureRedact(string(b), rootID, keyHex)
	}
	b := launchBrowser(t)
	srv := pageServer(t)
	env := &linkEnv{t: t, b: b, origin: srv.URL}
	bind := []string{"SLICC_CDP_BIND=localhost:" + strconv.Itoa(port) + "=" + rootID, "SLICC_CDP_RECEIPT_KEY=" + keyHex}
	env.a = startAttachEnv(t, false, bind, "--cdp", b.endpoint, "--cdp-extra", first.endpoint, "--origin", srv.URL, "--name", "it-node")
	env.p = b.openPage(t, srv.URL+"/index.html")
	env.waitUp("")
	var h struct {
		Browsers []helloBrowser `json:"browsers"`
	}
	env.p.eval("linkTest.ready()", &h)
	if len(h.Browsers) != 2 || h.Browsers[1].ID != "chrome-2" || h.Browsers[1].Seven {
		t.Fatalf("browsers %+v", h.Browsers)
	}
	nonces := []string{"real-chrome-nonce-0001", "real_chrome_nonce_0002_" + strconv.FormatInt(time.Now().UnixNano(), 36)}
	steps := []map[string]any{
		{"method": "Slicc.fixtureReceipt", "params": map[string]any{"nonce": nonces[0]}, "browserScope": true},
		{"method": "Slicc.fixtureReceipt", "params": map[string]any{"nonce": nonces[1]}, "browserScope": true},
		{"method": "Slicc.fixtureReceipt", "params": map[string]any{"nonce": "short"}, "browserScope": true},
		{"method": "Browser.getVersion", "browserScope": true},
	}
	var r fixtureSteps
	env.p.eval("linkTest.cdp.steps("+jsArgs("chrome-2", nil, steps)+")", &r)
	if r.Reset != "" || r.Error != "" || len(r.Results) != len(steps) {
		t.Fatalf("the bound OPEN against its own launch: %s", redact(r))
	}
	receipts := map[int]string{}
	codes := map[int]float64{}
	for _, line := range strings.Split(r.Transcript, "\n") {
		var m struct {
			ID     int `json:"id"`
			Result struct {
				Receipt string `json:"receipt"`
			} `json:"result"`
			Error struct {
				Code float64 `json:"code"`
			} `json:"error"`
		}
		if json.Unmarshal([]byte(line), &m) == nil {
			receipts[m.ID] = m.Result.Receipt
			codes[m.ID] = m.Error.Code
		}
		if strings.Contains(line, rootID) || strings.Contains(strings.ToLower(line), keyHex) {
			t.Fatal("the client saw the bound launch id or the key")
		}
	}
	for i, nonce := range nonces {
		want := fixtureReceipt(key, "chrome-2", rootID, nonce)
		if receipts[i+1] != want || len(want) != 43 {
			t.Fatalf("receipt %d does not match the recomputed HMAC", i+1)
		}
	}
	if receipts[1] == receipts[2] || codes[3] != -32602 {
		t.Fatalf("receipts differ %v, short nonce code %v", receipts[1] != receipts[2], codes[3])
	}
	t.Logf("bound OPEN accepted on the launch; receipts match the recomputed HMAC for %d nonces", len(nonces))

	first.life.cut()
	_ = first.cmd.Process.Kill()
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		if _, err := getVersion(first.endpoint); err != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the first Chrome still answers after SIGKILL")
		}
	}
	second := launchBrowserOn(t, port)
	if second.endpoint != first.endpoint {
		t.Fatalf("the replacement is on %s, not %s", second.endpoint, first.endpoint)
	}
	refusal := "the browser is not the launch this registration is bound to"
	var last fixtureSteps
	for deadline := time.Now().Add(60 * time.Second); ; time.Sleep(250 * time.Millisecond) {
		last = fixtureSteps{}
		env.p.eval("linkTest.cdp.steps("+jsArgs("chrome-2", nil, steps[:1])+")", &last)
		if last.Reset == "ECONNREFUSED" && last.Detail == refusal {
			break
		}
		if last.Reset == "" {
			t.Fatalf("the replacement was accepted: %s", redact(last))
		}
		if time.Now().After(deadline) {
			t.Fatalf("the replacement never gave the binding refusal: %s", redact(last))
		}
	}
	if !second.answers() {
		t.Fatal("the replacement stopped answering")
	}
	t.Logf("bound OPEN against the live replacement Chrome on the same port: RESET %s %q", last.Reset, last.Detail)
}

func fixtureRedact(s string, secrets ...string) string {
	for _, secret := range secrets {
		if secret != "" {
			s = strings.ReplaceAll(s, secret, "<redacted>")
			s = strings.ReplaceAll(s, strings.ToUpper(secret), "<redacted>")
		}
	}
	return s
}
