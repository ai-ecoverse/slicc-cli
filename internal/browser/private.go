package browser

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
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

func SixLinkedTargets(o Options) []string {
	o = o.withDefaults()
	var out []string
	for _, root := range o.platform(runtime.GOOS).sixRoots() {
		out = append(out, linkedChildren(root)...)
	}
	return uniqueStrings(out)
}

func linkedChildren(root string) []string {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if e.Type()&os.ModeSymlink != 0 {
			out = append(out, linkChain(filepath.Join(root, e.Name()))...)
		}
	}
	return out
}

const maxLinkHops = 40

func linkChain(p string) []string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return nil
	}
	vol := filepath.VolumeName(abs)
	cur := vol + string(filepath.Separator)
	queue := splitPath(abs[len(vol):])
	var out []string
	for hops := 0; len(queue) > 0; {
		name := queue[0]
		queue = queue[1:]
		switch name {
		case "", ".":
			continue
		case "..":
			cur = filepath.Dir(cur)
			continue
		}
		next := filepath.Join(cur, name)
		fi, err := os.Lstat(next)
		if err != nil || fi.Mode()&os.ModeSymlink == 0 {
			cur = next
			continue
		}
		if len(queue) == 0 {
			out = append(out, next)
		}
		if hops++; hops > maxLinkHops {
			return out
		}
		target, err := os.Readlink(next)
		if err != nil {
			return out
		}
		if tv := filepath.VolumeName(target); filepath.IsAbs(target) {
			cur = tv + string(filepath.Separator)
			target = target[len(tv):]
		}
		queue = append(splitPath(target), queue...)
	}
	return append(out, cur)
}

func splitPath(p string) []string {
	return strings.FieldsFunc(p, func(r rune) bool { return r < 128 && os.IsPathSeparator(uint8(r)) })
}
