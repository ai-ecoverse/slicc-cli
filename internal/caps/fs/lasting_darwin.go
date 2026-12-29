package fs

import (
	"encoding/hex"
	"os"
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

var fgetattrlist = sync.OnceValue(func() func(fd int32, list *attrList, buf *volumeUUID, size uintptr, options uint32) int32 {
	lib, err := purego.Dlopen("/usr/lib/libSystem.B.dylib", purego.RTLD_NOW|purego.RTLD_GLOBAL)
	if err != nil {
		return func(int32, *attrList, *volumeUUID, uintptr, uint32) int32 { return -1 }
	}
	var f func(fd int32, list *attrList, buf *volumeUUID, size uintptr, options uint32) int32
	purego.RegisterLibFunc(&f, lib, "fgetattrlist")
	return f
})

func volumeOf(d *os.File) volume {
	var fs unix.Statfs_t
	var st unix.Stat_t
	var got volumeUUID
	want := attrList{bitmapCount: unix.ATTR_BIT_MAP_COUNT, volume: unix.ATTR_VOL_INFO | unix.ATTR_VOL_UUID}
	if err := control(d, func(fd int) error {
		if err := unix.Fstatfs(fd, &fs); err != nil {
			return err
		}
		if err := unix.Fstat(fd, &st); err != nil {
			return err
		}
		if fgetattrlist()(int32(fd), &want, &got, unsafe.Sizeof(got), 0) != 0 {
			return unix.ENOTSUP
		}
		return nil
	}); err != nil || unix.ByteSliceToString(fs.Fstypename[:]) != "apfs" || uintptr(got.size) != unsafe.Sizeof(got) || got.uuid == [16]byte{} {
		return volume{}
	}
	return volume{id: hex.EncodeToString(got.uuid[:]), dev: u64(st.Dev)}
}

func lastingID(_ int, _ string, in info) string { return strconv.FormatUint(in.ino, 16) }
