package integration

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	hostfs "github.com/ai-ecoverse/slicc-cli/internal/caps/fs"
	"golang.org/x/sys/windows"
)

type upcasePair struct{ stored, asked rune }

func storedName(t *testing.T, p string) string {
	t.Helper()
	p16, err := windows.UTF16PtrFromString(p)
	if err != nil {
		t.Fatal(err)
	}
	var fd windows.Win32finddata
	h, err := windows.FindFirstFile(p16, &fd)
	if err != nil {
		t.Fatalf("FindFirstFile %+q: %v", p, err)
	}
	_ = windows.FindClose(h)
	return windows.UTF16ToString(fd.FileName[:])
}

func probeableUnit(u rune) bool {
	return u >= 0x20 && (u < 0xd800 || u >= 0xe000) && !strings.ContainsRune(`<>:"/\|?*`, u)
}

func volumeClasses(t *testing.T, dir string) (map[rune]rune, int) {
	t.Helper()
	rep := map[rune]rune{}
	refused := 0
	for u := rune(0); u < 0x10000; u++ {
		if !probeableUnit(u) {
			continue
		}
		name := string(u) + "x"
		err := os.Mkdir(filepath.Join(dir, name), 0o755)
		if err == nil {
			rep[u] = u
			continue
		}
		if !errors.Is(err, fs.ErrExist) {
			refused++
			continue
		}
		got := []rune(storedName(t, filepath.Join(dir, name)))
		if len(got) != 2 || got[1] != 'x' {
			t.Fatalf("%+q is stored as %+q", name, string(got))
		}
		r, ok := rep[got[0]]
		if !ok {
			t.Fatalf("%+q is stored as %+q, which was never created", name, string(got))
		}
		rep[u] = r
	}
	return rep, refused
}

func rtlUpcase(t *testing.T) func(rune) rune {
	t.Helper()
	proc := windows.NewLazySystemDLL("ntdll.dll").NewProc("RtlUpcaseUnicodeChar")
	if err := proc.Find(); err != nil {
		t.Fatal(err)
	}
	return func(u rune) rune {
		r, _, _ := proc.Call(uintptr(u))
		return rune(uint16(r))
	}
}

