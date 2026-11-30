package integration

import (
	"fmt"
	"os"
	"testing"

	"golang.org/x/sys/unix"
)

func openPTYSlave(t *testing.T, p *ttyProc) *os.File {
	t.Helper()
	rc, err := p.tty.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	n, ierr := 0, error(nil)
	if err := rc.Control(func(fd uintptr) { n, ierr = unix.IoctlGetInt(int(fd), unix.TIOCGPTN) }); err != nil || ierr != nil {
		t.Fatalf("pty number: %v %v", err, ierr)
	}
	f, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}

func ptyEcho(t *testing.T, slave *os.File, want bool) {
	t.Helper()
	rc, err := slave.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var st *unix.Termios
	var ierr error
	if err := rc.Control(func(fd uintptr) { st, ierr = unix.IoctlGetTermios(int(fd), unix.TCGETS) }); err != nil || ierr != nil {
		t.Fatalf("pty termios: %v %v", err, ierr)
	}
	on := st.Lflag&unix.ECHO != 0 && st.Lflag&unix.ICANON != 0
	if on != want {
		t.Fatalf("terminal echo and line mode on=%v, want %v (lflag %#x)", on, want, st.Lflag)
	}
}
