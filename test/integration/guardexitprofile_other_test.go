//go:build !windows

package integration

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"testing"
	"time"
)

var errExitProfileInUse = errors.New("exclusive fixture profile still referenced by a process")

func confirmExitProfile(profile string) error {
	const limit = 8 << 20
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ps", "-ww", "-U", strconv.Itoa(os.Getuid()), "-o", "command=")
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return errors.New("exclusive fixture process inventory unavailable")
	}
	if err := cmd.Start(); err != nil {
		return errors.New("exclusive fixture process inventory unavailable")
	}
	data, readErr := io.ReadAll(io.LimitReader(pipe, limit+1))
	if readErr != nil || len(data) > limit {
		cancel()
	}
	if err := cmd.Wait(); err != nil || readErr != nil || len(data) == 0 || len(data) > limit || ctx.Err() != nil {
		return errors.New("exclusive fixture process inventory incomplete")
	}
	if bytes.Contains(data, []byte(profile)) {
		return errExitProfileInUse
	}
	return nil
}

func TestGuardExitProfileFindsDetachedProcess(t *testing.T) {
	profile := t.TempDir()
	cmd := exec.Command("sh", "-c", "read -r done", "fixture", "--database="+profile+"/Crashpad")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stdin.Close() })
	if err := confirmExitProfile(profile); !errors.Is(err, errExitProfileInUse) {
		t.Errorf("detached fixture: got %v, want profile in use", err)
	}
	if _, err := io.WriteString(stdin, "done\n"); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	if err := confirmExitProfile(profile); err != nil {
		t.Fatal(err)
	}
}
