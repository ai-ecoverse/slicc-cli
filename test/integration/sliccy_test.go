package integration

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func stageSliccy(t *testing.T, node, version string) string {
	t.Helper()
	out := t.TempDir()
	args := []string{"../../scripts/npm-stage.mjs", "--name", "sliccy", "--launcher-only", "--version", version, "--deps-version", "1.2.3", "--from", t.TempDir(), "--out", out}
	if msg, err := exec.Command(node, args...).CombinedOutput(); err != nil {
		t.Fatalf("npm-stage: %v\n%s", err, msg)
	}
	return out
}

func publishEnv(t *testing.T, extra ...string) []string {
	t.Helper()
	env := []string{}
	for _, kv := range isolatedEnv(t) {
		key := strings.ToUpper(strings.SplitN(kv, "=", 2)[0])
		if key == "NODE_AUTH_TOKEN" || key == "NPM_TOKEN" || key == "REAL_NPM" || strings.HasPrefix(key, "NPM_CONFIG_") {
			continue
		}
		env = append(env, kv)
	}
	return append(env, append([]string{"npm_config_registry=http://127.0.0.1:1/", "npm_config_fetch_retries=0"}, extra...)...)
}

func publish(t *testing.T, node, dir string, env []string, args ...string) result {
	t.Helper()
	return runBin(t, env, node, append([]string{"../../scripts/npm-publish.mjs", "--dir", dir}, args...)...)
}

