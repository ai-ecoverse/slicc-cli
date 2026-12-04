//go:build !wasip1

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"

	hostfs "github.com/ai-ecoverse/slicc-cli/internal/caps/fs"
	"github.com/ai-ecoverse/slicc-cli/internal/flow"
	"github.com/ai-ecoverse/slicc-cli/internal/node"
	"github.com/ai-ecoverse/slicc-cli/internal/tui"
)

type liveCaps struct {
	applying sync.Mutex
	mu       sync.Mutex
	given    computeFlags
	compute  computeFlags
	mounts   []hostfs.Mount
	jerk     bool
	kernel   int
	fs       *hostfs.Server
	node     *node.Node
	relink   chan flow.Relink
}

type capsSnapshot struct {
	compute computeFlags
	jerk    bool
	kernel  int
}

func newLiveCaps(cf computeFlags, mounts []hostfs.Mount, jerk bool, kernel int) *liveCaps {
	return &liveCaps{given: cf, compute: cf, mounts: mounts, jerk: jerk, kernel: kernel, relink: make(chan flow.Relink, 1)}
}

func (lc *liveCaps) restore(s tui.Settings, warnf func(string, ...any)) {
	warn := func(format string, a ...any) { warnf("fs: "+format, a...) }
	var mounts []hostfs.Mount
	for _, f := range s.Folders {
		if f.Off {
			continue
		}
		m, ok := admitFolder(f, warn)
		if !ok {
			continue
		}
		if slices.ContainsFunc(mounts, func(o hostfs.Mount) bool { return o.Name == m.Name }) {
			warn("%s: the name is taken, skipping", m.Name)
			continue
		}
		mounts = append(mounts, m)
	}
	lc.mu.Lock()
	defer lc.mu.Unlock()
	lc.jerk, lc.kernel, lc.mounts = s.Jerk, s.Kernel, mounts
	lc.compute = computeFor(lc.given, s.Shell)
}

func (lc *liveCaps) snapshot() capsSnapshot {
	lc.mu.Lock()
	defer lc.mu.Unlock()
	return capsSnapshot{compute: lc.compute, jerk: lc.jerk, kernel: lc.kernel}
}

func (lc *liveCaps) share(n *node.Node, logf func(string, ...any)) (*hostfs.Server, func()) {
	lc.mu.Lock()
	srv, closeFS := shareMounts(n, slices.Clone(lc.mounts), logf)
	lc.fs, lc.node = srv, n
	lc.mu.Unlock()
	return srv, func() {
		lc.mu.Lock()
		if lc.node == n {
			lc.fs, lc.node = nil, nil
		}
		lc.mu.Unlock()
		closeFS()
	}
}

func (lc *liveCaps) liveMounts() bool {
	lc.mu.Lock()
	defer lc.mu.Unlock()
	return lc.fs.Live()
}

func (lc *liveCaps) settings(jerk bool) tui.Settings {
	lc.mu.Lock()
	defer lc.mu.Unlock()
	s := tui.Settings{Jerk: lc.jerk && jerk, Shell: slices.Clone(lc.compute.runner), Kernel: lc.kernel}
	for _, m := range lc.mounts {
		s.Folders = append(s.Folders, tui.Folder{Path: m.Root, Name: m.Name, ReadOnly: m.ReadOnly})
	}
	return s
}

func (lc *liveCaps) apply(s tui.Settings, relink bool, status func(string, ...any)) tui.Settings {
	lc.applying.Lock()
	defer lc.applying.Unlock()
	warn := func(format string, a ...any) { status("fs: "+format, a...) }
	lc.mu.Lock()
	kept, wanted := planFolders(lc.mounts, s.Folders)
	serving := lc.fs
	lc.commitLocked(serving, kept)
	if relink {
		lc.jerk, lc.kernel = s.Jerk, s.Kernel
		lc.compute = computeFor(lc.given, s.Shell)
		lc.relinkLocked()
	}
	lc.mu.Unlock()
	var widened []string
	var added []hostfs.Mount
	for _, f := range wanted {
		if i := slices.IndexFunc(kept, func(m hostfs.Mount) bool { return m.Name == f.Name && m.Root == f.Path }); i >= 0 {
			if why := widenable(kept[i]); why != "" {
				warn("%s: %s, so it stays read-only", f.Name, why)
				continue
			}
			widened = append(widened, f.Name)
			continue
		}
		if m, ok := admitFolder(f, warn); ok {
			added = append(added, m)
		}
	}
	lc.mu.Lock()
	if len(widened)+len(added) > 0 {
		mounts := slices.Clone(lc.mounts)
		for i := range mounts {
			if slices.Contains(widened, mounts[i].Name) {
				mounts[i].ReadOnly = false
			}
		}
		lc.commitLocked(lc.fs, append(mounts, added...))
		if lc.node != nil && !lc.fs.Live() {
			lc.relinkLocked()
		}
	}
	mounts := slices.Clone(lc.mounts)
	lc.mu.Unlock()
	if !relink {
		status("fs: sharing %s", mountNames(mounts))
	}
	s.Folders = sharedFolders(s.Folders, mounts)
	return s
}

