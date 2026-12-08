//go:build unix

package upgrade

import "syscall"

// diskFree returns the bytes free for an unprivileged writer at p.
func diskFree(p string) (int64, error) {
	free, _, err := diskSpaceOS(p)
	return free, err
}

// diskSpaceOS returns the bytes free (unprivileged) and the size of the
// file system at p.
func diskSpaceOS(p string) (free, total int64, err error) {
	var s syscall.Statfs_t
	if err := syscall.Statfs(p, &s); err != nil {
		return 0, 0, err
	}
	return int64(s.Bavail) * int64(s.Bsize), int64(s.Blocks) * int64(s.Bsize), nil
}
