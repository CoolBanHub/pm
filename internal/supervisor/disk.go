package supervisor

import "syscall"

// statfsSpace derives the used and total bytes of path's filesystem from its
// block counts. Either is 0 when the filesystem cannot be queried.
func statfsSpace(path string) (used, total int64) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(path, &stat); err != nil {
		return 0, 0
	}
	block := int64(stat.Bsize)
	total = int64(stat.Blocks) * block
	used = int64(stat.Blocks-stat.Bfree) * block
	return used, total
}
