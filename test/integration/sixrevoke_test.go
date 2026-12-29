package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	hostfs "github.com/ai-ecoverse/slicc-cli/internal/caps/fs"
	"github.com/ai-ecoverse/slicc-cli/internal/link"
	"github.com/ai-ecoverse/slicc-cli/internal/node"
	"github.com/ai-ecoverse/slicc-cli/internal/policy"
)

type sixShare struct {
	t    *testing.T
	root string
	ext  string
	l    *link.Link
}

func newSixShare(t *testing.T) *sixShare {
	t.Helper()
	h := newFakeHome(t)
	for k, v := range envMap(h.env) {
		switch k {
		case "HOME", "USERPROFILE", "LOCALAPPDATA", "APPDATA", "XDG_STATE_HOME", "XDG_CONFIG_HOME":
			t.Setenv(k, v)
		}
	}
	t.Setenv("SLICC_USER_DATA_DIR", "")
	root := sixRootIn(h)
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	return &sixShare{t: t, root: root, ext: physicalTempDir(t)}
}

func (s *sixShare) serve(specs ...string) {
	t := s.t
	t.Helper()
	n := node.New(node.Config{Name: "six share node", Version: "test", Policy: policy.Local(), Exit: true})
	mounts := hostfs.Load(specs, nil)
	if len(mounts) != len(specs) {
		t.Fatalf("shared %d of %v", len(mounts), specs)
	}
	srv := hostfs.Register(n, mounts)
	conn := newPipeConn()
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = n.Serve(ctx, conn)
	}()
	t.Cleanup(func() {
		cancel()
		<-served
		_ = srv.Close()
	})
	s.l = conn.startPage(t, "six-share").l
}

func (s *sixShare) linkSix(name, target string) {
	s.t.Helper()
	symlinkOrSkip(s.t, target, filepath.Join(s.root, name))
}

func (s *sixShare) waitFenced(p string) {
	s.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !isFenced(s.t, p); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			s.t.Fatalf("%s is still shared", p)
		}
	}
}

func resetCode(err error) string {
	var re *link.ResetError
	if errors.As(err, &re) {
		return re.Code
	}
	return ""
}

