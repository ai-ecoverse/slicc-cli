package tui

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	hostfs "github.com/ai-ecoverse/slicc-cli/internal/caps/fs"
)

func capsHangHome(t *testing.T) string {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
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
	ext, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return ext
}

func TestCapsShowWhatWasApplied(t *testing.T) {
	ext := capsHangHome(t)
	a, b := filepath.Join(ext, "a"), filepath.Join(ext, "b")
	m := New(Config{
		Settings: Settings{Folders: []Folder{{Path: a, Name: "a"}}},
		Apply: func(s Settings, _ bool) Settings {
			for i := range s.Folders {
				if s.Folders[i].Name == "b" {
					s.Folders[i].Off = true
				}
			}
			return s
		},
	})
	m.mode = ModeDashboard
	m.openCaps()
	m.caps.draft.Folders = append(m.caps.draft.Folders, Folder{Path: b, Name: "b"})
	next, _ := m.applyCaps()
	m = next.(Model)
	if len(m.settings.Folders) != 2 || m.settings.Folders[0].Off || !m.settings.Folders[1].Off {
		t.Fatalf("settings after a refused addition: %+v, want b off", m.settings.Folders)
	}
	m.openCaps()
	if cs := m.pending(); len(cs) != 0 {
		t.Fatalf("the screen opens with pending changes after apply: %+v", cs)
	}
}

func TestCapsEditRestrictsWithoutACheck(t *testing.T) {
	ext := capsHangHome(t)
	rw, ro := filepath.Join(ext, "writable"), filepath.Join(ext, "readable")
	for _, d := range []string{rw, ro} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := hostfs.Check(rw); err != nil {
		t.Fatalf("before the hang: %v", err)
	}
	release := make(chan struct{})
	var once sync.Once
	hostfs.SetInterleave(func(point, _ string) {
		if point == "scan" {
			<-release
		}
	})
	t.Cleanup(func() {
		hostfs.SetInterleave(nil)
		once.Do(func() { close(release) })
	})
	time.Sleep(300 * time.Millisecond)
	m := New(Config{Settings: Settings{Folders: []Folder{{Path: rw, Name: "a"}, {Path: ro, Name: "b", ReadOnly: true}}}})
	m.mode = ModeDashboard
	m.openCaps()
	if _, err := m.parseFolder(ro+":b", 1); err == nil || !strings.Contains(err.Error(), "still scanning") {
		t.Fatalf("making a read-only folder writable while a walk hangs: %v, want try again", err)
	}
	start := time.Now()
	f, err := m.parseFolder(rw+":a:ro", 0)
	if err != nil || !f.ReadOnly || time.Since(start) > time.Second {
		t.Fatalf("making a shared folder read-only while a walk hangs: %+v %v after %v", f, err, time.Since(start))
	}
}
