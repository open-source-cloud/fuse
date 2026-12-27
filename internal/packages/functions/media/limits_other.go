//go:build !linux

package media

// limitProcess does nothing: only Linux can limit a program that has started.
func limitProcess(int, int64, int64) {}

func fileTooLarge(error) bool { return false }

// HideFromPrograms does nothing: only Linux has a switch for it.
func HideFromPrograms() {}