func (s *sixShare) open(args map[string]any) (*link.Stream, string) {
	s.t.Helper()
	payload := map[string]any{"kind": "fs"}
	for k, v := range args {
		payload[k] = v
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	st, err := s.l.Open(ctx, payload, link.OpenOptions{})
	if err != nil {
		if code := resetCode(err); code != "" {
			return nil, code
		}
		s.t.Fatalf("open %v: %v", args, err)
	}
	return st, ""
}

func (s *sixShare) finish(st *link.Stream) ([]byte, string) {
	s.t.Helper()
	_ = st.SetReadDeadline(time.Now().Add(10 * time.Second))
	body, err := io.ReadAll(st)
	if err != nil {
		code := resetCode(err)
		if code == "" {
			s.t.Fatalf("stream: %v", err)
		}
		return body, code
	}
	return body, ""
}

func (s *sixShare) call(args map[string]any) (map[string]any, []byte, string) {
	s.t.Helper()
	st, code := s.open(args)
	if code != "" {
		return nil, nil, code
	}
	_ = st.CloseWrite()
	var opened map[string]any
	_ = json.Unmarshal(st.OpenedPayload(), &opened)
	body, code := s.finish(st)
	return opened, body, code
}

func (s *sixShare) want(code string, args map[string]any) {
	s.t.Helper()
	if _, _, got := s.call(args); got != code {
		s.t.Fatalf("%v: got %q, want %q", args, got, code)
	}
}

func (s *sixShare) fh(args map[string]any) float64 {
	s.t.Helper()
	opened, _, code := s.call(args)
	if code != "" {
		s.t.Fatalf("%v: %s", args, code)
	}
	return opened["fh"].(float64)
}

func (s *sixShare) write(fh float64, data string) string {
	s.t.Helper()
	st, code := s.open(map[string]any{"mount": "share", "op": "write", "fh": fh, "offset": 0})
	if code != "" {
		return code
	}
	_, _ = st.Write([]byte(data))
	_ = st.CloseWrite()
	_, code = s.finish(st)
	return code
}

func (s *sixShare) released(fh float64, mount string) {
	s.t.Helper()
	opened, _, code := s.call(map[string]any{"mount": mount, "op": "release", "fh": fh})
	if code != "" {
		s.t.Fatalf("release of a fenced handle on %s: %s", mount, code)
	}
	if _, ok := opened["attr"]; ok {
		s.t.Fatalf("release of a fenced handle on %s shows its attributes: %v", mount, opened)
	}
}

func openHere(p string) bool {
	return openIn(os.Getpid(), p)
}

func TestSixLinkRevokesOpenHandles(t *testing.T) {
	s := newSixShare(t)
	share := filepath.Join(s.ext, "share")
	notes := filepath.Join(share, "data", "notes.txt")
	writeFile(t, notes, "before")
	writeFile(t, filepath.Join(share, "other.txt"), "other")
	s.serve(share + ":share")
	w := s.fh(map[string]any{"mount": "share", "op": "open", "path": "data/notes.txt", "write": true})
	r := s.fh(map[string]any{"mount": "share", "op": "open", "path": "data/notes.txt"})
	o := s.fh(map[string]any{"mount": "share", "op": "open", "path": "other.txt", "write": true})
	if runtime.GOOS == "linux" && !openHere(notes) {
		t.Fatal("the write handle holds no descriptor")
	}
	s.linkSix("browser-coding-agent-chrome", filepath.Join(share, "data"))
	s.waitFenced(notes)
	if runtime.GOOS == "linux" {
		for deadline := time.Now().Add(10 * time.Second); openHere(notes); time.Sleep(50 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("the write handle's descriptor stayed open after its file was fenced")
			}
		}
	}
	if code := s.write(w, "after"); code != "EACCES" {
		t.Fatalf("a write on a handle opened before the fence: %q", code)
	}
	s.want("EACCES", map[string]any{"mount": "share", "op": "read", "fh": w, "offset": 0, "size": 6})
	s.want("EACCES", map[string]any{"mount": "share", "op": "read", "fh": r, "offset": 0, "size": 6})
	if code := s.write(w, ""); code != "EACCES" {
		t.Fatalf("an empty write on a handle opened before the fence: %q", code)
	}
	if runtime.GOOS != "windows" {
		s.want("EACCES", map[string]any{"mount": "share", "op": "setattr", "fh": w, "size": 0})
	}
	s.released(w, "share")
	s.want("EBADF", map[string]any{"mount": "share", "op": "release", "fh": w})
	if got := readFile(t, notes); got != "before" {
		t.Fatalf("the fenced file now holds %q", got)
	}
	if code := s.write(o, "changed"); code != "" {
		t.Fatalf("a write on a handle outside the fence: %q", code)
	}
	if _, body, code := s.call(map[string]any{"mount": "share", "op": "read", "fh": o, "offset": 0, "size": 7}); code != "" || string(body) != "changed" {
		t.Fatalf("a read outside the fence: %q %q", body, code)
	}
	s.want("", map[string]any{"mount": "share", "op": "release", "fh": o})
}

func TestSixLinkFencesMountRootsAndStopsTheirWatches(t *testing.T) {
	s := newSixShare(t)
	data := filepath.Join(s.ext, "six-data")
	makeSixTree(t, data, "")
	keep := filepath.Join(s.ext, "keep")
	writeFile(t, filepath.Join(keep, "k.txt"), "k")
	s.serve(data+":six", keep+":keep")
	held := s.fh(map[string]any{"mount": "six", "op": "open", "path": "Default/Preferences", "write": true})
	if _, body, code := s.call(map[string]any{"mount": "six", "op": "list", "path": ""}); code != "" || !bytes.Contains(body, []byte(`"Default"`)) {
		t.Fatalf("list before the fence: %q %q", body, code)
	}
	sixWatch, code := s.open(map[string]any{"op": "watch", "mounts": []string{"six"}})
	if code != "" {
		t.Fatalf("watch before the fence: %s", code)
	}
	keepWatch, code := s.open(map[string]any{"op": "watch", "mounts": []string{"keep"}})
	if code != "" {
		t.Fatalf("watch on keep: %s", code)
	}
	s.linkSix("browser-coding-agent-chrome-5720", data)
	s.waitFenced(data)
	for _, args := range []map[string]any{
		{"op": "list", "path": ""},
		{"op": "stat", "path": ""},
		{"op": "statfs"},
		{"op": "open", "path": "Default/Preferences"},
	} {
		args["mount"] = "six"
		s.want("EACCES", args)
	}
	s.want("EACCES", map[string]any{"op": "watch", "mounts": []string{"six"}})
	s.want("EACCES", map[string]any{"mount": "six", "op": "read", "fh": held, "offset": 0, "size": 1})
	s.released(held, "six")
	s.want("EBADF", map[string]any{"mount": "six", "op": "release", "fh": held})
	if _, code := s.finish(sixWatch); code != "EACCES" {
		t.Fatalf("the watch on a folder that is now fenced ended with %q", code)
	}
	writeFile(t, filepath.Join(keep, "k2.txt"), "k2")
	_ = keepWatch.SetReadDeadline(time.Now().Add(10 * time.Second))
	var seen []byte
	buf := make([]byte, 4096)
	for !bytes.Contains(seen, []byte("k2.txt")) {
		n, err := keepWatch.Read(buf)
		if err != nil {
			t.Fatalf("the watch on a folder outside the fence: %v after %q", err, seen)
		}
		seen = append(seen, buf[:n]...)
	}
	_ = keepWatch.CloseWrite()
	if _, body, code := s.call(map[string]any{"mount": "keep", "op": "list", "path": ""}); code != "" || !bytes.Contains(body, []byte("k2.txt")) {
		t.Fatalf("list outside the fence: %q %q", body, code)
	}
}

