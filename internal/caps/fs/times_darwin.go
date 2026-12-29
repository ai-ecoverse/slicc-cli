package fs

import (
	"sync"
	"syscall"
	"unsafe"

	"github.com/ebitengine/purego"
	"golang.org/x/sys/unix"
)

var getFutimens = sync.OnceValue(func() uintptr {
	lib, err := purego.Dlopen("/usr/lib/libSystem.B.dylib", purego.RTLD_NOW|purego.RTLD_GLOBAL)
	if err != nil {
		return 0
	}
	call, _ := purego.Dlsym(lib, "futimens")
	return call
})

func futimens(fd int, ts *[2]unix.Timespec) error {
	call := getFutimens()
	if call == 0 {
		return unix.ENOTSUP
	}
	if failed, _, errno := purego.SyscallN(call, uintptr(fd), uintptr(unsafe.Pointer(ts))); int32(failed) != 0 {
		return syscall.Errno(uint32(errno))
	}
	return nil
}
