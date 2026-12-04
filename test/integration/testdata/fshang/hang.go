package fs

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
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/link"
	"github.com/pion/webrtc/v4"
)

const (
	hangAnswer  = 10 * time.Second
	hangStalled = "stalled"
	hangEntry   = "browser-coding-agent-chrome"
)

type hangTree struct {
	six string
	ext string
}

func hangSamePath(a, b string) bool {
	if runtime.GOOS != "windows" {
		return a == b
	}
	trim := func(p string) string {
		if rest, ok := strings.CutPrefix(p, `\\?\UNC\`); ok {
			return `\\` + rest
		}
		return strings.TrimPrefix(p, `\\?\`)
	}
	return strings.EqualFold(filepath.Clean(trim(a)), filepath.Clean(trim(b)))
}

func hangVerdict(t *testing.T, p string) error {
	t.Helper()
	for deadline := time.Now().Add(hangAnswer); ; time.Sleep(20 * time.Millisecond) {
		if err := Check(p); !errors.Is(err, ErrUnchecked) {
			return err
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s is still unchecked", p)
		}
	}
}

func hangCurrent() *walk {
	scan.Lock()
	defer scan.Unlock()
	return scan.walk
}

func hangQuiet() {
	if w := hangCurrent(); w != nil {
		<-w.done
	}
}

func hangStale() {
	scan.Lock()
	scan.at = time.Time{}
	scan.Unlock()
}

func hangPhysical(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func newHangTree(t *testing.T) hangTree {
	t.Helper()
	home := hangPhysical(t)
	env := map[string]string{
		"HOME":                home,
		"USERPROFILE":         home,
		"LOCALAPPDATA":        filepath.Join(home, "Local"),
		"APPDATA":             filepath.Join(home, "Roaming"),
		"XDG_CONFIG_HOME":     filepath.Join(home, ".config"),
		"XDG_STATE_HOME":      filepath.Join(home, ".local", "state"),
		"SLICC_USER_DATA_DIR": "",
	}
	for k, v := range env {
		t.Setenv(k, v)
	}
	six := filepath.Join(home, ".local", "state", "slicc", "profiles")
	switch runtime.GOOS {
	case "darwin":
		six = filepath.Join(home, "Library", "Application Support", "Slicc", "profiles")
	case "windows":
		six = filepath.Join(home, "Local", "Slicc", "profiles")
	}
	if err := os.MkdirAll(six, 0o755); err != nil {
		t.Fatal(err)
	}
	return hangTree{six: six, ext: hangPhysical(t)}
}

func (tr hangTree) link(t *testing.T, target string) {
	t.Helper()
	at := filepath.Join(tr.six, hangEntry)
	_ = os.Remove(at)
	if err := os.Symlink(target, at); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("no symlinks here: %v", err)
		}
		t.Fatal(err)
	}
}

func hangWrite(t *testing.T, p, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func hangExchange(t *testing.T, page, node *webrtc.PeerConnection) {
	t.Helper()
	offer, err := page.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	ready := webrtc.GatheringCompletePromise(page)
	if err := page.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	<-ready
	if err := node.SetRemoteDescription(*page.LocalDescription()); err != nil {
		t.Fatal(err)
	}
	answer, err := node.CreateAnswer(nil)
	if err != nil {
		t.Fatal(err)
	}
	ready = webrtc.GatheringCompletePromise(node)
	if err := node.SetLocalDescription(answer); err != nil {
		t.Fatal(err)
	}
	<-ready
	if err := page.SetRemoteDescription(*node.LocalDescription()); err != nil {
		t.Fatal(err)
	}
}

type hangShare struct {
	t   *testing.T
	srv *Server
	l   *link.Link
}

func hangServe(t *testing.T, mounts ...Mount) *hangShare {
	t.Helper()
	srv := New(mounts, nil)
	api := link.NewAPI(link.APIOptions{Loopback: true})
	pagePC, err := api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	nodePC, err := api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	node, err := link.New(nodePC, link.RoleNode, link.Options{
		Hello:    link.Hello{Name: "hang node", Caps: []string{Cap}, Mounts: srv.Hello()},
		Handlers: map[string]link.Handler{Kind: srv.Handle},
	})
	if err != nil {
		t.Fatal(err)
	}
	page, err := link.New(pagePC, link.RolePage, link.Options{Hello: link.Hello{Name: "hang page"}})
	if err != nil {
		t.Fatal(err)
	}
	hangExchange(t, pagePC, nodePC)
	t.Cleanup(func() {
		_ = page.Close()
		_ = node.Close()
		_ = srv.Close()
	})
	select {
	case <-page.Ready():
	case <-time.After(15 * time.Second):
		t.Fatal("the link never came up")
	}
	return &hangShare{t: t, srv: srv, l: page}
}

func hangMount(t *testing.T, name, root string) Mount {
	t.Helper()
	mounts := Load([]string{root + ":" + name}, nil)
	if len(mounts) != 1 {
		t.Fatalf("%s was not shared", root)
	}
	return mounts[0]
}

func hangCode(err error) string {
	var re *link.ResetError
	if errors.As(err, &re) {
		return re.Code
	}
	return hangStalled
}

func (s *hangShare) open(args map[string]any) (*link.Stream, string) {
	payload := map[string]any{"kind": Kind}
	for k, v := range args {
		payload[k] = v
	}
	ctx, cancel := context.WithTimeout(context.Background(), hangAnswer)
	defer cancel()
	st, err := s.l.Open(ctx, payload, link.OpenOptions{})
	if err != nil {
		return nil, hangCode(err)
	}
	return st, ""
}

func (s *hangShare) finish(st *link.Stream) ([]byte, string) {
	_ = st.SetReadDeadline(time.Now().Add(hangAnswer))
	body, err := io.ReadAll(st)
	if err != nil {
		return body, hangCode(err)
	}
	return body, ""
}

func (s *hangShare) call(args map[string]any) (map[string]any, string) {
	st, code := s.open(args)
	if code != "" {
		return nil, code
	}
	_ = st.CloseWrite()
	var opened map[string]any
	_ = json.Unmarshal(st.OpenedPayload(), &opened)
	_, code = s.finish(st)
	return opened, code
}

func (s *hangShare) want(code string, args map[string]any) {
	s.t.Helper()
	if _, got := s.call(args); got != code {
		s.t.Fatalf("%v: got %q, want %q", args, got, code)
	}
}

func (s *hangShare) fh(args map[string]any) float64 {
	s.t.Helper()
	opened, code := s.call(args)
	if code != "" {
		s.t.Fatalf("%v: %s", args, code)
	}
	return opened["fh"].(float64)
}

func (s *hangShare) write(fh float64, data string) string {
	st, code := s.open(map[string]any{"mount": "share", "op": "write", "fh": fh, "offset": 0})
	if code != "" {
		return code
	}
	_, _ = st.Write([]byte(data))
	_ = st.CloseWrite()
	_, code = s.finish(st)
	return code
}

type walkHang struct {
	entered chan struct{}
	release chan struct{}
	scans   atomic.Int32
	enter   sync.Once
	free    sync.Once
	w       *walk
}

func hangWalksFor(t *testing.T, lapse bool) *walkHang {
	t.Helper()
	hangQuiet()
	h := &walkHang{entered: make(chan struct{}), release: make(chan struct{})}
	SetInterleave(func(point, _ string) {
		if point != "scan" {
			return
		}
		h.scans.Add(1)
		h.enter.Do(func() { close(h.entered) })
		<-h.release
	})
	t.Cleanup(func() {
		SetInterleave(nil)
		h.let()
	})
	for deadline := time.Now().Add(hangAnswer); h.w == nil; {
		hangStale()
		w := pending()
		select {
		case <-h.entered:
			h.w = w
		case <-w.done:
		case <-time.After(time.Until(deadline)):
			t.Fatal("no walk started")
		}
	}
	if lapse {
		h.w.lapse()
	}
	return h
}

func hangWalks(t *testing.T) *walkHang {
	t.Helper()
	return hangWalksFor(t, true)
}

func (h *walkHang) let() { h.free.Do(func() { close(h.release) }) }

func (h *walkHang) finish(t *testing.T) {
	t.Helper()
	h.let()
	select {
	case <-h.w.done:
	case <-time.After(hangAnswer):
		t.Fatal("the walk never ended")
	}
}

func (s *hangShare) handle(t *testing.T, fh float64) *handle {
	t.Helper()
	s.srv.mu.Lock()
	defer s.srv.mu.Unlock()
	for _, ss := range s.srv.sessions {
		ss.mu.Lock()
		h := ss.handles[uint64(fh)]
		ss.mu.Unlock()
		if h != nil {
			return h
		}
	}
	t.Fatalf("no handle %v", fh)
	return nil
}

func TestFenceHangRefusesEveryLookup(t *testing.T) {
	tr := newHangTree(t)
	share := filepath.Join(tr.ext, "share")
	far := filepath.Join(tr.ext, "far")
	hangWrite(t, filepath.Join(share, "a.txt"), "a")
	hangWrite(t, filepath.Join(share, "d", "inner.txt"), "inner")
	hangWrite(t, filepath.Join(far, "b.txt"), "b")
	s := hangServe(t, hangMount(t, "share", share), hangMount(t, "far", far))
	rh := s.fh(map[string]any{"mount": "share", "op": "open", "path": "a.txt"})
	wh := s.fh(map[string]any{"mount": "share", "op": "open", "path": "a.txt", "write": true})
	s.want("", map[string]any{"mount": "far", "op": "stat", "path": "b.txt"})
	h := hangWalks(t)
	for _, args := range []map[string]any{
		{"mount": "share", "op": "stat", "path": "a.txt"},
		{"mount": "far", "op": "stat", "path": "b.txt"},
		{"mount": "far", "op": "stat", "path": ""},
		{"mount": "share", "op": "open", "path": "a.txt"},
		{"mount": "share", "op": "open", "path": "new.txt", "create": true, "write": true},
		{"mount": "share", "op": "list", "path": "d"},
		{"mount": "share", "op": "read", "fh": rh, "offset": 0, "size": 1},
		{"mount": "share", "op": "statfs"},
		{"mount": "share", "op": "mkdir", "path": "made"},
		{"mount": "share", "op": "rename", "from": "a.txt", "to": "moved.txt"},
		{"op": "watch", "mounts": []string{"far"}},
	} {
		s.want("EAGAIN", args)
	}
	if code := s.write(wh, "w"); code != "EAGAIN" {
		t.Fatalf("a write while a walk hangs: %q", code)
	}
	for _, p := range []string{filepath.Join(share, "made"), filepath.Join(share, "new.txt"), filepath.Join(share, "moved.txt")} {
		if _, err := os.Lstat(p); err == nil {
			t.Fatalf("%s was made while a walk hung", p)
		}
	}
	if got, err := os.ReadFile(filepath.Join(share, "a.txt")); err != nil || string(got) != "a" {
		t.Fatalf("a.txt now holds %q, %v", got, err)
	}
	h.finish(t)
	s.want("", map[string]any{"mount": "far", "op": "stat", "path": "b.txt"})
	s.want("", map[string]any{"mount": "share", "op": "stat", "path": "a.txt"})
}

func TestFenceHangStartsOneWalk(t *testing.T) {
	tr := newHangTree(t)
	share := filepath.Join(tr.ext, "share")
	hangWrite(t, filepath.Join(share, "a.txt"), "a")
	s := hangServe(t, hangMount(t, "share", share))
	s.want("", map[string]any{"mount": "share", "op": "stat", "path": "a.txt"})
	h := hangWalks(t)
	start := time.Now()
	for range 5 {
		hangStale()
		var wg sync.WaitGroup
		codes := make([]string, 8)
		for i := range codes {
			wg.Go(func() {
				_, codes[i] = s.call(map[string]any{"mount": "share", "op": "stat", "path": "a.txt"})
			})
		}
		wg.Wait()
		for _, c := range codes {
			if c != "EAGAIN" {
				t.Fatalf("a lookup while a walk hangs: %q", c)
			}
		}
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("40 lookups past the walk's budget took %v to be refused", took)
	}
	if n := h.scans.Load(); n != 1 {
		t.Fatalf("%d walks started while one hung", n)
	}
	h.finish(t)
	s.want("", map[string]any{"mount": "share", "op": "stat", "path": "a.txt"})
}

func TestFenceHangBudget(t *testing.T) {
	tr := newHangTree(t)
	share := filepath.Join(tr.ext, "share")
	hangWrite(t, filepath.Join(share, "a.txt"), "a")
	if err := hangVerdict(t, share); err != nil {
		t.Fatalf("before the hang: %v", err)
	}
	t.Run("slow", func(t *testing.T) {
		hangQuiet()
		SetInterleave(func(point, _ string) {
			if point == "scan" {
				time.Sleep(2 * time.Second)
			}
		})
		t.Cleanup(func() { SetInterleave(nil) })
		hangStale()
		start := time.Now()
		err := Check(share)
		if took := time.Since(start); err != nil || took < 2*time.Second {
			t.Fatalf("a walk that took 2 s: %v after %v, want the folder decided", err, took)
		}
	})
	t.Run("hung", func(t *testing.T) {
		h := hangWalksFor(t, false)
		start := time.Now()
		checked := make(chan error, 1)
		go func() { checked <- Check(share) }()
		select {
		case err := <-checked:
			if took := time.Since(start); !errors.Is(err, ErrUnchecked) || took < 4*time.Second {
				t.Fatalf("a walk that hangs: %v after %v, want unchecked after about 5 s", err, took)
			}
		case <-time.After(7 * time.Second):
			t.Fatal("a walk that hangs: still undecided after 7 s, want unchecked after about 5 s")
		}
		h.finish(t)
	})
}

func TestFenceHangKeepsLearnedTargets(t *testing.T) {
	tr := newHangTree(t)
	share := filepath.Join(tr.ext, "share")
	hangWrite(t, filepath.Join(share, "old", "secret.txt"), "old")
	hangWrite(t, filepath.Join(share, "new", "secret.txt"), "new")
	hangWrite(t, filepath.Join(share, "free.txt"), "free")
	s := hangServe(t, hangMount(t, "share", share))
	s.want("", map[string]any{"mount": "share", "op": "stat", "path": "old/secret.txt"})
	tr.link(t, filepath.Join(share, "old"))
	hangStale()
	if err := hangVerdict(t, filepath.Join(share, "old", "secret.txt")); !errors.Is(err, ErrFenced) {
		t.Fatalf("old/secret.txt once six links it: %v", err)
	}
	s.want("EACCES", map[string]any{"mount": "share", "op": "stat", "path": "old/secret.txt"})
	s.want("", map[string]any{"mount": "share", "op": "stat", "path": "new/secret.txt"})
	h := hangWalks(t)
	tr.link(t, filepath.Join(share, "new"))
	for _, p := range []string{"old/secret.txt", "new/secret.txt", "free.txt"} {
		s.want("EAGAIN", map[string]any{"mount": "share", "op": "stat", "path": p})
		s.want("EAGAIN", map[string]any{"mount": "share", "op": "open", "path": p})
	}
	if !Published(filepath.Join(share, "old", "secret.txt")) {
		t.Fatal("the target learned before the hang left the published fence")
	}
	h.finish(t)
	hangStale()
	if err := hangVerdict(t, filepath.Join(share, "new", "secret.txt")); !errors.Is(err, ErrFenced) {
		t.Fatalf("new/secret.txt once six links it: %v", err)
	}
	s.want("EACCES", map[string]any{"mount": "share", "op": "stat", "path": "new/secret.txt"})
	s.want("EACCES", map[string]any{"mount": "share", "op": "stat", "path": "old/secret.txt"})
	s.want("", map[string]any{"mount": "share", "op": "stat", "path": "free.txt"})
}

func TestFenceHangPublicationWaitsForAdmittedOps(t *testing.T) {
	tr := newHangTree(t)
	share := filepath.Join(tr.ext, "share")
	data := filepath.Join(share, "data")
	notes := filepath.Join(data, "notes.txt")
	hangWrite(t, notes, "before")
	hangWrite(t, filepath.Join(share, "other.txt"), "other")
	s := hangServe(t, hangMount(t, "share", share))
	s.want("", map[string]any{"mount": "share", "op": "stat", "path": "other.txt"})
	hangQuiet()
	entered, resume, publishing := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var hit, tried atomic.Bool
	var once sync.Once
	let := func() { once.Do(func() { close(resume) }) }
	SetInterleave(func(point, p string) {
		switch {
		case point == "publishing" && hit.Load() && tried.CompareAndSwap(false, true):
			close(publishing)
		case point == "open" && hangSamePath(p, notes) && hit.CompareAndSwap(false, true):
			close(entered)
			<-resume
		}
	})
	t.Cleanup(func() {
		SetInterleave(nil)
		let()
	})
	opening := make(chan map[string]any, 1)
	go func() {
		opened, _ := s.call(map[string]any{"mount": "share", "op": "open", "path": "data/notes.txt", "write": true})
		opening <- opened
	}()
	select {
	case <-entered:
	case <-time.After(hangAnswer):
		t.Fatal("the open never reached its pause point")
	}
	tr.link(t, data)
	hangStale()
	w := pending()
	select {
	case <-publishing:
	case <-time.After(hangAnswer):
		t.Fatal("no walk tried to publish the grown fence")
	}
	w.lapse()
	s.want("EAGAIN", map[string]any{"mount": "share", "op": "stat", "path": "other.txt"})
	s.want("EAGAIN", map[string]any{"mount": "share", "op": "stat", "path": "data/notes.txt"})
	for end := time.Now().Add(300 * time.Millisecond); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if Published(notes) {
			t.Fatal("the grown fence was published while an operation admitted under the old one was still running")
		}
	}
	let()
	var fh float64
	select {
	case opened := <-opening:
		v, ok := opened["fh"].(float64)
		if !ok {
			t.Fatalf("the admitted open: %v", opened)
		}
		fh = v
	case <-time.After(hangAnswer):
		t.Fatal("the admitted open never finished")
	}
	if err := hangVerdict(t, notes); !errors.Is(err, ErrFenced) {
		t.Fatalf("notes.txt once the fence is published: %v", err)
	}
	if code := s.write(fh, "after"); code != "EACCES" {
		t.Fatalf("a write on a handle admitted before the fence: %q", code)
	}
	s.want("EACCES", map[string]any{"mount": "share", "op": "stat", "path": "data/notes.txt"})
	s.want("", map[string]any{"mount": "share", "op": "stat", "path": "other.txt"})
	if got, _ := os.ReadFile(notes); string(got) != "before" {
		t.Fatalf("the fenced file now holds %q", got)
	}
}

func TestFenceHangReleaseFreesWithoutAttributes(t *testing.T) {
	tr := newHangTree(t)
	share := filepath.Join(tr.ext, "share")
	hangWrite(t, filepath.Join(share, "w.txt"), "w")
	s := hangServe(t, hangMount(t, "share", share))
	wh := s.fh(map[string]any{"mount": "share", "op": "open", "path": "w.txt", "write": true})
	held := s.handle(t, wh)
	h := hangWalks(t)
	opened, code := s.call(map[string]any{"mount": "share", "op": "release", "fh": wh})
	if code != "" {
		t.Fatalf("release while a walk hangs: %q", code)
	}
	if _, ok := opened["attr"]; ok {
		t.Fatalf("release while a walk hangs shows the file's attributes: %v", opened)
	}
	if _, err := held.file.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("the released handle's descriptor: %v, want it closed", err)
	}
	h.finish(t)
	s.want("EBADF", map[string]any{"mount": "share", "op": "release", "fh": wh})
	if code := s.write(wh, "x"); code != "EBADF" {
		t.Fatalf("a write on a released handle: %q", code)
	}
}

func TestFenceHangStopsStreamsInFlight(t *testing.T) {
	t.Run("read", func(t *testing.T) {
		tr := newHangTree(t)
		share := filepath.Join(tr.ext, "share")
		big := strings.Repeat("r", 1<<20)
		hangWrite(t, filepath.Join(share, "big.bin"), big)
		s := hangServe(t, hangMount(t, "share", share))
		rh := s.fh(map[string]any{"mount": "share", "op": "open", "path": "big.bin"})
		reading, code := s.open(map[string]any{"mount": "share", "op": "read", "fh": rh, "offset": 0, "size": len(big)})
		if code != "" {
			t.Fatalf("read: %s", code)
		}
		_ = reading.CloseWrite()
		h := hangWalks(t)
		body, code := s.finish(reading)
		if code != "EAGAIN" || len(body) >= len(big) {
			t.Fatalf("a read in flight while a walk hangs: %d bytes, %q", len(body), code)
		}
		h.finish(t)
	})
	t.Run("write", func(t *testing.T) {
		tr := newHangTree(t)
		share := filepath.Join(tr.ext, "share")
		if err := os.MkdirAll(share, 0o755); err != nil {
			t.Fatal(err)
		}
		s := hangServe(t, hangMount(t, "share", share))
		wh := s.fh(map[string]any{"mount": "share", "op": "open", "path": "new.bin", "create": true, "write": true})
		writing, code := s.open(map[string]any{"mount": "share", "op": "write", "fh": wh, "offset": 0})
		if code != "" {
			t.Fatalf("write: %s", code)
		}
		const part = 64 * 1024
		if _, err := writing.Write(bytes.Repeat([]byte("a"), part)); err != nil {
			t.Fatal(err)
		}
		bin := filepath.Join(share, "new.bin")
		for deadline := time.Now().Add(hangAnswer); ; time.Sleep(20 * time.Millisecond) {
			if fi, err := os.Stat(bin); err == nil && fi.Size() == part {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("the first part of the write never landed")
			}
		}
		h := hangWalks(t)
		_, _ = writing.Write(bytes.Repeat([]byte("b"), part))
		_ = writing.CloseWrite()
		if _, code := s.finish(writing); code != "EAGAIN" {
			t.Fatalf("a write in flight while a walk hangs ended with %q", code)
		}
		if fi, err := os.Stat(bin); err != nil || fi.Size() != part {
			t.Fatalf("a write went on while a walk hung: %v", err)
		}
		h.finish(t)
	})
	t.Run("list", func(t *testing.T) {
		tr := newHangTree(t)
		share := filepath.Join(tr.ext, "share")
		dir := filepath.Join(share, "many")
		const files = 3000
		for i := range files {
			hangWrite(t, filepath.Join(dir, fmt.Sprintf("%s%05d", strings.Repeat("n", 90), i)), "")
		}
		s := hangServe(t, hangMount(t, "share", share))
		hangQuiet()
		var hang atomic.Bool
		entered, release := make(chan struct{}), make(chan struct{})
		paused, resume := make(chan struct{}), make(chan struct{})
		var enter, free, pause, unpause sync.Once
		SetInterleave(func(point, p string) {
			switch {
			case point == "scan" && hang.Load():
				enter.Do(func() { close(entered) })
				<-release
			case point == "batch" && hangSamePath(p, dir):
				first := false
				pause.Do(func() {
					first = true
					close(paused)
				})
				if first {
					<-resume
				}
			}
		})
		t.Cleanup(func() {
			SetInterleave(nil)
			free.Do(func() { close(release) })
			unpause.Do(func() { close(resume) })
		})
		listing, code := s.open(map[string]any{"mount": "share", "op": "list", "path": "many"})
		if code != "" {
			t.Fatalf("list: %s", code)
		}
		_ = listing.CloseWrite()
		select {
		case <-paused:
		case <-time.After(hangAnswer):
			t.Fatal("the list never reached its second batch")
		}
		_ = listing.SetReadDeadline(time.Now().Add(hangAnswer))
		var first []byte
		buf := make([]byte, 4096)
		for !bytes.Contains(first, []byte("\n")) {
			n, err := listing.Read(buf)
			first = append(first, buf[:n]...)
			if err != nil {
				t.Fatalf("the first batch: %d bytes, %v", len(first), err)
			}
		}
		hang.Store(true)
		hangStale()
		w := pending()
		select {
		case <-entered:
		case <-time.After(hangAnswer):
			t.Fatal("no walk started")
		}
		w.lapse()
		unpause.Do(func() { close(resume) })
		rest, code := s.finish(listing)
		if lines := bytes.Count(append(first, rest...), []byte("\n")); code != "EAGAIN" || lines >= files {
			t.Fatalf("a list whose second batch came while a walk hung: %d lines, %q", lines, code)
		}
		free.Do(func() { close(release) })
		<-w.done
	})
}

func TestFenceHangHoldsWatchChanges(t *testing.T) {
	tr := newHangTree(t)
	share := filepath.Join(tr.ext, "share")
	for _, d := range []string{"secret", "plain"} {
		if err := os.MkdirAll(filepath.Join(share, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	s := hangServe(t, hangMount(t, "share", share))
	watching, code := s.open(map[string]any{"op": "watch", "mounts": []string{"share"}})
	if code != "" {
		t.Fatalf("watch: %s", code)
	}
	t.Cleanup(func() { _ = watching.Reset("ECANCELED") })
	lines := make(chan string, 64)
	go func() {
		buf := make([]byte, 64*1024)
		for {
			n, err := watching.Read(buf)
			if n > 0 {
				lines <- string(buf[:n])
			}
			if err != nil {
				close(lines)
				return
			}
		}
	}()
	for quiet := time.After(hangAnswer); ; {
		select {
		case <-lines:
			continue
		case <-time.After(500 * time.Millisecond):
		case <-quiet:
			t.Fatal("the watch never went quiet")
		}
		break
	}
	h := hangWalks(t)
	tr.link(t, filepath.Join(share, "secret"))
	hangWrite(t, filepath.Join(share, "secret", "x.txt"), "x")
	hangWrite(t, filepath.Join(share, "plain", "y.txt"), "y")
	select {
	case l := <-lines:
		t.Fatalf("a watch named a change while the walk that decides it hung: %q", l)
	case <-time.After(time.Second):
	}
	h.finish(t)
	var seen strings.Builder
	for deadline := time.After(hangAnswer); !strings.Contains(seen.String(), "plain/y.txt"); {
		select {
		case l, ok := <-lines:
			if !ok {
				t.Fatalf("the watch ended; it showed %q", seen.String())
			}
			seen.WriteString(l)
		case <-deadline:
			t.Fatalf("the change outside the fence never came; the watch showed %q", seen.String())
		}
	}
	for end := time.After(300 * time.Millisecond); ; {
		select {
		case l := <-lines:
			seen.WriteString(l)
			continue
		case <-end:
		}
		break
	}
	if strings.Contains(seen.String(), "secret") || strings.Contains(seen.String(), `"all"`) {
		t.Fatalf("the watch showed a change inside the fence its walk learned: %q", seen.String())
	}
}

func TestFenceHangWatchCloseDropsHeldChange(t *testing.T) {
	for _, how := range []string{"closed", "lost"} {
		t.Run(how, func(t *testing.T) {
			tr := newHangTree(t)
			root := filepath.Join(tr.ext, "share")
			if err := os.MkdirAll(root, 0o755); err != nil {
				t.Fatal(err)
			}
			type backend struct {
				note func(string, bool)
				lost func()
			}
			started := make(chan backend, 4)
			stopped := make(chan struct{})
			var stopOnce sync.Once
			hub := newHub(func(_ string, n func(string, bool), l func()) (func(), error) {
				started <- backend{n, l}
				return func() { stopOnce.Do(func() { close(stopped) }) }, nil
			})
			t.Cleanup(hub.close)
			got := make(chan event, 16)
			unsubscribe := hub.subscribe(root, func(ev event) { got <- ev })
			t.Cleanup(unsubscribe)
			b := <-started
			h := hangWalks(t)
			returned := make(chan struct{})
			go func() {
				b.note("x.txt", true)
				close(returned)
			}()
			select {
			case <-returned:
				t.Fatal("a change was decided while the walk hung")
			case <-time.After(200 * time.Millisecond):
			}
			if how == "closed" {
				hub.close()
			} else {
				b.lost()
			}
			select {
			case <-returned:
			case <-time.After(WatchRestart / 2):
				t.Fatalf("the held change stayed held after the watch was %s", how)
			}
			if how == "closed" {
				select {
				case <-stopped:
				case <-time.After(hangAnswer):
					t.Fatal("the backend was never stopped")
				}
			}
			h.finish(t)
			for end := time.After(300 * time.Millisecond); ; {
				select {
				case ev := <-got:
					if len(ev.paths) > 0 {
						t.Fatalf("a watch that was %s named %v", how, ev.paths)
					}
					continue
				case <-end:
				}
				break
			}
		})
	}
}

func TestFenceHangRefusesMountsItCannotCheck(t *testing.T) {
	tr := newHangTree(t)
	dir := filepath.Join(tr.ext, "dir")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if mounts, rejected := LoadAll([]string{dir}, nil); len(mounts) != 1 || len(rejected) != 0 {
		t.Fatalf("before the hang: %v %v", mounts, rejected)
	}
	h := hangWalks(t)
	mounts, rejected := LoadAll([]string{dir}, nil)
	if len(mounts) != 0 || len(rejected) != 1 || rejected[0].Reason != RejectUnchecked {
		t.Fatalf("a mount loaded while a walk hangs: %v %v", mounts, rejected)
	}
	srv := New(nil, nil)
	t.Cleanup(func() { _ = srv.Close() })
	if err := srv.Add(Mount{Name: "dir", Root: dir}); !errors.Is(err, ErrUnchecked) {
		t.Fatalf("a folder added while a walk hangs: %v", err)
	}
	h.finish(t)
	if mounts, _ := LoadAll([]string{dir}, nil); len(mounts) != 1 {
		t.Fatal("the mount was still refused after the walk returned")
	}
}

func TestFenceHangFirstWalk(t *testing.T) {
	if os.Getenv("SLICC_FENCE_FIRST_WALK") != "1" {
		t.Skip("runs in a process of its own")
	}
	tr := newHangTree(t)
	share := filepath.Join(tr.ext, "share")
	hangWrite(t, filepath.Join(share, "a.txt"), "a")
	s := hangServe(t, Mount{Name: "share", Root: share})
	if Published(share) || published.Load() != nil {
		t.Fatal("a fence was published before the first walk")
	}
	h := hangWalks(t)
	s.want("EAGAIN", map[string]any{"mount": "share", "op": "stat", "path": "a.txt"})
	s.want("EAGAIN", map[string]any{"mount": "share", "op": "stat", "path": ""})
	h.finish(t)
	s.want("", map[string]any{"mount": "share", "op": "stat", "path": "a.txt"})
}
