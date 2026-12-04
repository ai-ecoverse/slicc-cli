package integration

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	hostfs "github.com/ai-ecoverse/slicc-cli/internal/caps/fs"
	"github.com/ai-ecoverse/slicc-cli/internal/link"
)

type pausePoint struct {
	entered chan struct{}
	resume  chan struct{}
	once    sync.Once
	hit     atomic.Bool
}

func pauseAt(t *testing.T, point, path string) *pausePoint {
	t.Helper()
	p := &pausePoint{entered: make(chan struct{}), resume: make(chan struct{})}
	hostfs.SetInterleave(func(pt, ph string) {
		if pt != point || ph != path || !p.hit.CompareAndSwap(false, true) {
			return
		}
		close(p.entered)
		<-p.resume
	})
	t.Cleanup(func() {
		hostfs.SetInterleave(nil)
		p.release()
	})
	return p
}

func (p *pausePoint) wait(t *testing.T) {
	t.Helper()
	select {
	case <-p.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the operation never reached its pause point")
	}
}

func (p *pausePoint) release() { p.once.Do(func() { close(p.resume) }) }

type asyncResult struct {
	opened map[string]any
	st     *link.Stream
	code   string
	err    error
}

func (s *sixShare) async(args map[string]any, finish bool) chan asyncResult {
	out := make(chan asyncResult, 1)
	payload := map[string]any{"kind": "fs"}
	for k, v := range args {
		payload[k] = v
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		st, err := s.l.Open(ctx, payload, link.OpenOptions{})
		if err != nil {
			out <- asyncResult{code: resetCode(err), err: err}
			return
		}
		var opened map[string]any
		_ = json.Unmarshal(st.OpenedPayload(), &opened)
		r := asyncResult{opened: opened, st: st}
		if finish {
			_ = st.CloseWrite()
			_ = st.SetReadDeadline(time.Now().Add(20 * time.Second))
			if _, err := io.ReadAll(st); err != nil {
				r.code, r.err = resetCode(err), err
			}
		}
		out <- r
	}()
	return out
}

func got(t *testing.T, ch chan asyncResult) asyncResult {
	t.Helper()
	select {
	case r := <-ch:
		if r.err != nil && r.code == "" {
			t.Fatalf("stream: %v", r.err)
		}
		return r
	case <-time.After(30 * time.Second):
		t.Fatal("the operation never finished")
	}
	return asyncResult{}
}

func publishWhilePaused(t *testing.T, s *sixShare, p *pausePoint, entry, target, probe string) chan bool {
	t.Helper()
	s.linkSix(entry, target)
	done := make(chan bool, 1)
	go func() {
		for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			if hostfs.Fenced(probe) {
				done <- true
				return
			}
		}
		done <- false
	}()
	select {
	case <-done:
		p.release()
		t.Fatalf("the fence on %s was published while an operation admitted under the old fence was still running", probe)
	case <-time.After(time.Second):
	}
	return done
}

func waitPublished(t *testing.T, done chan bool, probe string) {
	t.Helper()
	select {
	case ok := <-done:
		if !ok {
			t.Fatalf("%s isn't fenced", probe)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("the fence on %s was never published", probe)
	}
}

func TestSixLinkFenceWaitsForAnAdmittedOpen(t *testing.T) {
	s := newSixShare(t)
	share := filepath.Join(s.ext, "share")
	notes := filepath.Join(share, "data", "notes.txt")
	writeFile(t, notes, "before")
	s.serve(share + ":share")
	p := pauseAt(t, "open", notes)
	opening := s.async(map[string]any{"mount": "share", "op": "open", "path": "data/notes.txt", "write": true}, true)
	p.wait(t)
	done := publishWhilePaused(t, s, p, "browser-coding-agent-chrome", filepath.Join(share, "data"), notes)
	p.release()
	r := got(t, opening)
	if r.code != "" {
		t.Fatalf("an open admitted before the fence: %s", r.code)
	}
	waitPublished(t, done, notes)
	if runtime.GOOS == "linux" {
		for deadline := time.Now().Add(10 * time.Second); openHere(notes); time.Sleep(50 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("a handle admitted while the fence was published kept its descriptor")
			}
		}
	}
	if code := s.write("share", r.opened["fh"].(float64), "after"); code != "EACCES" {
		t.Fatalf("a write on a handle admitted while the fence was published: %q", code)
	}
	if now := readFile(t, notes); now != "before" {
		t.Fatalf("the fenced file now holds %q", now)
	}
}