func TestSliccyIsStagedAgainstTheReleasePackages(t *testing.T) {
	node := requireNode(t)
	staged := stageSliccy(t, node, "7.2.3")
	entries, err := os.ReadDir(staged)
	if err != nil || len(entries) != 1 {
		t.Fatalf("staged %v (%v), want only the launcher", entries, err)
	}
	data, err := os.ReadFile(filepath.Join(staged, "slicc", "package.json"))
	if err != nil {
		t.Fatal(err)
	}
	var pkg struct {
		Name     string                     `json:"name"`
		Version  string                     `json:"version"`
		Bin      map[string]string          `json:"bin"`
		Optional map[string]string          `json:"optionalDependencies"`
		Repo     struct{ Type, URL string } `json:"repository"`
	}
	if err := json.Unmarshal(data, &pkg); err != nil {
		t.Fatal(err)
	}
	if pkg.Repo.Type != "git" || pkg.Repo.URL != "git+https://github.com/ai-ecoverse/slicc-cli.git" {
		t.Fatalf("repository %+v, want slicc-cli, which npm's trusted publishing checks", pkg.Repo)
	}
	if pkg.Name != "sliccy" || pkg.Version != "7.2.3" || pkg.Bin["sliccy"] != "bin/slicc.js" || pkg.Bin["slicc"] != "bin/slicc.js" || len(pkg.Bin) != 2 {
		t.Fatalf("%+v", pkg)
	}
	if len(pkg.Optional) != len(allPlatforms) {
		t.Fatalf("optionalDependencies %v", pkg.Optional)
	}
	for _, d := range allPlatforms {
		if pkg.Optional[d] != "1.2.3" {
			t.Fatalf("optionalDependencies %v", pkg.Optional)
		}
	}
	readme, err := os.ReadFile(filepath.Join(staged, "slicc", "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"# sliccy\n", "This package runs `slicc`, the command line of SLICC seven", "`npx sliccy@7` runs this major", "npx sliccy@6", "two commands, `sliccy` and `slicc`", "sliccy's npm version is not the one `slicc --version` prints: it is slicc's major plus 6, with the same minor and patch", "This is sliccy@7.2.3, which runs slicc 1.2.3", "slicc 2.0.0 would be sliccy@8.0.0", "moves `next` to the same version", "the tags can differ; `npx @ai-ecoverse/slicc@latest` always runs seven"} {
		if !strings.Contains(string(readme), want) {
			t.Fatalf("README lacks %q:\n%s", want, readme)
		}
	}
	out := t.TempDir()
	if msg, err := exec.Command(node, "../../scripts/npm-stage.mjs", "--name", "sliccy", "--launcher-only", "--version", "8.0.0", "--deps-version", "2.0.0", "--from", t.TempDir(), "--out", out).CombinedOutput(); err != nil {
		t.Fatalf("npm-stage: %v\n%s", err, msg)
	}
	readme, err = os.ReadFile(filepath.Join(out, "slicc", "README.md"))
	if err != nil || !strings.Contains(string(readme), "`npx sliccy@8` runs this major") || strings.Contains(string(readme), "sliccy@7`") {
		t.Fatalf("the sliccy@8.0.0 README: %v\n%s", err, readme)
	}
}

func TestSliccyOnlyPublishesToLatest(t *testing.T) {
	node := requireNode(t)
	good := stageSliccy(t, node, "7.2.3")
	refusals := []struct {
		dir  string
		args []string
		want string
	}{
		{good, withLeg(sliccyLeg, "--dry-run", "--tag", "next"), "with the tag next; it only goes to latest, and next follows it"},
		{good, withLeg(sliccyLeg, "--dry-run", "--tag", "beta"), "with the tag beta; it only goes to latest"},
		{good, withLeg(sliccyLeg, "--dry-run", "--tag", "six"), "with the tag six; it only goes to latest"},
		{good, withLeg(sliccyLeg, "--tag", "next"), "with the tag next; it only goes to latest"},
		{good, withLeg(sliccLeg, "--dry-run"), "the slicc leg of slicc 1.2.3 is exactly"},
		{stageSliccy(t, node, "7.0.0-next.1.2.3"), withLeg(sliccyLeg, "--dry-run"), "sliccy@7.0.0-next.1.2.3; its version must be a release x.y.z, with no prerelease or build part"},
		{stageSliccy(t, node, "7.2.3-rc.1"), sliccyLeg, "sliccy@7.2.3-rc.1; its version must be a release x.y.z"},
		{stageSliccy(t, node, "7.2.4"), withLeg(sliccyLeg, "--dry-run"), "sliccy@7.2.4; this release is slicc 1.2.3, which is sliccy@7.2.3 (slicc's major + 6, the same minor and patch)"},
	}
	for _, c := range refusals {
		r := publish(t, node, c.dir, publishEnv(t), c.args...)
		if r.code != 1 || !strings.Contains(r.stderr, c.want) || strings.Contains(r.stdout+r.stderr, "Publishing to") {
			t.Fatalf("%v: %+v", c.args, r)
		}
	}
	r := publish(t, node, good, publishEnv(t), withLeg(sliccyLeg, "--dry-run")...)
	if r.code != 0 || !strings.Contains(r.stderr, "with tag latest") || !strings.Contains(r.stderr, "(dry-run)") || lastLine(r.stdout) != "npm-publish: PASS latest: checked 1 of 1 packages; latest and next would move to sliccy@7.2.3" {
		t.Fatalf("dry run: %+v", r)
	}
}

type fakeRegistry struct {
	*httptest.Server
	state     *npmState
	mu        sync.Mutex
	published map[string]bool
	asked     map[string]bool
	misses    map[string]int
}

func (f *fakeRegistry) late(dep string, misses int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.published[dep] = true
	f.misses[dep] = misses
}

func (f *fakeRegistry) wasAsked(dep string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.asked[dep]
}

func newFakeRegistry(t *testing.T, published ...string) *fakeRegistry {
	t.Helper()
	f := &fakeRegistry{state: newNPMState(waitTags), published: map[string]bool{}, asked: map[string]bool{}, misses: map[string]int{}}
	for _, p := range published {
		f.published[p] = true
	}
	f.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if f.state.serve(w, r) {
			return
		}
		path := strings.TrimPrefix(r.URL.Path, "/")
		at := strings.LastIndex(path, "/")
		if at > 0 {
			f.mu.Lock()
			f.asked[path[:at]+"@"+path[at+1:]] = true
			f.mu.Unlock()
		}
		f.mu.Lock()
		dep := path[:max(at, 0)] + "@" + path[at+1:]
		seen := r.Method == http.MethodGet && at > 0 && f.published[dep] && f.misses[dep] == 0
		if f.misses[dep] > 0 {
			f.misses[dep]--
		}
		f.mu.Unlock()
		if seen {
			_ = json.NewEncoder(w).Encode(map[string]string{"name": path[:at], "version": path[at+1:]})
			return
		}
		http.NotFound(w, r)
	}))
	f.Start()
	t.Cleanup(f.Close)
	return f
}

func registryEnv(t *testing.T, reg *fakeRegistry) []string {
	t.Helper()
	return registryEnvWaiting(t, reg, 0)
}

func registryEnvWaiting(t *testing.T, reg *fakeRegistry, seconds int) []string {
	t.Helper()
	env := []string{}
	for _, kv := range publishEnv(t, "SLICC_REGISTRY_WAIT_SECONDS="+strconv.Itoa(seconds), "SLICC_TAG_WAIT_SECONDS=10", "SLICC_RELEASE_REPO="+defaultRepo(t)) {
		if !strings.HasPrefix(kv, "npm_config_registry=") {
			env = append(env, kv)
		}
	}
	return append(env, "npm_config_registry="+reg.URL+"/")
}

func withFakeNPM(f fakeNPM, env []string) []string {
	out := []string{"FAKE_NPM_LOG=" + f.log}
	for _, kv := range env {
		if strings.HasPrefix(kv, "PATH=") {
			kv = "PATH=" + f.dir + string(os.PathListSeparator) + strings.TrimPrefix(kv, "PATH=")
		}
		out = append(out, kv)
	}
	return out
}

