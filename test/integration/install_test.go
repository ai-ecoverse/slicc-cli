package integration

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func buildJerk(t *testing.T, version string) []byte {
	t.Helper()
	out := filepath.Join(t.TempDir(), exeName("jerk"))
	build := exec.Command("go", "build", "-ldflags", "-X main.name=jerk -X main.version="+version, "-o", out, "./testdata/fakecompanion")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if msg, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, msg)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

type fakeReleases struct {
	*httptest.Server
	repo, asset, tag string
	mu               sync.Mutex
	payload          []byte
	sums             string
	attestations     []byte
	attested         string
	asked            atomic.Int32
	sig              *fakeSigstore
}

func (f *fakeReleases) attest(t *testing.T, o bundleOptions) {
	t.Helper()
	f.attestOver(t, o, false)
}

func (f *fakeReleases) attestOver(t *testing.T, o bundleOptions, sums bool) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	sum := sha256.Sum256(f.payload)
	f.attested = hex.EncodeToString(sum[:])
	if sums {
		sum = sha256.Sum256([]byte(f.sums))
		f.attested = hex.EncodeToString(sum[:])
	}
	if o.san == "" {
		o.san = releaseSAN(f.repo)
	}
	f.attestations = attestationList(f.sig.bundle(t, hex.EncodeToString(sum[:]), o))
}

func (f *fakeReleases) set(payload []byte, sums string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if payload != nil {
		f.payload = payload
	}
	f.sums = sums
}

func newJerkReleases(t *testing.T, tag string, payload []byte) *fakeReleases {
	t.Helper()
	f := &fakeReleases{repo: "ai-ecoverse/slicc-jerk", asset: "jerk-" + runtime.GOOS + "-" + runtime.GOARCH, tag: tag, payload: payload, sig: newFakeSigstore(t)}
	if runtime.GOOS == "windows" {
		f.asset += ".exe"
	}
	sum := sha256.Sum256(payload)
	f.sums = fmt.Sprintf("%s  %s\n", hex.EncodeToString(sum[:]), f.asset)
	f.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.asked.Add(1)
		f.mu.Lock()
		payload, sums, attestations, attested := f.payload, f.sums, f.attestations, f.attested
		f.mu.Unlock()
		switch r.URL.Path {
		case "/" + f.repo + "/releases/latest":
			http.Redirect(w, r, "/"+f.repo+"/releases/tag/"+f.tag, http.StatusFound)
		case "/" + f.repo + "/releases/download/" + f.tag + "/" + f.asset:
			_, _ = w.Write(payload)
		case "/" + f.repo + "/releases/download/" + f.tag + "/SHA256SUMS":
			_, _ = w.Write([]byte(sums))
		case "/repos/" + f.repo + "/releases/latest":
			_ = json.NewEncoder(w).Encode(map[string]any{"tag_name": f.tag, "assets": []map[string]string{
				{"name": f.asset, "browser_download_url": f.URL + "/dl/asset"},
				{"name": "SHA256SUMS", "browser_download_url": f.URL + "/dl/sums"},
			}})
		case "/dl/asset":
			_, _ = w.Write(payload)
		case "/dl/sums":
			_, _ = w.Write([]byte(sums))
		case "/repos/" + f.repo + "/attestations/sha256:" + attested:
			if attestations == nil {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write(attestations)
		default:
			http.NotFound(w, r)
		}
	}))
	f.Start()
	t.Cleanup(f.Close)
	f.attest(t, bundleOptions{})
	return f
}

func installEnv(t *testing.T, f *fakeReleases) ([]string, string) {
	t.Helper()
	env := isolatedEnv(t, "SLICC_UPDATE_API_BASE="+f.URL, "SLICC_UPDATE_WEB_BASE="+f.URL, f.sig.env())
	home := ""
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "HOME="); ok {
			home = v
		}
	}
	data := filepath.Join(home, ".local", "share", "slicc")
	switch runtime.GOOS {
	case "darwin":
		data = filepath.Join(home, "Library", "Application Support", "slicc")
	case "windows":
		data = filepath.Join(home, "cache", "slicc")
	default:
		env = append(env, "XDG_DATA_HOME=")
	}
	return env, filepath.Join(data, "bin", exeName(strings.SplitN(f.asset, "-", 2)[0]))
}

func TestInstallCompanions(t *testing.T) {
	f := newJerkReleases(t, "v1.4.2", buildJerk(t, "1.4.2"))
	env, dest := installEnv(t, f)
	r := runBin(t, env, binary, "install", "jerk")
	if r.code != 0 || !strings.Contains(r.stdout, "installed jerk 1.4.2 at "+dest) || !strings.Contains(r.stdout, "the build provenance attestation by "+jerkIdentity) {
		t.Fatalf("%+v", r)
	}
	if out, err := exec.Command(dest, "--version").Output(); err != nil || strings.TrimSpace(string(out)) != "jerk 1.4.2" {
		t.Fatalf("%s: %q %v", dest, out, err)
	}
	r = runBin(t, env, binary, "install", "jerk")
	if r.code != 0 || !strings.Contains(r.stdout, "jerk 1.4.2 is already installed at "+dest) {
		t.Fatalf("again: %+v", r)
	}
}

