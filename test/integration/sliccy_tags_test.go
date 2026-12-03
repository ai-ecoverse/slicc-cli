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
	sliccyRepo = "git+https://github.com/ai-ecoverse/slicc-cli.git"
	bothOnV    = "; latest and next on sliccy@7.2.3"
)

var (
	sliccyLeg = []string{"--leg", "sliccy", "--cli", tagsCLI}
	sliccLeg  = []string{"--leg", "slicc", "--cli", tagsCLI}
)

type npmState struct {
	mu         sync.Mutex
	tags       map[string]string
	docs       map[string]map[string]any
	tagStatus  int
	tagBody    string
	docStatus  int
	denyTags   bool
	dropMoves  bool
	staleTags  map[string]string
	staleReads int
	onPublish  func()
	tagReads   int
	tagMoves   []string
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

func (s *npmState) publishDoc(name, version string) {
	s.with(func(s *npmState) { s.docs[name+"@"+version] = map[string]any{"name": name, "version": version} })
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
			Pkg map[string]any
			Tag string
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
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
		if s.docStatus != 0 {
			http.Error(w, "unavailable", s.docStatus)
			return true
		}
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
      console.error('npm error TLOG_CREATE_ENTRY_ERROR');
      process.exit(1);
    }
    const pkg = JSON.parse(readFileSync(join(args[1], 'package.json'), 'utf8'));
    if (args.includes('--dry-run')) return console.error('+ ' + pkg.name + '@' + pkg.version + ' (dry-run)');
    const res = await post('/-/fake/publish', { pkg, tag: args[args.indexOf('--tag') + 1] });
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

func gitEnv() []string {
	return append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=release", "GIT_AUTHOR_EMAIL=release@example.test", "GIT_AUTHOR_DATE=2000-01-01T00:00:00Z",
		"GIT_COMMITTER_NAME=release", "GIT_COMMITTER_EMAIL=release@example.test", "GIT_COMMITTER_DATE=2000-01-01T00:00:00Z")
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = gitEnv()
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
	runGit(t, r.local, "update-ref", "HEAD", commitFor(t, r.local, "v"+tagsCLI))
	r.tag(t, r.local, local...)
	r.tag(t, r.origin, remote...)
	return r
}

func commitFor(t *testing.T, dir, message string) string {
	t.Helper()
	return runGit(t, dir, "commit-tree", runGit(t, dir, "mktree"), "-m", message)
}

func (r releaseRepo) tag(t *testing.T, dir string, specs ...string) {
	t.Helper()
	for _, spec := range specs {
		name, message, _ := strings.Cut(spec, "=")
		if message == "" {
			message = name
		}
		runGit(t, dir, "tag", name, commitFor(t, dir, message))
	}
}

