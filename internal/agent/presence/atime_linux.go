//go:build linux

package presence

import (
	"syscall"
	"time"
)

func statAccessTime(st *syscall.Stat_t) time.Time {
	return time.Unix(int64(st.Atim.Sec), int64(st.Atim.Nsec))
}
