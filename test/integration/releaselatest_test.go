package integration

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const fakeReleaseGH = `#!/usr/bin/env bash
set -u
echo "GH_TOKEN=${GH_TOKEN:-} $*" >>"$FAKE_GH/log"
case "$1 $2" in
  "release view")
    [ -f "$FAKE_GH/release.json" ] || { echo "release not found" >&2; exit 1; }
    echo 486033919 ;;
  "api repos/ai-ecoverse/slicc-cli/releases/486033919")
    cat "$FAKE_GH/release.json" ;;
  "api repos/ai-ecoverse/slicc-cli/releases/latest")
    [ -s "$FAKE_GH/latest" ] || exit 1
    cat "$FAKE_GH/latest" ;;
  "release download")
    dir=""
    patterns=()
    while [ $# -gt 0 ]; do
      case "$1" in
        --dir) dir="$2"; shift ;;
        --pattern) patterns+=("$2"); shift ;;
      esac
      shift
    done
    for p in "${patterns[@]}"; do
      [ -f "$FAKE_GH/assets/$p" ] || { echo "no assets match the file pattern" >&2; exit 1; }
      cp "$FAKE_GH/assets/$p" "$dir/$p"
    done ;;
  "release edit")
    for a in "$@"; do
      [ "$a" = --latest ] && echo "$3" >"$FAKE_GH/latest"
    done
    exit 0 ;;
  *) echo "unexpected gh $*" >&2; exit 1 ;;
esac
`

type fakeAsset struct {
	Name   string `json:"name"`
	State  string `json:"state"`
	Digest string `json:"digest"`
}

type fakeRelease struct {
	TagName string      `json:"tag_name"`
	Draft   bool        `json:"draft"`
	Assets  []fakeAsset `json:"assets"`
}

type releaseLatestRun struct {
	out    string
	err    error
	calls  []string
	latest string
}

