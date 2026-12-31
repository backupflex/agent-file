//go:build windows

package source

// dirOpenFlags: Windows has no O_DIRECTORY (and no FIFO blocking
// open to guard against), so the flag set is just O_RDONLY. The
// immediate Stat().IsDir() check in collectEntries still rejects a
// non-directory at every directory open, on every platform. The
// unix variant (diroflags_unix.go) adds O_NONBLOCK|O_DIRECTORY where
// the kernel provides them.
const dirOpenFlags = 0
