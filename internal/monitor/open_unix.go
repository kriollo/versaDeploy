//go:build unix

package monitor

import (
	"os"
	"syscall"
)

// noFollow: refuse a link and don't wait on a pipe.
const noFollow = syscall.O_NOFOLLOW | syscall.O_NONBLOCK

// shareWithGroup makes file readable by the group that owns dir.
func shareWithGroup(file string, dir os.FileInfo) error {
	if st, ok := dir.Sys().(*syscall.Stat_t); ok {
		if err := os.Chown(file, -1, int(st.Gid)); err != nil {
			return err
		}
	}
	return os.Chmod(file, 0640) //nolint:gosec // the dashboard's own group
}

func ownerOf(fi os.FileInfo) (uid int, ok bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return int(st.Uid), true
}

// keepGroup is best effort: only a member of the group can.
func keepGroup(file string, old os.FileInfo) {
	if st, ok := old.Sys().(*syscall.Stat_t); ok {
		_ = os.Chown(file, -1, int(st.Gid))
	}
}
