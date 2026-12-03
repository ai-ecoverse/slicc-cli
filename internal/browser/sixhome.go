package browser

import (
	"errors"
	"io/fs"
	"path/filepath"
	"strings"
)

var (
	SixWWWData   = filepath.Join("Default", "IndexedDB", "https_www.sliccy.ai_0.indexeddb.leveldb")
	SixLocalData = filepath.Join("Default", "IndexedDB", "http_localhost_5710_0.indexeddb.leveldb")
)

type SixFS interface {
	Stat(name string) (fs.FileInfo, error)
	EvalSymlinks(name string) (string, error)
}

type SixLook struct {
	Six     Six
	Dir     string
	SixRoot string
	Roots   []string
	Legacy  []string
}

type SixData struct {
	Six     Six
	Found   bool
	WWW     bool
	Local   bool
	Unknown bool
	Chosen  bool
}

func SixDataWith(fsys SixFS, look SixLook) SixData {
	d := SixData{Six: look.Six}
	phys, err := physicalIn(fsys, look.Dir)
	if err != nil {
		d.Unknown = true
		return d
	}
	fi, err := fsys.Stat(phys)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return d
	case err != nil:
		d.Unknown = true
		return d
	case !fi.IsDir():
		return d
	}
	d.Found = true
	var www, local bool
	d.WWW, www = presentIn(fsys, filepath.Join(phys, SixWWWData))
	d.Local, local = presentIn(fsys, filepath.Join(phys, SixLocalData))
	d.Unknown = www || local || (d.WWW && unusual(fsys, phys, look))
	return d
}

func presentIn(fsys SixFS, name string) (bool, bool) {
	_, err := fsys.Stat(name)
	switch {
	case err == nil:
		return true, false
	case errors.Is(err, fs.ErrNotExist):
		return false, false
	}
	return false, true
}

func unusual(fsys SixFS, phys string, look SixLook) bool {
	if base := filepath.Base(phys); sixNameRE.MatchString(base) && !strings.EqualFold(base, sixInfo.DefaultName) {
		return true
	}
	sixRoot, err := physicalIn(fsys, look.SixRoot)
	if err != nil {
		return true
	}
	for _, root := range append(append([]string{}, look.Roots...), look.Legacy...) {
		r, err := physicalIn(fsys, root)
		switch {
		case err != nil:
			return true
		case samePath(r, sixRoot) && !isRootIn(root, look.Roots):
		case samePath(phys, r) || under(phys, r) || under(r, phys):
			return true
		}
	}
	return false
}

func isRootIn(root string, roots []string) bool {
	for _, r := range roots {
		if r == root {
			return true
		}
	}
	return false
}

func physicalIn(fsys SixFS, p string) (string, error) {
	rest := ""
	for cur := p; ; {
		r, err := fsys.EvalSymlinks(cur)
		if err == nil {
			return filepath.Join(r, rest), nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return p, nil
		}
		rest = filepath.Join(filepath.Base(cur), rest)
		cur = parent
	}
}
