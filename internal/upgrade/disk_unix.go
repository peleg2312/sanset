//go:build unix

package upgrade

import "syscall"

// diskFree returns the bytes free for an unprivileged writer at p.
func diskFree(p string) (int64, error) {
	var s syscall.Statfs_t
	if err := syscall.Statfs(p, &s); err != nil {
		return 0, err
	}
	return int64(s.Bavail) * int64(s.Bsize), nil
}