func (s *sixShare) linkUnseen(name, target string) {
	s.t.Helper()
	s.linkSix(name, target)
	time.Sleep(2 * linkedRefreshForRows)
	if hostfs.Published(target) {
		s.t.Fatalf("%s was fenced by a scan outside the stream", target)
	}
}

const linkedRefreshForRows = 200 * time.Millisecond

func TestSixLinkStopsStreamsInFlight(t *testing.T) {
	big := bytes.Repeat([]byte("r"), 1<<20)
	t.Run("read", func(t *testing.T) {
		s := newSixShare(t)
		share := filepath.Join(s.ext, "share")
		data := filepath.Join(share, "data")
		writeFile(t, filepath.Join(data, "big.bin"), string(big))
		s.serve(share + ":share")
		rh := s.fh(map[string]any{"mount": "share", "op": "open", "path": "data/big.bin"})
		reading, code := s.open(map[string]any{"mount": "share", "op": "read", "fh": rh, "offset": 0, "size": len(big)})
		if code != "" {
			t.Fatalf("read: %s", code)
		}
		_ = reading.CloseWrite()
		bh := s.fh(map[string]any{"mount": "share", "op": "open", "path": "data/big.bin", "write": true})
		pinnedRead, code := s.open(map[string]any{"mount": "share", "op": "read", "fh": bh, "offset": 0, "size": len(big)})
		if code != "" {
			t.Fatalf("read on a write handle: %s", code)
		}
		_ = pinnedRead.CloseWrite()
		s.linkUnseen("browser-coding-agent-chrome", data)
		if body, code := s.finish(reading); code != "EACCES" || len(body) >= len(big) {
			t.Fatalf("a read in flight when its file was fenced: %d bytes, %q", len(body), code)
		}
		if body, code := s.finish(pinnedRead); code != "EACCES" || len(body) >= len(big) {
			t.Fatalf("a read on a write handle in flight when its file was fenced: %d bytes, %q", len(body), code)
		}
	})
	t.Run("write", func(t *testing.T) {
		s := newSixShare(t)
		share := filepath.Join(s.ext, "share")
		data := filepath.Join(share, "data")
		if err := os.MkdirAll(data, 0o755); err != nil {
			t.Fatal(err)
		}
		s.serve(share + ":share")
		wh := s.fh(map[string]any{"mount": "share", "op": "open", "path": "data/new.bin", "create": true, "write": true})
		writing, code := s.open(map[string]any{"mount": "share", "op": "write", "fh": wh, "offset": 0})
		if code != "" {
			t.Fatalf("write: %s", code)
		}
		const part = 64 * 1024
		if _, err := writing.Write(bytes.Repeat([]byte("a"), part)); err != nil {
			t.Fatal(err)
		}
		newBin := filepath.Join(data, "new.bin")
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			if fi, err := os.Stat(newBin); err == nil && fi.Size() == part {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("the first part of the write never landed")
			}
		}
		s.linkUnseen("browser-coding-agent-chrome", data)
		_, _ = writing.Write(bytes.Repeat([]byte("b"), part))
		_ = writing.CloseWrite()
		if _, code := s.finish(writing); code != "EACCES" {
			t.Fatalf("a write in flight when its file was fenced ended with %q", code)
		}
		if fi, err := os.Stat(newBin); err != nil || fi.Size() != part {
			t.Fatalf("a write went on after its file was fenced: %v %v", fi.Size(), err)
		}
	})
	t.Run("list", func(t *testing.T) {
		s := newSixShare(t)
		share := filepath.Join(s.ext, "share")
		data := filepath.Join(share, "data")
		const files = 3000
		for i := range files {
			writeFile(t, filepath.Join(data, "many", fmt.Sprintf("%s%05d", strings.Repeat("n", 90), i)), "")
		}
		s.serve(share + ":share")
		listing, code := s.open(map[string]any{"mount": "share", "op": "list", "path": "data/many"})
		if code != "" {
			t.Fatalf("list: %s", code)
		}
		_ = listing.CloseWrite()
		s.linkUnseen("browser-coding-agent-chrome", data)
		if body, code := s.finish(listing); code != "EACCES" || bytes.Count(body, []byte("\n")) >= files {
			t.Fatalf("a list in flight when its folder was fenced: %d lines, %q", bytes.Count(body, []byte("\n")), code)
		}
	})
}