func TestSixLinkFenceWaitsForAnAdmittedRename(t *testing.T) {
	s := newSixShare(t)
	share := filepath.Join(s.ext, "share")
	data := filepath.Join(share, "data")
	writeFile(t, filepath.Join(data, "a.txt"), "a")
	writeFile(t, filepath.Join(data, "b.txt"), "b")
	s.serve(share + ":share")
	p := pauseAt(t, "rename", filepath.Join(data, "a.txt"))
	moving := s.async(map[string]any{"mount": "share", "op": "rename", "from": "data/a.txt", "to": "a.txt"}, true)
	p.wait(t)
	done := publishWhilePaused(t, s, p, "browser-coding-agent-chrome", data, data)
	p.release()
	if r := got(t, moving); r.code != "" {
		t.Fatalf("a rename admitted before the fence: %s", r.code)
	}
	waitPublished(t, done, data)
	s.want("EACCES", map[string]any{"mount": "share", "op": "rename", "from": "data/b.txt", "to": "b.txt"})
	s.want("EACCES", map[string]any{"mount": "share", "op": "rename", "from": "a.txt", "to": "data/a.txt"})
	if _, err := os.Stat(filepath.Join(data, "b.txt")); err != nil {
		t.Fatalf("a file was moved out of the fence: %v", err)
	}
}

func TestSixLinkFenceWaitsForAnAdmittedWatch(t *testing.T) {
	s := newSixShare(t)
	data := filepath.Join(s.ext, "six-data")
	makeSixTree(t, data, "")
	s.serve(data + ":six")
	p := pauseAt(t, "watch", data)
	watching := s.async(map[string]any{"op": "watch", "mounts": []string{"six"}}, false)
	p.wait(t)
	done := publishWhilePaused(t, s, p, "browser-coding-agent-chrome", data, data)
	p.release()
	r := got(t, watching)
	waitPublished(t, done, data)
	code := r.code
	if r.st != nil {
		_, code = s.finish(r.st)
	}
	if code != "EACCES" {
		t.Fatalf("a watch admitted while the fence was published ended with %q", code)
	}
}

func TestSixLinkFenceStatHoldsItsDescriptor(t *testing.T) {
	s := newSixShare(t)
	share := filepath.Join(s.ext, "share")
	small := filepath.Join(share, "small.txt")
	writeFile(t, small, "small")
	big := filepath.Join(share, "big.txt")
	writeFile(t, big, strings.Repeat("b", 1000))
	s.serve(share + ":share")
	fh := s.fh(map[string]any{"mount": "share", "op": "open", "path": "small.txt", "write": true})
	p := pauseAt(t, "stat", small)
	reading := s.async(map[string]any{"mount": "share", "op": "read", "fh": fh, "offset": 0, "size": 0}, true)
	p.wait(t)
	s.want("", map[string]any{"mount": "share", "op": "release", "fh": fh})
	var others []*os.File
	t.Cleanup(func() {
		for _, f := range others {
			_ = f.Close()
		}
	})
	for range 256 {
		other, err := os.Open(big)
		if err != nil {
			t.Fatal(err)
		}
		others = append(others, other)
	}
	p.release()
	r := got(t, reading)
	if size, _ := r.opened["size"].(float64); r.code != "" || size != 5 {
		t.Fatalf("a read whose handle was released during its stat: %v %q, want the size of its own file", r.opened, r.code)
	}
}

func TestSixLinkFenceRescansOnceInAWhileDuringAStream(t *testing.T) {
	s := newSixShare(t)
	share := filepath.Join(s.ext, "share")
	writeFile(t, filepath.Join(share, "big.bin"), strings.Repeat("r", 1<<20))
	s.serve(share + ":share")
	fh := s.fh(map[string]any{"mount": "share", "op": "open", "path": "big.bin"})
	time.Sleep(300 * time.Millisecond)
	var scans atomic.Int32
	hostfs.SetInterleave(func(point, _ string) {
		if point == "scan" {
			scans.Add(1)
			time.Sleep(250 * time.Millisecond)
		}
	})
	t.Cleanup(func() { hostfs.SetInterleave(nil) })
	_, body, code := s.call(map[string]any{"mount": "share", "op": "read", "fh": fh, "offset": 0, "size": 1 << 20})
	hostfs.SetInterleave(nil)
	if code != "" || len(body) != 1<<20 {
		t.Fatalf("read: %d bytes, %q", len(body), code)
	}
	if n := scans.Load(); n == 0 || n > 3 {
		t.Fatalf("a read of 16 chunks rescanned %d times while each scan took longer than the refresh interval", n)
	}
}
