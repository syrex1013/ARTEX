//go:build !windows

package server

import (
	"os"
	"syscall"
)

const lootOpenFlags = os.O_RDONLY | syscall.O_NONBLOCK | syscall.O_NOFOLLOW
