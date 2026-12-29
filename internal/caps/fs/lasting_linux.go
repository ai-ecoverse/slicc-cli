package fs

import (
	"encoding/hex"
	"fmt"
	"strconv"

	"golang.org/x/sys/unix"
)

func volumeID(fd int) string {
	var fs unix.Statfs_t
	if unix.Fstatfs(fd, &fs) != nil {
		return ""
	}
	switch i64(fs.Type) {
	case unix.EXT4_SUPER_MAGIC, unix.XFS_SUPER_MAGIC, unix.BTRFS_SUPER_MAGIC, unix.TMPFS_MAGIC:
		return fmt.Sprintf("%08x%08x", uint32(fs.Fsid.Val[0]), uint32(fs.Fsid.Val[1]))
	}
	return ""
}

func (k keys) volumeAt(dir int, name string, dev uint64) string {
	if listed, seen := k.listed[dev]; seen && !listed {
		return ""
	}
	if name != "" {
		fd, err := openAt(dir, name, unix.O_PATH|unix.O_NOFOLLOW, 0)
		if err != nil {
			return ""
		}
		defer func() { _ = unix.Close(fd) }()
		dir = fd
	}
	id := volumeID(dir)
	k.listed[dev] = id != ""
	return id
}

func lastingID(dir int, name string, _ info) string {
	h, _, err := unix.NameToHandleAt(dir, name, unix.AT_EMPTY_PATH)
	if err != nil {
		return ""
	}
	return strconv.FormatInt(int64(h.Type()), 16) + "." + hex.EncodeToString(h.Bytes()) + "." + strconv.FormatInt(birthOf(dir, name), 16)
}
