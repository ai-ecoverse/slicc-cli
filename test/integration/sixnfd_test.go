package integration

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	hostfs "github.com/ai-ecoverse/slicc-cli/internal/caps/fs"
	"github.com/ai-ecoverse/slicc-cli/internal/link"
)

const (
	nfcCafe = "Caf\u00e9"
	nfdCafe = "Cafe\u0301"
)

var (
	marksBelowLast  = "a" + strings.Repeat("\u0301", 30) + "\u0323"
	marksBelowFirst = "a\u0323" + strings.Repeat("\u0301", 30)
)

type watchSeen struct {
	Mount string   `json:"mount"`
	Paths []string `json:"paths"`
	All   bool     `json:"all"`
	Ping  int      `json:"ping"`
}

func sameName(t *testing.T, a, b string) bool {
	t.Helper()
	fa, err := os.Lstat(a)
	if err != nil {
		t.Fatal(err)
	}
	fb, err := os.Lstat(b)
	if errors.Is(err, fs.ErrNotExist) {
		return false
	}
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(fa, fb) {
		t.Fatalf("%+q already exists next to %+q as an entry of its own", b, a)
	}
	return true
}

func makeDistinct(t *testing.T, a, b, name, contents string) {
	t.Helper()
	writeFile(t, filepath.Join(b, name), contents)
	fa, errA := os.Lstat(a)
	fb, errB := os.Lstat(b)
	if errA != nil || errB != nil || os.SameFile(fa, fb) {
		t.Fatalf("%+q and %+q are not two entries: %v %v", a, b, errA, errB)
	}
}

func foldedFenced(alias bool) bool {
	return alias || runtime.GOOS == "darwin"
}

func (s *sixShare) watchLines(st *link.Stream, until string) []watchSeen {
	s.t.Helper()
	_ = st.SetReadDeadline(time.Now().Add(10 * time.Second))
	var raw []byte
	var lines []watchSeen
	buf := make([]byte, 4096)
	for {
		for {
			i := bytes.IndexByte(raw, '\n')
			if i < 0 {
				break
			}
			var l watchSeen
			if err := json.Unmarshal(raw[:i], &l); err != nil {
				s.t.Fatalf("watch line %q: %v", raw[:i], err)
			}
			raw = raw[i+1:]
			if l.Ping != 0 {
				continue
			}
			lines = append(lines, l)
			if slices.Contains(l.Paths, until) {
				return lines
			}
		}
		n, err := st.Read(buf)
		if err != nil {
			s.t.Fatalf("watch before %q: %v after %+v", until, err, lines)
		}
		raw = append(raw, buf[:n]...)
	}
}

func exactLines(t *testing.T, lines []watchSeen, mount string, count int, want ...string) {
	t.Helper()
	var got []string
	for _, l := range lines {
		if l.Mount != mount || l.All {
			t.Fatalf("watch line %+v, want only paths %q on %s: %+v", l, want, mount, lines)
		}
		for _, p := range l.Paths {
			if !slices.Contains(got, p) {
				got = append(got, p)
			}
		}
	}
	slices.Sort(got)
	want = slices.Clone(want)
	slices.Sort(want)
	if !slices.Equal(got, want) || (count > 0 && len(lines) != count) {
		t.Fatalf("watch showed %+v, want paths %q in %d lines", lines, want, count)
	}
}