func TestInstallRefusesABadDownload(t *testing.T) {
	f := newJerkReleases(t, "v1.4.2", buildJerk(t, "1.4.2"))
	env, dest := installEnv(t, f)
	f.set(nil, strings.Repeat("0", 64)+"  "+f.asset+"\n")
	if r := runBin(t, env, binary, "install", "jerk"); r.code != 1 || !strings.Contains(r.stderr, "does not match its SHA-256 in SHA256SUMS") {
		t.Fatalf("checksum: %+v", r)
	}
	if _, err := os.Stat(dest); err == nil {
		t.Fatal("a mismatched download was installed")
	}
	payload := buildJerk(t, "1.4.1")
	sum := sha256.Sum256(payload)
	f.set(payload, hex.EncodeToString(sum[:])+"  "+f.asset+"\n")
	f.attest(t, bundleOptions{})
	if r := runBin(t, env, binary, "install", "jerk"); r.code != 1 || !strings.Contains(r.stderr, `reports version "1.4.1", expected 1.4.2`) {
		t.Fatalf("version: %+v", r)
	}
	if _, err := os.Stat(dest); err == nil {
		t.Fatal("a binary with the wrong version was installed")
	}
}

func TestInstallUsage(t *testing.T) {
	for _, args := range [][]string{{"install"}, {"install", "gh"}, {"install", "fnox"}, {"install", "jerk", "gh"}} {
		if r := runBin(t, isolatedEnv(t), binary, args...); r.code != 2 || !strings.Contains(r.stderr, "slicc install: name jerk\n") || !strings.Contains(r.stderr, "usage: slicc install jerk [--checksum-only]") {
			t.Fatalf("%v: %+v", args, r)
		}
	}
	r := runBin(t, isolatedEnv(t), binary, "install", "--help")
	if r.code != 0 || !strings.Contains(r.stdout, "ai-ecoverse/slicc-jerk") || !strings.Contains(r.stdout, "SHA256SUMS") || strings.Contains(r.stdout, "fnox") {
		t.Fatalf("%+v", r)
	}
	if r := runBin(t, isolatedEnv(t), binary, "--help"); !strings.Contains(r.stdout, "slicc install jerk ") || strings.Contains(r.stdout, "fnox") {
		t.Fatalf("%+v", r)
	}
}

func TestInstalledCompanionsAreOnTheChildrensPath(t *testing.T) {
	requireBinary(t, "ssh")
	home := t.TempDir()
	data := filepath.Join(home, ".local", "share", "slicc")
	switch runtime.GOOS {
	case "darwin":
		data = filepath.Join(home, "Library", "Application Support", "slicc")
	case "windows":
		data = filepath.Join(home, "Local", "slicc")
	}
	bin := filepath.Join(data, "bin")
	writeFile(t, filepath.Join(bin, exeName("jerk")), "")
	env := append(homeEnv(home), "XDG_DATA_HOME="+filepath.Join(home, ".local", "share"), "LOCALAPPDATA="+filepath.Join(home, "Local"))
	b := launchBrowser(t)
	n := startSSHNodeEnv(t, b, pageServer(t), home, env, runnerArgs()...)
	out, errOut, code := systemSSH(t, n.fixture(t), n.hello.SSHHostKey, "", "env PATH")
	parts := filepath.SplitList(strings.TrimSpace(strings.ReplaceAll(out, "\r", "")))
	if code != 0 || len(parts) < 2 || parts[len(parts)-1] != bin {
		t.Fatalf("code %d stderr %q: PATH %v doesn't end with %s", code, errOut, parts, bin)
	}
}

func TestInstallRequiresTheAttestation(t *testing.T) {
	f := newJerkReleases(t, "v0.9.0", buildJerk(t, "0.9.0"))
	env, dest := installEnv(t, f)
	f.mu.Lock()
	f.attestations = nil
	f.mu.Unlock()
	if r := runBin(t, env, binary, "install", "jerk"); r.code != 1 || !strings.Contains(r.stderr, "fetching the attestation of "+f.asset) {
		t.Fatalf("no attestation: %+v", r)
	}
	f.attest(t, bundleOptions{san: releaseSAN("ai-ecoverse/slicc-jerk-fork")})
	if r := runBin(t, env, binary, "install", "jerk"); r.code != 1 || !strings.Contains(r.stderr, "no attestation of "+f.asset+" by "+jerkIdentity+" verifies: attestation identity") {
		t.Fatalf("another repo's identity: %+v", r)
	}
	if _, err := os.Stat(dest); err == nil {
		t.Fatal("an unattested binary was installed")
	}
	r := runBin(t, env, binary, "install", "jerk", "--checksum-only")
	if r.code != 0 || !strings.Contains(r.stderr, "warning: --checksum-only skips the attestation") || !strings.Contains(r.stdout, "SHA256SUMS only; the attestation wasn't checked") {
		t.Fatalf("--checksum-only: %+v", r)
	}
}