func runReleaseLatest(t *testing.T, latest string, change func(dir string, rel *fakeRelease)) releaseLatestRun {
	t.Helper()
	fake := t.TempDir()
	bin := filepath.Join(fake, "bin")
	assets := filepath.Join(fake, "assets")
	for _, d := range []string{bin, assets} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(fakeReleaseGH), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"SHA256SUMS", "SHA256SUMS.sigstore.json"} {
		raw, err := os.ReadFile(filepath.Join("testdata", "releaselatest", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(assets, name), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var rel fakeRelease
	raw, err := os.ReadFile(filepath.Join("testdata", "releaselatest", "release.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &rel); err != nil {
		t.Fatal(err)
	}
	if !rel.Draft || rel.TagName != "v1.94.21" {
		t.Fatalf("the fixture is %s, draft %v; want the v1.94.21 draft", rel.TagName, rel.Draft)
	}
	write := true
	if change != nil {
		change(assets, &rel)
		write = rel.TagName != ""
	}
	if write {
		raw, _ = json.Marshal(rel)
		if err := os.WriteFile(filepath.Join(fake, "release.json"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(fake, "latest"), []byte(latest+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	script, err := filepath.Abs("../../scripts/release-latest.sh")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", script, "1.94.21")
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GH_TOKEN=") && !strings.HasPrefix(kv, "GITHUB_TOKEN=") && !strings.HasPrefix(kv, "PATH=") {
			env = append(env, kv)
		}
	}
	cmd.Env = append(env, "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "FAKE_GH="+fake, "SLICC_RELEASE_TOKEN=release-token", "RUNNER_TEMP="+t.TempDir())
	out, err := cmd.CombinedOutput()
	log, _ := os.ReadFile(filepath.Join(fake, "log"))
	now, _ := os.ReadFile(filepath.Join(fake, "latest"))
	run := releaseLatestRun{out: string(out), err: err, latest: strings.TrimSpace(string(now))}
	for _, line := range strings.Split(strings.TrimSpace(string(log)), "\n") {
		if line == "" {
			continue
		}
		token, call, _ := strings.Cut(line, " ")
		if token != "GH_TOKEN=release-token" {
			t.Errorf("gh %s ran with %s, want SLICC_RELEASE_TOKEN as GH_TOKEN", call, token)
		}
		run.calls = append(run.calls, call)
	}
	return run
}

func (r releaseLatestRun) edits() []string {
	var out []string
	for _, c := range r.calls {
		if strings.HasPrefix(c, "release edit ") {
			out = append(out, c)
		}
	}
	return out
}

func setAsset(rel *fakeRelease, name, digest string) {
	for i := range rel.Assets {
		if rel.Assets[i].Name == name {
			rel.Assets[i].Digest = digest
		}
	}
}

func dropAsset(rel *fakeRelease, name string) {
	rel.Assets = slices.DeleteFunc(rel.Assets, func(a fakeAsset) bool { return a.Name == name })
}

func TestReleaseLatestPromotesTheDraftOnlyAfterItsAttestationVerifies(t *testing.T) {
	run := runReleaseLatest(t, "v1.94.20", nil)
	if run.err != nil {
		t.Fatalf("release-latest failed on an attested draft: %v\n%s", run.err, run.out)
	}
	if !strings.Contains(run.out, "release-verify: PASS v1.94.21") || !strings.Contains(run.out, "release-latest: PASS v1.94.21 is latest") {
		t.Errorf("release-latest didn't report the verified bundle and the promotion:\n%s", run.out)
	}
	if edits := run.edits(); strings.Join(edits, "|") != "release edit v1.94.21 --repo ai-ecoverse/slicc-cli --draft=false --latest" {
		t.Fatalf("release-latest edited %q, want one publish of v1.94.21 as latest", edits)
	}
	download := slices.IndexFunc(run.calls, func(c string) bool { return strings.HasPrefix(c, "release download v1.94.21 ") })
	edit := slices.IndexFunc(run.calls, func(c string) bool { return strings.HasPrefix(c, "release edit ") })
	if download < 0 || edit < download || !strings.Contains(run.calls[download], "--pattern SHA256SUMS --pattern SHA256SUMS.sigstore.json") {
		t.Errorf("release-latest didn't download SHA256SUMS and its bundle from the release before publishing it: %q", run.calls)
	}
	if run.latest != "v1.94.21" {
		t.Errorf("latest is %s after the promotion", run.latest)
	}
}

func TestReleaseLatestLeavesTheDraftAndThePreviousLatestWhenTheReleaseIsIncomplete(t *testing.T) {
	tampered := func(dir string) string {
		raw, err := os.ReadFile(filepath.Join(dir, "SHA256SUMS"))
		if err != nil {
			t.Fatal(err)
		}
		raw = []byte(strings.Replace(string(raw), "c1ee3d42", "c1ee3d43", 1))
		if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
		d := sha256.Sum256(raw)
		return "sha256:" + hex.EncodeToString(d[:])
	}
	cases := []struct {
		name, want string
		change     func(dir string, rel *fakeRelease)
	}{
		{"no GitHub release", "has no GitHub release", func(_ string, rel *fakeRelease) { rel.TagName = "" }},
		{"no bundle attached yet", "has no SHA256SUMS or SHA256SUMS.sigstore.json", func(dir string, rel *fakeRelease) {
			dropAsset(rel, "SHA256SUMS.sigstore.json")
			if err := os.Remove(filepath.Join(dir, "SHA256SUMS.sigstore.json")); err != nil {
				t.Fatal(err)
			}
		}},
		{"a bundle that isn't the attached one", "SHA256SUMS.sigstore.json on the release has SHA-256", func(_ string, rel *fakeRelease) {
			setAsset(rel, "SHA256SUMS.sigstore.json", "sha256:"+strings.Repeat("0", 64))
		}},
		{"a SHA256SUMS the bundle doesn't attest", "SHA256SUMS.sigstore.json doesn't verify for", func(dir string, rel *fakeRelease) {
			setAsset(rel, "SHA256SUMS", tampered(dir))
		}},
		{"a binary missing from the release", "the release has no slicc-linux-amd64", func(_ string, rel *fakeRelease) {
			dropAsset(rel, "slicc-linux-amd64")
		}},
		{"a binary SHA256SUMS doesn't list", "slicc-darwin-arm64 on the release has SHA-256", func(_ string, rel *fakeRelease) {
			setAsset(rel, "slicc-darwin-arm64", "sha256:"+strings.Repeat("ab", 32))
		}},
		{"an upload that didn't finish", `install.sh is "open", not uploaded`, func(_ string, rel *fakeRelease) {
			for i := range rel.Assets {
				if rel.Assets[i].Name == "install.sh" {
					rel.Assets[i].State = "open"
				}
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			run := runReleaseLatest(t, "v1.94.20", c.change)
			if run.err == nil {
				t.Fatalf("release-latest passed:\n%s", run.out)
			}
			if !strings.Contains(run.out, c.want) || !strings.Contains(run.out, "v1.94.21") || !strings.Contains(run.out, "so it stays a draft and the previous release stays latest") {
				t.Errorf("release-latest didn't say %q and that v1.94.21 stays a draft:\n%s", c.want, run.out)
			}
			if edits := run.edits(); len(edits) != 0 {
				t.Errorf("release-latest edited the release: %q", edits)
			}
			if run.latest != "v1.94.20" {
				t.Errorf("latest is %s, want v1.94.20 still", run.latest)
			}
		})
	}
}

func TestReleaseLatestPublishesAnOlderDraftWithoutTakingLatest(t *testing.T) {
	run := runReleaseLatest(t, "v1.95.0", nil)
	if run.err != nil {
		t.Fatalf("release-latest failed: %v\n%s", run.err, run.out)
	}
	if edits := run.edits(); strings.Join(edits, "|") != "release edit v1.94.21 --repo ai-ecoverse/slicc-cli --draft=false --latest=false" {
		t.Fatalf("release-latest edited %q, want v1.94.21 published without taking latest", edits)
	}
	if run.latest != "v1.95.0" || !strings.Contains(run.out, "v1.95.0 is newer and stays latest") {
		t.Errorf("latest is %s:\n%s", run.latest, run.out)
	}
}

func TestTheGitHubReleaseIsADraftUntilAfterReleasePromotesIt(t *testing.T) {
	var rc struct {
		Plugins []json.RawMessage `json:"plugins"`
	}
	if err := json.Unmarshal([]byte(readRepo(t, ".releaserc.json")), &rc); err != nil {
		t.Fatal(err)
	}
	var github struct {
		DraftRelease   *bool  `json:"draftRelease"`
		SuccessComment string `json:"successComment"`
	}
	for _, raw := range rc.Plugins {
		var name string
		var entry []json.RawMessage
		if json.Unmarshal(raw, &name) != nil {
			if err := json.Unmarshal(raw, &entry); err != nil || json.Unmarshal(entry[0], &name) != nil {
				t.Fatalf("plugin %s", raw)
			}
		}
		if name == "@semantic-release/github" {
			if err := json.Unmarshal(entry[1], &github); err != nil {
				t.Fatal(err)
			}
		}
	}
	if github.DraftRelease == nil || !*github.DraftRelease {
		t.Error("@semantic-release/github doesn't publish a draft; a release would be latest before its attestation is attached")
	}
	if !strings.Contains(github.SuccessComment, "(https://github.com/ai-ecoverse/slicc-cli/releases/tag/${nextRelease.gitTag})") {
		t.Errorf("the success comment %q doesn't link the release by its tag; a draft's own URL is untagged and breaks once it is published", github.SuccessComment)
	}
	if after := ciInput(t, "after-release"); !strings.HasPrefix(after, `scripts/release-latest.sh "$RELEASE_VERSION" && `) {
		t.Errorf("after-release is %q; the draft becomes latest first, and only then does anything else run", after)
	}
}