func TestWindowsSixFenceUpcase(t *testing.T) {
	probe := physicalTempDir(t)
	start := time.Now()
	rep, refused := volumeClasses(t, probe)
	up := rtlUpcase(t)
	var pairs []upcasePair
	for u := rune(0); u < 0x10000; u++ {
		r, ok := rep[u]
		if !ok {
			continue
		}
		if v := up(u); v != u && probeableUnit(v) && rep[v] != r {
			if _, probed := rep[v]; !probed {
				continue
			}
			t.Errorf("the OS upcases %U to %U, and the volume keeps them apart", u, v)
		}
		if r != u {
			if up(u) != up(r) {
				t.Errorf("the volume matches %U with %U, which the OS upcases to %U and %U", u, r, up(u), up(r))
			}
			pairs = append(pairs, upcasePair{r, u})
		}
	}
	t.Logf("the volume at %s matches %d units with another, refused %d names, probed in %v", probe, len(pairs), refused, time.Since(start))
	if refused > 64 {
		t.Fatalf("the volume refused %d of the probe names", refused)
	}
	if len(pairs) < 900 {
		t.Fatalf("the volume matches only %d units with another", len(pairs))
	}
	for _, p := range pairs {
		if strings.ToLower(string(p.stored)) != strings.ToLower(string(p.asked)) {
			t.Errorf("the volume matches %U with %U, which lowercasing keeps apart", p.asked, p.stored)
		}
	}
	for _, c := range []struct{ a, b rune }{{0x03c2, 0x03c3}, {0x0131, 'I'}, {0x017f, 'S'}, {0x0130, 'i'}} {
		if rep[c.a] == rep[c.b] {
			t.Errorf("the volume matches %U with %U", c.a, c.b)
		}
	}
	if t.Failed() {
		return
	}

	t.Run("every pair the volume matches is fenced", func(t *testing.T) {
		s := newSixShare(t)
		share := filepath.Join(s.ext, "share")
		for i := 0; i*100 < len(pairs); i++ {
			chunk := pairs[i*100 : min(len(pairs), (i+1)*100)]
			var stored, asked []rune
			for _, p := range chunk {
				stored = append(stored, p.stored)
				asked = append(asked, p.asked)
			}
			fencedDir := filepath.Join(share, fmt.Sprintf("c%02d-%s", i, string(stored)))
			askedDir := filepath.Join(share, fmt.Sprintf("c%02d-%s", i, string(asked)))
			writeFile(t, filepath.Join(fencedDir, "notes.txt"), "secret")
			if !sameName(t, fencedDir, askedDir) {
				t.Fatalf("the volume keeps %+q and %+q apart", fencedDir, askedDir)
			}
			junctionTo(t, fencedDir, filepath.Join(s.root, fmt.Sprintf("upcase-%02d", i)))
			s.waitFenced(fencedDir)
			if !hostfs.Fenced(filepath.Join(askedDir, "notes.txt")) {
				for _, p := range chunk {
					t.Logf("in chunk %d: %U stored, %U asked", i, p.stored, p.asked)
				}
				t.Errorf("%+q, which the volume matches with the fenced %+q, is not fenced", askedDir, fencedDir)
			}
		}
	})

	t.Run("names the volume matches in another case", func(t *testing.T) {
		for _, c := range []struct{ fenced, asked string }{
			{"Private", "PRIVATE"},
			{"Caf\u00e9", "CAF\u00c9"},
			{"\u03bb\u03cc\u03b3\u03bf\u03c3", "\u039b\u038c\u0393\u039f\u03a3"},
		} {
			s := newSixShare(t)
			share := filepath.Join(s.ext, "share")
			writeFile(t, filepath.Join(share, c.fenced, "notes.txt"), "secret")
			if !sameName(t, filepath.Join(share, c.fenced), filepath.Join(share, c.asked)) {
				t.Fatalf("the volume keeps %+q and %+q apart", c.fenced, c.asked)
			}
			s.serve(share + ":share")
			junctionTo(t, filepath.Join(share, c.fenced), filepath.Join(s.root, "browser-coding-agent-chrome"))
			s.waitFenced(filepath.Join(share, c.fenced, "notes.txt"))
			for _, args := range []map[string]any{
				{"op": "open", "path": c.fenced + "/notes.txt"},
				{"op": "open", "path": c.asked + "/notes.txt"},
				{"op": "open", "path": c.asked + "/new.txt", "write": true, "create": true},
				{"op": "stat", "path": c.asked},
				{"op": "list", "path": c.asked},
				{"op": "rename", "from": c.asked, "to": "moved"},
				{"op": "rmdir", "path": c.asked},
				{"op": "unlink", "path": c.asked + "/notes.txt"},
			} {
				args["mount"] = "share"
				s.want("EACCES", args)
			}
			if got := readFile(t, filepath.Join(share, c.fenced, "notes.txt")); got != "secret" {
				t.Fatalf("the fenced file now holds %q", got)
			}
		}
	})

	t.Run("names the volume keeps apart stay apart", func(t *testing.T) {
		for _, c := range []struct{ fenced, asked string }{
			{nfcCafe, nfdCafe},
			{"\u03bb\u03cc\u03b3\u03bf\u03c2", "\u03bb\u03cc\u03b3\u03bf\u03c3"},
		} {
			s := newSixShare(t)
			share := filepath.Join(s.ext, "share")
			writeFile(t, filepath.Join(share, c.fenced, "notes.txt"), "secret")
			if sameName(t, filepath.Join(share, c.fenced), filepath.Join(share, c.asked)) {
				t.Fatalf("the volume matches %+q with %+q", c.fenced, c.asked)
			}
			makeDistinct(t, filepath.Join(share, c.fenced), filepath.Join(share, c.asked), "notes.txt", "shared")
			s.serve(share + ":share")
			junctionTo(t, filepath.Join(share, c.fenced), filepath.Join(s.root, "browser-coding-agent-chrome"))
			s.waitFenced(filepath.Join(share, c.fenced, "notes.txt"))
			s.want("EACCES", map[string]any{"mount": "share", "op": "open", "path": c.fenced + "/notes.txt"})
			if hostfs.Fenced(filepath.Join(share, c.asked)) {
				t.Fatalf("%+q, a folder of its own, is fenced", c.asked)
			}
			fh := s.fh(map[string]any{"mount": "share", "op": "open", "path": c.asked + "/notes.txt"})
			if _, body, code := s.call(map[string]any{"mount": "share", "op": "read", "fh": fh, "offset": 0, "size": 6}); code != "" || string(body) != "shared" {
				t.Fatalf("a read of %+q: %q %q", c.asked, body, code)
			}
			s.want("", map[string]any{"mount": "share", "op": "release", "fh": fh})
		}
	})
}
