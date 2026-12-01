package integration

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/update"
)

type publishedSliccPin struct {
	tag, commit, sha256 string
}

var publishedSliccPins = map[string]publishedSliccPin{
	"1.74.1":  {"v1.74.1", "496a1005e814f9c94a0b94a96acde63d944ff0e1", "b974b2ca37121f70ef29aef2e40a01dd5f128a49cb59bfa4ebccb4d639d2e5a5"},
	"1.71.0":  {"v1.71.0", "660b395c9a43db256190a753d20911cab77d74cf", "63b927e9728dddb307ed40652c541e8ce5ebe756a0246622ad52dcb86e76ae85"},
	"1.70.22": {"v1.70.22", "fcfba4301c14ee8972b665826a010ebf8c232b4c", "76156f21720fd0f35e367e503541acd40855d1a2b8d1e42a4e46c55ed35db775"},
	"1.70.21": {"v1.70.21", "51e71fd84f6d87bbf1e81589f4a72f13ef3ec433", "1f356ee5064b754aae10f416885e6dedeff858a39abbf4fbcfadd1e7afd8b69b"},
	"1.70.18": {"v1.70.18", "642a7c3ec97871aec1c2a40da0b5c8f4838f02ff", "f1a1bcf0557bce92fa309d8474279b8778a755520bb3c94bc7617b77e1251f9d"},
}

var (
	publishedMu   sync.Mutex
	publishedPath = map[string]string{}
)

type stageVerifier func(context.Context, string, string) error

var errReviewedDigest = errors.New("staged binary does not match the reviewed digest")

const downloadAttempts = 4

func pinnedStage(want string, measured *string, next stageVerifier) stageVerifier {
	return func(ctx context.Context, path, version string) error {
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		got := hex.EncodeToString(sum[:])
		if got != want {
			return errReviewedDigest
		}
		*measured = got
		return next(ctx, path, version)
	}
}

func applyPinned(ctx context.Context, c *update.Checker, rel *update.Release, dest, want string) (string, error) {
	var measured string
	c.Verify = pinnedStage(want, &measured, c.Verify)
	var err error
	for attempt := 1; attempt <= downloadAttempts; attempt++ {
		err = c.Apply(ctx, rel, dest)
		if err == nil || errors.Is(err, errReviewedDigest) || ctx.Err() != nil {
			break
		}
		time.Sleep(time.Duration(attempt) * 10 * time.Second)
	}
	if err != nil {
		return "", err
	}
	if measured == "" || measured != want {
		return "", errors.New("updater did not verify the staged digest")
	}
	return measured, nil
}

type fixtureTransport func(*http.Request) (*http.Response, error)

