// SPDX-License-Identifier: Apache-2.0

//go:build linux

package smith

import (
	"os"

	"golang.org/x/sys/unix"
)

// dropFileCache tells the kernel the byte range just read will not be needed again, so hashing a huge weight file does not evict other pages.
// Best effort by design: the hash is correct either way, so a failure is not an error.
func dropFileCache(f *os.File, off, n int64) {
	if n > 0 {
		_ = unix.Fadvise(int(f.Fd()), off, n, unix.FADV_DONTNEED)
	}
}
