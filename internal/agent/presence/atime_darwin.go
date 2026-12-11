//go:build darwin

package presence

import (
	"syscall"
	"time"
)

func statAccessTime(st *syscall.Stat_t) time.Time {
	return time.Unix(int64(st.Atimespec.Sec), int64(st.Atimespec.Nsec))
}
