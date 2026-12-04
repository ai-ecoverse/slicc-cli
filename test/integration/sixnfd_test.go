package integration

import (
	"bytes"
	"encoding/json"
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
	if err != nil {
		return false
	}
	return os.SameFile(fa, fb)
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

func onlyPaths(t *testing.T, lines []watchSeen, mount string, allowed ...string) {
	t.Helper()
	for _, l := range lines {
		if l.Mount != mount || l.All {
			t.Fatalf("watch line %+v, want only paths %q on %s: %+v", l, allowed, mount, lines)
		}
		for _, p := range l.Paths {
			if !slices.Contains(allowed, p) {
				t.Fatalf("watch showed %q, want only %q: %+v", p, allowed, lines)
			}
		}
	}
}

func TestSixLinkFenceFollowsTheVolumesNameMatching(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows keys fold case with ToLower, not the volume's upcase table")
	}
	t.Run("fresh lookups in another spelling", func(t *testing.T) {
		for _, c := range []struct{ fenced, asked string }{
			{nfcCafe, nfdCafe},
			{nfdCafe, nfcCafe},
			{"Private", "PRIVATE"},
			{"Stra\u00dfe", "STRASSE"},
			{"\u03bb\u03cc\u03b3\u03bf\u03c2", "\u039b\u038c\u0393\u039f\u03a3"},
			{"\ufb01le", "FILE"},
			{marksBelowLast, marksBelowFirst},
			{marksBelowFirst, marksBelowLast},
		} {
			s := newSixShare(t)
			share := filepath.Join(s.ext, "share")
			writeFile(t, filepath.Join(share, c.fenced, "notes.txt"), "secret")
			alias := sameName(t, filepath.Join(share, c.fenced), filepath.Join(share, c.asked))
			if !alias {
				writeFile(t, filepath.Join(share, c.asked, "notes.txt"), "shared")
			}
			s.serve(share + ":share")
			s.linkSix("browser-coding-agent-chrome", filepath.Join(share, c.fenced))
			s.waitFenced(filepath.Join(share, c.fenced, "notes.txt"))
			s.want("EACCES", map[string]any{"mount": "share", "op": "open", "path": c.fenced + "/notes.txt"})
			if !alias {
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
				t.Errorf("%+q, the same folder as %+q here, is not fenced", c.asked, c.fenced)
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
				writeFile(t, filepath.Join(target, "notes.txt"), "elsewhere")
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
			writeFile(t, filepath.Join(share, nfdCafe, "ordinary.txt"), "ordinary")
		}
		s.serve(share + ":share")
		s.linkSix("browser-coding-agent-chrome", filepath.Join(share, nfcCafe, "six"))
		s.waitFenced(filepath.Join(share, nfcCafe, "six"))
		s.want("EACCES", map[string]any{"mount": "share", "op": "rename", "from": nfcCafe, "to": "moved"})
		if alias {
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
			writeFile(t, filepath.Join(share, nfdCafe, "notes.txt"), "before")
		}
		s.serve(share + ":share")
		w := s.fh(map[string]any{"mount": "share", "op": "open", "path": nfdCafe + "/notes.txt", "write": true})
		r := s.fh(map[string]any{"mount": "share", "op": "open", "path": nfdCafe + "/notes.txt"})
		s.linkSix("browser-coding-agent-chrome", filepath.Join(share, nfcCafe))
		s.waitFenced(notes)
		if !alias {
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
			makeSixTree(t, asked, "")
		}
		s.serve(asked + ":six")
		held := s.fh(map[string]any{"mount": "six", "op": "open", "path": "Default/Preferences"})
		watching, code := s.open(map[string]any{"op": "watch", "mounts": []string{"six"}})
		if code != "" {
			t.Fatalf("watch before the fence: %s", code)
		}
		s.linkSix("browser-coding-agent-chrome", data)
		s.waitFenced(data)
		if !alias {
			if hostfs.Fenced(asked) {
				t.Fatalf("%+q, a folder of its own, is fenced", asked)
			}
			s.want("", map[string]any{"mount": "six", "op": "stat", "path": ""})
			s.want("", map[string]any{"mount": "six", "op": "read", "fh": held, "offset": 0, "size": 1})
			if mounts := hostfs.Load([]string{asked + ":again"}, nil); len(mounts) != 1 {
				t.Fatalf("a folder of its own is not shared again: %v", mounts)
			}
			_ = watching.CloseWrite()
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
			writeFile(t, filepath.Join(share, nfdCafe, "seed.txt"), "seed")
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
		if alias {
			onlyPaths(t, lines, "share", "marker.txt", "")
		} else {
			onlyPaths(t, lines, "share", "marker.txt", "", nfcCafe, nfcCafe+"/hidden-change.txt")
			if !slices.ContainsFunc(lines, func(l watchSeen) bool { return slices.Contains(l.Paths, nfcCafe+"/hidden-change.txt") }) {
				t.Fatalf("watch didn't show a change in a folder of its own: %+v", lines)
			}
		}
		_ = watching.CloseWrite()
	})
	t.Run("watch of a folder shared in another spelling", func(t *testing.T) {
		s := newSixShare(t)
		disk := filepath.Join(s.ext, nfcCafe)
		writeFile(t, filepath.Join(disk, "seed.txt"), "seed")
		asked := filepath.Join(s.ext, nfdCafe)
		if !sameName(t, disk, asked) {
			writeFile(t, filepath.Join(asked, "seed.txt"), "seed")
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
		onlyPaths(t, s.watchLines(watching, "changed.txt"), "share", "changed.txt", "")
		_ = watching.CloseWrite()
	})
}
