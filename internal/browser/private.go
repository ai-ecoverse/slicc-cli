package browser

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

func PrivateDirs(o Options) []string {
	dirs := OwnPrivateDirs(o)
	for _, root := range SixLinkRoots(o) {
		linked, _ := linkedChildren(o, root)
		dirs = append(dirs, linked...)
	}
	return uniqueStrings(dirs)
}

func OwnPrivateDirs(o Options) []string {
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
	for _, k := range knownBrowsers {
		dirs = append(dirs, p.userDataDirs(k)...)
		if p.goos == "linux" && k.linux.snap != "" {
			dirs = append(dirs, p.snapProfilesDir(k.linux.snap), p.snapLegacyProfilesDir(k.linux.snap))
		}
	}
	return uniqueStrings(dirs)
}

func SixLinkRoots(o Options) []string {
	o = o.withDefaults()
	return o.platform(runtime.GOOS).sixRoots()
}

func SixLinkEnvDir(o Options) string {
	o = o.withDefaults()
	return o.platform(runtime.GOOS).sixEnvDir()
}

func linkedChildren(o Options, root string) ([]string, bool) {
	entries, complete := SixLinkEntries(o, root)
	var out []string
	for _, child := range entries {
		found, ok := SixLinkChain(o, child)
		out = append(out, found...)
		complete = complete && ok
	}
	return out, complete
}

func SixLinkEntries(o Options, root string) ([]string, bool) {
	o = o.withDefaults()
	entries, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, true
	}
	if err != nil {
		return nil, false
	}
	var out []string
	for _, e := range entries {
		child := filepath.Join(root, e.Name())
		fi, err := o.Lstat(child)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err == nil && fi.Mode()&(os.ModeSymlink|os.ModeIrregular) == 0 {
			continue
		}
		out = append(out, child)
	}
	return out, true
}

const maxLinkHops = 40

func SixLinkChain(o Options, p string) ([]string, bool) {
	o = o.withDefaults()
	abs, err := filepath.Abs(p)
	if err != nil {
		return nil, false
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
		fi, err := o.Lstat(next)
		if errors.Is(err, fs.ErrNotExist) {
			cur = next
			continue
		}
		if err != nil {
			return append(out, next), false
		}
		if fi.Mode()&(os.ModeSymlink|os.ModeIrregular) == 0 {
			cur = next
			continue
		}
		target, err := os.Readlink(next)
		if err != nil {
			if fi.Mode()&os.ModeSymlink == 0 {
				cur = next
				continue
			}
			return append(out, next), false
		}
		if len(queue) == 0 {
			out = append(out, next)
		}
		if hops++; hops > maxLinkHops {
			if !filepath.IsAbs(target) {
				target = filepath.Join(cur, target)
			}
			return append(out, next, filepath.Clean(target)), false
		}
		if tv := filepath.VolumeName(target); filepath.IsAbs(target) {
			cur = tv + string(filepath.Separator)
			target = target[len(tv):]
		}
		queue = append(splitPath(target), queue...)
	}
	return append(out, cur), true
}

func splitPath(p string) []string {
	return strings.FieldsFunc(p, func(r rune) bool { return r < 128 && os.IsPathSeparator(uint8(r)) })
}
