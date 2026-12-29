package fs

import (
	"encoding/hex"
	"fmt"
	"os"
	"strconv"

	"golang.org/x/sys/unix"
)

func volumeOf(d *os.File) volume {
	var fs unix.Statfs_t
	var st unix.Stat_t
	if err := control(d, func(fd int) error {
		if err := unix.Fstatfs(fd, &fs); err != nil {
			return err
		}
		return unix.Fstat(fd, &st)
	}); err != nil {
		return volume{}
	}
	switch i64(fs.Type) {
	case unix.EXT4_SUPER_MAGIC, unix.XFS_SUPER_MAGIC, unix.BTRFS_SUPER_MAGIC, unix.TMPFS_MAGIC:
		return volume{id: fmt.Sprintf("%08x%08x", uint32(fs.Fsid.Val[0]), uint32(fs.Fsid.Val[1])), dev: u64(st.Dev)}
	}
	return volume{}
}

func lastingID(dir int, name string, _ info) string {
	h, _, err := unix.NameToHandleAt(dir, name, unix.AT_EMPTY_PATH)
	if err != nil {
		return ""
	}
	return strconv.FormatInt(int64(h.Type()), 16) + "." + hex.EncodeToString(h.Bytes())
}