func defaultRepo(t *testing.T) string {
	t.Helper()
	return newReleaseRepo(t, nil, []string{"v" + tagsCLI}).local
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
		"SLICC_TAG_WAIT_SECONDS=15",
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

func sliccLegDir(t *testing.T) string {
	t.Helper()
	version := tagsCLI
	pkgs := map[string]map[string]any{
		"slicc": {"name": "@ai-ecoverse/slicc", "version": version, "optionalDependencies": map[string]string{}},
		"wasi":  {"name": "@ai-ecoverse/wasi-slicc", "version": version},
	}
	for _, d := range allPlatforms {
		pkgs[strings.TrimPrefix(d, "@ai-ecoverse/")] = map[string]any{"name": d, "version": version}
		pkgs["slicc"]["optionalDependencies"].(map[string]string)[d] = version
	}
	return writePackages(t, pkgs)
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

func publishSliccy(t *testing.T, node, dir string, env []string, args ...string) result {
	t.Helper()
	return publish(t, node, dir, env, append(append([]string{}, sliccyLeg...), args...)...)
}

const manualRepair = "Nothing more is moved automatically. Before any manual change, read npm dist-tag ls sliccy and git ls-remote --tags origin again. If latest or next is newer than 7.2.3, or either can't be read for certain, move nothing and investigate. If v1.2.3 isn't origin's newest release tag, or sliccy@7.2.3 isn't on npm, leave the tags to the next release. Only once sliccy@7.2.3's provenance names ai-ecoverse/slicc-cli at the commit of origin's v1.2.3, run npm dist-tag add sliccy@7.2.3 <tag> for each tag that is older than 7.2.3 or absent from a successful read, and for no other"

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

func stageRelease(t *testing.T, out string) {
	t.Helper()
	from := t.TempDir()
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
	r := runBin(t, publishEnv(t), requireSh(t), "../../scripts/npm-stage-release.sh", tagsCLI, from, out)
	if r.code != 0 || !strings.Contains(r.stdout, "npm-stage-release: staged slicc 1.2.3 in "+out+"/npm and sliccy@7.2.3 in "+out+"/npm-sliccy") {
		t.Fatalf("npm-stage-release.sh: %+v", r)
	}
}

func TestReleaseStagesAndRunsTheConfiguredPublish(t *testing.T) {
	node, sh := requirePosixNPM(t), requireSh(t)
	build := readRepo(t, "scripts/release-build.sh")
	if !strings.Contains(build, `sh scripts/npm-stage-release.sh "$version"`) || strings.Contains(build, "npm-stage.mjs") {
		t.Fatal("release-build.sh doesn't stage through scripts/npm-stage-release.sh alone")
	}
	for _, file := range []string{"scripts/release-build.sh", "scripts/npm-stage-release.sh", ".releaserc.json", "scripts/npm-publish.mjs", "scripts/npm-stage.mjs"} {
		if text := readRepo(t, file); strings.Contains(text, "7.0.0-next") || strings.Contains(text, "npm-next") {
			t.Errorf("%s still names 7.0.0-next or npm-next", file)
		}
	}
	work := t.TempDir()
	stageRelease(t, filepath.Join(work, "dist"))
	var pkg struct {
		Name     string               `json:"name"`
		Version  string               `json:"version"`
		Optional map[string]string    `json:"optionalDependencies"`
		Repo     struct{ URL string } `json:"repository"`
	}
	data, err := os.ReadFile(filepath.Join(work, "dist", "npm-sliccy", "slicc", "package.json"))
	if err != nil || json.Unmarshal(data, &pkg) != nil {
		t.Fatalf("staged sliccy: %v %s", err, data)
	}
	if pkg.Name != "sliccy" || pkg.Version != "7.2.3" || pkg.Repo.URL != sliccyRepo || len(pkg.Optional) != len(allPlatforms) {
		t.Fatalf("staged sliccy %+v", pkg)
	}
	for _, d := range allPlatforms {
		if pkg.Optional[d] != tagsCLI {
			t.Fatalf("staged sliccy pins %s at %q", d, pkg.Optional[d])
		}
	}
	modules := filepath.Join(t.TempDir(), "node_modules")
	if err := os.CopyFS(filepath.Join(modules, "sliccy"), os.DirFS(filepath.Join(work, "dist", "npm-sliccy", "slicc"))); err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(filepath.Join(modules, "@ai-ecoverse", "slicc-"+target()), os.DirFS(filepath.Join(work, "dist", "npm", "slicc-"+target()))); err != nil {
		t.Fatal(err)
	}
	if r := runBin(t, isolatedEnv(t), node, filepath.Join(modules, "sliccy", "bin", "slicc.js"), "--version"); r.code != 0 || r.stdout != "slicc 1.2.3\n" {
		t.Fatalf("the staged sliccy runs: %+v", r)
	}

	if err := os.MkdirAll(filepath.Join(work, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"verdict.sh", "npm-publish.mjs", "sliccy-version.mjs", "is-main.mjs"} {
		data, err := os.ReadFile(filepath.Join("..", "..", "scripts", file))
		if err != nil {
			t.Fatal(err)
		}
		writeExe(t, filepath.Join(work, "scripts", file), data)
	}
	var rc struct {
		Plugins []any `json:"plugins"`
	}
	if err := json.Unmarshal([]byte(readRepo(t, ".releaserc.json")), &rc); err != nil {
		t.Fatal(err)
	}
	var publishCmd string
	for _, p := range rc.Plugins {
		if list, ok := p.([]any); ok && len(list) == 2 {
			if opts, ok := list[1].(map[string]any); ok && opts["publishCmd"] != nil {
				publishCmd = fmt.Sprint(opts["publishCmd"])
			}
		}
	}
	if publishCmd == "" {
		t.Fatal(".releaserc.json has no publishCmd")
	}
	f := newFakeNPM(t, node)
	reg := newTagRegistry(t, map[string]string{"latest": "6.260.45", "next": "7.0.0-next.1.76.8", "six": "6.260.45"})
	cmd := exec.Command(sh, "-c", strings.ReplaceAll(publishCmd, "${nextRelease.version}", tagsCLI))
	cmd.Dir, cmd.Env = work, tagEnv(t, f, reg)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("publishCmd: %v\n%s", err, out)
	}
	for _, want := range []string{"npm-publish: PASS latest: published 8, 0 already published of 8 packages\n", "npm-publish: PASS latest: published 1, 0 already published of 1 packages" + bothOnV + "\n"} {
		if !strings.Contains(string(out), want) {
			t.Fatalf("publishCmd lacks %q:\n%s", want, out)
		}
	}
	publishes := f.ran(t, "publish")
	if len(publishes) != 9 {
		t.Fatalf("publishes %q", publishes)
	}
	for _, p := range publishes {
		if !strings.HasSuffix(p, " --access public --tag latest --provenance") {
			t.Fatalf("publish %q", p)
		}
	}
	if last := publishes[8]; last != "publish "+filepath.Join("dist", "npm-sliccy", "slicc")+" --access public --tag latest --provenance" {
		t.Fatalf("the last publish is %q, not the staged sliccy", last)
	}
	if got := f.ran(t, "dist-tag"); len(got) != 1 || got[0] != "dist-tag add sliccy@7.2.3 next" {
		t.Fatalf("dist-tag calls %q", got)
	}
	if tags, _, _ := reg.snapshot(); tags["latest"] != "7.2.3" || tags["next"] != "7.2.3" || tags["six"] != "6.260.45" {
		t.Fatalf("dist-tags after the release: %v", tags)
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
	type row struct {
		version string
		deps    map[string]string
		args    []string
		extra   map[string]any
		want    string
	}
	leg := func(tag string) []string { return append([]string{"--tag", tag}, sliccyLeg...) }
	cases := []row{
		{"7.2.3", pinned(tagsCLI), leg("next"), nil, "refusing to publish sliccy with the tag next; it only goes to latest, and next follows it"},
		{"7.2.3", pinned(tagsCLI), leg("beta"), nil, "refusing to publish sliccy with the tag beta; it only goes to latest"},
		{"7.2.3", pinned(tagsCLI), leg("six"), nil, "refusing to publish sliccy with the tag six; it only goes to latest"},
		{"7.2.3", pinned(tagsCLI), []string{}, nil, "--leg must be slicc or sliccy"},
		{"7.2.3", pinned(tagsCLI), []string{"--leg", "sliccy"}, nil, `--cli must be this release's slicc version, x.y.z, not ""`},
		{"7.2.3", pinned(tagsCLI), []string{"--leg", "sliccy", "--cli", "1.2.3-rc.1"}, nil, `--cli must be this release's slicc version, x.y.z, not "1.2.3-rc.1"`},
		{"7.0.0-next.1.2.3", pinned(tagsCLI), leg("latest"), nil, "refusing to publish sliccy@7.0.0-next.1.2.3; its version must be a release x.y.z, with no prerelease or build part"},
		{"7.2.3-rc.1", pinned(tagsCLI), leg("latest"), nil, "refusing to publish sliccy@7.2.3-rc.1; its version must be a release x.y.z"},
		{"7.2.3+build.1", pinned(tagsCLI), leg("latest"), nil, "refusing to publish sliccy@7.2.3+build.1; its version must be a release x.y.z"},
		{"6.2.3", pinned(tagsCLI), leg("latest"), nil, "refusing to publish sliccy@6.2.3; its major must be 7 or more, since the majors below are SLICC six"},
		{"7.2.4", pinned(tagsCLI), leg("latest"), nil, "refusing to publish sliccy@7.2.4; this release is slicc 1.2.3, which is sliccy@7.2.3 (slicc's major + 6, the same minor and patch)"},
		{"8.2.3", pinned(tagsCLI), leg("latest"), nil, "refusing to publish sliccy@8.2.3; this release is slicc 1.2.3, which is sliccy@7.2.3"},
		{"7.2.3", pinned("1.2.2"), leg("latest"), nil, "refusing to publish sliccy@7.2.3; its platform pins @ai-ecoverse/slicc-darwin-amd64@1.2.2"},
		{"7.2.3", mixed, leg("latest"), nil, "refusing to publish sliccy@7.2.3; its platform pins @ai-ecoverse/slicc-linux-arm64@1.2.4 aren't this release's slicc 1.2.3"},
		{"7.2.3", nil, leg("latest"), nil, "refusing to publish sliccy@7.2.3; it doesn't pin @ai-ecoverse/slicc-darwin-amd64, @ai-ecoverse/slicc-darwin-arm64"},
		{"7.2.3", short, leg("latest"), nil, "refusing to publish sliccy@7.2.3; it doesn't pin @ai-ecoverse/slicc-darwin-amd64; it must pin all 6 platform packages"},
		{"7.2.3", stray, leg("latest"), nil, "refusing to publish sliccy@7.2.3; left-pad is not a platform package"},
		{"7.2.3", short, leg("latest"), map[string]any{"dependencies": map[string]string{"@ai-ecoverse/slicc-darwin-amd64": "1.2.2"}}, "refusing to publish sliccy@7.2.3; it sets dependencies; it may only have optionalDependencies on the platform packages"},
		{"7.2.3", pinned(tagsCLI), leg("latest"), map[string]any{"peerDependencies": map[string]string{}}, "refusing to publish sliccy@7.2.3; it sets peerDependencies"},
		{"7.2.3", pinned(tagsCLI), leg("latest"), map[string]any{"tag": "next"}, "refusing to publish sliccy@7.2.3; its package.json sets tag, which would change how it is published"},
		{"7.2.3", pinned(tagsCLI), leg("latest"), map[string]any{"publishConfig": map[string]string{"provenance": "false"}}, "refusing to publish sliccy@7.2.3; its package.json sets publishConfig"},
		{"7.2.3", pinned(tagsCLI), leg("latest"), map[string]any{"scripts": map[string]string{"prepack": "true"}}, "refusing to publish sliccy@7.2.3; its package.json sets scripts"},
		{"7.2.3", pinned(tagsCLI), leg("latest"), map[string]any{"name": " sliccy"}, `the sliccy leg of slicc 1.2.3 is exactly sliccy@7.2.3, and it holds " sliccy"@7.2.3`},
		{"7.2.3", pinned(tagsCLI), leg("latest"), map[string]any{"name": "@ai-ecoverse/slicc"}, `the sliccy leg of slicc 1.2.3 is exactly sliccy@7.2.3, and it holds "@ai-ecoverse/slicc"@7.2.3`},
		{"1.2.3", pinned(tagsCLI), append([]string{"--tag", "latest"}, sliccLeg...), nil, `the slicc leg of slicc 1.2.3 is exactly @ai-ecoverse/slicc@1.2.3, @ai-ecoverse/wasi-slicc@1.2.3,`},
	}
	for _, c := range cases {
		for _, dry := range []bool{true, false} {
			f := newFakeNPM(t, node)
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
			args := append([]string{}, c.args...)
			if dry {
				args = append(args, "--dry-run")
			}
			r := publish(t, node, dir, tagEnv(t, f, reg), args...)
			if r.code == 0 || !strings.Contains(r.stderr, c.want) || strings.Contains(r.stdout, "npm-publish: PASS") || strings.Contains(r.stdout, "PARTIAL") {
				t.Errorf("sliccy@%s %v %v (dry run %v): %+v", c.version, c.args, c.extra, dry, r)
				continue
			}
			if calls := f.calls(t); len(calls) != 0 {
				t.Errorf("sliccy@%s %v %v (dry run %v) ran npm %q", c.version, c.args, c.extra, dry, calls)
			}
			if n := reg.total(); n != 0 {
				t.Errorf("sliccy@%s %v %v (dry run %v) sent the registry %d requests", c.version, c.args, c.extra, dry, n)
			}
		}
	}
}

func TestSliccLegMustBeTheExactReleaseSet(t *testing.T) {
	node := requirePosixNPM(t)
	full := sliccLegDir(t)
	missing := sliccLegDir(t)
	if err := os.RemoveAll(filepath.Join(missing, "wasi")); err != nil {
		t.Fatal(err)
	}
	extra := sliccLegDir(t)
	if err := os.CopyFS(filepath.Join(extra, "sliccy"), os.DirFS(filepath.Join(sliccyDir(t, "7.2.3", pinned(tagsCLI)), "slicc"))); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		dir  string
		args []string
		want string
	}{
		"missing wasi":   {missing, sliccLeg, "the slicc leg of slicc 1.2.3 is exactly"},
		"extra sliccy":   {extra, sliccLeg, "the slicc leg of slicc 1.2.3 is exactly"},
		"other version":  {full, []string{"--leg", "slicc", "--cli", "1.2.4"}, "@1.2.3; this release is slicc 1.2.4"},
		"as sliccy leg":  {full, sliccyLeg, "the sliccy leg of slicc 1.2.3 is exactly sliccy@7.2.3, and it holds"},
		"prerelease cli": {full, []string{"--leg", "slicc", "--cli", "1.2.3-rc.1"}, `--cli must be this release's slicc version, x.y.z, not "1.2.3-rc.1"`},
	} {
		f := newFakeNPM(t, node)
		reg := newTagRegistry(t, nil)
		r := publish(t, node, c.dir, tagEnv(t, f, reg), c.args...)
		if r.code == 0 || !strings.Contains(r.stderr, c.want) || len(f.calls(t)) != 0 || reg.total() != 0 {
			t.Errorf("%s: %+v", name, r)
		}
	}
	f := newFakeNPM(t, node)
	reg := newTagRegistry(t, nil)
	r := publish(t, node, full, tagEnv(t, f, reg), sliccLeg...)
	if r.code != 0 || lastLine(r.stdout) != "npm-publish: PASS latest: published 8, 0 already published of 8 packages" || len(f.writes(t)) != 8 {
		t.Fatalf("the full slicc leg: %+v", r)
	}
}

func TestSliccyPublishesUnderLatestAndMovesNext(t *testing.T) {
	node := requirePosixNPM(t)
	f := newFakeNPM(t, node)
	reg := newTagRegistry(t, map[string]string{"latest": "6.300.1", "next": "7.0.0-next.1.2.2", "six": "6.300.1"})
	dir := sliccyDir(t, "7.2.3", pinned(tagsCLI))
	r := publishSliccy(t, node, dir, tagEnv(t, f, reg))
	if r.code != 0 || lastLine(r.stdout) != "npm-publish: PASS latest: published 1, 0 already published of 1 packages"+bothOnV {
		t.Fatalf("publish: %+v", r)
	}
	want := []string{"publish " + filepath.Join(dir, "slicc") + " --access public --tag latest --provenance", "dist-tag add sliccy@7.2.3 next"}
	if got := f.writes(t); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("writes %q, want %q", got, want)
	}
	if tags, _, _ := reg.snapshot(); tags["latest"] != "7.2.3" || tags["next"] != "7.2.3" || tags["six"] != "6.300.1" || len(tags) != 3 {
		t.Fatalf("dist-tags after the release: %v", tags)
	}
	calls := f.calls(t)
	if len(calls) < 2 || calls[0][0] != "--version" || strings.Join(calls[1], " ") != "config get dry-run" {
		t.Fatalf("npm's version and dry-run config weren't checked first: %q", calls)
	}
	for _, call := range calls {
		if call[0] == "view" {
			t.Fatalf("the sliccy leg asked npm view instead of the registry: %q", call)
		}
	}
}

func TestSliccyWaitsForAStaleLatestInsteadOfRewritingIt(t *testing.T) {
	node := requirePosixNPM(t)
	f := newFakeNPM(t, node)
	reg := newTagRegistry(t, map[string]string{"latest": "6.300.1", "next": "7.0.0-next.1.2.2"})
	reg.with(func(s *npmState) {
		s.onPublish = func() {
			s.with(func(s *npmState) {
				s.staleTags = map[string]string{"latest": "6.300.1", "next": "7.0.0-next.1.2.2"}
				s.staleReads = 2
			})
		}
	})
	r := publishSliccy(t, node, sliccyDir(t, "7.2.3", pinned(tagsCLI)), tagEnv(t, f, reg))
	if r.code != 0 || lastLine(r.stdout) != "npm-publish: PASS latest: published 1, 0 already published of 1 packages"+bothOnV {
		t.Fatalf("a registry that shows the old latest for two reads: %+v", r)
	}
	if got := f.ran(t, "dist-tag"); len(got) != 1 || got[0] != "dist-tag add sliccy@7.2.3 next" {
		t.Fatalf("dist-tag calls %q", got)
	}
}

func TestSliccyNeverPromotesAVersionItDidNotPublish(t *testing.T) {
	node := requirePosixNPM(t)
	for _, c := range []struct {
		name string
		tags map[string]string
		code int
	}{
		{"in place", map[string]string{"latest": "7.2.3", "next": "7.2.3"}, 0},
		{"next behind", map[string]string{"latest": "7.2.3", "next": "7.0.0-next.1.2.3"}, 4},
		{"both behind", map[string]string{"latest": "7.2.0", "next": "7.2.0"}, 4},
		{"latest behind", map[string]string{"latest": "6.300.1", "next": "7.2.3"}, 4},
	} {
		f := newFakeNPM(t, node)
		reg := newTagRegistry(t, c.tags)
		reg.publishDoc("sliccy", "7.2.3")
		r := publishSliccy(t, node, sliccyDir(t, "7.2.3", pinned(tagsCLI)), tagEnv(t, f, reg, "GITHUB_ACTIONS=true"))
		if got := f.writes(t); len(got) != 0 {
			t.Errorf("%s: wrote %q", c.name, got)
		}
		if c.code == 0 {
			if r.code != 0 || lastLine(r.stdout) != "npm-publish: PASS latest: published 0, 1 already published of 1 packages"+bothOnV {
				t.Errorf("%s: %+v", c.name, r)
			}
			continue
		}
		want := fmt.Sprintf("npm-publish: FAIL sliccy@7.2.3 is already on npm, but its dist-tags aren't both on it; this script promotes only a version it publishes itself. This sliccy run wrote nothing to npm. Last observed dist-tags: latest %q, next %q. %s", c.tags["latest"], c.tags["next"], manualRepair)
		if r.code != 4 || !strings.Contains(r.stderr, want) || !strings.Contains(r.stdout, "::error title=sliccy not released::") {
			t.Errorf("%s: %+v\nwant %s", c.name, r, want)
		}
	}
}

func TestSliccyRefusesAnUncertainRegistryLookup(t *testing.T) {
	node := requirePosixNPM(t)
	f := newFakeNPM(t, node)
	reg := newTagRegistry(t, map[string]string{"latest": "6.300.1", "next": "7.0.0-next.1.2.2"}, func(s *npmState) { s.docStatus = http.StatusServiceUnavailable })
	start := time.Now()
	r := publishSliccy(t, node, sliccyDir(t, "7.2.3", pinned(tagsCLI)), tagEnv(t, f, reg, "SLICC_TAG_WAIT_SECONDS=3"))
	if r.code != 4 || !strings.Contains(r.stderr, "npm-publish: FAIL can't tell whether sliccy@7.2.3 is on the registry (HTTP 503). This sliccy run wrote nothing to npm.") {
		t.Fatalf("a 503 for the version: %+v", r)
	}
	if got := f.writes(t); len(got) != 0 {
		t.Fatalf("wrote %q", got)
	}
	if elapsed := time.Since(start); elapsed < 3*time.Second || elapsed > 15*time.Second {
		t.Fatalf("gave up after %v with a 3 s budget", elapsed)
	}
}

func TestSliccyOlderReleaseMovesNothing(t *testing.T) {
	node := requirePosixNPM(t)
	for _, c := range []struct {
		name          string
		local, remote []string
		newest        string
		tags          map[string]string
	}{
		{"newer origin tag", nil, []string{"v1.2.3", "v1.4.0"}, "1.4.0", map[string]string{"latest": "7.2.0", "next": "7.2.0"}},
		{"newer origin tag, registry stale", []string{"v1.2.3"}, []string{"v1.2.3", "v1.2.10"}, "1.2.10", map[string]string{"latest": "7.2.3", "next": "7.0.0-next.1.2.3"}},
	} {
		f := newFakeNPM(t, node)
		reg := newTagRegistry(t, c.tags)
		repo := newReleaseRepo(t, c.local, c.remote)
		r := publishSliccy(t, node, sliccyDir(t, "7.2.3", pinned(tagsCLI)), tagEnv(t, f, reg, "GITHUB_ACTIONS=true", "SLICC_RELEASE_REPO="+repo.local))
		warn := "npm-publish: WARN latest: sliccy@7.2.3 not published or promoted; origin's newest release tag is v" + c.newest + ", newer than v1.2.3"
		if r.code != 0 || !strings.Contains(r.stdout, warn) || !strings.Contains(r.stderr, warn) || lastLine(r.stdout) != "npm-publish: PARTIAL latest: published 0, 0 already published, skipped sliccy@7.2.3 of 1 packages" || !strings.Contains(r.stdout, "::warning title=sliccy@latest not published::") {
			t.Errorf("%s: %+v", c.name, r)
		}
		if got := f.writes(t); len(got) != 0 || reg.total() != 0 {
			t.Errorf("%s: wrote %q, %d registry requests", c.name, got, reg.total())
		}
	}
}

func TestSliccyTrustsOnlyOriginsReleaseTag(t *testing.T) {
	node := requirePosixNPM(t)
	dir := sliccyDir(t, "7.2.3", pinned(tagsCLI))
	for _, c := range []struct {
		name          string
		local, remote []string
		want          string
	}{
		{"local-only tag", []string{"v1.2.3"}, []string{"v1.2.2"}, "npm-publish: refusing to publish sliccy@7.2.3: origin has no release tag v1.2.3"},
		{"origin on another commit", nil, []string{"v1.2.3=elsewhere"}, "npm-publish: refusing to publish sliccy@7.2.3: origin's v1.2.3 is "},
		{"local tag disagrees", []string{"v1.2.3=elsewhere"}, []string{"v1.2.3"}, "npm-publish: refusing to publish sliccy@7.2.3: the local tag v1.2.3 is "},
	} {
		f := newFakeNPM(t, node)
		reg := newTagRegistry(t, map[string]string{"latest": "6.300.1", "next": "7.0.0-next.1.2.2"})
		repo := newReleaseRepo(t, c.local, c.remote)
		r := publishSliccy(t, node, dir, tagEnv(t, f, reg, "SLICC_RELEASE_REPO="+repo.local))
		if r.code != 1 || !strings.Contains(r.stderr, c.want) || len(f.writes(t)) != 0 || reg.total() != 0 {
			t.Errorf("%s: %+v", c.name, r)
		}
	}
	f := newFakeNPM(t, node)
	reg := newTagRegistry(t, map[string]string{"latest": "6.300.1", "next": "7.0.0-next.1.2.2"})
	repo := newReleaseRepo(t, []string{"v1.2.3", "v2.0.0"}, []string{"v1.2.3"})
	r := publishSliccy(t, node, dir, tagEnv(t, f, reg, "SLICC_RELEASE_REPO="+repo.local))
	if r.code != 0 || lastLine(r.stdout) != "npm-publish: PASS latest: published 1, 0 already published of 1 packages"+bothOnV {
		t.Fatalf("a newer local-only tag: %+v", r)
	}
	r = publishSliccy(t, node, dir, tagEnv(t, f, reg, "SLICC_RELEASE_REPO="+t.TempDir()))
	if r.code != 1 || !strings.Contains(r.stderr, "npm-publish: refusing to publish sliccy@7.2.3: can't list origin's release tags (") {
		t.Fatalf("no git repository: %+v", r)
	}
}

func TestSliccyStopsWhenANewerReleaseAppearsMidRun(t *testing.T) {
	node := requirePosixNPM(t)
	repo := newReleaseRepo(t, nil, []string{"v1.2.3"})
	sha := commitFor(t, repo.origin, "v1.3.0")
	f := newFakeNPM(t, node)
	reg := newTagRegistry(t, map[string]string{"latest": "6.300.1", "next": "7.0.0-next.1.2.2"})
	tagged := make(chan error, 1)
	reg.with(func(s *npmState) {
		s.onPublish = func() {
			cmd := exec.Command("git", "-C", repo.origin, "tag", "v1.3.0", sha)
			cmd.Env = gitEnv()
			tagged <- cmd.Run()
		}
	})
	r := publishSliccy(t, node, sliccyDir(t, "7.2.3", pinned(tagsCLI)), tagEnv(t, f, reg, "SLICC_RELEASE_REPO="+repo.local))
	want := "npm-publish: FAIL origin has the release tag v1.3.0, newer than v1.2.3. This sliccy run ran npm publish sliccy@7.2.3 --tag latest (exit 0). Last observed dist-tags: latest \"7.2.3\", next \"7.0.0-next.1.2.2\". " + manualRepair
	if r.code != 4 || !strings.Contains(r.stderr, want) {
		t.Fatalf("a release tag that appears after the publish: %+v\nwant %s", r, want)
	}
	if err := <-tagged; err != nil {
		t.Fatal(err)
	}
	if got := f.ran(t, "dist-tag"); len(got) != 0 {
		t.Fatalf("moved %q", got)
	}
}

func TestSliccyPublishIsNeverRetried(t *testing.T) {
	node := requirePosixNPM(t)
	f := newFakeNPM(t, node)
	reg := newTagRegistry(t, map[string]string{"latest": "6.300.1", "next": "7.0.0-next.1.2.2"})
	r := publishSliccy(t, node, sliccyDir(t, "7.2.3", pinned(tagsCLI)), tagEnv(t, f, reg, "FAKE_NPM_FAIL=slicc"))
	want := "npm-publish: FAIL npm publish sliccy@7.2.3 --tag latest failed, and isn't retried, since a retry could move latest after a newer release; whether it reached the registry is unknown. This sliccy run ran npm publish sliccy@7.2.3 --tag latest (exit 1). Last observed dist-tags: latest \"6.300.1\", next \"7.0.0-next.1.2.2\". "
	if r.code != 4 || !strings.Contains(r.stderr, want) {
		t.Fatalf("a failed publish: %+v", r)
	}
	if got := f.ran(t, "publish"); len(got) != 1 {
		t.Fatalf("publishes %q, want exactly one attempt", got)
	}
	if got := f.ran(t, "dist-tag"); len(got) != 0 {
		t.Fatalf("moved %q", got)
	}
	if strings.Contains(readRepo(t, "scripts/npm-publish.mjs"), "spawnSync('npm'") || !strings.Contains(readRepo(t, "scripts/npm-publish.mjs"), "process.env.REAL_NPM || 'npm'") {
		t.Fatal("npm-publish.mjs doesn't call the pipeline's REAL_NPM, so the pipeline's npm shim could retry the sliccy publish")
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
		want      string
	}{
		{"404", nil, http.StatusNotFound, "", false, "npm-publish: FAIL can't read sliccy's dist-tags from the registry (HTTP 404). This sliccy run wrote nothing to npm."},
		{"500", nil, http.StatusInternalServerError, "", false, "npm-publish: FAIL can't read sliccy's dist-tags from the registry (HTTP 500)."},
		{"array", nil, 0, `["7.2.3"]`, false, "npm-publish: FAIL can't read sliccy's dist-tags from the registry (the answer is not a JSON object)."},
		{"no next", map[string]string{"latest": "6.300.1"}, 0, "", false, "npm-publish: FAIL sliccy@next on the registry is missing, not a version."},
		{"no latest", map[string]string{"next": "7.0.0-next.1.2.2"}, 0, "", false, "npm-publish: FAIL sliccy@latest on the registry is missing, not a version."},
		{"bad latest", nil, 0, `{"latest":"banana","next":"7.2.0"}`, false, `npm-publish: FAIL sliccy@latest on the registry is "banana", not a version.`},
		{"numeric next", nil, 0, `{"latest":"7.2.0","next":7}`, false, `npm-publish: FAIL sliccy@next on the registry is 7, not a version.`},
		{"leading zero", nil, 0, `{"latest":"6.300.1","next":"7.0.0-next.01"}`, false, `npm-publish: FAIL sliccy@next on the registry is "7.0.0-next.01", not a version.`},
		{"newer latest", map[string]string{"latest": "7.4.0", "next": "7.4.0"}, 0, "", false, "npm-publish: FAIL sliccy@latest on the registry is 7.4.0, newer than 7.2.3. This sliccy run wrote nothing to npm. Last observed dist-tags: latest \"7.4.0\", next \"7.4.0\"."},
		{"newer next major", map[string]string{"latest": "7.2.0", "next": "8.0.0"}, 0, "", false, "npm-publish: FAIL sliccy@next on the registry is 8.0.0, newer than 7.2.3."},
		{"published, newer next", map[string]string{"latest": "7.2.3", "next": "8.0.0"}, 0, "", true, "npm-publish: FAIL sliccy@next on the registry is 8.0.0, newer than 7.2.3. This sliccy run wrote nothing to npm. Last observed dist-tags: latest \"7.2.3\", next \"8.0.0\". " + manualRepair},
	} {
		f := newFakeNPM(t, node)
		reg := newTagRegistry(t, c.tags, func(s *npmState) { s.tagStatus, s.tagBody = c.status, c.body })
		if c.published {
			reg.publishDoc("sliccy", "7.2.3")
		}
		before, _, _ := reg.snapshot()
		r := publishSliccy(t, node, dir, tagEnv(t, f, reg, "GITHUB_ACTIONS=true", "SLICC_TAG_WAIT_SECONDS=3"))
		if r.code != 4 || !strings.Contains(r.stderr, c.want) || !strings.Contains(r.stderr, manualRepair) || !strings.Contains(r.stdout, "::error title=sliccy not released::") {
			t.Errorf("%s: %+v", c.name, r)
		}
		if strings.Contains(r.stderr, "isn't on 7.2.3") {
			t.Errorf("%s: the repair text moves every tag that isn't on the version: %+v", c.name, r)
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
	f := newFakeNPM(t, node)
	reg := newTagRegistry(t, map[string]string{"latest": "6.300.1", "next": "7.0.0-next.1.2.2"}, func(s *npmState) { s.denyTags = true })
	dir := sliccyDir(t, "7.2.3", pinned(tagsCLI))
	r := publishSliccy(t, node, dir, tagEnv(t, f, reg, "GITHUB_ACTIONS=true", "SLICC_TAG_WAIT_SECONDS=30"))
	want := "npm-publish: FAIL npm dist-tag add sliccy@7.2.3 next failed 3 times. This sliccy run ran npm publish sliccy@7.2.3 --tag latest (exit 0), then npm dist-tag add sliccy@7.2.3 next (exit 1), then npm dist-tag add sliccy@7.2.3 next (exit 1), then npm dist-tag add sliccy@7.2.3 next (exit 1). " +
		"Last observed dist-tags: latest \"7.2.3\", next \"7.0.0-next.1.2.2\". " +
		`If npm says the trusted publisher can't manage dist-tags, turn on "Allow npm dist-tag" for sliccy's trusted publisher (ai-ecoverse/slicc-cli, ci.yml) in the package's settings on npmjs.com. ` + manualRepair
	if r.code != 4 || !strings.Contains(r.stderr, want) || !strings.Contains(r.stderr, "this trusted publisher can't manage dist-tags") || !strings.Contains(r.stdout, "::error title=sliccy not released::") {
		t.Fatalf("a refused tag move: %+v\nwant %s", r, want)
	}
	tags, moves, _ := reg.snapshot()
	if tags["latest"] != "7.2.3" || tags["next"] != "7.0.0-next.1.2.2" || len(moves) != 3 {
		t.Fatalf("dist-tags %v after moves %q", tags, moves)
	}

	f.reset(t)
	sh := requireSh(t)
	cmd := exec.Command(sh, append([]string{"scripts/verdict.sh", "npm-publish", node, "scripts/npm-publish.mjs", "--dir", dir, "--tag", "latest"}, sliccyLeg...)...)
	cmd.Dir = "../.."
	cmd.Env = tagEnv(t, f, reg)
	out, err := cmd.CombinedOutput()
	exit, ok := err.(*exec.ExitError)
	if !ok || exit.ExitCode() != 4 || !strings.Contains(string(out), "verdict: npm-publish failed (exit 4)") || !strings.Contains(string(out), "sliccy@7.2.3 is already on npm, but its dist-tags aren't both on it") {
		t.Fatalf("verdict.sh on a rerun after a failed tag move: %v\n%s", err, out)
	}
	if got := f.writes(t); len(got) != 0 {
		t.Fatalf("the rerun wrote %q", got)
	}
}

func TestSliccyTagThatNeverShowsFailsWithinTheBudget(t *testing.T) {
	node := requirePosixNPM(t)
	f := newFakeNPM(t, node)
	reg := newTagRegistry(t, map[string]string{"latest": "6.300.1", "next": "7.0.0-next.1.2.2"}, func(s *npmState) { s.dropMoves = true })
	start := time.Now()
	r := publishSliccy(t, node, sliccyDir(t, "7.2.3", pinned(tagsCLI)), tagEnv(t, f, reg, "SLICC_TAG_WAIT_SECONDS=3"))
	elapsed := time.Since(start)
	if r.code != 4 || !strings.Contains(r.stderr, "npm-publish: FAIL ") || !strings.Contains(r.stderr, "Last observed dist-tags: latest \"7.2.3\", next \"7.0.0-next.1.2.2\".") {
		t.Fatalf("a tag move the registry never shows: %+v", r)
	}
	if elapsed < 3*time.Second || elapsed > 12*time.Second {
		t.Fatalf("gave up after %v with a 3 s budget", elapsed)
	}
}

func TestNPMPublishRefusesAnNPMThatCantMoveDistTags(t *testing.T) {
	node := requirePosixNPM(t)
	legs := map[string]struct {
		dir  string
		args []string
	}{
		"sliccy": {sliccyDir(t, "7.2.3", pinned(tagsCLI)), sliccyLeg},
		"slicc":  {sliccLegDir(t), sliccLeg},
	}
	for _, version := range []string{"11.5.1", "11.20.9", "12.0.0", "12.1.9", "10.9.3", "12.2.0-rc.0", "11.21.0-pre.1", "12.2", "v12.2.3", "not a version", "fail"} {
		for name, leg := range legs {
			f := newFakeNPM(t, node)
			reg := newTagRegistry(t, map[string]string{"latest": "6.300.1", "next": "7.0.0-next.1.2.2"})
			r := publish(t, node, leg.dir, tagEnv(t, f, reg, "FAKE_NPM_VERSION="+version), leg.args...)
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
		f := newFakeNPM(t, node)
		reg := newTagRegistry(t, map[string]string{"latest": "6.300.1", "next": "7.0.0-next.1.2.2"})
		r := publishSliccy(t, node, legs["sliccy"].dir, tagEnv(t, f, reg, "FAKE_NPM_VERSION="+version))
		if r.code != 0 || lastLine(r.stdout) != "npm-publish: PASS latest: published 1, 0 already published of 1 packages"+bothOnV {
			t.Errorf("npm %s: %+v", version, r)
		}
	}
}

func TestNPMPublishRefusesNPMsOwnDryRunConfig(t *testing.T) {
	node := requirePosixNPM(t)
	legs := map[string]struct {
		dir  string
		args []string
	}{
		"sliccy": {sliccyDir(t, "7.2.3", pinned(tagsCLI)), sliccyLeg},
		"slicc":  {sliccLegDir(t), sliccLeg},
	}
	for name, leg := range legs {
		f := newFakeNPM(t, node)
		reg := newTagRegistry(t, map[string]string{"latest": "7.2.0", "next": "7.2.0"})
		r := publish(t, node, leg.dir, tagEnv(t, f, reg, "npm_config_dry_run=true"), leg.args...)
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
	f := newFakeNPM(t, node)
	reg := newTagRegistry(t, map[string]string{"latest": "7.2.0", "next": "7.2.0"})
	r := publishSliccy(t, node, legs["sliccy"].dir, tagEnv(t, f, reg, "npm_config_dry_run=true"), "--dry-run")
	if r.code != 0 || len(f.writes(t)) != 0 || reg.total() != 0 {
		t.Fatalf("npm's dry-run config with --dry-run: %+v", r)
	}
}

func TestSliccyLatePlatformPackagesLeaveLatestAndNext(t *testing.T) {
	node := requirePosixNPM(t)
	f := newFakeNPM(t, node)
	reg := newTagRegistry(t, map[string]string{"latest": "6.300.1", "next": "7.0.0-next.1.2.2"})
	repo := newReleaseRepo(t, nil, []string{"v1.2.3", "v1.3.0"})
	runGit(t, repo.local, "update-ref", "HEAD", commitFor(t, repo.local, "v1.3.0"))
	r := publish(t, node, sliccyDir(t, "7.3.0", pinned("1.3.0")), tagEnv(t, f, reg, "GITHUB_ACTIONS=true", "SLICC_RELEASE_REPO="+repo.local), "--leg", "sliccy", "--cli", "1.3.0")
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
	f := newFakeNPM(t, node)
	reg := newTagRegistry(t, map[string]string{"latest": "7.9.0", "next": "7.9.0"})
	dir := sliccyDir(t, "7.2.3", pinned(tagsCLI))
	r := publishSliccy(t, node, dir, tagEnv(t, f, reg, "FAKE_NPM_VERSION=11.5.1", "SLICC_RELEASE_REPO="+t.TempDir()), "--dry-run")
	if r.code != 0 || lastLine(r.stdout) != "npm-publish: PASS latest: checked 1 of 1 packages; latest and next would move to sliccy@7.2.3" {
		t.Fatalf("dry run: %+v", r)
	}
	if got := f.ran(t, "publish"); len(got) != 1 || got[0] != "publish "+filepath.Join(dir, "slicc")+" --access public --tag latest --dry-run" {
		t.Fatalf("dry run publishes %q", got)
	}
	if got := f.writes(t); len(got) != 0 || reg.total() != 0 {
		t.Fatalf("dry run wrote %q, %d registry requests", got, reg.total())
	}
}