func TestSliccyNeedsItsPlatformPackagesOnTheRegistry(t *testing.T) {
	node := requirePosixNPM(t)
	staged := stageSliccy(t, node, "7.2.3")
	var deps, missing []string
	for _, d := range allPlatforms {
		deps = append(deps, d+"@1.2.3")
		missing = append(missing, d+"@1.2.3 (HTTP 404)")
	}
	f := newFakeNPM(t, node)
	r := publish(t, node, staged, withFakeNPM(f, registryEnv(t, newFakeRegistry(t))), sliccyLeg...)
	if r.code != 0 || !strings.Contains(r.stderr, "npm-publish: WARN latest: sliccy@7.2.3 not published; not on the registry: ") || !strings.Contains(r.stdout, "npm-publish: PARTIAL latest: ") || len(f.publishes(t)) != 0 {
		t.Fatalf("missing dependencies: %+v", r)
	}
	for _, m := range missing {
		if !strings.Contains(r.stderr, m) {
			t.Fatalf("the warning doesn't name %s: %+v", m, r)
		}
	}
	if got := f.ran(t, "dist-tag"); len(got) != 0 {
		t.Fatalf("moved a dist-tag for an unpublished sliccy: %q", got)
	}
	f.reset(t)
	reg := newFakeRegistry(t, deps...)
	r = publish(t, node, staged, withFakeNPM(f, registryEnvWaiting(t, reg, 120)), sliccyLeg...)
	if r.code != 0 || !strings.Contains(r.stdout, "every optional dependency of sliccy@7.2.3 is on the registry") || strings.Contains(r.stderr, "not on the registry") || len(f.publishes(t)) != 1 || lastLine(r.stdout) != "npm-publish: PASS latest: published 1, 0 already published of 1 packages; latest and next on sliccy@7.2.3" {
		t.Fatalf("dependencies present: %+v", r)
	}
	if tags, _, _ := reg.state.snapshot(); tags["latest"] != "7.2.3" || tags["next"] != "7.2.3" {
		t.Fatalf("dist-tags %v", tags)
	}
	dep := deps[2]
	for _, wait := range []int{0, 3} {
		reg := newFakeRegistry(t, deps...)
		reg.late(dep, 1)
		r := publish(t, node, staged, registryEnvWaiting(t, reg, wait), withLeg(sliccyLeg, "--dry-run", "--require-registry")...)
		if wait == 0 && (r.code != 3 || !strings.Contains(r.stderr, "not on the registry: "+dep+" (HTTP 404)")) {
			t.Fatalf("a platform package npm serves late, without a wait: %+v", r)
		}
		if wait > 0 && (r.code != 0 || !reg.wasAsked(dep) || !strings.Contains(r.stdout, "waiting for "+dep+" (HTTP 404) to appear on the registry") || !strings.Contains(r.stdout, "every optional dependency of sliccy@7.2.3 is on the registry")) {
			t.Fatalf("a platform package npm serves late, with a wait: %+v", r)
		}
	}
}

func requireNPM(t *testing.T) string {
	t.Helper()
	npm, err := exec.LookPath("npm")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("npm is required for the npx tests")
		}
		t.Skip("npm is not installed")
	}
	return npm
}

func npmPack(t *testing.T, npm, dir string, env []string) string {
	t.Helper()
	dest := t.TempDir()
	cmd := exec.Command(npm, "pack", dir, "--pack-destination", dest)
	cmd.Env, cmd.Dir = env, dest
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("npm pack %s: %v\n%s", dir, err, out)
	}
	tarballs, _ := filepath.Glob(filepath.Join(dest, "*.tgz"))
	if len(tarballs) != 1 {
		t.Fatalf("npm pack %s gave %v", dir, tarballs)
	}
	return "file:" + filepath.ToSlash(tarballs[0])
}

func TestSliccyRunsThroughNpxUnderBothBins(t *testing.T) {
	node, npm := requireNode(t), requireNPM(t)
	env := append(isolatedEnv(t), "npm_config_cache="+t.TempDir(), "npm_config_registry=http://127.0.0.1:1/",
		"npm_config_fetch_retries=0", "npm_config_audit=false", "npm_config_fund=false", "npm_config_update_notifier=false")
	platform := npmPack(t, npm, filepath.Join(stage(t, node, binary), "slicc-"+target()), env)
	sliccy := npmPack(t, npm, filepath.Join(stage(t, node, binary, "--name", "sliccy", "--launcher-only", "--version", "7.2.3", "--deps-version", platform), "slicc"), env)
	for name, args := range map[string][]string{
		"npx sliccy":         {"exec", "--yes", "--", sliccy, "--version"},
		"the sliccy command": {"exec", "--yes", "--package", sliccy, "--", "sliccy", "--version"},
		"the slicc command":  {"exec", "--yes", "--package", sliccy, "--", "slicc", "--version"},
	} {
		cmd := exec.Command(npm, args...)
		cmd.Env, cmd.Dir = env, t.TempDir()
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(out), "slicc 1.2.3-test") {
			t.Fatalf("%s: %v\n%s", name, err, out)
		}
	}
}
