//go:build windows

package server

import "os"

// Windows named pipes are outside the relative filesystem paths accepted here.
// Descriptor identity checks remain shared with the Unix implementation.
const lootOpenFlags = os.O_RDONLY
