package integration

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	tagsCLI    = "1.2.3"
	slsaV1     = "https://slsa.dev/provenance/v1"
	sliccyRepo = "git+https://github.com/ai-ecoverse/slicc-cli.git"
)

type npmState struct {
	mu         sync.Mutex
	tags       map[string]string
	docs       map[string]map[string]any
	tagStatus  int
	tagBody    string
	denyTags   bool
	dropMoves  bool
	staleTags  map[string]string
	staleReads int
	noProof    bool
	onPublish  func()
	tagReads   int
	tagMoves   []string
	requests   int
}

func newNPMState(tags map[string]string) *npmState {
	s := &npmState{tags: map[string]string{}, docs: map[string]map[string]any{}}
	for k, v := range tags {
		s.tags[k] = v
	}
	return s
}

func (s *npmState) with(f func(*npmState)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f(s)
}

func sliccyDoc(cli string, proof bool) map[string]any {
	pins := map[string]any{}
	for _, d := range allPlatforms {
		pins[d] = cli
	}
	doc := map[string]any{"name": "sliccy", "version": "7.2.3", "optionalDependencies": pins, "repository": map[string]any{"type": "git", "url": sliccyRepo}}
	if proof {
		doc["dist"] = map[string]any{"attestations": map[string]any{"provenance": map[string]any{"predicateType": slsaV1}}}
	}
	return doc
}

func (s *npmState) publishDoc(doc map[string]any) {
	s.with(func(s *npmState) { s.docs[fmt.Sprint(doc["name"])+"@"+fmt.Sprint(doc["version"])] = doc })
}

func (s *npmState) serve(w http.ResponseWriter, r *http.Request) bool {
	path := strings.TrimPrefix(r.URL.Path, "/")
	s.mu.Lock()
	var hook func()
	defer func() {
		s.mu.Unlock()
		if hook != nil {
			hook()
		}
	}()
	switch {
	case path == "-/package/sliccy/dist-tags":
		s.requests++
		s.tagReads++
		switch {
		case s.tagStatus != 0:
			http.Error(w, "unavailable", s.tagStatus)
		case s.tagBody != "":
			_, _ = w.Write([]byte(s.tagBody))
		case s.staleReads > 0:
			s.staleReads--
			_ = json.NewEncoder(w).Encode(s.staleTags)
		default:
			_ = json.NewEncoder(w).Encode(s.tags)
		}
	case path == "-/fake/view":
		var body struct{ Spec string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		doc, ok := s.docs[body.Spec]
		if !ok {
			http.NotFound(w, r)
			return true
		}
		_, _ = fmt.Fprint(w, doc["version"])
	case path == "-/fake/publish":
		var body struct {
			Pkg        map[string]any
			Tag        string
			Provenance bool
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Provenance && !s.noProof {
			body.Pkg["dist"] = map[string]any{"attestations": map[string]any{"provenance": map[string]any{"predicateType": slsaV1}}}
		}
		name, version := fmt.Sprint(body.Pkg["name"]), fmt.Sprint(body.Pkg["version"])
		s.docs[name+"@"+version] = body.Pkg
		if name == "sliccy" {
			s.tags[body.Tag] = version
		}
		hook = s.onPublish
	case path == "-/fake/dist-tag":
		var body struct{ Spec, Tag string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		s.tagMoves = append(s.tagMoves, body.Spec+" "+body.Tag)
		if s.denyTags {
			http.Error(w, "this trusted publisher can't manage dist-tags", http.StatusForbidden)
			return true
		}
		if !s.dropMoves {
			s.tags[body.Tag] = strings.TrimPrefix(body.Spec, "sliccy@")
		}
	case strings.HasPrefix(path, "sliccy/"):
		s.requests++
		doc, ok := s.docs["sliccy@"+strings.TrimPrefix(path, "sliccy/")]
		if !ok {
			http.NotFound(w, r)
			return true
		}
		_ = json.NewEncoder(w).Encode(doc)
	default:
		return false
	}
	return true
}

func (s *npmState) snapshot() (map[string]string, []string, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tags := map[string]string{}
	for k, v := range s.tags {
		tags[k] = v
	}
	return tags, append([]string(nil), s.tagMoves...), s.tagReads
}

type tagRegistry struct {
	*httptest.Server
	*npmState
	all int
}

func newTagRegistry(t *testing.T, tags map[string]string, setup ...func(*npmState)) *tagRegistry {
	t.Helper()
	reg := &tagRegistry{npmState: newNPMState(tags)}
	for _, f := range setup {
		f(reg.npmState)
	}
	reg.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reg.with(func(*npmState) { reg.all++ })
		if reg.serve(w, r) {
			return
		}
		path := strings.TrimPrefix(r.URL.Path, "/")
		at := strings.LastIndex(path, "/")
		if r.Method != http.MethodGet || at <= 0 || path[at+1:] != tagsCLI || !strings.HasPrefix(path, "@ai-ecoverse/slicc-") {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"name": path[:at], "version": path[at+1:]})
	}))
	t.Cleanup(reg.Close)
	return reg
}

func (reg *tagRegistry) total() int {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	return reg.all
}

const fakeNPMScript = `
const { appendFileSync, readFileSync } = require('node:fs');
const { join } = require('node:path');
const args = process.argv.slice(2);
appendFileSync(process.env.FAKE_NPM_LOG, JSON.stringify(args) + '\n');
const base = (process.env.npm_config_registry || '').replace(/\/+$/, '');
const post = (path, body) => fetch(base + path, { method: 'POST', body: JSON.stringify(body) });
(async () => {
  if (args[0] === '--version') {
    if (process.env.FAKE_NPM_VERSION === 'fail') process.exit(1);
    return console.log(process.env.FAKE_NPM_VERSION || '12.2.3');
  }
  if (args[0] === 'config' && args[1] === 'get' && args[2] === 'registry') return console.log(process.env.npm_config_registry || 'https://registry.npmjs.org/');
  if (args[0] === 'config' && args[1] === 'get' && args[2] === 'dry-run') return console.log(process.env.npm_config_dry_run || 'false');
  if (args[0] === 'view') {
    const res = await post('/-/fake/view', { spec: args[1] });
    if (!res.ok) process.exit(1);
    return console.log(await res.text());
  }
  if (args[0] === 'publish') {
    const fail = process.env.FAKE_NPM_FAIL;
    if (fail && args[1].endsWith('/' + fail)) {
      console.error('npm error E403 forbidden');
      process.exit(1);
    }
    const pkg = JSON.parse(readFileSync(join(args[1], 'package.json'), 'utf8'));
    if (args.includes('--dry-run')) return console.error('+ ' + pkg.name + '@' + pkg.version + ' (dry-run)');
    const res = await post('/-/fake/publish', { pkg, tag: args[args.indexOf('--tag') + 1], provenance: args.includes('--provenance') });
    if (!res.ok) process.exit(1);
    return console.log('published ' + args[1]);
  }
  if (args[0] === 'dist-tag' && args[1] === 'add') {
    const res = await post('/-/fake/dist-tag', { spec: args[2], tag: args[3] });
    if (!res.ok) {
      console.error('npm error code E403');
      console.error('npm error 403 Forbidden - ' + (await res.text()).trim());
      process.exit(1);
    }
    return console.log('+' + args[3] + ': ' + args[2]);
  }
  process.exit(99);
})();
`

