//go:build !unix

package services

// diskFreeBytes is not implemented on this platform: -1 means unknown, and
// uploads go ahead without the free-space check.
func diskFreeBytes(path string) int64 { return -1 }
