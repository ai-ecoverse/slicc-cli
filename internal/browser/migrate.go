package browser

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

func MigrateProfiles(o Options) []string {
	if o.ProfilesDir != "" {
		return nil
	}
	o = o.withDefaults()
	p := o.platform(runtime.GOOS)
	pairs := [][2]string{{p.legacyProfilesDir(), p.profilesDir()}}
	if p.goos == "linux" {
		for _, k := range knownBrowsers {
			if k.linux.snap != "" {
				pairs = append(pairs, [2]string{p.snapLegacyProfilesDir(k.linux.snap), p.snapProfilesDir(k.linux.snap)})
			}
		}
	}
	var notices []string
	six := newSixMatcher(p, true)
	seen := map[string]bool{}
	for _, pair := range pairs {
		if seen[pair[1]] {
			continue
		}
		seen[pair[1]] = true
		notices = append(notices, migrateProfiles(pair[0], pair[1], six)...)
	}
	return notices
}

const MigratedMarker = ".migrated-from-profiles"

func migrateProfiles(from, to string, six sixMatcher) []string {
	marker := filepath.Join(to, MigratedMarker)
	if _, err := os.Lstat(marker); !errors.Is(err, os.ErrNotExist) {
		return nil
	}
	entries, err := os.ReadDir(from)
	if err != nil {
		return nil
	}
	var names []string
	for _, e := range entries {
		if name := e.Name(); e.IsDir() && !strings.HasPrefix(name, ".") && !sixNameRE.MatchString(name) && ValidProfileName(name) {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return nil
	}
	if six.within(from) || six.within(to) {
		return []string{fmt.Sprintf("SLICC profiles stay in %s: it or %s is in SLICC six's Chrome profile, so slicc moves nothing; move them to a folder outside six's profile yourself", from, to)}
	}
	if err := os.MkdirAll(to, 0o700); err != nil {
		return []string{fmt.Sprintf("can't create %s (%v); SLICC profiles stay in %s", to, err, from)}
	}
	var notices []string
	for _, name := range names {
		if n := migrateProfile(name, from, to, six); n != "" {
			notices = append(notices, n)
		}
	}
	_ = os.WriteFile(marker, nil, 0o600)
	return notices
}

func migrateProfile(name, from, to string, six sixMatcher) string {
	src, dst := filepath.Join(from, name), filepath.Join(to, name)
	if six.within(src) || six.holds(src) || six.within(dst) {
		return fmt.Sprintf("profile %s stays in %s, since SLICC six's Chrome profile is in it or it would land in six's; move six's profile out of it, then move %s to %s yourself", name, from, src, dst)
	}
	if pid := profileOwner(src); pid > 0 {
		return fmt.Sprintf("profile %s is in use by process %d, so it stays in %s; quit that browser, then move it to %s", name, pid, from, to)
	}
	if _, err := os.Lstat(dst); err == nil {
		return fmt.Sprintf("profile %s stays in %s, since %s already exists", name, from, dst)
	}
	if err := os.Rename(src, dst); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Sprintf("profile %s stays in %s: %v", name, from, err)
	}
	return ""
}
