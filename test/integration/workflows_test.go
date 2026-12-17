package integration

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func readRepo(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile("../../" + path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(raw), "\r\n", "\n")
}

func ciYAML(t *testing.T) string {
	t.Helper()
	return readRepo(t, ".github/workflows/ci.yml")
}

var releaseSecrets = []string{"APPLE_CERTIFICATE_BASE64", "APPLE_DEVELOPER_CERTIFICATE_PASSWORD", "APPLE_API_KEY_ID", "APPLE_API_KEY_ISSUER_ID", "APPLE_API_KEY_P8_BASE64"}

func ciInput(t *testing.T, name string) string {
	t.Helper()
	m := regexp.MustCompile(`\n {6}` + regexp.QuoteMeta(name) + `: (.+)\n`).FindStringSubmatch(ciYAML(t))
	if m == nil {
		return ""
	}
	return m[1]
}

func ciPipelineTag(t *testing.T) string {
	t.Helper()
	m := regexp.MustCompile(`(?m)^    uses: ai-ecoverse/slicc-shared-web/\.github/workflows/pipeline\.yml@(v[0-9]+\.[0-9]+\.[0-9]+)$`).FindAllStringSubmatch(ciYAML(t), -1)
	if len(m) != 1 {
		t.Fatalf("ci.yml calls the shared pipeline %d times, want once at a release tag", len(m))
	}
	return m[0][1]
}

type packageManifest struct {
	Scripts         map[string]string `json:"scripts"`
	DevDependencies map[string]string `json:"devDependencies"`
	Fledgling       struct {
		Workflow string   `json:"workflow"`
		Repo     string   `json:"repo"`
		Include  []string `json:"include"`
	} `json:"fledgling"`
}

