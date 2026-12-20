// SPDX-License-Identifier: Apache-2.0

//go:build !linux && !darwin

package smith

import "io/fs"

// changeNano is 0 where the inode change time is not read; size and modification time are then all there is.
func changeNano(fs.FileInfo) int64 { return 0 }
