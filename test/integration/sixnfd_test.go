package integration

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	hostfs "github.com/ai-ecoverse/slicc-cli/internal/caps/fs"
	"github.com/ai-ecoverse/slicc-cli/internal/link"
)

const (
	nfcCafe = "Caf\u00e9"
	nfdCafe = "Cafe\u0301"
)

func (s *sixShare) watchUntil(st *link.Stream, want string) []byte {
	s.t.Helper()
	_ = st.SetReadDeadline(time.Now().Add(10 * time.Second))
	var seen []byte
	buf := make([]byte, 4096)
	for !bytes.Contains(seen, []byte(want)) {
		n, err := st.Read(buf)
		if err != nil {
			s.t.Fatalf("watch before %q: %v after %q", want, err, seen)
		}
		seen = append(seen, buf[:n]...)
	}
	return seen
}

func TestSixLinkFenceFoldsNamesLikeMacOS(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS volumes fold case and Unicode normalization; this one doesn't")
	}
	t.Run("fresh lookups in another spelling", func(t *testing.T) {
		for _, c := range []struct{ disk, linked, asked string }{
			{nfcCafe, nfcCafe, nfdCafe},
			{nfcCafe, nfdCafe, nfcCafe},
			{"Stra\u00dfe", "Stra\u00dfe", "STRASSE"},
			{"\u03bb\u03cc\u03b3\u03bf\u03c2", "\u03bb\u03cc\u03b3\u03bf\u03c2", "\u039b\u038c\u0393\u039f\u03a3"},
			{"\ufb01le", "\ufb01le", "FILE"},
		} {
			s := newSixShare(t)
			share := filepath.Join(s.ext, "share")
			writeFile(t, filepath.Join(share, c.disk, "notes.txt"), "secret")
			writeFile(t, filepath.Join(share, "other.txt"), "other")
			s.serve(share + ":share")
			s.linkSix("browser-coding-agent-chrome", filepath.Join(share, c.linked))
			s.waitFenced(filepath.Join(share, c.linked, "notes.txt"))
			if !hostfs.Fenced(filepath.Join(share, c.asked, "notes.txt")) {
				t.Errorf("%q is not fenced once six links %q", c.asked, c.linked)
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
			if got := readFile(t, filepath.Join(share, c.disk, "notes.txt")); got != "secret" {
				t.Fatalf("the fenced file now holds %q", got)
			}
			if _, body, code := s.call(map[string]any{"mount": "share", "op": "open", "path": "other.txt"}); code != "" {
				t.Fatalf("a file outside the fence: %q %q", body, code)
			}
		}
	})
	t.Run("links back into the folder in another spelling stay outside", func(t *testing.T) {
		s := newSixShare(t)
		share := filepath.Join(s.ext, nfcCafe)
		writeFile(t, filepath.Join(share, "notes.txt"), "notes")
		for name, target := range map[string]string{"nfd": filepath.Join(s.ext, nfdCafe), "upper": filepath.Join(s.ext, "CAF\u00c9")} {
			symlinkOrSkip(t, target, filepath.Join(share, name))
		}
		symlinkOrSkip(t, share, filepath.Join(share, "same"))
		s.serve(share + ":share")
		s.want("", map[string]any{"mount": "share", "op": "stat", "path": "same/notes.txt"})
		s.want("EACCES", map[string]any{"mount": "share", "op": "stat", "path": "nfd/notes.txt"})
		s.want("EACCES", map[string]any{"mount": "share", "op": "stat", "path": "upper/notes.txt"})
	})
	t.Run("ancestors in the other spelling", func(t *testing.T) {
		s := newSixShare(t)
		share := filepath.Join(s.ext, "share")
		writeFile(t, filepath.Join(share, nfcCafe, "six", "Default", "Preferences"), "prefs")
		s.serve(share + ":share")
		s.linkSix("browser-coding-agent-chrome", filepath.Join(share, nfcCafe, "six"))
		s.waitFenced(filepath.Join(share, nfcCafe, "six"))
		s.want("EACCES", map[string]any{"mount": "share", "op": "rename", "from": nfdCafe, "to": "moved"})
		s.want("EACCES", map[string]any{"mount": "share", "op": "rmdir", "path": nfdCafe})
		if _, err := os.Stat(filepath.Join(share, nfcCafe, "six", "Default", "Preferences")); err != nil {
			t.Fatalf("the folder above six's profile moved: %v", err)
		}
	})
	t.Run("handles opened in the other spelling", func(t *testing.T) {
		s := newSixShare(t)
		share := filepath.Join(s.ext, "share")
		notes := filepath.Join(share, nfcCafe, "notes.txt")
		writeFile(t, notes, "before")
		s.serve(share + ":share")
		w := s.fh(map[string]any{"mount": "share", "op": "open", "path": nfdCafe + "/notes.txt", "write": true})
		r := s.fh(map[string]any{"mount": "share", "op": "open", "path": nfdCafe + "/notes.txt"})
		s.linkSix("browser-coding-agent-chrome", filepath.Join(share, nfcCafe))
		s.waitFenced(notes)
		if code := s.write(w, "after"); code != "EACCES" {
			t.Fatalf("a write on a handle opened in the other spelling: %q", code)
		}
		s.want("EACCES", map[string]any{"mount": "share", "op": "read", "fh": r, "offset": 0, "size": 6})
		if got := readFile(t, notes); got != "before" {
			t.Fatalf("the fenced file now holds %q", got)
		}
		s.released(w, "share")
		s.released(r, "share")
	})
	t.Run("mounts and their watches in the other spelling", func(t *testing.T) {
		s := newSixShare(t)
		data := filepath.Join(s.ext, nfcCafe)
		makeSixTree(t, data, "")
		asked := filepath.Join(s.ext, nfdCafe)
		s.serve(asked + ":six")
		held := s.fh(map[string]any{"mount": "six", "op": "open", "path": "Default/Preferences"})
		watching, code := s.open(map[string]any{"op": "watch", "mounts": []string{"six"}})
		if code != "" {
			t.Fatalf("watch before the fence: %s", code)
		}
		s.linkSix("browser-coding-agent-chrome", data)
		s.waitFenced(data)
		if !hostfs.Fenced(asked) {
			t.Fatalf("%q is not fenced once six links %q", asked, data)
		}
		s.want("EACCES", map[string]any{"mount": "six", "op": "list", "path": ""})
		s.want("EACCES", map[string]any{"mount": "six", "op": "stat", "path": ""})
		s.want("EACCES", map[string]any{"op": "watch", "mounts": []string{"six"}})
		s.want("EACCES", map[string]any{"mount": "six", "op": "read", "fh": held, "offset": 0, "size": 1})
		if _, code := s.finish(watching); code != "EACCES" {
			t.Fatalf("the watch on a folder shared in the other spelling ended with %q", code)
		}
		if mounts := hostfs.Load([]string{asked + ":again"}, nil); len(mounts) != 0 {
			t.Fatalf("a folder fenced in the other spelling is shared again: %v", mounts)
		}
	})
	t.Run("watch drops changes in the other spelling", func(t *testing.T) {
		s := newSixShare(t)
		share := filepath.Join(s.ext, "share")
		writeFile(t, filepath.Join(share, nfcCafe, "seed.txt"), "seed")
		s.serve(share + ":share")
		s.linkSix("browser-coding-agent-chrome", filepath.Join(share, nfdCafe))
		s.waitFenced(filepath.Join(share, nfdCafe, "seed.txt"))
		watching, code := s.open(map[string]any{"op": "watch", "mounts": []string{"share"}})
		if code != "" {
			t.Fatalf("watch: %s", code)
		}
		time.Sleep(300 * time.Millisecond)
		writeFile(t, filepath.Join(share, nfcCafe, "hidden-change.txt"), "x")
		time.Sleep(300 * time.Millisecond)
		writeFile(t, filepath.Join(share, "marker.txt"), "m")
		seen := s.watchUntil(watching, "marker.txt")
		if bytes.Contains(seen, []byte("hidden-change")) || bytes.Contains(seen, []byte(`"all"`)) {
			t.Fatalf("watch showed a change inside a folder fenced in the other spelling: %q", seen)
		}
		_ = watching.CloseWrite()
	})
	t.Run("watch of a folder shared in the other spelling", func(t *testing.T) {
		s := newSixShare(t)
		disk := filepath.Join(s.ext, nfcCafe)
		writeFile(t, filepath.Join(disk, "seed.txt"), "seed")
		s.serve(filepath.Join(s.ext, nfdCafe) + ":share")
		watching, code := s.open(map[string]any{"op": "watch", "mounts": []string{"share"}})
		if code != "" {
			t.Fatalf("watch: %s", code)
		}
		time.Sleep(300 * time.Millisecond)
		writeFile(t, filepath.Join(disk, "changed.txt"), "c")
		s.watchUntil(watching, `"changed.txt"`)
		_ = watching.CloseWrite()
	})
}