func TestSixLinkRevokesTheRequestedSpelling(t *testing.T) {
	s := newSixShare(t)
	share := filepath.Join(s.ext, "share")
	actual := filepath.Join(share, "real")
	notes := filepath.Join(actual, "notes.txt")
	writeFile(t, notes, "before")
	const files = 3000
	for i := range files {
		writeFile(t, filepath.Join(actual, "many", fmt.Sprintf("%s%05d", strings.Repeat("n", 90), i)), "")
	}
	via := filepath.Join(share, "via")
	symlinkOrSkip(t, "real", via)
	s.serve(share + ":share")
	w := s.fh(map[string]any{"mount": "share", "op": "open", "path": "via/notes.txt", "write": true})
	listing, code := s.open(map[string]any{"mount": "share", "op": "list", "path": "via/many"})
	if code != "" {
		t.Fatalf("list: %s", code)
	}
	_ = listing.CloseWrite()
	if err := os.Remove(via); err != nil {
		t.Fatal(err)
	}
	s.linkSix("browser-coding-agent-chrome", via)
	s.waitFenced(filepath.Join(via, "notes.txt"))
	if isFenced(t, notes) {
		t.Fatalf("%s, where the requested name led, is fenced too", notes)
	}
	if code := s.write(w, "after"); code != "EACCES" {
		t.Fatalf("a write on a handle opened through a name that is now fenced: %q", code)
	}
	if got := readFile(t, notes); got != "before" {
		t.Fatalf("the file opened through a fenced name now holds %q", got)
	}
	s.released(w, "share")
	if body, code := s.finish(listing); code != "EACCES" || bytes.Count(body, []byte("\n")) >= files {
		t.Fatalf("a list through a name that is now fenced: %d lines, %q", bytes.Count(body, []byte("\n")), code)
	}
}

func TestSixLinkFenceKeepsARetargetedTarget(t *testing.T) {
	s := newSixShare(t)
	first := filepath.Join(s.ext, "first")
	second := filepath.Join(s.ext, "second")
	makeSixTree(t, first, "")
	makeSixTree(t, second, "")
	entry := filepath.Join(s.root, "browser-coding-agent-chrome")
	if isFenced(t, first) {
		t.Fatalf("%s is fenced before six links to it", first)
	}
	s.linkSix("browser-coding-agent-chrome", first)
	s.waitFenced(filepath.Join(first, "Default", "Preferences"))
	if err := os.Remove(entry); err != nil {
		t.Fatal(err)
	}
	s.linkSix("browser-coding-agent-chrome", second)
	s.waitFenced(filepath.Join(second, "Default", "Preferences"))
	for end := time.Now().Add(time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if !isFenced(t, filepath.Join(first, "Default", "Preferences")) {
			t.Fatalf("%s, where six's profile was linked before, is shared again", first)
		}
	}
	if isFenced(t, filepath.Join(s.ext, "elsewhere")) {
		t.Errorf("%s, next to six's linked profiles, is fenced", filepath.Join(s.ext, "elsewhere"))
	}
}

func TestSixLinkStopsAReadThroughAMovedName(t *testing.T) {
	s := newSixShare(t)
	share := filepath.Join(s.ext, "share")
	big := strings.Repeat("r", 1<<20)
	writeFile(t, filepath.Join(share, "a", "f.bin"), big)
	writeFile(t, filepath.Join(share, "b", "f.bin"), big)
	via := filepath.Join(share, "via")
	symlinkOrSkip(t, "a", via)
	s.serve(share + ":share")
	fh := s.fh(map[string]any{"mount": "share", "op": "open", "path": "via/f.bin"})
	if err := os.Remove(via); err != nil {
		t.Fatal(err)
	}
	symlinkOrSkip(t, "b", via)
	reading, code := s.open(map[string]any{"mount": "share", "op": "read", "fh": fh, "offset": 0, "size": len(big)})
	if code != "" {
		t.Fatalf("read: %s", code)
	}
	_ = reading.CloseWrite()
	s.linkSix("browser-coding-agent-chrome", filepath.Join(share, "b"))
	s.waitFenced(filepath.Join(share, "b", "f.bin"))
	if body, code := s.finish(reading); code != "EACCES" || len(body) >= len(big) {
		t.Fatalf("a read of a file that is now fenced, reached through a name that moved since the open: %d bytes, %q", len(body), code)
	}
}
