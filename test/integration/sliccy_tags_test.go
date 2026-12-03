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
)

const tagsCLI = "1.2.3"

type tagRegistry struct {
	*httptest.Server
	mu        sync.Mutex
	tags      map[string]string
	published map[string]bool
	tagStatus int
	tagBody   string
	denyTags  bool
	tagReads  int
	tagMoves  []string
}

func newTagRegistry(t *testing.T, tags map[string]string, published ...string) *tagRegistry {
	t.Helper()
	reg := &tagRegistry{tags: map[string]string{}, published: map[string]bool{}}
	for k, v := range tags {
		reg.tags[k] = v
	}
	for _, p := range published {
		reg.published[p] = true
	}
	for _, d := range allPlatforms {
		reg.published[d+"@"+tagsCLI] = true
	}
	reg.Server = httptest.NewServer(http.HandlerFunc(reg.serve))
	t.Cleanup(reg.Close)
	return reg
}

func (reg *tagRegistry) serve(w http.ResponseWriter, r *http.Request) {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	path := strings.TrimPrefix(r.URL.Path, "/")
	switch {
	case r.Method == http.MethodGet && path == "-/package/sliccy/dist-tags":
		reg.tagReads++
		if reg.tagStatus != 0 {
			http.Error(w, "unavailable", reg.tagStatus)
			return
		}
		if reg.tagBody != "" {
			_, _ = w.Write([]byte(reg.tagBody))
			return
		}
		_ = json.NewEncoder(w).Encode(reg.tags)
	case r.Method == http.MethodPost && path == "-/fake/publish":
		var body struct{ Name, Version, Tag string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		reg.published[body.Name+"@"+body.Version] = true
		if body.Name == "sliccy" {
			reg.tags[body.Tag] = body.Version
		}
	case r.Method == http.MethodPost && path == "-/fake/dist-tag":
		var body struct{ Spec, Tag string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		reg.tagMoves = append(reg.tagMoves, body.Spec+" "+body.Tag)
		if reg.denyTags {
			http.Error(w, "this trusted publisher can't manage dist-tags", http.StatusForbidden)
			return
		}
		reg.tags[body.Tag] = strings.TrimPrefix(body.Spec, "sliccy@")
	case r.Method == http.MethodGet:
		at := strings.LastIndex(path, "/")
		if at <= 0 || !reg.published[strings.ReplaceAll(path[:at], "%2f", "/")+"@"+path[at+1:]] {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"name": path[:at], "version": path[at+1:]})
	default:
		http.NotFound(w, r)
	}
}

func (reg *tagRegistry) snapshot() (map[string]string, []string, int) {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	tags := map[string]string{}
	for k, v := range reg.tags {
		tags[k] = v
	}
	return tags, append([]string(nil), reg.tagMoves...), reg.tagReads
}

const tagNPM = `
const { appendFileSync, readFileSync } = require('node:fs');
const { join } = require('node:path');
const args = process.argv.slice(2);
appendFileSync(process.env.FAKE_NPM_LOG, JSON.stringify(args) + '\n');
const base = process.env.npm_config_registry.replace(/\/+$/, '');
const post = (path, body) => fetch(base + path, { method: 'POST', body: JSON.stringify(body) });
(async () => {
  if (args[0] === '--version') return console.log(process.env.FAKE_NPM_VERSION || '12.2.3');
  if (args[0] === 'view') {
    const [name, version] = [args[1].slice(0, args[1].lastIndexOf('@')), args[1].slice(args[1].lastIndexOf('@') + 1)];
    const res = await fetch(base + '/' + name.replace('/', '%2f') + '/' + version);
    if (!res.ok) process.exit(1);
    return console.log(version);
  }
  if (args[0] === 'publish') {
    const pkg = JSON.parse(readFileSync(join(args[1], 'package.json'), 'utf8'));
    const tag = args[args.indexOf('--tag') + 1];
    if (args.includes('--dry-run')) return console.error('+ ' + pkg.name + '@' + pkg.version + ' (dry-run)');
    await post('/-/fake/publish', { name: pkg.name, version: pkg.version, tag });
    return console.log('+ ' + pkg.name + '@' + pkg.version);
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
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "npm"), []byte("#!"+node+"\n"+tagNPM), 0o755); err != nil {
		t.Fatal(err)
	}
	return fakeNPM{dir: dir, log: filepath.Join(t.TempDir(), "calls")}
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
	return append(env, append([]string{
		"npm_config_registry=" + reg.URL + "/",
		"FAKE_NPM_LOG=" + f.log,
		"SLICC_REGISTRY_WAIT_SECONDS=0",
		"SLICC_REGISTRY_POLL_SECONDS=1",
	}, extra...)...)
}

func sliccyDir(t *testing.T, version string, deps map[string]string) string {
	t.Helper()
	pkg := map[string]any{"name": "sliccy", "version": version}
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

func TestReleaseStagesAndPublishesTheMappedSliccy(t *testing.T) {
	build := readRepo(t, "scripts/release-build.sh")
	for _, want := range []string{
		`sliccy="$(node scripts/sliccy-version.mjs "$version")"`,
		"--out dist/npm-sliccy",
		`--version "$sliccy" --deps-version "$version" --companions`,
	} {
		if !strings.Contains(build, want) {
			t.Errorf("release-build.sh lacks %s", want)
		}
	}
	rc := readRepo(t, ".releaserc.json")
	if !strings.Contains(rc, "node scripts/npm-publish.mjs --dir dist/npm-sliccy --tag latest") {
		t.Error(".releaserc.json doesn't publish dist/npm-sliccy under latest")
	}
	for _, file := range []string{"scripts/release-build.sh", ".releaserc.json", "scripts/npm-publish.mjs", "scripts/npm-stage.mjs"} {
		if text := readRepo(t, file); strings.Contains(text, "7.0.0-next") || strings.Contains(text, "npm-next") {
			t.Errorf("%s still names 7.0.0-next or npm-next", file)
		}
	}
	node := requirePosixNPM(t)
	r := runBin(t, isolatedEnv(t), node, "../../scripts/sliccy-version.mjs", tagsCLI)
	if r.code != 0 {
		t.Fatalf("%+v", r)
	}
	mapped := strings.TrimSpace(r.stdout)
	staged := stage(t, node, binary, "--name", "sliccy", "--launcher-only", "--version", mapped, "--deps-version", tagsCLI)
	f := newTagNPM(t, node)
	reg := newTagRegistry(t, map[string]string{"latest": "6.300.1"})
	r = publish(t, node, staged, tagEnv(t, f, reg), "--tag", "latest", "--dry-run")
	if r.code != 0 || lastLine(r.stdout) != "npm-publish: PASS latest: checked 1 of 1 packages; next would move to sliccy@7.2.3" {
		t.Fatalf("the staged sliccy@%s: %+v", mapped, r)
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
	var major, minor int
	if _, err := fmt.Sscanf(version, "%d.%d.", &major, &minor); err != nil {
		t.Fatalf("package-lock.json's node_modules/npm is %q: %v", version, err)
	}
	if ok := major > 12 || (major == 12 && minor >= 2) || (major == 11 && minor >= 21); !ok {
		t.Errorf("the release job runs npm %s from package-lock.json, which can't move dist-tags through trusted publishing (11.21.0+ or 12.2.0+)", version)
	}
	if !strings.Contains(readRepo(t, "scripts/npm-publish.mjs"), "major > 12 || (major === 12 && minor >= 2) || (major === 11 && minor >= 21)") {
		t.Error("npm-publish.mjs doesn't hold npm to 11.21.0+ or 12.2.0+")
	}
}

func TestSliccyGuardRefusesBeforeNPMOrTheRegistry(t *testing.T) {
	node := requirePosixNPM(t)
	mixed := pinned(tagsCLI)
	mixed["@ai-ecoverse/slicc-linux-arm64"] = "1.2.4"
	stray := pinned(tagsCLI)
	stray["left-pad"] = tagsCLI
	cases := []struct {
		version string
		deps    map[string]string
		tag     string
		want    string
	}{
		{"7.2.3", pinned(tagsCLI), "next", "refusing to publish sliccy with the tag next; it only goes to latest, and next follows it"},
		{"7.2.3", pinned(tagsCLI), "beta", "refusing to publish sliccy with the tag beta; it only goes to latest"},
		{"7.2.3", pinned(tagsCLI), "six", "refusing to publish sliccy with the tag six; it only goes to latest"},
		{"7.0.0-next.1.2.3", pinned(tagsCLI), "latest", "refusing to publish sliccy@7.0.0-next.1.2.3; its version must be a release x.y.z, with no prerelease or build part"},
		{"7.2.3-rc.1", pinned(tagsCLI), "latest", "refusing to publish sliccy@7.2.3-rc.1; its version must be a release x.y.z"},
		{"7.2.3+build.1", pinned(tagsCLI), "latest", "refusing to publish sliccy@7.2.3+build.1; its version must be a release x.y.z"},
		{"07.2.3", pinned(tagsCLI), "latest", "refusing to publish sliccy@07.2.3; its version must be a release x.y.z"},
		{"7.2", pinned("1.2"), "latest", "refusing to publish sliccy@7.2; its version must be a release x.y.z"},
		{"6.2.3", pinned("0.2.3"), "latest", "refusing to publish sliccy@6.2.3; its major must be 7 or more, since the majors below are SLICC six"},
		{"7.2.4", pinned(tagsCLI), "latest", "refusing to publish sliccy@7.2.4; its platform packages pin slicc 1.2.3, which is sliccy@7.2.3 (slicc's major + 6, the same minor and patch)"},
		{"8.2.3", pinned(tagsCLI), "latest", "refusing to publish sliccy@8.2.3; its platform packages pin slicc 1.2.3, which is sliccy@7.2.3"},
		{"7.3.3", pinned(tagsCLI), "latest", "refusing to publish sliccy@7.3.3; its platform packages pin slicc 1.2.3, which is sliccy@7.2.3"},
		{"7.2.3", pinned("1.2.3-test"), "latest", "refusing to publish sliccy@7.2.3; its platform packages pin 1.2.3-test: 1.2.3-test is not a release version x.y.z"},
		{"7.2.3", pinned("^1.2.3"), "latest", "refusing to publish sliccy@7.2.3; its platform packages pin ^1.2.3: ^1.2.3 is not a release version x.y.z"},
		{"7.2.3", mixed, "latest", "refusing to publish sliccy@7.2.3; its platform packages pin different versions: 1.2.3, 1.2.4"},
		{"7.2.3", nil, "latest", "refusing to publish sliccy@7.2.3; it pins no platform package, so it names no slicc version"},
		{"7.2.3", map[string]string{"@ai-ecoverse/slicc-jerk": "^1.4.0"}, "latest", "refusing to publish sliccy@7.2.3; it pins no platform package"},
		{"7.2.3", stray, "latest", "refusing to publish sliccy@7.2.3; left-pad is not a platform package"},
	}
	for _, c := range cases {
		for _, dry := range []bool{true, false} {
			f := newTagNPM(t, node)
			reg := newTagRegistry(t, map[string]string{"latest": "6.300.1"})
			args := []string{"--tag", c.tag}
			if dry {
				args = append(args, "--dry-run")
			}
			r := publish(t, node, sliccyDir(t, c.version, c.deps), tagEnv(t, f, reg), args...)
			if r.code != 1 || !strings.Contains(r.stderr, "npm-publish: "+c.want) || strings.Contains(r.stdout, "npm-publish: PASS") || strings.Contains(r.stdout, "PARTIAL") {
				t.Errorf("sliccy@%s --tag %s (dry run %v): %+v", c.version, c.tag, dry, r)
				continue
			}
			if calls := f.calls(t); len(calls) != 0 {
				t.Errorf("sliccy@%s --tag %s (dry run %v) ran npm %q", c.version, c.tag, dry, calls)
			}
			if _, _, reads := reg.snapshot(); reads != 0 {
				t.Errorf("sliccy@%s --tag %s (dry run %v) read the dist-tags", c.version, c.tag, dry)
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
	if r.code != 0 || lastLine(r.stdout) != "npm-publish: PASS latest: published 1, 0 already published of 1 packages; next moved to sliccy@7.2.3" {
		t.Fatalf("publish: %+v", r)
	}
	if !strings.Contains(r.stdout, "moved sliccy@next from 7.0.0-next.1.2.2 to 7.2.3") {
		t.Fatalf("no tag move line: %+v", r)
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
	if len(calls) == 0 || calls[0][0] != "--version" {
		t.Fatalf("npm's version wasn't checked first: %q", calls)
	}
}

func TestSliccyRerunFinishesAMissingNextMove(t *testing.T) {
	node := requirePosixNPM(t)
	f := newTagNPM(t, node)
	reg := newTagRegistry(t, map[string]string{"latest": "7.2.3", "next": "7.0.0-next.1.2.3"}, "sliccy@7.2.3")
	dir := sliccyDir(t, "7.2.3", pinned(tagsCLI))
	r := publish(t, node, dir, tagEnv(t, f, reg), "--tag", "latest")
	if r.code != 0 || lastLine(r.stdout) != "npm-publish: PASS latest: published 0, 1 already published of 1 packages; next moved to sliccy@7.2.3" || !strings.Contains(r.stdout, "sliccy@7.2.3 is already published") {
		t.Fatalf("rerun: %+v", r)
	}
	if got := f.ran(t, "publish"); len(got) != 0 {
		t.Fatalf("a rerun published %q again", got)
	}
	if tags, moves, _ := reg.snapshot(); tags["next"] != "7.2.3" || tags["latest"] != "7.2.3" || len(moves) != 1 {
		t.Fatalf("dist-tags %v after moves %q", tags, moves)
	}

	f.reset(t)
	r = publish(t, node, dir, tagEnv(t, f, reg), "--tag", "latest")
	if r.code != 0 || lastLine(r.stdout) != "npm-publish: PASS latest: published 0, 1 already published of 1 packages; next already sliccy@7.2.3" {
		t.Fatalf("second rerun: %+v", r)
	}
	if got := append(f.ran(t, "publish"), f.ran(t, "dist-tag")...); len(got) != 0 {
		t.Fatalf("a rerun with next in place ran %q", got)
	}
}

func TestSliccyOlderRerunNeverMovesLatestOrNextBackwards(t *testing.T) {
	node := requirePosixNPM(t)
	dir := sliccyDir(t, "7.2.3", pinned(tagsCLI))
	for _, c := range []struct {
		name      string
		tags      map[string]string
		published []string
		code      int
		verdict   string
		warn      string
	}{
		{"unpublished", map[string]string{"latest": "7.3.0", "next": "7.3.0"}, nil, 0,
			"npm-publish: PARTIAL latest: published 0, 0 already published, skipped sliccy@7.2.3 of 1 packages",
			"npm-publish: WARN latest: sliccy@7.2.3 not published; sliccy@latest is already 7.3.0, a newer release"},
		{"unpublished, next behind", map[string]string{"latest": "7.3.0", "next": "7.0.0-next.1.2.3"}, nil, 0,
			"npm-publish: PARTIAL latest: published 0, 0 already published, skipped sliccy@7.2.3 of 1 packages",
			"npm-publish: WARN latest: sliccy@7.2.3 not published; sliccy@latest is already 7.3.0, a newer release"},
		{"published, next behind", map[string]string{"latest": "7.3.0", "next": "7.0.0-next.1.2.3"}, []string{"sliccy@7.2.3"}, 0,
			"npm-publish: PASS latest: published 0, 1 already published of 1 packages; next kept on 7.0.0-next.1.2.3", ""},
		{"published, next newer", map[string]string{"latest": "7.2.3", "next": "7.3.0"}, []string{"sliccy@7.2.3"}, 0,
			"npm-publish: PASS latest: published 0, 1 already published of 1 packages; next kept on 7.3.0", ""},
		{"published, next a newer major", map[string]string{"latest": "7.2.3", "next": "8.0.0"}, []string{"sliccy@7.2.3"}, 0,
			"npm-publish: PASS latest: published 0, 1 already published of 1 packages; next kept on 8.0.0", ""},
	} {
		f := newTagNPM(t, node)
		reg := newTagRegistry(t, c.tags, c.published...)
		r := publish(t, node, dir, tagEnv(t, f, reg, "GITHUB_ACTIONS=true"), "--tag", "latest")
		if r.code != c.code || lastLine(r.stdout) != c.verdict {
			t.Errorf("%s: %+v", c.name, r)
			continue
		}
		if c.warn != "" && (!strings.Contains(r.stdout, c.warn) || !strings.Contains(r.stderr, c.warn) || !strings.Contains(r.stdout, "::warning title=sliccy@latest not published::")) {
			t.Errorf("%s: missing %q and its annotation: %+v", c.name, c.warn, r)
		}
		if got := append(f.ran(t, "publish"), f.ran(t, "dist-tag")...); len(got) != 0 {
			t.Errorf("%s: ran %q", c.name, got)
		}
		tags, _, reads := reg.snapshot()
		for k, v := range c.tags {
			if tags[k] != v {
				t.Errorf("%s: %s moved from %s to %s", c.name, k, v, tags[k])
			}
		}
		if reads != 1 {
			t.Errorf("%s: read the dist-tags %d times, want 1", c.name, reads)
		}
	}
}

func TestSliccyFailedNextMoveIsALoudFailure(t *testing.T) {
	node := requirePosixNPM(t)
	f := newTagNPM(t, node)
	reg := newTagRegistry(t, map[string]string{"latest": "6.300.1", "next": "7.0.0-next.1.2.2"})
	reg.denyTags = true
	dir := sliccyDir(t, "7.2.3", pinned(tagsCLI))
	r := publish(t, node, dir, tagEnv(t, f, reg, "GITHUB_ACTIONS=true"), "--tag", "latest")
	want := "npm-publish: FAIL sliccy@7.2.3 is on npm, but npm dist-tag add sliccy@7.2.3 next failed 3 times, so sliccy@next is still 7.0.0-next.1.2.2. " +
		`If npm says the trusted publisher can't manage dist-tags, turn on "Allow npm dist-tag" for sliccy's trusted publisher (ai-ecoverse/slicc-cli, ci.yml) in the package's settings on npmjs.com. ` +
		"The next release moves next; until then a maintainer can run npm dist-tag add sliccy@7.2.3 next"
	if r.code != 4 || !strings.Contains(r.stderr, want) || !strings.Contains(r.stderr, "this trusted publisher can't manage dist-tags") {
		t.Fatalf("a refused tag move: %+v", r)
	}
	if !strings.Contains(r.stdout, "::error title=sliccy@next not moved::") {
		t.Fatalf("missing the error annotation: %+v", r)
	}
	if out := r.stdout + r.stderr; strings.Contains(out, "npm-publish: PASS") || strings.Contains(out, "PARTIAL") {
		t.Fatalf("a refused tag move printed a verdict: %+v", r)
	}
	tags, moves, _ := reg.snapshot()
	if tags["latest"] != "7.2.3" || tags["next"] != "7.0.0-next.1.2.2" || len(moves) != 3 {
		t.Fatalf("dist-tags %v after moves %q", tags, moves)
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
	reg.mu.Lock()
	reg.denyTags = false
	reg.mu.Unlock()
	r = publish(t, node, dir, tagEnv(t, f, reg), "--tag", "latest")
	if r.code != 0 || lastLine(r.stdout) != "npm-publish: PASS latest: published 0, 1 already published of 1 packages; next moved to sliccy@7.2.3" {
		t.Fatalf("a rerun once the permission is on: %+v", r)
	}
	if tags, _, _ := reg.snapshot(); tags["next"] != "7.2.3" {
		t.Fatalf("dist-tags %v", tags)
	}
}

func TestNPMPublishRefusesAnNPMThatCantMoveDistTags(t *testing.T) {
	node := requirePosixNPM(t)
	dirs := map[string]string{
		"sliccy": sliccyDir(t, "7.2.3", pinned(tagsCLI)),
		"latest": writePackages(t, map[string]map[string]any{"linux": {"name": "@ai-ecoverse/slicc-linux-amd64", "version": tagsCLI}}),
	}
	for _, version := range []string{"11.5.1", "11.20.9", "12.0.0", "12.1.9", "10.9.3", "not a version"} {
		for name, dir := range dirs {
			f := newTagNPM(t, node)
			reg := newTagRegistry(t, map[string]string{"latest": "6.300.1"})
			r := publish(t, node, dir, tagEnv(t, f, reg, "FAKE_NPM_VERSION="+version), "--tag", "latest")
			want := "npm-publish: npm " + version + " can't move dist-tags through trusted publishing, which needs npm 11.21.0 or newer in 11.x, or 12.2.0 or newer; nothing was published."
			if r.code != 1 || !strings.Contains(r.stderr, want) {
				t.Errorf("npm %s, %s: %+v", version, name, r)
			}
			if calls := f.calls(t); len(calls) != 1 || calls[0][0] != "--version" {
				t.Errorf("npm %s, %s: ran npm %q", version, name, calls)
			}
			if _, _, reads := reg.snapshot(); reads != 0 {
				t.Errorf("npm %s, %s: read the dist-tags", version, name)
			}
		}
	}
	for _, version := range []string{"11.21.0", "11.22.1", "12.2.0", "12.2.3", "13.0.0"} {
		f := newTagNPM(t, node)
		reg := newTagRegistry(t, map[string]string{"latest": "6.300.1"})
		r := publish(t, node, dirs["sliccy"], tagEnv(t, f, reg, "FAKE_NPM_VERSION="+version), "--tag", "latest")
		if r.code != 0 || lastLine(r.stdout) != "npm-publish: PASS latest: published 1, 0 already published of 1 packages; next moved to sliccy@7.2.3" {
			t.Errorf("npm %s: %+v", version, r)
		}
	}
}

func TestSliccyLatePlatformPackagesLeaveLatestAndNext(t *testing.T) {
	node := requirePosixNPM(t)
	f := newTagNPM(t, node)
	reg := newTagRegistry(t, map[string]string{"latest": "6.300.1", "next": "7.0.0-next.1.2.2"})
	r := publish(t, node, sliccyDir(t, "7.3.0", pinned("1.3.0")), tagEnv(t, f, reg, "GITHUB_ACTIONS=true"), "--tag", "latest")
	if r.code != 0 || !strings.HasPrefix(lastLine(r.stdout), "npm-publish: PARTIAL latest: published 0, 0 already published, skipped sliccy@7.3.0 of 1 packages; registry wait ") {
		t.Fatalf("late platform packages: %+v", r)
	}
	if !strings.Contains(r.stdout, "sliccy@latest and sliccy@next stay on their previous versions until the next release.") {
		t.Fatalf("the annotation doesn't name both tags: %+v", r)
	}
	if got := append(f.ran(t, "publish"), f.ran(t, "dist-tag")...); len(got) != 0 {
		t.Fatalf("ran %q", got)
	}
	if tags, _, reads := reg.snapshot(); tags["latest"] != "6.300.1" || tags["next"] != "7.0.0-next.1.2.2" || reads != 0 {
		t.Fatalf("dist-tags %v, read %d times", tags, reads)
	}
}

func TestSliccyNeedsReadableDistTags(t *testing.T) {
	node := requirePosixNPM(t)
	dir := sliccyDir(t, "7.2.3", pinned(tagsCLI))
	for _, c := range []struct {
		status int
		body   string
		want   string
	}{
		{http.StatusInternalServerError, "", "npm-publish: can't read the dist-tags of sliccy from the registry (HTTP 500); refusing to go on, since latest and next must never move backwards"},
		{0, `["7.2.3"]`, "npm-publish: can't read the dist-tags of sliccy from the registry (the answer is not a JSON object)"},
		{0, `{"latest":"banana"}`, `npm-publish: sliccy@latest on the registry is "banana", not a version; refusing to go on`},
		{0, `{"latest":7}`, `npm-publish: sliccy@latest on the registry is 7, not a version`},
	} {
		f := newTagNPM(t, node)
		reg := newTagRegistry(t, nil)
		reg.tagStatus, reg.tagBody = c.status, c.body
		r := publish(t, node, dir, tagEnv(t, f, reg), "--tag", "latest")
		if r.code != 1 || !strings.Contains(r.stderr, c.want) {
			t.Errorf("%d %s: %+v", c.status, c.body, r)
		}
		if got := append(f.ran(t, "publish"), f.ran(t, "dist-tag")...); len(got) != 0 {
			t.Errorf("%d %s: ran %q", c.status, c.body, got)
		}
	}

	f := newTagNPM(t, node)
	reg := newTagRegistry(t, nil)
	reg.tagStatus = http.StatusNotFound
	r := publish(t, node, dir, tagEnv(t, f, reg), "--tag", "latest")
	if r.code != 0 || lastLine(r.stdout) != "npm-publish: PASS latest: published 1, 0 already published of 1 packages; next moved to sliccy@7.2.3" {
		t.Fatalf("a package with no dist-tags yet: %+v", r)
	}
}

func TestSliccyDryRunMovesNoTag(t *testing.T) {
	node := requirePosixNPM(t)
	f := newTagNPM(t, node)
	reg := newTagRegistry(t, map[string]string{"latest": "7.9.0"})
	dir := sliccyDir(t, "7.2.3", pinned(tagsCLI))
	r := publish(t, node, dir, tagEnv(t, f, reg, "FAKE_NPM_VERSION=11.5.1"), "--tag", "latest", "--dry-run")
	if r.code != 0 || lastLine(r.stdout) != "npm-publish: PASS latest: checked 1 of 1 packages; next would move to sliccy@7.2.3" {
		t.Fatalf("dry run: %+v", r)
	}
	if got := f.ran(t, "publish"); len(got) != 1 || got[0] != "publish "+filepath.Join(dir, "slicc")+" --access public --tag latest --dry-run" {
		t.Fatalf("dry run publishes %q", got)
	}
	if got := f.ran(t, "dist-tag"); len(got) != 0 {
		t.Fatalf("dry run moved %q", got)
	}
	if tags, _, reads := reg.snapshot(); tags["latest"] != "7.9.0" || reads != 0 {
		t.Fatalf("dry run: dist-tags %v, read %d times", tags, reads)
	}
}
