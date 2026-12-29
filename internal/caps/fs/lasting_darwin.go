package fs

import (
	"encoding/hex"
	"strconv"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
	"golang.org/x/sys/unix"
)

type attrList struct {
	bitmapCount uint16
	_           uint16
	_           uint32
	volume      uint32
	_           [3]uint32
}

type volumeUUID struct {
	size uint32
	uuid [16]byte
}

type volumeCalls struct {
	opened func(fd int32, list *attrList, buf *volumeUUID, size uintptr, options uint32) int32
	named  func(dir int32, name string, list *attrList, buf *volumeUUID, size uintptr, options uint64) int32
}

var getVolume = sync.OnceValue(func() (c volumeCalls) {
	lib, err := purego.Dlopen("/usr/lib/libSystem.B.dylib", purego.RTLD_NOW|purego.RTLD_GLOBAL)
	if err != nil {
		return volumeCalls{
			opened: func(int32, *attrList, *volumeUUID, uintptr, uint32) int32 { return -1 },
			named:  func(int32, string, *attrList, *volumeUUID, uintptr, uint64) int32 { return -1 },
		}
	}
	purego.RegisterLibFunc(&c.opened, lib, "fgetattrlist")
	purego.RegisterLibFunc(&c.named, lib, "getattrlistat")
	return c
})

func uuidAt(dir int, name string) string {
	var got volumeUUID
	want := attrList{bitmapCount: unix.ATTR_BIT_MAP_COUNT, volume: unix.ATTR_VOL_INFO | unix.ATTR_VOL_UUID}
	var failed int32
	if name == "" {
		failed = getVolume().opened(int32(dir), &want, &got, unsafe.Sizeof(got), 0)
	} else {
		failed = getVolume().named(int32(dir), name, &want, &got, unsafe.Sizeof(got), unix.FSOPT_NOFOLLOW)
	}
	if failed != 0 || uintptr(got.size) != unsafe.Sizeof(got) || got.uuid == [16]byte{} {
		return ""
	}
	return hex.EncodeToString(got.uuid[:])
}

func isAPFS(fs *unix.Statfs_t) bool { return unix.ByteSliceToString(fs.Fstypename[:]) == "apfs" }

func volumeID(fd int) string {
	var fs unix.Statfs_t
	if unix.Fstatfs(fd, &fs) != nil || !isAPFS(&fs) {
		return ""
	}
	return uuidAt(fd, "")
}

func onAPFS(dev uint64) bool {
	n, err := unix.Getfsstat(nil, unix.MNT_NOWAIT)
	if err != nil {
		return false
	}
	mounted := make([]unix.Statfs_t, n+8)
	if n, err = unix.Getfsstat(mounted, unix.MNT_NOWAIT); err != nil {
		return false
	}
	for i := range mounted[:n] {
		if u64(mounted[i].Fsid.Val[0]) == dev {
			return isAPFS(&mounted[i])
		}
	}
	return false
}

func (k keys) volumeAt(dir int, name string, dev uint64) string {
	listed, seen := k.listed[dev]
	if !seen {
		listed = onAPFS(dev)
		k.listed[dev] = listed
	}
	if !listed {
		return ""
	}
	return uuidAt(dir, name)
}

func lastingID(_ int, _ string, in info) string { return strconv.FormatUint(in.ino, 16) }
