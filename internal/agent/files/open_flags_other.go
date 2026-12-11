//go:build !unix

package files

import "os"

const openReadOnlyFlags = os.O_RDONLY
