//go:build !windows

package source

import "syscall"

// dirOpenFlags: O_NONBLOCK makes opening a swapped-in FIFO return at
// once instead of blocking until a writer appears; O_DIRECTORY makes
// the kernel reject non-directories at open. Together with the
// immediate Stat().IsDir() check in collectEntries, a directory raced
// to a FIFO, device, or regular file fails the run fast instead of
// hanging or being read as a directory. Windows has no O_DIRECTORY;
// see diropenflags_windows.go.
const dirOpenFlags = syscall.O_RDONLY | syscall.O_NONBLOCK | syscall.O_DIRECTORY
