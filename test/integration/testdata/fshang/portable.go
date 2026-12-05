package fs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/link"
	"github.com/pion/webrtc/v4"
)

const portStalled = "stalled"

func portDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func portHome(t *testing.T) string {
	t.Helper()
	home := portDir(t)
	for k, v := range map[string]string{
		"HOME":                home,
		"USERPROFILE":         home,
		"LOCALAPPDATA":        filepath.Join(home, "Local"),
		"APPDATA":             filepath.Join(home, "Roaming"),
		"XDG_CONFIG_HOME":     filepath.Join(home, ".config"),
		"XDG_STATE_HOME":      filepath.Join(home, ".local", "state"),
		"SLICC_USER_DATA_DIR": "",
	} {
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
	return portDir(t)
}

func portLink(t *testing.T, srv *Server) *link.Link {
	t.Helper()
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
		Hello:    link.Hello{Name: "portable node", Caps: []string{Cap}, Mounts: srv.Hello()},
		Handlers: map[string]link.Handler{Kind: srv.Handle},
	})
	if err != nil {
		t.Fatal(err)
	}
	page, err := link.New(pagePC, link.RolePage, link.Options{Hello: link.Hello{Name: "portable page"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][2]*webrtc.PeerConnection{{pagePC, nodePC}} {
		offer, err := pair[0].CreateOffer(nil)
		if err != nil {
			t.Fatal(err)
		}
		ready := webrtc.GatheringCompletePromise(pair[0])
		if err := pair[0].SetLocalDescription(offer); err != nil {
			t.Fatal(err)
		}
		<-ready
		if err := pair[1].SetRemoteDescription(*pair[0].LocalDescription()); err != nil {
			t.Fatal(err)
		}
		answer, err := pair[1].CreateAnswer(nil)
		if err != nil {
			t.Fatal(err)
		}
		ready = webrtc.GatheringCompletePromise(pair[1])
		if err := pair[1].SetLocalDescription(answer); err != nil {
			t.Fatal(err)
		}
		<-ready
		if err := pair[0].SetRemoteDescription(*pair[1].LocalDescription()); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		_ = page.Close()
		_ = node.Close()
	})
	select {
	case <-page.Ready():
	case <-time.After(15 * time.Second):
		t.Fatal("the link never came up")
	}
	return page
}

func portStat(l *link.Link, within time.Duration) string {
	ctx, cancel := context.WithTimeout(context.Background(), within)
	defer cancel()
	st, err := l.Open(ctx, map[string]any{"kind": Kind, "mount": "share", "op": "stat", "path": "a.txt"}, link.OpenOptions{})
	if err != nil {
		var re *link.ResetError
		if errors.As(err, &re) {
			return re.Code
		}
		return portStalled
	}
	_ = st.CloseWrite()
	return ""
}

func TestFenceRefusesWhileAScanHangs(t *testing.T) {
	ext := portHome(t)
	share := filepath.Join(ext, "share")
	if err := os.MkdirAll(share, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(share, "a.txt"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	mounts := Load([]string{share + ":share"}, nil)
	if len(mounts) != 1 {
		t.Fatalf("before the hang: %v", mounts)
	}
	srv := New(mounts, nil)
	t.Cleanup(func() { _ = srv.Close() })
	l := portLink(t, srv)
	if code := portStat(l, 10*time.Second); code != "" {
		t.Fatalf("a stat before the hang: %q", code)
	}
	release := make(chan struct{})
	var once sync.Once
	let := func() { once.Do(func() { close(release) }) }
	SetInterleave(func(point, _ string) {
		if point == "scan" {
			<-release
		}
	})
	t.Cleanup(func() {
		SetInterleave(nil)
		let()
	})
	time.Sleep(300 * time.Millisecond)
	if code := portStat(l, 8*time.Second); code != "EAGAIN" {
		t.Fatalf("a stat while the scan of six's links hangs: %q, want EAGAIN", code)
	}
	loaded := make(chan []Rejected, 1)
	go func() {
		_, rejected := LoadAll([]string{share}, nil)
		loaded <- rejected
	}()
	select {
	case rejected := <-loaded:
		if len(rejected) != 1 || rejected[0].Reason != "unchecked" {
			t.Fatalf("a folder shared while the scan hangs: rejected %v, want unchecked", rejected)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("sharing a folder stalled while the scan hung")
	}
	let()
	for deadline := time.Now().Add(10 * time.Second); portStat(l, 10*time.Second) != ""; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("a stat was still refused after the scan returned")
		}
	}
}
