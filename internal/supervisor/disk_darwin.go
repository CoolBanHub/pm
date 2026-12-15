//go:build darwin

package supervisor

import (
	"encoding/binary"
	"unsafe"

	"golang.org/x/sys/unix"
)

// DiskSpace reports the bytes in use on, and the capacity of, the filesystem
// backing path. Either is 0 when the filesystem cannot be queried.
//
// statfs leaves purgeable space out of its free count, so on APFS its used
// figure runs ahead of the one df and Disk Utility show; the volume's own
// used-space attribute agrees with them and is preferred.
func DiskSpace(path string) (used, total int64) {
	if used, total, ok := volumeSpace(path); ok {
		return used, total
	}
	return statfsSpace(path)
}

// volumeSpace reads the capacity and the used space of path's volume.
func volumeSpace(path string) (used, total int64, ok bool) {
	name, err := unix.BytePtrFromString(path)
	if err != nil {
		return 0, 0, false
	}
	attributes := unix.Attrlist{
		Bitmapcount: 5, // ATTR_BIT_MAP_COUNT
		Volattr:     unix.ATTR_VOL_INFO | unix.ATTR_VOL_SIZE | unix.ATTR_VOL_SPACEUSED,
	}
	// The buffer starts with its total length, then the attributes follow in
	// bit order, packed without padding.
	var buffer [4 + 8 + 8]byte
	_, _, errno := unix.Syscall6(unix.SYS_GETATTRLIST, uintptr(unsafe.Pointer(name)),
		uintptr(unsafe.Pointer(&attributes)), uintptr(unsafe.Pointer(&buffer[0])), uintptr(len(buffer)), 0, 0)
	if errno != 0 || binary.NativeEndian.Uint32(buffer[0:4]) < uint32(len(buffer)) {
		return 0, 0, false
	}
	order := binary.NativeEndian
	total, used = int64(order.Uint64(buffer[4:12])), int64(order.Uint64(buffer[12:20]))
	if total <= 0 || used < 0 {
		return 0, 0, false
	}
	return used, total, true
}