func newTagNPM(t *testing.T, node string) fakeNPM {
	t.Helper()
	return newFakeNPM(t, node)
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

type releaseRepo struct {
	local, origin string
}

func newReleaseRepo(t *testing.T, local, remote []string) releaseRepo {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Fatal("git is required for the sliccy release tests")
	}
	r := releaseRepo{local: t.TempDir(), origin: t.TempDir()}
	for _, dir := range []string{r.local, r.origin} {
		runGit(t, dir, "init", "-q", "--bare")
	}
	runGit(t, r.local, "remote", "add", "origin", r.origin)
	r.tag(t, r.local, local...)
	r.tag(t, r.origin, remote...)
	return r
}

func (r releaseRepo) tag(t *testing.T, dir string, names ...string) {
	t.Helper()
	for _, name := range names {
		obj := filepath.Join(t.TempDir(), "release")
		if err := os.WriteFile(obj, []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
		runGit(t, dir, "tag", name, runGit(t, dir, "hash-object", "-w", obj))
	}
}

func defaultRepo(t *testing.T) string {
	t.Helper()
	return newReleaseRepo(t, []string{"v" + tagsCLI}, []string{"v" + tagsCLI}).local
}

func tagEnv(t *testing.T, f fakeNPM, reg *tagRegistry, extra ...string) []string {
	t.Helper()
	env := []string{}
	for _, kv := range publishEnv(t) {
		key := strings.SplitN(kv, "=", 2)[0]
		switch key {
		case "npm_config_registry", "GITHUB_ACTIONS":
			continue
		case "PATH":
			kv = "PATH=" + f.dir + string(os.PathListSeparator) + strings.TrimPrefix(kv, "PATH=")
		}
		env = append(env, kv)
	}
	base := []string{
		"npm_config_registry=" + reg.URL + "/",
		"FAKE_NPM_LOG=" + f.log,
		"SLICC_REGISTRY_WAIT_SECONDS=0",
		"SLICC_REGISTRY_POLL_SECONDS=1",
		"SLICC_TAG_WAIT_SECONDS=3",
	}
	repo := false
	for _, kv := range extra {
		repo = repo || strings.HasPrefix(kv, "SLICC_RELEASE_REPO=")
	}
	if !repo {
		base = append(base, "SLICC_RELEASE_REPO="+defaultRepo(t))
	}
	return append(env, append(base, extra...)...)
}

func sliccyDir(t *testing.T, version string, deps map[string]string) string {
	t.Helper()
	pkg := map[string]any{"name": "sliccy", "version": version, "repository": map[string]string{"type": "git", "url": sliccyRepo}}
	if deps != nil {
		pkg["optionalDependencies"] = deps
	}
	return writePackages(t, map[string]map[string]any{"slicc": pkg})
}

func pinned(version string) map[string]string {
	deps := map[string]string{"@ai-ecoverse/slicc-jerk": "^1.4.0"}
	for _, d := range allPlatforms {
		deps[d] = version
	}
	return deps
}

func (f fakeNPM) ran(t *testing.T, verb string) []string {
	t.Helper()
	var out []string
	for _, call := range f.calls(t) {
		if call[0] == verb {
			out = append(out, strings.Join(call, " "))
		}
	}
	return out
}

func (f fakeNPM) writes(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, call := range f.calls(t) {
		if (call[0] == "publish" && !strings.Contains(strings.Join(call, " "), "--dry-run")) || call[0] == "dist-tag" {
			out = append(out, strings.Join(call, " "))
		}
	}
	return out
}

const bothOnV = "; latest and next on sliccy@7.2.3"

func TestSliccyVersionIsSliccsMajorPlusSix(t *testing.T) {
	node := requireNode(t)
	for _, c := range []struct {
		cli, want string
		code      int
	}{
		{"1.76.8", "7.76.8\n", 0},
		{"2.0.0", "8.0.0\n", 0},
		{"1.0.0", "7.0.0\n", 0},
		{"10.11.12", "16.11.12\n", 0},
		{"0.9.1", "sliccy-version: slicc 0.9.1 would be sliccy@6.9.1, below 7.0.0, which is SLICC six's range\n", 2},
		{"1.2.3-rc.1", "sliccy-version: 1.2.3-rc.1 is not a release version x.y.z\n", 2},
		{"v1.2.3", "sliccy-version: v1.2.3 is not a release version x.y.z\n", 2},
		{"1.02.3", "sliccy-version: 1.02.3 is not a release version x.y.z\n", 2},
		{"", "sliccy-version:  is not a release version x.y.z\n", 2},
	} {
		r := runBin(t, isolatedEnv(t), node, "../../scripts/sliccy-version.mjs", c.cli)
		got := r.stdout
		if c.code != 0 {
			got = r.stderr
		}
		if r.code != c.code || got != c.want {
			t.Errorf("sliccy-version %q: %+v, want exit %d and %q", c.cli, r, c.code, c.want)
		}
	}
}

func TestReleaseStagingPinsEveryPlatformAtTheMappedVersion(t *testing.T) {
	node, sh := requirePosixNPM(t), requireSh(t)
	build := readRepo(t, "scripts/release-build.sh")
	if !strings.Contains(build, `sh scripts/npm-stage-release.sh "$version"`) || strings.Contains(build, "npm-stage.mjs") {
		t.Fatal("release-build.sh doesn't stage through scripts/npm-stage-release.sh alone")
	}
	if rc := readRepo(t, ".releaserc.json"); !strings.Contains(rc, "node scripts/npm-publish.mjs --dir dist/npm-sliccy --tag latest") {
		t.Fatal(".releaserc.json doesn't publish dist/npm-sliccy under latest")
	}
	for _, file := range []string{"scripts/release-build.sh", "scripts/npm-stage-release.sh", ".releaserc.json", "scripts/npm-publish.mjs", "scripts/npm-stage.mjs"} {
		if text := readRepo(t, file); strings.Contains(text, "7.0.0-next") || strings.Contains(text, "npm-next") {
			t.Errorf("%s still names 7.0.0-next or npm-next", file)
		}
	}
	from, out := t.TempDir(), t.TempDir()
	host := buildVersion(t, tagsCLI, t.TempDir())
	for _, d := range allPlatforms {
		asset := strings.TrimPrefix(d, "@ai-ecoverse/")
		if strings.Contains(asset, "windows") {
			asset += ".exe"
		}
		data := []byte("stub " + asset)
		if asset == assetName() {
			var err error
			if data, err = os.ReadFile(host); err != nil {
				t.Fatal(err)
			}
		}
		writeExe(t, filepath.Join(from, asset), data)
	}
	writeExe(t, filepath.Join(from, "slicc-wasip1-wasm.wasm"), []byte("\x00asm"))
	r := runBin(t, publishEnv(t), sh, "../../scripts/npm-stage-release.sh", tagsCLI, from, out)
	if r.code != 0 || !strings.Contains(r.stdout, "npm-stage-release: staged slicc 1.2.3 in "+out+"/npm and sliccy@7.2.3 in "+out+"/npm-sliccy") {
		t.Fatalf("npm-stage-release.sh: %+v", r)
	}
	var pkg struct {
		Name     string               `json:"name"`
		Version  string               `json:"version"`
		Optional map[string]string    `json:"optionalDependencies"`
		Repo     struct{ URL string } `json:"repository"`
	}
	data, err := os.ReadFile(filepath.Join(out, "npm-sliccy", "slicc", "package.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &pkg); err != nil {
		t.Fatal(err)
	}
	if pkg.Name != "sliccy" || pkg.Version != "7.2.3" || pkg.Repo.URL != sliccyRepo || len(pkg.Optional) != len(allPlatforms) {
		t.Fatalf("staged sliccy %+v", pkg)
	}
	for _, d := range allPlatforms {
		if pkg.Optional[d] != tagsCLI {
			t.Fatalf("staged sliccy pins %s at %q: %v", d, pkg.Optional[d], pkg.Optional)
		}
		var platform struct{ Name, Version string }
		data, err := os.ReadFile(filepath.Join(out, "npm", strings.TrimPrefix(d, "@ai-ecoverse/"), "package.json"))
		if err != nil || json.Unmarshal(data, &platform) != nil || platform.Name != d || platform.Version != tagsCLI {
			t.Fatalf("staged %s: %+v %v", d, platform, err)
		}
	}
	modules := filepath.Join(t.TempDir(), "node_modules")
	if err := os.CopyFS(filepath.Join(modules, "sliccy"), os.DirFS(filepath.Join(out, "npm-sliccy", "slicc"))); err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(filepath.Join(modules, "@ai-ecoverse", "slicc-"+target()), os.DirFS(filepath.Join(out, "npm", "slicc-"+target()))); err != nil {
		t.Fatal(err)
	}
	if r := runBin(t, isolatedEnv(t), node, filepath.Join(modules, "sliccy", "bin", "slicc.js"), "--version"); r.code != 0 || r.stdout != "slicc 1.2.3\n" {
		t.Fatalf("the staged sliccy runs: %+v", r)
	}
	f := newTagNPM(t, node)
	reg := newTagRegistry(t, map[string]string{"latest": "6.300.1", "next": "7.0.0-next.1.2.2"})
	r = publish(t, node, filepath.Join(out, "npm-sliccy"), tagEnv(t, f, reg), "--dry-run")
	if r.code != 0 || lastLine(r.stdout) != "npm-publish: PASS latest: checked 1 of 1 packages; latest and next would move to sliccy@7.2.3" {
		t.Fatalf("dry run of the staged sliccy: %+v", r)
	}
	r = publish(t, node, filepath.Join(out, "npm"), tagEnv(t, f, reg), "--dry-run")
	if r.code != 0 || lastLine(r.stdout) != "npm-publish: PASS latest: checked 8 of 8 packages" {
		t.Fatalf("dry run of the staged release packages: %+v", r)
	}
}

func TestReleaseRunsAnNPMThatCanMoveDistTags(t *testing.T) {
	var lock struct {
		Packages map[string]struct {
			Version string `json:"version"`
		} `json:"packages"`
	}
	if err := json.Unmarshal([]byte(readRepo(t, "package-lock.json")), &lock); err != nil {
		t.Fatal(err)
	}
	version := lock.Packages["node_modules/npm"].Version
	var major, minor, patch int
	if n, err := fmt.Sscanf(version, "%d.%d.%d", &major, &minor, &patch); err != nil || n != 3 || fmt.Sprintf("%d.%d.%d", major, minor, patch) != version {
		t.Fatalf("package-lock.json's node_modules/npm is %q, not a stable version", version)
	}
	if ok := major > 12 || (major == 12 && minor >= 2) || (major == 11 && minor >= 21); !ok {
		t.Errorf("the release job runs npm %s from package-lock.json, which can't move dist-tags through trusted publishing (11.21.0+ or 12.2.0+)", version)
	}
}

func TestSliccyGuardRefusesBeforeNPMOrTheRegistry(t *testing.T) {
	node := requirePosixNPM(t)
	mixed := pinned(tagsCLI)
	mixed["@ai-ecoverse/slicc-linux-arm64"] = "1.2.4"
	stray := pinned(tagsCLI)
	stray["left-pad"] = tagsCLI
	short := pinned(tagsCLI)
	delete(short, "@ai-ecoverse/slicc-darwin-amd64")
	cases := []struct {
		version string
		deps    map[string]string
		tag     string
		extra   map[string]any
		want    string
	}{
		{"7.2.3", pinned(tagsCLI), "next", nil, "refusing to publish sliccy with the tag next; it only goes to latest, and next follows it"},
		{"7.2.3", pinned(tagsCLI), "beta", nil, "refusing to publish sliccy with the tag beta; it only goes to latest"},
		{"7.2.3", pinned(tagsCLI), "six", nil, "refusing to publish sliccy with the tag six; it only goes to latest"},
		{"7.0.0-next.1.2.3", pinned(tagsCLI), "latest", nil, "refusing to publish sliccy@7.0.0-next.1.2.3; its version must be a release x.y.z, with no prerelease or build part"},
		{"7.2.3-rc.1", pinned(tagsCLI), "latest", nil, "refusing to publish sliccy@7.2.3-rc.1; its version must be a release x.y.z"},
		{"7.2.3+build.1", pinned(tagsCLI), "latest", nil, "refusing to publish sliccy@7.2.3+build.1; its version must be a release x.y.z"},
		{"07.2.3", pinned(tagsCLI), "latest", nil, "refusing to publish sliccy@07.2.3; its version must be a release x.y.z"},
		{"7.2", pinned("1.2"), "latest", nil, "refusing to publish sliccy@7.2; its version must be a release x.y.z"},
		{"6.2.3", pinned("0.2.3"), "latest", nil, "refusing to publish sliccy@6.2.3; its major must be 7 or more, since the majors below are SLICC six"},
		{"7.2.4", pinned(tagsCLI), "latest", nil, "refusing to publish sliccy@7.2.4; its platform packages pin slicc 1.2.3, which is sliccy@7.2.3 (slicc's major + 6, the same minor and patch)"},
		{"8.2.3", pinned(tagsCLI), "latest", nil, "refusing to publish sliccy@8.2.3; its platform packages pin slicc 1.2.3, which is sliccy@7.2.3"},
		{"7.3.3", pinned(tagsCLI), "latest", nil, "refusing to publish sliccy@7.3.3; its platform packages pin slicc 1.2.3, which is sliccy@7.2.3"},
		{"7.2.3", pinned("1.2.3-test"), "latest", nil, "refusing to publish sliccy@7.2.3; its platform packages pin 1.2.3-test: 1.2.3-test is not a release version x.y.z"},
		{"7.2.3", pinned("^1.2.3"), "latest", nil, "refusing to publish sliccy@7.2.3; its platform packages pin ^1.2.3: ^1.2.3 is not a release version x.y.z"},
		{"7.2.3", mixed, "latest", nil, "refusing to publish sliccy@7.2.3; its platform packages pin different versions: 1.2.3, 1.2.4"},
		{"7.2.3", nil, "latest", nil, "refusing to publish sliccy@7.2.3; it doesn't pin @ai-ecoverse/slicc-darwin-amd64, @ai-ecoverse/slicc-darwin-arm64"},
		{"7.2.3", map[string]string{"@ai-ecoverse/slicc-jerk": "^1.4.0"}, "latest", nil, "refusing to publish sliccy@7.2.3; it doesn't pin"},
		{"7.2.3", short, "latest", nil, "refusing to publish sliccy@7.2.3; it doesn't pin @ai-ecoverse/slicc-darwin-amd64; it must pin all 6 platform packages"},
		{"7.2.3", stray, "latest", nil, "refusing to publish sliccy@7.2.3; left-pad is not a platform package"},
		{"7.2.3", short, "latest", map[string]any{"dependencies": map[string]string{"@ai-ecoverse/slicc-darwin-amd64": "1.2.2"}}, "refusing to publish sliccy@7.2.3; it sets dependencies; it may only have optionalDependencies on the platform packages"},
		{"7.2.3", pinned(tagsCLI), "latest", map[string]any{"peerDependencies": map[string]string{}}, "refusing to publish sliccy@7.2.3; it sets peerDependencies"},
		{"7.2.3", pinned(tagsCLI), "latest", map[string]any{"bundleDependencies": []string{}}, "refusing to publish sliccy@7.2.3; it sets bundleDependencies"},
		{"7.2.3", pinned(tagsCLI), "latest", map[string]any{"tag": "next"}, "refusing to publish sliccy@7.2.3; its package.json sets tag, which would override how it is published"},
		{"7.2.3", pinned(tagsCLI), "latest", map[string]any{"publishConfig": map[string]string{"provenance": "false"}}, "refusing to publish sliccy@7.2.3; its package.json sets publishConfig"},
		{"7.0.0-rc.1", pinned(tagsCLI), "latest", map[string]any{"name": " sliccy"}, `refusing to publish " sliccy"; npm-publish.mjs only publishes @ai-ecoverse/slicc, @ai-ecoverse/wasi-slicc, sliccy,`},
		{"6.0.0", pinned(tagsCLI), "latest", map[string]any{"name": "SLICCY"}, `refusing to publish "SLICCY"; npm-publish.mjs only publishes`},
		{"1.2.3", nil, "latest", map[string]any{"name": "@ai-ecoverse/slicc-linux-amd64 "}, `refusing to publish "@ai-ecoverse/slicc-linux-amd64 "`},
	}
	for _, c := range cases {
		for _, dry := range []bool{true, false} {
			f := newTagNPM(t, node)
			reg := newTagRegistry(t, map[string]string{"latest": "6.300.1", "next": "7.0.0-next.1.2.2"})
			dir := sliccyDir(t, c.version, c.deps)
			if c.extra != nil {
				pkg := map[string]any{}
				data, _ := os.ReadFile(filepath.Join(dir, "slicc", "package.json"))
				_ = json.Unmarshal(data, &pkg)
				for k, v := range c.extra {
					pkg[k] = v
				}
				data, _ = json.Marshal(pkg)
				if err := os.WriteFile(filepath.Join(dir, "slicc", "package.json"), data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			args := []string{"--tag", c.tag}
			if dry {
				args = append(args, "--dry-run")
			}
			r := publish(t, node, dir, tagEnv(t, f, reg), args...)
			if r.code != 1 || !strings.Contains(r.stderr, "npm-publish: "+c.want) || strings.Contains(r.stdout, "npm-publish: PASS") || strings.Contains(r.stdout, "PARTIAL") {
				t.Errorf("sliccy@%s --tag %s %v (dry run %v): %+v", c.version, c.tag, c.extra, dry, r)
				continue
			}
			if calls := f.calls(t); len(calls) != 0 {
				t.Errorf("sliccy@%s --tag %s %v (dry run %v) ran npm %q", c.version, c.tag, c.extra, dry, calls)
			}
			if n := reg.total(); n != 0 {
				t.Errorf("sliccy@%s --tag %s %v (dry run %v) sent the registry %d requests", c.version, c.tag, c.extra, dry, n)
			}
		}
	}
}

func TestSliccyPublishesUnderLatestAndMovesNext(t *testing.T) {
	node := requirePosixNPM(t)
	f := newTagNPM(t, node)
	reg := newTagRegistry(t, map[string]string{"latest": "6.300.1", "next": "7.0.0-next.1.2.2", "six": "6.300.1"})
	dir := sliccyDir(t, "7.2.3", pinned(tagsCLI))
	r := publish(t, node, dir, tagEnv(t, f, reg), "--tag", "latest")
	if r.code != 0 || lastLine(r.stdout) != "npm-publish: PASS latest: published 1, 0 already published of 1 packages"+bothOnV {
		t.Fatalf("publish: %+v", r)
	}
	for _, want := range []string{"moved sliccy@next from 7.0.0-next.1.2.2 to 7.2.3", "sliccy@7.2.3 on the registry pins this release's platform packages and has provenance"} {
		if !strings.Contains(r.stdout, want) {
			t.Fatalf("missing %q: %+v", want, r)
		}
	}
	want := "publish " + filepath.Join(dir, "slicc") + " --access public --tag latest --provenance"
	if got := f.ran(t, "publish"); len(got) != 1 || got[0] != want {
		t.Fatalf("publishes %q, want [%q]", got, want)
	}
	if got := f.ran(t, "dist-tag"); len(got) != 1 || got[0] != "dist-tag add sliccy@7.2.3 next" {
		t.Fatalf("dist-tag calls %q", got)
	}
	tags, _, _ := reg.snapshot()
	if tags["latest"] != "7.2.3" || tags["next"] != "7.2.3" || tags["six"] != "6.300.1" || len(tags) != 3 {
		t.Fatalf("dist-tags after the release: %v", tags)
	}
	calls := f.calls(t)
	if len(calls) < 2 || calls[0][0] != "--version" || strings.Join(calls[1], " ") != "config get dry-run" {
		t.Fatalf("npm's version and dry-run config weren't checked first: %q", calls)
	}
}

func TestSliccyWaitsForAStaleLatestInsteadOfRewritingIt(t *testing.T) {
	node := requirePosixNPM(t)
	f := newTagNPM(t, node)
	reg := newTagRegistry(t, map[string]string{"latest": "6.300.1", "next": "7.0.0-next.1.2.2"})
	reg.with(func(s *npmState) {
		s.onPublish = func() {
			s.with(func(s *npmState) {
				s.staleTags = map[string]string{"latest": "6.300.1", "next": "7.0.0-next.1.2.2"}
				s.staleReads = 2
			})
		}
	})
	r := publish(t, node, sliccyDir(t, "7.2.3", pinned(tagsCLI)), tagEnv(t, f, reg), "--tag", "latest")
	if r.code != 0 || lastLine(r.stdout) != "npm-publish: PASS latest: published 1, 0 already published of 1 packages"+bothOnV {
		t.Fatalf("a registry that shows the old latest for two reads: %+v", r)
	}
	if got := f.ran(t, "dist-tag"); len(got) != 1 || got[0] != "dist-tag add sliccy@7.2.3 next" {
		t.Fatalf("dist-tag calls %q", got)
	}
}

func TestSliccyRerunRepairsBothTagsOfAVerifiedRelease(t *testing.T) {
	node := requirePosixNPM(t)
	for _, c := range []struct {
		name  string
		tags  map[string]string
		moves []string
	}{
		{"next behind", map[string]string{"latest": "7.2.3", "next": "7.0.0-next.1.2.3"}, []string{"dist-tag add sliccy@7.2.3 next"}},
		{"both behind", map[string]string{"latest": "7.2.0", "next": "7.2.0"}, []string{"dist-tag add sliccy@7.2.3 latest", "dist-tag add sliccy@7.2.3 next"}},
		{"in place", map[string]string{"latest": "7.2.3", "next": "7.2.3"}, nil},
	} {
		f := newTagNPM(t, node)
		reg := newTagRegistry(t, c.tags)
		reg.publishDoc(sliccyDoc(tagsCLI, true))
		r := publish(t, node, sliccyDir(t, "7.2.3", pinned(tagsCLI)), tagEnv(t, f, reg), "--tag", "latest")
		if r.code != 0 || lastLine(r.stdout) != "npm-publish: PASS latest: published 0, 1 already published of 1 packages"+bothOnV || !strings.Contains(r.stdout, "sliccy@7.2.3 is already published") {
			t.Errorf("%s: %+v", c.name, r)
			continue
		}
		if got := f.writes(t); strings.Join(got, "|") != strings.Join(c.moves, "|") {
			t.Errorf("%s: wrote %q, want %q", c.name, got, c.moves)
		}
		if tags, _, _ := reg.snapshot(); tags["latest"] != "7.2.3" || tags["next"] != "7.2.3" {
			t.Errorf("%s: dist-tags %v", c.name, tags)
		}
	}
}

func TestSliccyRerunRefusesAnUnverifiedRelease(t *testing.T) {
	node := requirePosixNPM(t)
	wrongPins := sliccyDoc("1.2.2", true)
	otherRepo := sliccyDoc(tagsCLI, true)
	otherRepo["repository"] = map[string]any{"url": "git+https://github.com/someone/else.git"}
	withDeps := sliccyDoc(tagsCLI, true)
	withDeps["dependencies"] = map[string]any{"left-pad": "1.0.0"}
	for _, c := range []struct {
		name string
		doc  map[string]any
		want string
	}{
		{"no provenance", sliccyDoc(tagsCLI, false), "it has no provenance attestation"},
		{"other pins", wrongPins, "its platform pins are"},
		{"other repository", otherRepo, "its repository is git+https://github.com/someone/else.git"},
		{"dependencies", withDeps, "it has dependencies"},
	} {
		f := newTagNPM(t, node)
		reg := newTagRegistry(t, map[string]string{"latest": "7.2.0", "next": "7.2.0"})
		reg.publishDoc(c.doc)
		r := publish(t, node, sliccyDir(t, "7.2.3", pinned(tagsCLI)), tagEnv(t, f, reg), "--tag", "latest")
		want := "npm-publish: refusing to move sliccy's dist-tags: sliccy@7.2.3 on the registry is not this release's artifact; " + c.want
		if r.code != 1 || !strings.Contains(r.stderr, want) {
			t.Errorf("%s: %+v", c.name, r)
		}
		if got := f.writes(t); len(got) != 0 {
			t.Errorf("%s: wrote %q", c.name, got)
		}
	}

	f := newTagNPM(t, node)
	reg := newTagRegistry(t, map[string]string{"latest": "6.300.1", "next": "7.0.0-next.1.2.2"}, func(s *npmState) { s.noProof = true })
	r := publish(t, node, sliccyDir(t, "7.2.3", pinned(tagsCLI)), tagEnv(t, f, reg), "--tag", "latest")
	if r.code != 1 || !strings.Contains(r.stderr, "sliccy@7.2.3 on the registry is not this release's artifact; it has no provenance attestation") {
		t.Fatalf("a fresh publish without provenance: %+v", r)
	}
	if got := f.ran(t, "dist-tag"); len(got) != 0 {
		t.Fatalf("moved %q after a publish without provenance", got)
	}
}

func TestSliccyOlderReleaseMovesNothing(t *testing.T) {
	node := requirePosixNPM(t)
	for _, c := range []struct {
		name          string
		local, remote []string
		tags          map[string]string
		status        int
		published     bool
	}{
		{"newer local tag, stale registry", []string{"v1.2.3", "v1.4.0"}, []string{"v1.2.3", "v1.4.0"}, map[string]string{"latest": "7.2.0", "next": "7.2.0"}, 0, false},
		{"newer local tag, registry 404", []string{"v1.2.3", "v1.4.0"}, []string{"v1.2.3", "v1.4.0"}, nil, http.StatusNotFound, false},
		{"newer remote tag only", []string{"v1.2.3"}, []string{"v1.2.3", "v1.3.0"}, map[string]string{"latest": "7.2.0", "next": "7.2.0"}, 0, true},
		{"newer tag, already published", []string{"v1.2.3", "v1.2.10"}, []string{"v1.2.3", "v1.2.10"}, map[string]string{"latest": "7.2.3", "next": "7.0.0-next.1.2.3"}, 0, true},
	} {
		f := newTagNPM(t, node)
		reg := newTagRegistry(t, c.tags, func(s *npmState) { s.tagStatus = c.status })
		if c.published {
			reg.publishDoc(sliccyDoc(tagsCLI, true))
		}
		repo := newReleaseRepo(t, c.local, c.remote)
		r := publish(t, node, sliccyDir(t, "7.2.3", pinned(tagsCLI)), tagEnv(t, f, reg, "GITHUB_ACTIONS=true", "SLICC_RELEASE_REPO="+repo.local), "--tag", "latest")
		newest := strings.TrimPrefix(c.local[len(c.local)-1], "v")
		if len(c.remote) > len(c.local) {
			newest = strings.TrimPrefix(c.remote[len(c.remote)-1], "v")
		}
		warn := "npm-publish: WARN latest: sliccy@7.2.3 not published or promoted; slicc-cli's newest release is v" + newest
		if r.code != 0 || !strings.Contains(r.stdout, warn) || !strings.Contains(r.stderr, warn) || !strings.HasPrefix(lastLine(r.stdout), "npm-publish: PARTIAL latest: published 0, 0 already published, skipped sliccy@7.2.3 of 1 packages") || !strings.Contains(r.stdout, "::warning title=sliccy@latest not published::") {
			t.Errorf("%s: %+v", c.name, r)
		}
		if got := f.writes(t); len(got) != 0 {
			t.Errorf("%s: wrote %q", c.name, got)
		}
		if _, _, reads := reg.snapshot(); reads != 0 {
			t.Errorf("%s: read the dist-tags %d times", c.name, reads)
		}
	}
}

func TestSliccyNeedsItsReleaseTag(t *testing.T) {
	node := requirePosixNPM(t)
	dir := sliccyDir(t, "7.2.3", pinned(tagsCLI))
	for name, c := range map[string]struct {
		repo, want string
	}{
		"missing tag": {newReleaseRepo(t, []string{"v1.2.2"}, []string{"v1.2.2"}).local, "npm-publish: slicc-cli has no release tag v1.2.3, the slicc version sliccy@7.2.3 runs; refusing to move sliccy's dist-tags"},
		"no git repo": {t.TempDir(), "npm-publish: can't list slicc-cli's release tags (git tag --list v*:"},
		"no origin":   {newReleaseRepo(t, []string{"v1.2.3"}, nil).origin, "npm-publish: can't list slicc-cli's release tags (git ls-remote --tags --refs origin refs/tags/v*:"},
	} {
		f := newTagNPM(t, node)
		reg := newTagRegistry(t, map[string]string{"latest": "6.300.1", "next": "7.0.0-next.1.2.2"})
		r := publish(t, node, dir, tagEnv(t, f, reg, "SLICC_RELEASE_REPO="+c.repo), "--tag", "latest")
		if r.code != 1 || !strings.Contains(r.stderr, c.want) {
			t.Errorf("%s: %+v", name, r)
		}
		if got := f.writes(t); len(got) != 0 {
			t.Errorf("%s: wrote %q", name, got)
		}
	}
}

func TestSliccyStopsWhenANewerReleaseAppearsMidRun(t *testing.T) {
	node := requirePosixNPM(t)
	repo := newReleaseRepo(t, []string{"v1.2.3"}, []string{"v1.2.3"})
	f := newTagNPM(t, node)
	reg := newTagRegistry(t, map[string]string{"latest": "6.300.1", "next": "7.0.0-next.1.2.2"})
	obj := filepath.Join(t.TempDir(), "release")
	if err := os.WriteFile(obj, []byte("v1.3.0"), 0o600); err != nil {
		t.Fatal(err)
	}
	sha := runGit(t, repo.origin, "hash-object", "-w", obj)
	tagged := make(chan error, 1)
	reg.with(func(s *npmState) {
		s.onPublish = func() {
			cmd := exec.Command("git", "-C", repo.origin, "tag", "v1.3.0", sha)
			cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull)
			tagged <- cmd.Run()
		}
	})
	r := publish(t, node, sliccyDir(t, "7.2.3", pinned(tagsCLI)), tagEnv(t, f, reg, "SLICC_RELEASE_REPO="+repo.local), "--tag", "latest")
	if r.code != 4 || !strings.Contains(r.stderr, "npm-publish: FAIL slicc-cli's release v1.3.0 appeared while sliccy@7.2.3 (slicc 1.2.3) was being released; nothing more was moved") {
		t.Fatalf("a release tag that appears after the publish: %+v", r)
	}
	if err := <-tagged; err != nil {
		t.Fatal(err)
	}
	if got := f.ran(t, "dist-tag"); len(got) != 0 {
		t.Fatalf("moved %q", got)
	}
}

func TestSliccyFailsClosedOnUnexpectedTags(t *testing.T) {
	node := requirePosixNPM(t)
	dir := sliccyDir(t, "7.2.3", pinned(tagsCLI))
	for _, c := range []struct {
		name      string
		tags      map[string]string
		status    int
		body      string
		published bool
		code      int
		want      string
	}{
		{"404", nil, http.StatusNotFound, "", false, 1, "npm-publish: can't read the dist-tags of sliccy from the registry (HTTP 404); refusing to go on without them"},
		{"500", nil, http.StatusInternalServerError, "", false, 1, "npm-publish: can't read the dist-tags of sliccy from the registry (HTTP 500)"},
		{"array", nil, 0, `["7.2.3"]`, false, 1, "npm-publish: can't read the dist-tags of sliccy from the registry (the answer is not a JSON object)"},
		{"no next", map[string]string{"latest": "6.300.1"}, 0, "", false, 1, "npm-publish: sliccy@next on the registry is missing, not a version; refusing to go on"},
		{"no latest", map[string]string{"next": "7.0.0-next.1.2.2"}, 0, "", false, 1, "npm-publish: sliccy@latest on the registry is missing, not a version"},
		{"bad latest", nil, 0, `{"latest":"banana","next":"7.2.0"}`, false, 1, `npm-publish: sliccy@latest on the registry is "banana", not a version`},
		{"numeric next", nil, 0, `{"latest":"7.2.0","next":7}`, false, 1, `npm-publish: sliccy@next on the registry is 7, not a version`},
		{"newer latest", map[string]string{"latest": "7.4.0", "next": "7.4.0"}, 0, "", false, 4, "npm-publish: FAIL sliccy@latest on the registry is 7.4.0, newer than 7.2.3, the mapping of slicc-cli's newest release tag; something outside this release wrote it. Nothing was moved"},
		{"newer next, published", map[string]string{"latest": "7.2.3", "next": "7.4.0"}, 0, "", true, 4, "npm-publish: FAIL sliccy@next on the registry is 7.4.0, newer than 7.2.3"},
		{"newer next major", map[string]string{"latest": "7.2.0", "next": "8.0.0"}, 0, "", false, 4, "npm-publish: FAIL sliccy@next on the registry is 8.0.0, newer than 7.2.3"},
	} {
		f := newTagNPM(t, node)
		reg := newTagRegistry(t, c.tags, func(s *npmState) { s.tagStatus, s.tagBody = c.status, c.body })
		if c.published {
			reg.publishDoc(sliccyDoc(tagsCLI, true))
		}
		before, _, _ := reg.snapshot()
		r := publish(t, node, dir, tagEnv(t, f, reg, "GITHUB_ACTIONS=true"), "--tag", "latest")
		if r.code != c.code || !strings.Contains(r.stderr, c.want) || strings.Contains(r.stdout, "npm-publish: PASS") {
			t.Errorf("%s: %+v", c.name, r)
		}
		if c.code == 4 && !strings.Contains(r.stdout, "::error title=sliccy@") {
			t.Errorf("%s: no error annotation: %+v", c.name, r)
		}
		if got := f.writes(t); len(got) != 0 {
			t.Errorf("%s: wrote %q", c.name, got)
		}
		if after, _, _ := reg.snapshot(); fmt.Sprint(after) != fmt.Sprint(before) {
			t.Errorf("%s: dist-tags went from %v to %v", c.name, before, after)
		}
	}
}

func TestSliccyFailedTagMoveIsALoudFailure(t *testing.T) {
	node := requirePosixNPM(t)
	f := newTagNPM(t, node)
	reg := newTagRegistry(t, map[string]string{"latest": "6.300.1", "next": "7.0.0-next.1.2.2"}, func(s *npmState) { s.denyTags = true })
	dir := sliccyDir(t, "7.2.3", pinned(tagsCLI))
	r := publish(t, node, dir, tagEnv(t, f, reg, "GITHUB_ACTIONS=true"), "--tag", "latest")
	want := "npm-publish: FAIL sliccy@7.2.3 is on npm, but npm dist-tag add sliccy@7.2.3 next failed 3 times; last observed latest 7.2.3, next 7.0.0-next.1.2.2. " +
		`If npm says the trusted publisher can't manage dist-tags, turn on "Allow npm dist-tag" for sliccy's trusted publisher (ai-ecoverse/slicc-cli, ci.yml) in the package's settings on npmjs.com. ` +
		"The next release moves both tags. To repair by hand, first check npm dist-tag ls sliccy and that v1.2.3 is still slicc-cli's newest release, then run npm dist-tag add sliccy@7.2.3 next for each tag that is behind"
	if r.code != 4 || !strings.Contains(r.stderr, want) || !strings.Contains(r.stderr, "this trusted publisher can't manage dist-tags") {
		t.Fatalf("a refused tag move: %+v", r)
	}
	if !strings.Contains(r.stdout, "::error title=sliccy@next not moved::") {
		t.Fatalf("missing the error annotation: %+v", r)
	}
	if out := r.stdout + r.stderr; strings.Contains(out, "npm-publish: PASS") || strings.Contains(out, "PARTIAL") {
		t.Fatalf("a refused tag move printed a verdict: %+v", r)
	}
	tags, moves, reads := reg.snapshot()
	if tags["latest"] != "7.2.3" || tags["next"] != "7.0.0-next.1.2.2" || len(moves) != 3 {
		t.Fatalf("dist-tags %v after moves %q", tags, moves)
	}
	if reads < 5 {
		t.Fatalf("read the dist-tags %d times, want a read before the publish, after it and before each of the 3 attempts", reads)
	}

	f.reset(t)
	sh := requireSh(t)
	cmd := exec.Command(sh, "scripts/verdict.sh", "npm-publish", node, "scripts/npm-publish.mjs", "--dir", dir, "--tag", "latest")
	cmd.Dir = "../.."
	cmd.Env = tagEnv(t, f, reg)
	out, err := cmd.CombinedOutput()
	exit, ok := err.(*exec.ExitError)
	if !ok || exit.ExitCode() != 4 || !strings.Contains(string(out), "verdict: npm-publish failed (exit 4)") || !strings.Contains(string(out), "sliccy@7.2.3 is already published") {
		t.Fatalf("verdict.sh on a rerun whose tag move fails: %v\n%s", err, out)
	}
	if got := f.ran(t, "publish"); len(got) != 0 {
		t.Fatalf("the rerun published %q again", got)
	}

	f.reset(t)
	reg.with(func(s *npmState) { s.denyTags = false })
	r = publish(t, node, dir, tagEnv(t, f, reg), "--tag", "latest")
	if r.code != 0 || lastLine(r.stdout) != "npm-publish: PASS latest: published 0, 1 already published of 1 packages"+bothOnV {
		t.Fatalf("a rerun once the permission is on: %+v", r)
	}
	if tags, _, _ := reg.snapshot(); tags["next"] != "7.2.3" {
		t.Fatalf("dist-tags %v", tags)
	}
}

func TestSliccyTagThatNeverShowsFailsAfterTheWait(t *testing.T) {
	node := requirePosixNPM(t)
	f := newTagNPM(t, node)
	reg := newTagRegistry(t, map[string]string{"latest": "6.300.1", "next": "7.0.0-next.1.2.2"}, func(s *npmState) { s.dropMoves = true })
	start := time.Now()
	r := publish(t, node, sliccyDir(t, "7.2.3", pinned(tagsCLI)), tagEnv(t, f, reg), "--tag", "latest")
	if r.code != 4 || !strings.Contains(r.stderr, "npm-publish: FAIL sliccy@7.2.3 is on npm, but the registry still doesn't show sliccy@next on 7.2.3 after 3 s; last observed latest 7.2.3, next 7.0.0-next.1.2.2") {
		t.Fatalf("a tag move the registry never shows: %+v", r)
	}
	if elapsed := time.Since(start); elapsed < 3*time.Second || elapsed > 30*time.Second {
		t.Fatalf("gave up after %v with SLICC_TAG_WAIT_SECONDS=3", elapsed)
	}
}

func TestNPMPublishRefusesAnNPMThatCantMoveDistTags(t *testing.T) {
	node := requirePosixNPM(t)
	dirs := map[string]string{
		"sliccy": sliccyDir(t, "7.2.3", pinned(tagsCLI)),
		"latest": writePackages(t, map[string]map[string]any{"linux": {"name": "@ai-ecoverse/slicc-linux-amd64", "version": tagsCLI}}),
	}
	for _, version := range []string{"11.5.1", "11.20.9", "12.0.0", "12.1.9", "10.9.3", "12.2.0-rc.0", "11.21.0-pre.1", "12.2", "v12.2.3", "not a version", "fail"} {
		for name, dir := range dirs {
			f := newTagNPM(t, node)
			reg := newTagRegistry(t, map[string]string{"latest": "6.300.1", "next": "7.0.0-next.1.2.2"})
			r := publish(t, node, dir, tagEnv(t, f, reg, "FAKE_NPM_VERSION="+version), "--tag", "latest")
			if r.code != 1 || !strings.Contains(r.stderr, "can't move dist-tags through trusted publishing, which needs a stable npm 11.21.0 or newer in 11.x, or 12.2.0 or newer; nothing was published.") {
				t.Errorf("npm %s, %s: %+v", version, name, r)
			}
			if calls := f.calls(t); len(calls) != 1 || calls[0][0] != "--version" {
				t.Errorf("npm %s, %s: ran npm %q", version, name, calls)
			}
			if n := reg.total(); n != 0 {
				t.Errorf("npm %s, %s: sent the registry %d requests", version, name, n)
			}
		}
	}
	for _, version := range []string{"11.21.0", "11.22.1", "12.2.0", "12.2.3", "13.0.0"} {
		f := newTagNPM(t, node)
		reg := newTagRegistry(t, map[string]string{"latest": "6.300.1", "next": "7.0.0-next.1.2.2"})
		r := publish(t, node, dirs["sliccy"], tagEnv(t, f, reg, "FAKE_NPM_VERSION="+version), "--tag", "latest")
		if r.code != 0 || lastLine(r.stdout) != "npm-publish: PASS latest: published 1, 0 already published of 1 packages"+bothOnV {
			t.Errorf("npm %s: %+v", version, r)
		}
	}
}

func TestNPMPublishRefusesNPMsOwnDryRunConfig(t *testing.T) {
	node := requirePosixNPM(t)
	dirs := map[string]string{
		"sliccy": sliccyDir(t, "7.2.3", pinned(tagsCLI)),
		"latest": writePackages(t, map[string]map[string]any{"linux": {"name": "@ai-ecoverse/slicc-linux-amd64", "version": tagsCLI}}),
	}
	for name, dir := range dirs {
		f := newTagNPM(t, node)
		reg := newTagRegistry(t, map[string]string{"latest": "7.2.0", "next": "7.2.0"})
		reg.publishDoc(sliccyDoc(tagsCLI, true))
		r := publish(t, node, dir, tagEnv(t, f, reg, "npm_config_dry_run=true"), "--tag", "latest")
		if r.code != 1 || !strings.Contains(r.stderr, "npm-publish: npm's dry-run config is true, but npm-publish.mjs wasn't given --dry-run; refusing, since npm dist-tag ignores that config and would write") {
			t.Errorf("%s: %+v", name, r)
		}
		if calls := f.calls(t); len(calls) != 2 || strings.Join(calls[1], " ") != "config get dry-run" {
			t.Errorf("%s: ran npm %q", name, calls)
		}
		if n := reg.total(); n != 0 {
			t.Errorf("%s: sent the registry %d requests", name, n)
		}
	}
	f := newTagNPM(t, node)
	reg := newTagRegistry(t, map[string]string{"latest": "7.2.0", "next": "7.2.0"})
	r := publish(t, node, dirs["sliccy"], tagEnv(t, f, reg, "npm_config_dry_run=true"), "--tag", "latest", "--dry-run")
	if r.code != 0 || len(f.writes(t)) != 0 || reg.total() != 0 {
		t.Fatalf("npm's dry-run config with --dry-run: %+v", r)
	}
}

func TestSliccyLatePlatformPackagesLeaveLatestAndNext(t *testing.T) {
	node := requirePosixNPM(t)
	f := newTagNPM(t, node)
	reg := newTagRegistry(t, map[string]string{"latest": "6.300.1", "next": "7.0.0-next.1.2.2"})
	repo := newReleaseRepo(t, []string{"v1.2.3", "v1.3.0"}, []string{"v1.2.3", "v1.3.0"})
	r := publish(t, node, sliccyDir(t, "7.3.0", pinned("1.3.0")), tagEnv(t, f, reg, "GITHUB_ACTIONS=true", "SLICC_RELEASE_REPO="+repo.local), "--tag", "latest")
	if r.code != 0 || !strings.HasPrefix(lastLine(r.stdout), "npm-publish: PARTIAL latest: published 0, 0 already published, skipped sliccy@7.3.0 of 1 packages; registry wait ") {
		t.Fatalf("late platform packages: %+v", r)
	}
	if !strings.Contains(r.stdout, "sliccy@latest and sliccy@next stay where they are until the next release.") {
		t.Fatalf("the annotation doesn't name both tags: %+v", r)
	}
	if got := f.writes(t); len(got) != 0 {
		t.Fatalf("wrote %q", got)
	}
	if tags, _, reads := reg.snapshot(); tags["latest"] != "6.300.1" || tags["next"] != "7.0.0-next.1.2.2" || reads != 0 {
		t.Fatalf("dist-tags %v, read %d times", tags, reads)
	}
}

func TestSliccyDryRunMovesNoTag(t *testing.T) {
	node := requirePosixNPM(t)
	f := newTagNPM(t, node)
	reg := newTagRegistry(t, map[string]string{"latest": "7.9.0", "next": "7.9.0"})
	dir := sliccyDir(t, "7.2.3", pinned(tagsCLI))
	r := publish(t, node, dir, tagEnv(t, f, reg, "FAKE_NPM_VERSION=11.5.1", "SLICC_RELEASE_REPO="+t.TempDir()), "--tag", "latest", "--dry-run")
	if r.code != 0 || lastLine(r.stdout) != "npm-publish: PASS latest: checked 1 of 1 packages; latest and next would move to sliccy@7.2.3" {
		t.Fatalf("dry run: %+v", r)
	}
	if got := f.ran(t, "publish"); len(got) != 1 || got[0] != "publish "+filepath.Join(dir, "slicc")+" --access public --tag latest --dry-run" {
		t.Fatalf("dry run publishes %q", got)
	}
	if got := f.writes(t); len(got) != 0 {
		t.Fatalf("dry run wrote %q", got)
	}
	if n := reg.total(); n != 0 {
		t.Fatalf("dry run sent the registry %d requests", n)
	}
}
