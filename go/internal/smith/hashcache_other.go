// SPDX-License-Identifier: Apache-2.0

//go:build !linux

package smith

import "os"

// dropFileCache does nothing off Linux (the host is Linux; this keeps development builds working).
func dropFileCache(*os.File, int64, int64) {}
