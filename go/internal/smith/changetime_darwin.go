// SPDX-License-Identifier: Apache-2.0

package smith

import (
	"io/fs"
	"syscall"
)

// changeNano is the file's inode change time, or 0 when fi does not carry one.
func changeNano(fi fs.FileInfo) int64 {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0
	}
	return st.Ctimespec.Nano()
}