func (lc *liveCaps) commitLocked(srv *hostfs.Server, mounts []hostfs.Mount) {
	lc.mounts = mounts
	if srv != nil {
		srv.Set(mounts)
	}
}

func (lc *liveCaps) relinkLocked() {
	rl := flow.Relink{Kernel: lc.kernel, Compute: lc.compute.dashboard()}
	select {
	case <-lc.relink:
	default:
	}
	lc.relink <- rl
}

func planFolders(current []hostfs.Mount, rows []tui.Folder) (kept []hostfs.Mount, wanted []tui.Folder) {
	for _, f := range rows {
		if f.Off {
			continue
		}
		i := slices.IndexFunc(current, func(m hostfs.Mount) bool { return m.Name == f.Name && m.Root == f.Path })
		if i < 0 {
			wanted = append(wanted, f)
			continue
		}
		m := current[i]
		if f.ReadOnly {
			m.ReadOnly = true
		} else if m.ReadOnly {
			wanted = append(wanted, f)
		}
		kept = append(kept, m)
	}
	return kept, wanted
}

func widenable(m hostfs.Mount) string {
	now, reason := hostfs.PrepareFolder(m.Root, m.Name, false)
	if reason != "" || now.Root != m.Root {
		return m.Root + " is no longer the folder it was shared as"
	}
	if err := hostfs.Check(now.Root); err != nil {
		_, why := hostfs.Refusal(err)
		return why
	}
	return ""
}

func admitFolder(f tui.Folder, warn func(string, ...any)) (hostfs.Mount, bool) {
	m, reason := hostfs.PrepareFolder(f.Path, f.Name, f.ReadOnly)
	switch reason {
	case "":
	case hostfs.RejectNotFolder:
		warn("%s: %s is not an existing folder, skipping", f.Name, f.Path)
		return hostfs.Mount{}, false
	default:
		warn("%s: invalid name, skipping", f.Name)
		return hostfs.Mount{}, false
	}
	if err := hostfs.Check(m.Root); err != nil {
		_, why := hostfs.Refusal(err)
		warn("%s: %s, skipping", f.Name, why)
		return hostfs.Mount{}, false
	}
	return m, true
}

func sharedFolders(folders []tui.Folder, mounts []hostfs.Mount) []tui.Folder {
	out := slices.Clone(folders)
	for i, f := range out {
		if f.Off {
			continue
		}
		j := slices.IndexFunc(mounts, func(m hostfs.Mount) bool { return m.Name == f.Name })
		if j < 0 {
			out[i].Off = true
			continue
		}
		out[i].Path, out[i].ReadOnly = mounts[j].Root, mounts[j].ReadOnly
	}
	return out
}

func computeFor(given computeFlags, runner []string) computeFlags {
	if len(runner) == 0 {
		return computeFlags{}
	}
	if slices.Equal(runner, given.runner) {
		return given
	}
	cf := computeFlags{runner: slices.Clone(runner)}
	if path, err := exec.LookPath(cf.runner[0]); err == nil {
		if abs, err := filepath.Abs(path); err == nil {
			cf.runner[0] = abs
		}
	}
	return cf
}

func mountNames(mounts []hostfs.Mount) string {
	if len(mounts) == 0 {
		return "no folders"
	}
	names := make([]string, 0, len(mounts))
	for _, m := range mounts {
		if m.ReadOnly {
			names = append(names, m.Name+" (read-only)")
		} else {
			names = append(names, m.Name)
		}
	}
	return strings.Join(names, ", ")
}

func defaultRunner() []string {
	if runtime.GOOS == "windows" {
		if _, err := exec.LookPath("pwsh"); err == nil {
			return []string{"pwsh", "-Command"}
		}
		return []string{"powershell", "-Command"}
	}
	if sh := os.Getenv("SHELL"); sh != "" {
		return []string{sh, "-c"}
	}
	return []string{"/bin/sh", "-c"}
}

func statusTo(send func(flow.Event)) func(string, ...any) {
	return func(format string, a ...any) {
		send(flow.Event{Event: flow.Status, Message: fmt.Sprintf(format, a...)})
	}
}
