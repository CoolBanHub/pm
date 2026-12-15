//go:build linux

package supervisor

// DiskSpace reports the bytes in use on, and the capacity of, the filesystem
// backing path. Either is 0 when the filesystem cannot be queried.
func DiskSpace(path string) (used, total int64) {
	return statfsSpace(path)
}
