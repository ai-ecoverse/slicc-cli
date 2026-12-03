//go:build windows

package browser

import (
	"errors"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
)

func lockHeld(dir string) bool {
	name, err := windows.UTF16PtrFromString(filepath.Join(dir, "lockfile"))
	if err != nil {
		return false
	}
	h, err := windows.CreateFile(name, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err == nil {
		_ = windows.CloseHandle(h)
		return false
	}
	return !errors.Is(err, windows.ERROR_FILE_NOT_FOUND) && !errors.Is(err, windows.ERROR_PATH_NOT_FOUND)
}

var (
	restartManager      = windows.NewLazySystemDLL("rstrtmgr.dll")
	rmStartSession      = restartManager.NewProc("RmStartSession")
	rmRegisterResources = restartManager.NewProc("RmRegisterResources")
	rmGetList           = restartManager.NewProc("RmGetList")
	rmEndSession        = restartManager.NewProc("RmEndSession")
)

type rmProcessInfo struct {
	PID         uint32
	StartTime   windows.Filetime
	AppName     [256]uint16
	ServiceName [64]uint16
	AppType     int32
	AppStatus   uint32
	TSSessionID uint32
	Restartable int32
}

func lockOwner(dir string) (int, bool) {
	return restartManagerOwner(dir), true
}

func restartManagerOwner(dir string) int {
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	name, err := windows.UTF16PtrFromString(filepath.Join(dir, "lockfile"))
	if err != nil || rmStartSession.Find() != nil {
		return 0
	}
	var session uint32
	key := make([]uint16, 33)
	if r, _, _ := rmStartSession.Call(uintptr(unsafe.Pointer(&session)), 0, uintptr(unsafe.Pointer(&key[0]))); r != 0 {
		return 0
	}
	defer func() { _, _, _ = rmEndSession.Call(uintptr(session)) }()
	files := []*uint16{name}
	if r, _, _ := rmRegisterResources.Call(uintptr(session), 1, uintptr(unsafe.Pointer(&files[0])), 0, 0, 0, 0); r != 0 {
		return 0
	}
	var needed, count uint32
	var reasons uint32
	infos := make([]rmProcessInfo, 8)
	count = uint32(len(infos))
	if r, _, _ := rmGetList.Call(uintptr(session), uintptr(unsafe.Pointer(&needed)), uintptr(unsafe.Pointer(&count)), uintptr(unsafe.Pointer(&infos[0])), uintptr(unsafe.Pointer(&reasons))); r != 0 || count != 1 {
		return 0
	}
	return int(infos[0].PID)
}