const jerkIdentity = "https://github.com/ai-ecoverse/slicc-jerk/.github/workflows/release.yml@refs/heads/main or https://github.com/ai-ecoverse/slicc-jerk/.github/workflows/ci.yml@refs/heads/main or https://github.com/ai-ecoverse/slicc-shared-web/.github/workflows/pipeline.yml@refs/tags/v2.* or v3.* called from https://github.com/ai-ecoverse/slicc-jerk/.github/workflows/ci.yml@refs/heads/main"

func TestInstallTakesJerksReleaseAndCIWorkflowsAndNoOther(t *testing.T) {
	for _, c := range []struct {
		name string
		o    bundleOptions
		ok   bool
	}{
		{"release.yml at main", bundleOptions{san: releaseSAN("ai-ecoverse/slicc-jerk")}, true},
		{"ci.yml at main", bundleOptions{san: "https://github.com/ai-ecoverse/slicc-jerk/.github/workflows/ci.yml@refs/heads/main"}, true},
		{"the shared pipeline called from jerk's ci.yml", pipelineBundle("ai-ecoverse/slicc-jerk"), true},
		{"another workflow", bundleOptions{san: "https://github.com/ai-ecoverse/slicc-jerk/.github/workflows/nightly.yml@refs/heads/main"}, false},
		{"ci.yml at a branch", bundleOptions{san: "https://github.com/ai-ecoverse/slicc-jerk/.github/workflows/ci.yml@refs/heads/feature"}, false},
		{"slicc-cli's ci.yml", bundleOptions{san: "https://github.com/ai-ecoverse/slicc-cli/.github/workflows/ci.yml@refs/heads/main"}, false},
		{"the shared pipeline called from slicc-cli", pipelineBundle("ai-ecoverse/slicc-cli"), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newJerkReleases(t, "v0.9.0", buildJerk(t, "0.9.0"))
			f.attest(t, c.o)
			env, dest := installEnv(t, f)
			r := runBin(t, env, binary, "install", "jerk")
			if c.ok && (r.code != 0 || !strings.Contains(r.stdout, "installed jerk 0.9.0 at "+dest)) {
				t.Fatalf("refused: %+v", r)
			}
			if !c.ok && (r.code != 1 || !strings.Contains(r.stderr, "attestation identity")) {
				t.Fatalf("accepted: %+v", r)
			}
		})
	}
}

func TestInstallTakesAnAttestationOverSHA256SUMS(t *testing.T) {
	f := newJerkReleases(t, "v0.6.0", buildJerk(t, "0.6.0"))
	f.attestOver(t, bundleOptions{}, true)
	env, dest := installEnv(t, f)
	if r := runBin(t, env, binary, "install", "jerk"); r.code != 0 || !strings.Contains(r.stdout, "installed jerk 0.6.0 at "+dest) {
		t.Fatalf("%+v", r)
	}
	f.attestOver(t, bundleOptions{san: releaseSAN("ai-ecoverse/slicc-cli")}, true)
	if r := runBin(t, env, binary, "install", "jerk"); r.code != 0 {
		t.Fatalf("already installed: %+v", r)
	}
	if err := os.Remove(dest); err != nil {
		t.Fatal(err)
	}
	if r := runBin(t, env, binary, "install", "jerk"); r.code != 1 || !strings.Contains(r.stderr, "no attestation of SHA256SUMS by "+jerkIdentity+" verifies") {
		t.Fatalf("SHA256SUMS attested by another repo: %+v", r)
	}
}

func TestInstallRefusesAJerkOlderThanTheLinkNeeds(t *testing.T) {
	f := newJerkReleases(t, "v0.5.0", buildJerk(t, "0.5.0"))
	env, dest := installEnv(t, f)
	if r := runBin(t, env, binary, "install", "jerk"); r.code != 1 || !strings.Contains(r.stderr, "ai-ecoverse/slicc-jerk 0.5.0 is older than 0.6.0, the first release slicc works with") {
		t.Fatalf("%+v", r)
	}
	if _, err := os.Stat(dest); err == nil {
		t.Fatal("an old jerk was installed")
	}
}
