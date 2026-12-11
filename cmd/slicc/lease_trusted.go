//go:build !wasip1

package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/ai-ecoverse/slicc-cli/internal/fence"
	"github.com/ai-ecoverse/slicc-cli/internal/flock"
	"github.com/ai-ecoverse/slicc-cli/internal/lease"
)

type requesterPin struct {
	Origin      string `json:"origin"`
	Thread      string `json:"thread"`
	Fingerprint string `json:"fingerprint"`
	Label       string `json:"label"`
}

var safeThread = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
var safeLabel = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9 ._-]{0,63}$`)

func trustDir() (string, error) {
	dir, e := fence.ConfigDir()
	if e != nil {
		return "", e
	}
	return filepath.Join(dir, "trusted-requesters"), nil
}
func (r requesterPin) path(dir string) string {
	return filepath.Join(dir, fmt.Sprintf("%x.json", sha256.Sum256([]byte(r.Origin+"\x00"+r.Thread))))
}
func trustLock(path string) (func(), error) {
	f, e := openLeaseFile(path+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if e != nil {
		return nil, e
	}
	ok, e := flock.TryLock(f)
	if e != nil || !ok {
		_ = f.Close()
		return nil, errors.New("requester is in use (stop its listener before forgetting or relinking)")
	}
	return func() { flock.Unlock(f); _ = f.Close() }, nil
}
func readPin(path string) (requesterPin, error) {
	var r requesterPin
	if e := leaseOwnerOnly(path, false); e != nil {
		return r, e
	}
	f, e := openLeaseFile(path, os.O_RDONLY, 0)
	if e != nil {
		return r, e
	}
	defer func() { _ = f.Close() }()
	v, e := io.ReadAll(io.LimitReader(f, 4097))
	if e != nil || len(v) > 4096 || json.Unmarshal(v, &r) != nil || !safeThread.MatchString(r.Thread) || !safeLabel.MatchString(r.Label) || !lease.ValidJKT(r.Fingerprint) {
		return r, errors.New("invalid trusted requester record")
	}
	u, e := workerEndpoint(r.Origin + "/check")
	if e != nil || r.Origin != u.Scheme+"://"+u.Host || r.path(filepath.Dir(path)) != path {
		return r, errors.New("invalid trusted requester binding")
	}
	return r, nil
}
func savePin(path string, r requesterPin) error {
	b, e := json.Marshal(r)
	if e != nil {
		return e
	}
	tmp, e := os.CreateTemp(filepath.Dir(path), ".new-*")
	if e != nil {
		return e
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, e = tmp.Write(b)
	if e == nil {
		e = tmp.Sync()
	}
	ec := tmp.Close()
	if e != nil {
		return e
	}
	if ec != nil {
		return ec
	}
	return os.Rename(tmp.Name(), path)
}
func trustDecision(ctx context.Context, out io.Writer, r requesterPin, desk listenerAsker) (func(), error) {
	dir, e := trustDir()
	if e != nil {
		return nil, e
	}
	if e = os.MkdirAll(dir, 0700); e != nil {
		return nil, e
	}
	if e = leaseOwnerOnly(dir, true); e != nil {
		return nil, e
	}
	path := r.path(dir)
	release, e := trustLock(path)
	if e != nil {
		return nil, e
	}
	ok := false
	defer func() {
		if !ok {
			release()
		}
	}()
	old, e := readPin(path)
	switch {
	case e == nil:
		if old.Fingerprint != r.Fingerprint {
			return nil, fmt.Errorf("requester fingerprint CHANGED for %s / %s; stored %s, presented %s; no request accepted", r.Origin, r.Thread, old.Fingerprint, r.Fingerprint)
		}
		fmt.Fprintf(out, "Remembered requester: %s (%s / %s)\n", old.Label, r.Origin, r.Thread)
	case errors.Is(e, os.ErrNotExist):
		word := ""
		if desk != nil {
			choice, err := desk.ask(ctx, listenerCard{Kind: "trust", Origin: r.Origin, Thread: r.Thread, Label: r.Label, Requester: r.Fingerprint}, nil)
			if err != nil {
				return nil, err
			}
			word = strings.ToUpper(choice)
		} else {
			fmt.Fprintf(out, "Requester identity: %s / %s\nLocal label: %s\nEd25519 fingerprint (JKT): %s\nCompare it with the operator inbox. Trust only permits requests, not browser access.\n", r.Origin, r.Thread, r.Label, r.Fingerprint)
			word = workerWord(ctx, out, "Type ONCE or REMEMBER to trust this requester (Enter rejects): ")
		}
		if ctx.Err() != nil {
			return nil, errNotApproved
		}
		switch word {
		case "ONCE":
		case "REMEMBER":
			if e = savePin(path, r); e != nil {
				return nil, e
			}
		default:
			return nil, errNotApproved
		}
	default:
		return nil, e
	}
	ok = true
	return release, nil
}
func manageRequesterPins(args []string, out io.Writer) error {
	dir, e := trustDir()
	if e != nil {
		return e
	}
	if len(args) == 1 && args[0] == "list" {
		if e = leaseOwnerOnly(dir, true); e != nil {
			return e
		}
		files, e := os.ReadDir(dir)
		if errors.Is(e, os.ErrNotExist) {
			return nil
		}
		if e != nil {
			return e
		}
		for _, f := range files {
			if strings.HasSuffix(f.Name(), ".json") {
				r, e := readPin(filepath.Join(dir, f.Name()))
				if e != nil {
					return e
				}
				fmt.Fprintf(out, "%s\t%s\t%s\t%s\n", r.Label, r.Origin, r.Thread, r.Fingerprint)
			}
		}
		return nil
	}
	if len(args) != 3 || args[0] != "forget" || !safeThread.MatchString(args[2]) {
		return errors.New("use slicc lease trust list | forget <https-origin> <thread-id>")
	}
	u, e := workerEndpoint(args[1] + "/check")
	if e != nil || args[1] != u.Scheme+"://"+u.Host {
		return errors.New("invalid requester origin")
	}
	path := (requesterPin{Origin: args[1], Thread: args[2]}).path(dir)
	if e = leaseOwnerOnly(dir, true); e != nil {
		return e
	}
	release, e := trustLock(path)
	if e != nil {
		return e
	}
	defer release()
	if _, e = readPin(path); e != nil {
		return e
	}
	return os.Remove(path)
}
