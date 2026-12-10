package integration

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const reinstallNotice = "**Installs older than v1.76.5 can't `slicc update` to this release**, the first one signed by slicc-shared-web's pipeline at v3: reinstall once with `curl -fsSL https://get.sliccy.ai/slicc | sh` (`curl -fsSL https://get.sliccy.ai/slicc | sh -s -- --dir <folder>` for a slicc outside `~/.local/bin`; on Windows `irm https://get.sliccy.ai/slicc.ps1 | iex`)."

func releaseNoticeCmd(t *testing.T) string {
	t.Helper()
	var rc struct {
		Plugins []json.RawMessage `json:"plugins"`
	}
	if err := json.Unmarshal([]byte(readRepo(t, ".releaserc.json")), &rc); err != nil {
		t.Fatal(err)
	}
	notice, generator, cmd := -1, -1, ""
	for i, raw := range rc.Plugins {
		var name string
		if json.Unmarshal(raw, &name) == nil {
			if name == "@semantic-release/release-notes-generator" {
				generator = i
			}
			continue
		}
		var entry []json.RawMessage
		if err := json.Unmarshal(raw, &entry); err != nil || len(entry) != 2 {
			t.Fatalf("plugin %d of .releaserc.json is %s", i, raw)
		}
		var config struct {
			GenerateNotesCmd string `json:"generateNotesCmd"`
		}
		if json.Unmarshal(entry[1], &config) == nil && config.GenerateNotesCmd != "" {
			if notice >= 0 {
				t.Fatal(".releaserc.json has two generateNotesCmd")
			}
			notice, cmd = i, config.GenerateNotesCmd
		}
	}
	if cmd != "sh scripts/release-notice.sh '${lastRelease.gitHead}'" {
		t.Fatalf("the release notes run %q, want scripts/release-notice.sh with the last release's commit", cmd)
	}
	if generator < 0 || notice > generator {
		t.Fatalf("the notice is plugin %d and the release notes generator plugin %d; semantic-release joins notes in plugin order, so the notice goes first", notice, generator)
	}
	return cmd
}

func TestTheFirstReleaseOnPipelineV3TellsOlderInstallsToReinstall(t *testing.T) {
	cmd := releaseNoticeCmd(t)
	script, err := filepath.Abs("../../scripts/release-notice.sh")
	if err != nil {
		t.Fatal(err)
	}
	cmd = strings.Replace(cmd, "scripts/release-notice.sh", script, 1)
	repo := t.TempDir()
	runGit(t, repo, "init", "-q")
	file := filepath.Join(repo, "ci.yml")
	commit := func(ci, parent string) string {
		if err := os.WriteFile(file, []byte(ci), 0o644); err != nil {
			t.Fatal(err)
		}
		blob := runGit(t, repo, "hash-object", "-w", file)
		runGit(t, repo, "update-index", "--add", "--cacheinfo", "100644,"+blob+",.github/workflows/ci.yml")
		args := []string{"commit-tree", runGit(t, repo, "write-tree"), "-m", "c"}
		if parent != "" {
			args = append(args, "-p", parent)
		}
		return runGit(t, repo, args...)
	}
	v2 := "jobs:\n  ci:\n    uses: ai-ecoverse/slicc-shared-web/.github/workflows/pipeline.yml@v3.11.2\n  release:\n    uses: ai-ecoverse/slicc-shared-web/.github/workflows/pipeline.yml@v2.20.0\n"
	released := commit(v2, "")
	moved := commit(ciYAML(t), released)
	later := commit(ciYAML(t), moved)
	stillV2 := commit(v2, released)
	for _, c := range []struct {
		name, head, last, want, warn string
	}{
		{"the first release after the move", moved, released, reinstallNotice, ""},
		{"a later release", later, moved, "", ""},
		{"a release still on v2", stillV2, released, "", ""},
		{"the first release ever", moved, "", "", ""},
		{"a last release git can't show", moved, strings.Repeat("0", 40), "", "release-notice: can't read .github/workflows/ci.yml"},
	} {
		runGit(t, repo, "update-ref", "HEAD", c.head)
		run := exec.Command("sh", "-c", strings.ReplaceAll(cmd, "${lastRelease.gitHead}", c.last))
		run.Dir = repo
		run.Env = gitEnv()
		var stdout, stderr bytes.Buffer
		run.Stdout, run.Stderr = &stdout, &stderr
		if err := run.Run(); err != nil {
			t.Fatalf("%s: %v\n%s", c.name, err, stderr.String())
		}
		if got := strings.TrimSpace(stdout.String()); got != c.want {
			t.Errorf("%s: notes %q, want %q", c.name, got, c.want)
		}
		if c.warn == "" && stderr.Len() > 0 || !strings.Contains(stderr.String(), c.warn) {
			t.Errorf("%s: stderr %q, want %q", c.name, stderr.String(), c.warn)
		}
	}
}