func manifest(t *testing.T) packageManifest {
	t.Helper()
	var m packageManifest
	if err := json.Unmarshal([]byte(readRepo(t, "package.json")), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func npmScript(t *testing.T, name string) string {
	t.Helper()
	return manifest(t).Scripts[name]
}

func TestCIIsOneCallerOfTheSharedPipelineAtTheHarnessRelease(t *testing.T) {
	for dir, want := range map[string][]string{"../../.github": {"workflows"}, "../../.github/workflows": {"ci.yml", "windows.yml"}} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, e := range entries {
			got = append(got, e.Name())
		}
		if strings.Join(got, " ") != strings.Join(want, " ") {
			t.Errorf("%s holds %v, want only %v", dir, got, want)
		}
	}
	version := manifest(t).DevDependencies["@ai-ecoverse/slicc-shared-web"]
	if !regexp.MustCompile(`^3\.[0-9]+\.[0-9]+$`).MatchString(version) {
		t.Fatalf("the @ai-ecoverse/slicc-shared-web devDependency is %q, want an exact 3.x", version)
	}
	jobs := strings.SplitN(ciYAML(t), "\njobs:\n", 2)[1]
	names := regexp.MustCompile(`(?m)^  [a-z-]+:$`).FindAllString(jobs, -1)
	if strings.Join(names, " ") != "  ci:" {
		t.Fatalf("ci.yml has jobs %v, want ci alone", names)
	}
	head := "  ci:\n    uses: ai-ecoverse/slicc-shared-web/.github/workflows/pipeline.yml@v" + version + "\n    secrets:\n"
	for i, name := range releaseSecrets {
		head += fmt.Sprintf("      PIPELINE_RELEASE_SECRET_%d: ${{ github.event_name == 'push' && secrets.%s || '' }}\n", i+1, name)
	}
	head += fmt.Sprintf("      PIPELINE_RELEASE_SECRET_%d: ${{ github.event_name == 'push' && secrets.GITHUB_TOKEN || '' }}\n", len(releaseSecrets)+1)
	head += "      AWS_BEARER_TOKEN_BEDROCK: ${{ secrets.AWS_BEARER_TOKEN_BEDROCK }}\n      SLICC_ISSUES_TOKEN: ${{ secrets.SLICC_ISSUES_TOKEN }}\n      CLOUDFLARE_API_TOKEN: ${{ secrets.CLOUDFLARE_API_TOKEN }}\n    with:\n"
	if !strings.HasPrefix(jobs, head) {
		t.Fatalf("ci.yml's ci job doesn't call pipeline.yml@v%s on every event with the five Apple secrets and the workflow token in release-secrets' slots on pushes only and the pipeline's three own secrets:\n%s", version, jobs)
	}
	for _, name := range []string{"release-secrets", "attest", "after-release", "release-timeout-minutes", "review-prompt"} {
		if !strings.Contains(jobs, "\n      "+name+":") {
			t.Errorf("ci.yml's ci job doesn't set %s", name)
		}
	}
}

func TestCIRunsOnPullRequestsMergeGroupsAndMainAndCancelsOnlyPullRequests(t *testing.T) {
	ci := ciYAML(t)
	for _, want := range []string{
		"\non:\n  pull_request:\n    types: [opened, synchronize, reopened, ready_for_review]\n  merge_group:\n  push:\n    branches: [main]\n",
		"\nconcurrency:\n  group: ci-${{ github.event.pull_request.number || github.ref }}\n  cancel-in-progress: ${{ github.event_name == 'pull_request' }}\n",
		"\npermissions:\n  contents: write\n  actions: read\n  issues: write\n  pull-requests: write\n  statuses: write\n  id-token: write\n  attestations: write\n\n",
	} {
		if !strings.Contains(ci, want) {
			t.Errorf("ci.yml lacks %q", want)
		}
	}
	for _, banned := range []string{"workflow_dispatch", "schedule:", "workflow_run", "workflow_call", "vars.", "runs-on", "review-renovate", "release-environment", "deploy"} {
		if strings.Contains(ci, banned) {
			t.Errorf("ci.yml names %q", banned)
		}
	}
}

func TestTheWorkflowHasNoCommentsButRenovateAnnotations(t *testing.T) {
	for _, file := range []string{"ci.yml", "windows.yml"} {
		for i, line := range strings.Split(readRepo(t, ".github/workflows/"+file), "\n") {
			if trimmed := strings.TrimSpace(line); strings.HasPrefix(trimmed, "#") && !strings.HasPrefix(trimmed, "# renovate:") {
				t.Errorf("%s line %d is a comment: %s", file, i+1, line)
			}
		}
	}
}

func TestTheWindowsWorkflowRunsArgsSixProfileAndInstallerTestsOnPushesToMain(t *testing.T) {
	yml := readRepo(t, ".github/workflows/windows.yml")
	for _, want := range []string{
		"\non:\n  push:\n    branches: [main]\n\npermissions:\n  contents: read\n\njobs:\n",
		"\n  args:\n    runs-on: windows-latest\n    timeout-minutes: ",
		"\n      - run: npm ci\n      - run: go test -count=1 -v -run '^TestWindows(Args|SixLock|SixAttach|SixJunction|SixFenceJunction|SixFenceUpcase|Installer)$' ./test/integration/\n        env:\n          SLICC_HEADLESS: '1'\n",
		"\n  installer-arm64:\n    runs-on: windows-11-arm\n    timeout-minutes: ",
		"\n      - run: go test -count=1 -v -run '^TestWindowsInstaller$' ./test/integration/\n",
	} {
		if !strings.Contains(yml, want) {
			t.Errorf("windows.yml lacks %q", want)
		}
	}
	declared := declaredTests(t)
	for _, name := range []string{"TestWindowsArgs", "TestWindowsSixLock", "TestWindowsSixAttach", "TestWindowsSixJunction", "TestWindowsSixFenceJunction", "TestWindowsSixFenceUpcase", "TestWindowsInstaller"} {
		if !slices.Contains(declared, name) {
			t.Errorf("windows.yml runs %s, which no test file declares", name)
		}
	}
	for _, uses := range regexp.MustCompile(`(?m)uses: (\S+)$`).FindAllStringSubmatch(yml, -1) {
		if !regexp.MustCompile(`^[a-z-]+/[a-z-]+@[0-9a-f]{40}$`).MatchString(uses[1]) {
			t.Errorf("windows.yml uses %s, want a full commit SHA", uses[1])
		}
	}
}

func TestThePipelineLintsAndTestsWhatThisRepoRunsLocally(t *testing.T) {
	step := regexp.MustCompile(regexp.QuoteMeta("      lint: |\n        # renovate: datasource=github-releases depName=golangci/golangci-lint\n        GOLANGCI_LINT=") + `v[0-9]+\.[0-9]+\.[0-9]+` + regexp.QuoteMeta("\n        for attempt in 1 2 3 4 5; do\n          curl -fsSL \"https://raw.githubusercontent.com/golangci/golangci-lint/$GOLANGCI_LINT/install.sh\" | sh -s -- -b \"$RUNNER_TEMP/golangci-lint\" \"$GOLANGCI_LINT\" && break\n          [ \"$attempt\" = 5 ] && exit 1\n          sleep $((attempt * 15))\n        done\n        PATH=\"$RUNNER_TEMP/golangci-lint:$PATH\" npm run lint\n        npm run lint:sh\n"))
	if len(step.FindAllStringIndex(ciYAML(t), -1)) != 1 || strings.Count(ciYAML(t), "\n      node-version: '>=26.13.0 <27'\n") != 1 || ciInput(t, "release-node-version") != "" {
		t.Errorf("ci.yml doesn't install the pinned golangci-lint with retries, run npm run lint and npm run lint:sh, on Node 26, with the release on the pipeline's own release-node-version:\n%s", ciYAML(t))
	}
	run := "      test: |\n        chrome=$(npx --yes --package @ai-ecoverse/slicc-cdp slicc-cdp find-browser | tail -1)\n        version=$(\"$chrome\" --version | sed 's/ *$//')\n        case $version in\n          \"Google Chrome for Testing \"*) ;;\n          *) echo \"::error title=Chrome::$chrome is $version, not the Chrome for Testing the pipeline installed\"; exit 1 ;;\n        esac\n        echo \"Integration tests run $version at $chrome\"\n        SLICC_TEST_CHROME=$chrome npm test\n"
	if strings.Count(ciYAML(t), "\n      test:") != 1 || !strings.Contains(ciYAML(t), "\n        npm run lint:sh\n"+run+"      shards: ") {
		t.Errorf("ci.yml's ci job doesn't run npm test on the Chrome for Testing the pipeline installed, and only that:\n%s", ciYAML(t))
	}
	for _, name := range []string{"test-glob", "require-tests", "node-options"} {
		if got := ciInput(t, name); got != "" {
			t.Errorf("ci.yml sets %s: %s; npm test is the pipeline's default command and writes the JUnit report the integration check counts", name, got)
		}
	}
	lint := npmScript(t, "lint")
	for _, want := range []string{"go vet ./...", "GOOS=darwin go vet ./...", "GOOS=windows go vet ./...", "golangci-lint run", "go mod tidy -diff"} {
		if !strings.Contains(lint, want) {
			t.Errorf("npm run lint lacks %q: %s", want, lint)
		}
	}
	if !strings.Contains(npmScript(t, "lint:sh"), "shellcheck -s sh install.sh") {
		t.Errorf("npm run lint:sh doesn't check install.sh")
	}
	if test := npmScript(t, "test"); !strings.HasPrefix(test, "node scripts/test-shard.mjs ci/"+ciInput(t, "shards")+" -race ") || !strings.HasSuffix(test, " -v ./test/integration/...") {
		t.Errorf("npm test is %q; it runs the integration tests with -race and -v on the pipeline's %s shards", test, ciInput(t, "shards"))
	}
}

func TestSemanticReleasePublishesFromTheTrustedCIWorkflow(t *testing.T) {
	m := manifest(t)
	if m.Fledgling.Workflow != "ci.yml" || m.Fledgling.Repo != "ai-ecoverse/slicc-cli" {
		t.Errorf("fledgling trusts %s in %s, want ci.yml in ai-ecoverse/slicc-cli", m.Fledgling.Workflow, m.Fledgling.Repo)
	}
	staged := map[string]bool{}
	for _, name := range m.Fledgling.Include {
		staged[name] = true
	}
	for _, name := range []string{"@ai-ecoverse/slicc", "@ai-ecoverse/wasi-slicc", "sliccy"} {
		if !staged[name] {
			t.Errorf("fledgling.include lacks %s, which the release publishes", name)
		}
	}
	rc := readRepo(t, ".releaserc.json")
	for _, want := range []string{
		`"branches": ["main"]`,
		`"prepareCmd": "sh scripts/verdict.sh release-build bash scripts/release-build.sh '${nextRelease.version}'"`,
		"sh scripts/verdict.sh npm-publish node scripts/npm-publish.mjs --leg slicc --cli '${nextRelease.version}' && sh scripts/verdict.sh npm-publish node scripts/npm-publish.mjs --dir dist/npm-sliccy --tag latest --leg sliccy --cli '${nextRelease.version}'\"",
		`{ "path": "artifacts/release/install.sh", "label": "install.sh" }`,
		`{ "path": "artifacts/release/install.ps1", "label": "install.ps1" }`,
		`{ "path": "artifacts/release/SHA256SUMS", "label": "SHA256SUMS" }`,
	} {
		if !strings.Contains(rc, want) {
			t.Errorf(".releaserc.json lacks %s", want)
		}
	}
	if !strings.Contains(readRepo(t, "scripts/npm-publish.mjs"), "args.push(dryRun ? '--dry-run' : '--provenance');") {
		t.Error("npm-publish.mjs doesn't publish with provenance")
	}
	if !strings.Contains(readRepo(t, "scripts/release-build.sh"), `SLICC_SIGN="${SLICC_SIGN:-required}" bash scripts/package.sh`) {
		t.Error("the release build doesn't require signing and notarization")
	}
	if got := ciInput(t, "release-secrets"); got != strings.Join(releaseSecrets, " ")+" SLICC_RELEASE_TOKEN" {
		t.Errorf("release-secrets is %q; the release signs and notarizes with the five Apple secrets, and after-release promotes the draft with SLICC_RELEASE_TOKEN", got)
	}
	if got := ciInput(t, "attest"); got != "artifacts/release/SHA256SUMS" {
		t.Errorf("attest is %q; slicc update needs the pipeline's attestation of SHA256SUMS", got)
	}
	if got := ciInput(t, "after-release"); got != `scripts/release-latest.sh "$RELEASE_VERSION" && scripts/go-warm.sh "$RELEASE_VERSION"` {
		t.Errorf("after-release is %q; it makes the attested draft latest, then warms the Go proxy", got)
	}
}

func TestRenovateKeepsTheSharedPresetAndTheBrowsersGroup(t *testing.T) {
	var config struct {
		Extends      []string `json:"extends"`
		PackageRules []struct {
			MatchPackageNames []string `json:"matchPackageNames"`
			GroupSlug         string   `json:"groupSlug"`
		} `json:"packageRules"`
		CustomManagers []any `json:"customManagers"`
	}
	if err := json.Unmarshal([]byte(readRepo(t, "renovate.json")), &config); err != nil {
		t.Fatal(err)
	}
	if strings.Join(config.Extends, " ") != "github>ai-ecoverse/slicc-shared-web" {
		t.Errorf("renovate.json extends %v", config.Extends)
	}
	if len(config.CustomManagers) != 0 {
		t.Errorf("renovate.json has %d custom managers; nothing in the workflow needs one", len(config.CustomManagers))
	}
	found := false
	for _, rule := range config.PackageRules {
		found = found || rule.GroupSlug == "slicc-browsers" && strings.Join(rule.MatchPackageNames, " ") == "@ai-ecoverse/slicc-browsers github.com/ai-ecoverse/slicc-browsers"
	}
	if !found {
		t.Error("renovate.json no longer moves slicc-browsers' npm and Go pins together")
	}
}
