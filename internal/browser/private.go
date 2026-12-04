package browser

import (
	"os"
	"path/filepath"
	"runtime"
)

func PrivateDirs(o Options) []string {
	o = o.withDefaults()
	p := o.platform(runtime.GOOS)
	dirs := []string{o.profilesDir(p), p.profilesDir(), p.legacyProfilesDir()}
	six := p.sixRoots()
	if d := p.sixEnvDir(); d != "" {
		six = append(six, d)
	}
	for _, d := range six {
		dirs = append(dirs, d, resolvedPath(d))
	}
	for _, root := range p.sixRoots() {
		dirs = append(dirs, linkedChildren(root)...)
	}
	for _, k := range knownBrowsers {
		dirs = append(dirs, p.userDataDirs(k)...)
		if p.goos == "linux" && k.linux.snap != "" {
			dirs = append(dirs, p.snapProfilesDir(k.linux.snap), p.snapLegacyProfilesDir(k.linux.snap))
		}
	}
	return uniqueStrings(dirs)
}

func linkedChildren(root string) []string {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	real := resolvedPath(root)
	var out []string
	for _, e := range entries {
		child := filepath.Join(root, e.Name())
		if r := resolvedPath(child); !samePath(r, filepath.Join(real, e.Name())) {
			out = append(out, r)
		}
		if target, err := os.Readlink(child); err == nil {
			if !filepath.IsAbs(target) {
				target = filepath.Join(root, target)
			}
			if r := resolvedPath(target); !samePath(r, filepath.Join(real, e.Name())) {
				out = append(out, r)
			}
		}
	}
	return out
}