func TestSixLinkFenceFollowsTheVolumesNameMatching(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("TestWindowsSixFenceUpcase holds the Windows rows")
	}
	t.Run("fresh lookups in another spelling", func(t *testing.T) {
		for _, c := range []struct{ fenced, asked string }{
			{nfcCafe, nfdCafe},
			{nfdCafe, nfcCafe},
			{"Private", "PRIVATE"},
			{"Stra\u00dfe", "STRASSE"},
			{"\u03bb\u03cc\u03b3\u03bf\u03c2", "\u039b\u038c\u0393\u039f\u03a3"},
			{"\ufb01le", "FILE"},
			{"\u03bb\u03cc\u03b3\u03bf\u03c2", "\u03bb\u03cc\u03b3\u03bf\u03c3"},
			{"\u212aeys", "keys"},
			{marksBelowLast, marksBelowFirst},
			{marksBelowFirst, marksBelowLast},
		} {
			s := newSixShare(t)
			share := filepath.Join(s.ext, "share")
			writeFile(t, filepath.Join(share, c.fenced, "notes.txt"), "secret")
			alias := sameName(t, filepath.Join(share, c.fenced), filepath.Join(share, c.asked))
			if !alias {
				makeDistinct(t, filepath.Join(share, c.fenced), filepath.Join(share, c.asked), "notes.txt", "shared")
			}
			s.serve(share + ":share")
			s.linkSix("browser-coding-agent-chrome", filepath.Join(share, c.fenced))
			s.waitFenced(filepath.Join(share, c.fenced, "notes.txt"))
			s.want("EACCES", map[string]any{"mount": "share", "op": "open", "path": c.fenced + "/notes.txt"})
			if !foldedFenced(alias) {
				if hostfs.Fenced(filepath.Join(share, c.asked)) {
					t.Errorf("%+q, a folder of its own next to the fenced %+q, is fenced", c.asked, c.fenced)
					continue
				}
				fh := s.fh(map[string]any{"mount": "share", "op": "open", "path": c.asked + "/notes.txt", "write": true})
				if code := s.write(fh, "SHARED"); code != "" {
					t.Errorf("a write to %+q: %q", c.asked, code)
				}
				if _, body, code := s.call(map[string]any{"mount": "share", "op": "read", "fh": fh, "offset": 0, "size": 6}); code != "" || string(body) != "SHARED" {
					t.Errorf("a read of %+q: %q %q", c.asked, body, code)
				}
				s.want("", map[string]any{"mount": "share", "op": "release", "fh": fh})
				s.want("", map[string]any{"mount": "share", "op": "rename", "from": c.asked, "to": "moved"})
				continue
			}
			if !hostfs.Fenced(filepath.Join(share, c.asked, "notes.txt")) {
				t.Errorf("%+q, spelled like %+q after folding (same entry: %v), is not fenced", c.asked, c.fenced, alias)
				continue
			}
			for _, args := range []map[string]any{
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
	t.Run("links back into the folder in another spelling stay outside", func(t *testing.T) {
		s := newSixShare(t)
		share := filepath.Join(s.ext, nfcCafe)
		writeFile(t, filepath.Join(share, "notes.txt"), "notes")
		for name, target := range map[string]string{"nfd": filepath.Join(s.ext, nfdCafe), "upper": filepath.Join(s.ext, "CAF\u00c9")} {
			if !sameName(t, share, target) {
				makeDistinct(t, share, target, "notes.txt", "elsewhere")
			}
			symlinkOrSkip(t, target, filepath.Join(share, name))
		}
		symlinkOrSkip(t, share, filepath.Join(share, "same"))
		s.serve(share + ":share")
		s.want("", map[string]any{"mount": "share", "op": "stat", "path": "same/notes.txt"})
		s.want("EACCES", map[string]any{"mount": "share", "op": "stat", "path": "nfd/notes.txt"})
		s.want("EACCES", map[string]any{"mount": "share", "op": "stat", "path": "upper/notes.txt"})
	})
	t.Run("ancestors in another spelling", func(t *testing.T) {
		s := newSixShare(t)
		share := filepath.Join(s.ext, "share")
		writeFile(t, filepath.Join(share, nfcCafe, "six", "Default", "Preferences"), "prefs")
		alias := sameName(t, filepath.Join(share, nfcCafe), filepath.Join(share, nfdCafe))
		if !alias {
			makeDistinct(t, filepath.Join(share, nfcCafe), filepath.Join(share, nfdCafe), "six/ordinary.txt", "ordinary")
		}
		s.serve(share + ":share")
		s.linkSix("browser-coding-agent-chrome", filepath.Join(share, nfcCafe, "six"))
		s.waitFenced(filepath.Join(share, nfcCafe, "six"))
		s.want("EACCES", map[string]any{"mount": "share", "op": "rename", "from": nfcCafe, "to": "moved"})
		if foldedFenced(alias) {
			s.want("EACCES", map[string]any{"mount": "share", "op": "rename", "from": nfdCafe, "to": "moved"})
			s.want("EACCES", map[string]any{"mount": "share", "op": "rmdir", "path": nfdCafe})
		} else {
			s.want("", map[string]any{"mount": "share", "op": "rename", "from": nfdCafe, "to": "moved"})
		}
		if _, err := os.Stat(filepath.Join(share, nfcCafe, "six", "Default", "Preferences")); err != nil {
			t.Fatalf("the folder above six's profile moved: %v", err)
		}
	})
	t.Run("handles opened in another spelling", func(t *testing.T) {
		s := newSixShare(t)
		share := filepath.Join(s.ext, "share")
		notes := filepath.Join(share, nfcCafe, "notes.txt")
		writeFile(t, notes, "before")
		alias := sameName(t, filepath.Join(share, nfcCafe), filepath.Join(share, nfdCafe))
		if !alias {
			makeDistinct(t, filepath.Join(share, nfcCafe), filepath.Join(share, nfdCafe), "notes.txt", "before")
		}
		s.serve(share + ":share")
		w := s.fh(map[string]any{"mount": "share", "op": "open", "path": nfdCafe + "/notes.txt", "write": true})
		r := s.fh(map[string]any{"mount": "share", "op": "open", "path": nfdCafe + "/notes.txt"})
		s.linkSix("browser-coding-agent-chrome", filepath.Join(share, nfcCafe))
		s.waitFenced(notes)
		if !foldedFenced(alias) {
			if code := s.write(w, "after!"); code != "" {
				t.Fatalf("a write on a handle in a folder of its own: %q", code)
			}
			if _, body, code := s.call(map[string]any{"mount": "share", "op": "read", "fh": r, "offset": 0, "size": 6}); code != "" || string(body) != "after!" {
				t.Fatalf("a read on a handle in a folder of its own: %q %q", body, code)
			}
			s.want("", map[string]any{"mount": "share", "op": "release", "fh": w})
			s.want("", map[string]any{"mount": "share", "op": "release", "fh": r})
			return
		}
		if code := s.write(w, "after"); code != "EACCES" {
			t.Fatalf("a write on a handle opened in another spelling: %q", code)
		}
		s.want("EACCES", map[string]any{"mount": "share", "op": "read", "fh": r, "offset": 0, "size": 6})
		if got := readFile(t, notes); got != "before" {
			t.Fatalf("the fenced file now holds %q", got)
		}
		s.released(w, "share")
		s.released(r, "share")
	})
	t.Run("mounts and their watches in another spelling", func(t *testing.T) {
		s := newSixShare(t)
		data := filepath.Join(s.ext, nfcCafe)
		makeSixTree(t, data, "")
		asked := filepath.Join(s.ext, nfdCafe)
		alias := sameName(t, data, asked)
		if !alias {
			makeDistinct(t, data, asked, "Default/Preferences", "ordinary")
		}
		time.Sleep(time.Second)
		s.serve(asked + ":six")
		held := s.fh(map[string]any{"mount": "six", "op": "open", "path": "Default/Preferences"})
		watching, code := s.open(map[string]any{"op": "watch", "mounts": []string{"six"}})
		if code != "" {
			t.Fatalf("watch before the fence: %s", code)
		}
		time.Sleep(300 * time.Millisecond)
		s.linkSix("browser-coding-agent-chrome", data)
		s.waitFenced(data)
		if !foldedFenced(alias) {
			if hostfs.Fenced(asked) {
				t.Fatalf("%+q, a folder of its own, is fenced", asked)
			}
			s.want("", map[string]any{"mount": "six", "op": "stat", "path": ""})
			s.want("", map[string]any{"mount": "six", "op": "read", "fh": held, "offset": 0, "size": 1})
			writeFile(t, filepath.Join(asked, "marker.txt"), "m")
			exactLines(t, s.watchLines(watching, "marker.txt"), "six", 1, "marker.txt", "")
			_ = watching.CloseWrite()
			if mounts := hostfs.Load([]string{asked + ":again"}, nil); len(mounts) != 1 {
				t.Fatalf("a folder of its own is not shared again: %v", mounts)
			}
			return
		}
		if !hostfs.Fenced(asked) {
			t.Fatalf("%+q is not fenced once six links %+q", asked, data)
		}
		s.want("EACCES", map[string]any{"mount": "six", "op": "list", "path": ""})
		s.want("EACCES", map[string]any{"mount": "six", "op": "stat", "path": ""})
		s.want("EACCES", map[string]any{"op": "watch", "mounts": []string{"six"}})
		s.want("EACCES", map[string]any{"mount": "six", "op": "read", "fh": held, "offset": 0, "size": 1})
		if _, code := s.finish(watching); code != "EACCES" {
			t.Fatalf("the watch on a folder shared in another spelling ended with %q", code)
		}
		if mounts := hostfs.Load([]string{asked + ":again"}, nil); len(mounts) != 0 {
			t.Fatalf("a folder fenced in another spelling is shared again: %v", mounts)
		}
	})
	t.Run("watch drops changes in another spelling", func(t *testing.T) {
		s := newSixShare(t)
		share := filepath.Join(s.ext, "share")
		writeFile(t, filepath.Join(share, nfcCafe, "seed.txt"), "seed")
		alias := sameName(t, filepath.Join(share, nfcCafe), filepath.Join(share, nfdCafe))
		if !alias {
			makeDistinct(t, filepath.Join(share, nfcCafe), filepath.Join(share, nfdCafe), "seed.txt", "seed")
		}
		s.serve(share + ":share")
		s.linkSix("browser-coding-agent-chrome", filepath.Join(share, nfdCafe))
		s.waitFenced(filepath.Join(share, nfdCafe, "seed.txt"))
		time.Sleep(time.Second)
		watching, code := s.open(map[string]any{"op": "watch", "mounts": []string{"share"}})
		if code != "" {
			t.Fatalf("watch: %s", code)
		}
		time.Sleep(300 * time.Millisecond)
		writeFile(t, filepath.Join(share, nfcCafe, "hidden-change.txt"), "x")
		time.Sleep(300 * time.Millisecond)
		writeFile(t, filepath.Join(share, "marker.txt"), "m")
		lines := s.watchLines(watching, "marker.txt")
		if foldedFenced(alias) {
			exactLines(t, lines, "share", 1, "marker.txt", "")
		} else {
			exactLines(t, lines, "share", 0, "marker.txt", "", nfcCafe, nfcCafe+"/hidden-change.txt")
		}
		_ = watching.CloseWrite()
	})
	t.Run("watch of a folder shared in another spelling", func(t *testing.T) {
		s := newSixShare(t)
		disk := filepath.Join(s.ext, nfcCafe)
		writeFile(t, filepath.Join(disk, "seed.txt"), "seed")
		asked := filepath.Join(s.ext, nfdCafe)
		if !sameName(t, disk, asked) {
			makeDistinct(t, disk, asked, "seed.txt", "seed")
			disk = asked
		}
		time.Sleep(time.Second)
		s.serve(asked + ":share")
		watching, code := s.open(map[string]any{"op": "watch", "mounts": []string{"share"}})
		if code != "" {
			t.Fatalf("watch: %s", code)
		}
		time.Sleep(300 * time.Millisecond)
		writeFile(t, filepath.Join(disk, "changed.txt"), "c")
		exactLines(t, s.watchLines(watching, "changed.txt"), "share", 1, "changed.txt", "")
		_ = watching.CloseWrite()
	})
}
