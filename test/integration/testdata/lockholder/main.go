//go:build windows

package main

import (
	"fmt"
	"io"
	"os"

	"golang.org/x/sys/windows"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	admins, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		return err
	}
	admin, err := windows.Token(0).IsMember(admins)
	if err != nil || admin {
		return fmt.Errorf("expected a non-admin token (member: %t, error: %v)", admin, err)
	}
	if len(os.Args) != 3 {
		return fmt.Errorf("expected a lock mode and file")
	}
	name, err := windows.UTF16PtrFromString(os.Args[2])
	if err != nil {
		return err
	}
	access, share := uint32(windows.GENERIC_WRITE), uint32(windows.FILE_SHARE_READ)
	creation, flags := uint32(windows.CREATE_ALWAYS), uint32(windows.FILE_ATTRIBUTE_NORMAL)
	switch os.Args[1] {
	case "chrome":
		flags |= windows.FILE_FLAG_DELETE_ON_CLOSE
	case "exclusive":
		share = 0
	case "reader":
		access, creation = windows.GENERIC_READ, windows.OPEN_EXISTING
	default:
		return fmt.Errorf("unknown lock mode")
	}
	h, err := windows.CreateFile(name, access, share, nil, creation, flags, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	fmt.Println("ready")
	_, err = io.Copy(io.Discard, os.Stdin)
	return err
}