func TestSixLinkFenceKeepsSpellingsApartOffMacOS(t *testing.T) {
	if runtime.GOOS == "darwin" {
		t.Skip("macOS volumes fold case and Unicode normalization")
	}
	for _, c := range []struct{ fenced, other string }{
		{nfcCafe, nfdCafe},
		{"Stra\u00dfe", "STRASSE"},
	} {
		s := newSixShare(t)
		share := filepath.Join(s.ext, "share")
		writeFile(t, filepath.Join(share, c.fenced, "notes.txt"), "fenced")
		writeFile(t, filepath.Join(share, c.other, "notes.txt"), "shared")
		s.serve(share + ":share")
		s.linkSix("browser-coding-agent-chrome", filepath.Join(share, c.fenced))
		s.waitFenced(filepath.Join(share, c.fenced, "notes.txt"))
		s.want("EACCES", map[string]any{"mount": "share", "op": "open", "path": c.fenced + "/notes.txt"})
		if hostfs.Fenced(filepath.Join(share, c.other)) {
			t.Fatalf("%q, a different folder here, is fenced", c.other)
		}
		w := s.fh(map[string]any{"mount": "share", "op": "open", "path": c.other + "/notes.txt", "write": true})
		if code := s.write(w, "SHARED"); code != "" {
			t.Fatalf("a write to %q: %q", c.other, code)
		}
		if _, body, code := s.call(map[string]any{"mount": "share", "op": "read", "fh": w, "offset": 0, "size": 6}); code != "" || string(body) != "SHARED" {
			t.Fatalf("a read of %q: %q %q", c.other, body, code)
		}
		s.want("", map[string]any{"mount": "share", "op": "release", "fh": w})
		s.want("", map[string]any{"mount": "share", "op": "rename", "from": c.other, "to": "moved"})
	}
}
