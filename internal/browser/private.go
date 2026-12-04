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
		linked, _ := linkedChildren(root)
		dirs = append(dirs, linked...)
	}
	for _, k := range knownBrowsers {
		dirs = append(dirs, p.userDataDirs(k)...)
		if p.goos == "linux" && k.linux.snap != "" {
			dirs = append(dirs, p.snapProfilesDir(k.linux.snap), p.snapLegacyProfilesDir(k.linux.snap))
		}
	}
	return uniqueStrings(dirs)
}

func SixLinkedTargets(o Options) ([]string, bool) {
	o = o.withDefaults()
	p := o.platform(runtime.GOOS)
	var out []string
	complete := true
	add := func(found []string, ok bool) {
		out = append(out, found...)
		complete = complete && ok
	}
	for _, root := range p.sixRoots() {
		add(linkChain(root))
		add(linkedChildren(root))
	}
	if d := p.sixEnvDir(); d != "" {
		add(linkChain(d))
	}
	return uniqueStrings(out), complete
}

func linkedChildren(root string) ([]string, bool) {
	entries, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, true
	}
	if err != nil {
		return nil, false
	}
	var out []string
	complete := true
	for _, e := range entries {
		child := filepath.Join(root, e.Name())
		fi, err := os.Lstat(child)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err == nil && fi.Mode()&(os.ModeSymlink|os.ModeIrregular) == 0 {
			continue
		}
		found, ok := linkChain(child)
		out = append(out, found...)
		complete = complete && ok
	}
	return out, complete
}

const maxLinkHops = 40

func linkChain(p string) ([]string, bool) {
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
		fi, err := os.Lstat(next)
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