func (f fixtureTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func checkStageOrder(t *testing.T) {
	const asset = "inert fixture"
	sum := sha256.Sum256([]byte(asset))
	digest := hex.EncodeToString(sum[:])
	const base = "https://fixture.invalid/"
	rel := &update.Release{Version: "1.0.0", AssetName: "candidate", AssetURL: base + "candidate", ChecksumsURL: base + "sums"}
	for _, tc := range []struct {
		name, pin string
		calls     int
	}{{"WrongPinNeverRunsVersion", strings.Repeat("0", 64), 0}, {"MeasuredBeforeVersion", digest, 1}} {
		t.Run(tc.name, func(t *testing.T) {
			dest := filepath.Join(t.TempDir(), "slicc")
			c := update.NewChecker()
			c.ChecksumOnly = true
			c.HTTP = &http.Client{Transport: fixtureTransport(func(r *http.Request) (*http.Response, error) {
				var body string
				switch r.URL.String() {
				case rel.AssetURL:
					body = asset
				case rel.ChecksumsURL:
					body = digest + "  candidate\n"
				default:
					return nil, errors.New("unexpected fixture request")
				}
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
			})}
			calls := 0
			c.Verify = func(_ context.Context, path, version string) error {
				calls++
				if path != update.StagingPath(dest) || version != rel.Version {
					t.Fatal("wrong version probe")
				}
				return nil
			}
			got, err := applyPinned(t.Context(), c, rel, dest, tc.pin)
			if calls != tc.calls {
				t.Fatal("reviewed digest did not gate the version probe")
			}
			if tc.calls == 0 {
				if !errors.Is(err, errReviewedDigest) || got != "" {
					t.Fatal("missing digest refusal")
				}
			} else if err != nil || got != digest {
				t.Fatal("missing measured receipt")
			}
		})
	}
}

func publishedSlicc(t *testing.T, version string) string {
	t.Helper()
	pin, ok := publishedSliccPins[version]
	if !ok {
		t.Fatalf("no reviewed pin for slicc %s", version)
	}
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Fatalf("the reviewed published-slicc pins are for linux/amd64, not %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	publishedMu.Lock()
	defer publishedMu.Unlock()
	if path, ok := publishedPath[version]; ok {
		return path
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "ls-remote", "https://github.com/ai-ecoverse/slicc-cli.git", "refs/tags/"+pin.tag).Output()
	if err != nil || strings.Fields(string(out)) == nil || strings.Fields(string(out))[0] != pin.commit {
		t.Fatalf("tag %s does not point at the reviewed commit %s: %q %v", pin.tag, pin.commit, out, err)
	}
	dir := filepath.Join(filepath.Dir(binary), "published", pin.tag)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(dir, "slicc")
	c := update.NewChecker()
	c.APIBase, c.WebBase = update.DefaultAPIBase, update.DefaultWebBase
	base := update.DefaultWebBase + "/" + update.Repo + "/releases/download/" + pin.tag + "/"
	rel := &update.Release{Version: version, AssetName: "slicc-linux-amd64", AssetURL: base + "slicc-linux-amd64", ChecksumsURL: base + update.ChecksumsName, BundleURL: base + update.BundleName}
	measured, err := applyPinned(ctx, c, rel, dest, pin.sha256)
	if err != nil {
		t.Fatalf("published slicc %s: %v", pin.tag, err)
	}
	t.Logf("ci-proof artifact=slicc-%s source=published root=attestation sha256=%s head=%s platform=linux-amd64", pin.tag, measured, pin.commit)
	publishedPath[version] = dest
	return dest
}

func sourceSliccProof(t *testing.T) {
	t.Helper()
	data, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	head, err := exec.Command("git", "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	t.Logf("ci-proof artifact=slicc-source source=build root=none sha256=%s head=%s", hex.EncodeToString(sum[:]), strings.TrimSpace(string(head)))
}

const leaderRowLeaves = `TestLeaderAdmissionDeadline
TestLeaderAnswerPin/NoFingerprint TestLeaderAnswerPin/OtherAlgorithm TestLeaderAnswerPin/OtherBroker TestLeaderAnswerPin/SecondFingerprint
TestLeaderClaimsWithItsOwnRuntime/Conflict TestLeaderClaimsWithItsOwnRuntime/Follower TestLeaderClaimsWithItsOwnRuntime/Forbidden TestLeaderClaimsWithItsOwnRuntime/NoSocket TestLeaderClaimsWithItsOwnRuntime/OtherController
TestLeaderDiagnostics/CapabilityName TestLeaderDiagnostics/Certificate TestLeaderDiagnostics/Claim TestLeaderDiagnostics/Create TestLeaderDiagnostics/MismatchedKey TestLeaderDiagnostics/MissingKey TestLeaderDiagnostics/Socket TestLeaderDiagnostics/Typed
TestLeaderHelloWire/Caps TestLeaderHelloWire/DevVersion TestLeaderHelloWire/Duplicate TestLeaderHelloWire/Protocol TestLeaderHelloWire/Role TestLeaderHelloWire/Version
TestLeaderHubErrors
TestLeaderHubOrigins/ControllerEmptyQuery TestLeaderHubOrigins/ControllerFragment TestLeaderHubOrigins/ControllerHTTPS TestLeaderHubOrigins/ControllerLocalhost TestLeaderHubOrigins/ControllerOnAnotherOrigin TestLeaderHubOrigins/ControllerTrailingDot TestLeaderHubOrigins/ControllerUserInfo TestLeaderHubOrigins/ExtraCapabilityOnAnotherOrigin TestLeaderHubOrigins/JoinEmptyQuery TestLeaderHubOrigins/JoinOnAnotherOrigin TestLeaderHubOrigins/SocketExtraQuery TestLeaderHubOrigins/SocketHTTPScheme TestLeaderHubOrigins/SocketOnAnotherOrigin TestLeaderHubOrigins/SocketOtherPath TestLeaderHubOrigins/SocketSecureScheme TestLeaderHubOrigins/WebhookOnAnotherOrigin
TestLeaderKeepsItsBroker
TestLeaderLinksBroker/v1.2.3-test TestLeaderLinksBroker/v1.70.22 TestLeaderLinksBroker/v1.71.0
TestLeaderLossIsTerminal/BrokerGone TestLeaderLossIsTerminal/HubAnswers TestLeaderLossIsTerminal/HubQuiet TestLeaderLossIsTerminal/SocketGone
TestLeaderOfferOutbox
TestLeaderPublication
TestLeaderRefusesOlderBroker/v1.70.18 TestLeaderRefusesOlderBroker/v1.70.21
TestLeaderRefusesRedirects/Claim TestLeaderRefusesRedirects/Create TestLeaderRefusesRedirects/Socket
TestLeaderRefusesUntrustedJoins/FullJoinIsOffered TestLeaderRefusesUntrustedJoins/GuestMetadataOnFull TestLeaderRefusesUntrustedJoins/GuestSeat TestLeaderRefusesUntrustedJoins/HTTPInICEConfig TestLeaderRefusesUntrustedJoins/NoRuntime TestLeaderRefusesUntrustedJoins/SevenRuntime TestLeaderRefusesUntrustedJoins/TrustMissing
TestLeaderRelayConfig
TestLeaderRemoteDescription/Match TestLeaderRemoteDescription/NoFingerprint TestLeaderRemoteDescription/OtherAlgorithm TestLeaderRemoteDescription/OtherBroker TestLeaderRemoteDescription/SecondFingerprint
TestLeaderTypedOrigin
TestLeaderVersionFloor
TestLeaderWaitsForConnected/Delayed TestLeaderWaitsForConnected/Missing TestLeaderWaitsForConnected/OtherController`

func leaderRowEnv(t *testing.T) string {
	t.Helper()
	var parts []string
	for _, v := range []string{"1.71.0", "1.70.22", "1.70.21", "1.70.18"} {
		parts = append(parts, v+"="+publishedSlicc(t, v))
	}
	parts = append(parts, "1.2.3-test="+binary)
	return "SLICC_TRAYLEADER_FOLLOWERS=" + strings.Join(parts, ",")
}

func leaderRowRun(t *testing.T, root, env, run string, race bool, mutated map[string]string) ([]byte, error) {
	t.Helper()
	scratch := t.TempDir()
	replace := map[string]string{filepath.Join(root, "internal/signal/trayleader/rows_test.go"): filepath.Join(root, "test/integration/testdata/trayleader/rows.go")}
	replace[filepath.Join(root, "internal/signal/trayleader/checks_test.go")] = filepath.Join(root, "test/integration/testdata/trayleader/checks.go")
	const linkFile = "internal/link/link.go"
	data, err := os.ReadFile(filepath.Join(root, linkFile))
	if err != nil {
		t.Fatal(err)
	}
	linkBody := string(data)
	for from, to := range map[string]string{
		"close(l.sentHello)":   "RowHellos.Add(1)\n\tclose(l.sentHello)",
		"return ch.dc.Send(b)": "err := ch.dc.Send(b)\n\tif err == nil && len(b) >= HeaderSize && FrameType(b[0]) == FrameOpen { RowOpens.Add(1) }; return err",
	} {
		if strings.Count(linkBody, from) != 1 {
			t.Fatal("wire counter anchor changed")
		}
		linkBody = strings.Replace(linkBody, from, to, 1)
	}
	if mutated == nil {
		mutated = map[string]string{}
	}
	mutated[linkFile] = linkBody
	mutated["internal/link/row_counts.go"] = `package link
import "sync/atomic"
var RowHellos, RowOpens atomic.Uint64
`
	for file, body := range mutated {
		dest := filepath.Join(scratch, strings.ReplaceAll(file, "/", "_"))
		if err := os.WriteFile(dest, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		replace[filepath.Join(root, file)] = dest
	}
	data, err = json.Marshal(map[string]any{"Replace": replace})
	if err != nil {
		t.Fatal(err)
	}
	overlay := filepath.Join(scratch, "overlay.json")
	if err := os.WriteFile(overlay, data, 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"test", "-json", "-count=1", "-timeout=6m", "-overlay", overlay, "-run", run}
	if race {
		args = append(args, "-race")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", append(args, "./internal/signal/trayleader")...)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), env)
	return cmd.CombinedOutput()
}

type leaderLeaf struct {
	outcome string
	phase   bool
	reason  string
}

var rowLocation = regexp.MustCompile(`(?:rows_test|checks_test|rows|checks|hub|leader|link|origin)\.go:[0-9]+`)

func rowLocations(out []byte) []string {
	locations := rowLocation.FindAllString(string(out), -1)
	slices.Sort(locations)
	return slices.Compact(locations)
}

func leaderRowLeavesOf(t *testing.T, out []byte, err error) map[string]leaderLeaf {
	t.Helper()
	seen := map[string]leaderLeaf{}
	s := bufio.NewScanner(bytes.NewReader(out))
	s.Buffer(make([]byte, 4096), 4<<20)
	for s.Scan() {
		var ev struct{ Action, Test, Output string }
		if json.Unmarshal(s.Bytes(), &ev) != nil {
			t.Fatalf("not go test JSON; locations %v", rowLocations(out))
		}
		if strings.Contains(ev.Output, "panic:") || strings.Contains(ev.Output, "DATA RACE") || strings.Contains(ev.Output, "[build failed]") {
			t.Fatalf("unclean child run; locations %v", rowLocations(out))
		}
		if ev.Test == "" {
			continue
		}
		row := seen[ev.Test]
		if ev.Action == "output" && strings.Contains(ev.Output, "trayleader phase reached") {
			row.phase = true
		}
		if _, reason, ok := strings.Cut(ev.Output, "trayleader reason: "); ok && ev.Action == "output" && row.phase {
			row.reason = strings.TrimSpace(reason)
		}
		switch ev.Action {
		case "pass", "fail", "skip":
			if row.outcome != "" {
				t.Fatalf("two outcomes for %s", ev.Test)
			}
			row.outcome = ev.Action
		}
		seen[ev.Test] = row
	}
	if s.Err() != nil {
		t.Fatal(s.Err())
	}
	leaves := map[string]leaderLeaf{}
	reds := 0
	for name, row := range seen {
		parent := false
		for other := range seen {
			parent = parent || strings.HasPrefix(other, name+"/")
		}
		if parent {
			continue
		}
		switch {
		case row.outcome == "pass" && row.phase:
		case row.outcome == "fail" && row.phase && row.reason != "":
			reds++
		case row.outcome == "fail":
			t.Fatalf("leaf %s failed without its phase and reason; locations %v", name, rowLocations(out))
		default:
			t.Fatalf("leaf %s ended %q; locations %v", name, row.outcome, rowLocations(out))
		}
		leaves[name] = row
	}
	var exit *exec.ExitError
	if len(leaves) == 0 || reds == 0 && err != nil || reds > 0 && (!errors.As(err, &exit) || exit.ExitCode() != 1) {
		t.Fatalf("child result %v with %d leaves, %d red; locations %v", err, len(leaves), reds, rowLocations(out))
	}
	return leaves
}

func leaderRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	if root, err = filepath.EvalSymlinks(root); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestLeaseLeaderRows(t *testing.T) {
	t.Run("ReviewedDigestBeforeVersion", checkStageOrder)
	root := leaderRoot(t)
	sourceSliccProof(t)
	env := leaderRowEnv(t)
	out, err := leaderRowRun(t, root, env, "^TestLeader", true, nil)
	leaves := leaderRowLeavesOf(t, out, err)
	var names []string
	for name, row := range leaves {
		names = append(names, name)
		if row.outcome != "pass" {
			t.Errorf("row %s failed", name)
		}
	}
	slices.Sort(names)
	if !slices.Equal(names, strings.Fields(leaderRowLeaves)) {
		t.Fatalf("leaves\n%s\nwant\n%s", strings.Join(names, " "), leaderRowLeaves)
	}
	if t.Failed() {
		t.Logf("row locations: %v", rowLocations(out))
	}
}

type leaderMutant struct {
	name, reason, file, from, to, run string
	named                             []string
}

func leaderMutants() []leaderMutant {
	const hub, leader = "internal/signal/trayleader/hub.go", "internal/signal/trayleader/leader.go"
	return []leaderMutant{
		{"NoLeafCheck", "unverified-leaf", leader, "if !leafMatches {", "if false && !leafMatches {", "^TestLeaderPublication$", []string{"TestLeaderPublication"}},
		{"NoAnswerPin", "remote-description", leader, `if text == "" || len(text) > maxBody || !answerPinned(text, pin) {`, `if text == "" || len(text) > maxBody {`, "^TestLeaderRemoteDescription$",
			[]string{"TestLeaderRemoteDescription/OtherBroker", "TestLeaderRemoteDescription/SecondFingerprint", "TestLeaderRemoteDescription/OtherAlgorithm", "TestLeaderRemoteDescription/NoFingerprint"}},
		{"NoCreateOriginCheck", "origin-check", hub, "\t\tif _, err := hub.Capability(cp.URL, false); err != nil {\n\t\t\treturn nil, ErrOrigin\n\t\t}\n", "", "^TestLeaderHubOrigins$",
			[]string{"TestLeaderHubOrigins/ControllerFragment", "TestLeaderHubOrigins/ControllerHTTPS", "TestLeaderHubOrigins/ControllerLocalhost", "TestLeaderHubOrigins/ControllerOnAnotherOrigin", "TestLeaderHubOrigins/ControllerTrailingDot", "TestLeaderHubOrigins/ControllerUserInfo", "TestLeaderHubOrigins/ExtraCapabilityOnAnotherOrigin", "TestLeaderHubOrigins/JoinOnAnotherOrigin", "TestLeaderHubOrigins/WebhookOnAnotherOrigin"}},
		{"NoSocketOriginCheck", "origin-check", hub, "\tws, err := hub.Capability(r.Websocket.URL, true)\n", "\tws, err := url.Parse(r.Websocket.URL)\n", "^TestLeaderHubOrigins$",
			[]string{"TestLeaderHubOrigins/SocketHTTPScheme", "TestLeaderHubOrigins/SocketOnAnotherOrigin", "TestLeaderHubOrigins/SocketSecureScheme"}},
		{"FollowRedirect", "followed-redirect", hub, "c := &http.Client{CheckRedirect: refuseRedirect, Timeout: setupBound}", "c := &http.Client{Timeout: setupBound}", "^TestLeaderRefusesRedirects$",
			[]string{"TestLeaderRefusesRedirects/Create", "TestLeaderRefusesRedirects/Claim", "TestLeaderRefusesRedirects/Socket"}},
		{"RuntimeFallback", "claim-wire", hub, `map[string]string{"controllerId": controllerID, "runtime": Runtime}, http.StatusOK, &r); err != nil {`,
			`map[string]string{"controllerId": controllerID, "runtime": Runtime}, http.StatusOK, &r); err != nil && postJSON(ctx, c, t.controller.String(), map[string]string{"controllerId": controllerID, "runtime": "slicc-seven/1"}, http.StatusOK, &r) != nil {`,
			"^TestLeaderClaimsWithItsOwnRuntime$", []string{"TestLeaderClaimsWithItsOwnRuntime/Forbidden", "TestLeaderClaimsWithItsOwnRuntime/Conflict"}},
		{"NoVersionGate", "old-broker-published", leader, " || releasedBefore(h.Version, MinFollower) {", " {", "^(TestLeaderRefusesOlderBroker|TestLeaderLinksBroker)$",
			[]string{"TestLeaderRefusesOlderBroker/v1.70.21", "TestLeaderRefusesOlderBroker/v1.70.18"}},
		{"EvictLive", "second-offer", leader, "\tif l.live != nil || l.pending != nil {\n", "\tif l.pending != nil {\n", "^TestLeaderKeepsItsBroker$", []string{"TestLeaderKeepsItsBroker"}},
		{"TrustIgnored", "untrusted-offer", leader, `if j.Runtime != FollowerRuntime || j.Trust == nil || *j.Trust != "full" || guest {`, `if _ = guest; j.Runtime != FollowerRuntime {`, "^TestLeaderRefusesUntrustedJoins$",
			[]string{"TestLeaderRefusesUntrustedJoins/GuestSeat", "TestLeaderRefusesUntrustedJoins/GuestMetadataOnFull", "TestLeaderRefusesUntrustedJoins/TrustMissing"}},
		{"RuntimeIgnored", "untrusted-offer", leader, `if j.Runtime != FollowerRuntime || j.Trust == nil`, `if j.Trust == nil`, "^TestLeaderRefusesUntrustedJoins$",
			[]string{"TestLeaderRefusesUntrustedJoins/SevenRuntime", "TestLeaderRefusesUntrustedJoins/NoRuntime"}},
		{"ConnectedIDsIgnored", "connected-ids", leader, `first.Type != "leader.connected" || first.TrayID != t.trayID || first.ControllerID != id {`, `first.Type != "leader.connected" {`, "^TestLeaderWaitsForConnected$",
			[]string{"TestLeaderWaitsForConnected/OtherController"}},
		{"SocketLossIgnored", "socket-loss-ignored", leader, "\t\tif err != nil {\n\t\t\tl.fail(ErrLost)\n\t\t\treturn\n\t\t}\n\t\tl.handle(data)", "\t\tif err != nil {\n\t\t\treturn\n\t\t}\n\t\tl.handle(data)", "^TestLeaderLossIsTerminal$",
			[]string{"TestLeaderLossIsTerminal/SocketGone"}},
		{"PeerLossIgnored", "broker-loss-ignored", leader, "\tcase <-a.link.Done():\n\t\tl.fail(ErrPeerLost)\n", "\tcase <-a.link.Done():\n", "^TestLeaderLossIsTerminal$",
			[]string{"TestLeaderLossIsTerminal/BrokerGone"}},
		{"NoIdleBound", "idle-pings-continued", leader, "\t\tif quiet > l.idleBound {\n", "\t\tif false && quiet > l.idleBound {\n", "^TestLeaderLossIsTerminal$",
			[]string{"TestLeaderLossIsTerminal/HubQuiet"}},
	}
}

func TestLeaseLeaderCatchesMutants(t *testing.T) {
	root := leaderRoot(t)
	env := leaderRowEnv(t)
	mutants := leaderMutants()
	sources := map[string]string{}
	for _, m := range mutants {
		if _, ok := sources[m.file]; !ok {
			data, err := os.ReadFile(filepath.Join(root, m.file))
			if err != nil {
				t.Fatal(err)
			}
			sources[m.file] = string(data)
		}
		if n := strings.Count(sources[m.file], m.from); n != 1 {
			t.Fatalf("mutant %s anchor appears %d times in %s", m.name, n, m.file)
		}
	}
	baseOut, baseErr := leaderRowRun(t, root, env, "^TestLeader", false, nil)
	base := leaderRowLeavesOf(t, baseOut, baseErr)
	if baseErr != nil || !slices.Equal(slices.Sorted(maps.Keys(base)), strings.Fields(leaderRowLeaves)) {
		t.Fatal("mutant baseline failed or incomplete")
	}
	gate := make(chan struct{}, 3)
	for _, m := range mutants {
		t.Run(m.name, func(t *testing.T) {
			t.Parallel()
			gate <- struct{}{}
			defer func() { <-gate }()
			out, err := leaderRowRun(t, root, env, m.run, false, map[string]string{m.file: strings.Replace(sources[m.file], m.from, m.to, 1)})
			var red, named, incidental []string
			leaves := leaderRowLeavesOf(t, out, err)
			re := regexp.MustCompile(m.run)
			var wantGroup []string
			for name := range base {
				parent, _, _ := strings.Cut(name, "/")
				if re.MatchString(parent) {
					wantGroup = append(wantGroup, name)
				}
			}
			slices.Sort(wantGroup)
			if !slices.Equal(slices.Sorted(maps.Keys(leaves)), wantGroup) {
				t.Fatalf("mutant %s changed its baseline inventory", m.name)
			}
			for name, row := range leaves {
				if row.outcome != "fail" {
					continue
				}
				if row.reason != m.reason {
					t.Fatalf("mutant %s failed %s for an unexpected reason", m.name, name)
				}
				red = append(red, name)
				if slices.Contains(m.named, name) {
					named = append(named, name)
				} else {
					incidental = append(incidental, name)
				}
			}
			for _, s := range [][]string{red, named, incidental} {
				slices.Sort(s)
			}
			t.Logf("ci-proof mutant=%s file=%s group=%s red=%v named=%v incidental=%v", m.name, m.file, m.run, red, named, incidental)
			for _, want := range m.named {
				if !slices.Contains(named, want) {
					t.Errorf("named row %s survived mutant %s", want, m.name)
				}
			}
		})
	}
}
