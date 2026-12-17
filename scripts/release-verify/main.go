package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/ai-ecoverse/slicc-cli/internal/attest"
	"github.com/ai-ecoverse/slicc-cli/internal/update"
)

type asset struct {
	Name   string `json:"name"`
	State  string `json:"state"`
	Digest string `json:"digest"`
}

type release struct {
	TagName string  `json:"tag_name"`
	Assets  []asset `json:"assets"`
}

func main() {
	if len(os.Args) != 5 {
		fmt.Fprintln(os.Stderr, "usage: go run ./scripts/release-verify <tag> <release.json> <SHA256SUMS> <SHA256SUMS.sigstore.json>")
		os.Exit(2)
	}
	n, err := verify(os.Args[1], os.Args[2], os.Args[3], os.Args[4])
	if err != nil {
		fmt.Fprintf(os.Stderr, "release-verify: FAIL %s: %s\n", os.Args[1], err)
		os.Exit(1)
	}
	fmt.Printf("release-verify: PASS %s: %s verifies for %s, and the release holds the %d files it lists\n", os.Args[1], update.BundleName, update.NewChecker().Identity(), n)
}

func digest(b []byte) string {
	d := sha256.Sum256(b)
	return hex.EncodeToString(d[:])
}

func verify(tag, releasePath, sumsPath, bundlePath string) (int, error) {
	if !update.IsReleaseVersion(tag) {
		return 0, fmt.Errorf("%q is not a release tag", tag)
	}
	raw, err := os.ReadFile(releasePath)
	if err != nil {
		return 0, err
	}
	var rel release
	if err := json.Unmarshal(raw, &rel); err != nil {
		return 0, fmt.Errorf("the release doesn't parse: %w", err)
	}
	if rel.TagName != tag {
		return 0, fmt.Errorf("the release is %q", rel.TagName)
	}
	assets := map[string]asset{}
	for _, a := range rel.Assets {
		assets[a.Name] = a
	}
	sums, err := os.ReadFile(sumsPath)
	if err != nil {
		return 0, err
	}
	bundle, err := os.ReadFile(bundlePath)
	if err != nil {
		return 0, err
	}
	sumsDigest := digest(sums)
	for name, want := range map[string]string{update.ChecksumsName: sumsDigest, update.BundleName: digest(bundle)} {
		if err := attached(assets, name, want); err != nil {
			return 0, err
		}
	}
	root, err := attest.DefaultRoot()
	if err != nil {
		return 0, err
	}
	id := update.NewChecker().Identity()
	if err := attest.Verify(bundle, sumsDigest, id, root); err != nil {
		return 0, fmt.Errorf("%s doesn't verify for %s: %w", update.BundleName, id, err)
	}
	seen := map[string]bool{}
	for _, line := range strings.Split(strings.TrimRight(string(sums), "\n"), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			return 0, fmt.Errorf("%s has a malformed line %q", update.ChecksumsName, line)
		}
		hash, name := strings.ToLower(fields[0]), strings.TrimPrefix(fields[1], "*")
		if len(hash) != sha256.Size*2 || strings.Trim(hash, "0123456789abcdef") != "" {
			return 0, fmt.Errorf("%s lists %s with a malformed SHA-256", update.ChecksumsName, name)
		}
		if name == "" || strings.ContainsAny(name, `/\`) || seen[name] {
			return 0, fmt.Errorf("%s lists %q, which is not one release file", update.ChecksumsName, name)
		}
		seen[name] = true
		if err := attached(assets, name, hash); err != nil {
			return 0, err
		}
	}
	return len(seen), nil
}

func attached(assets map[string]asset, name, want string) error {
	a, ok := assets[name]
	if !ok {
		return fmt.Errorf("the release has no %s", name)
	}
	if a.State != "uploaded" {
		return fmt.Errorf("%s is %q, not uploaded", name, a.State)
	}
	if got := strings.ToLower(strings.TrimPrefix(a.Digest, "sha256:")); got != want {
		return fmt.Errorf("%s on the release has SHA-256 %q, want %s", name, got, want)
	}
	return nil
}
