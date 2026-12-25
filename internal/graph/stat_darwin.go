package graph

import (
	"io/fs"
	"syscall"
)

func statOf(info fs.FileInfo) sourceStat {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return sourceStat{inode: int64(st.Ino), ctime: st.Ctimespec.Nano()}
	}
	return sourceStat{}
}
