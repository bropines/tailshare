//go:build !unix

package daemon

import "os"

const syncReadFlags = os.O_RDONLY
