package main

import (
	"os"

	"golang.org/x/sys/windows"
)

// The OS releases the lock even if Edge terminates the process.
func lockUpdate(root *os.Root) (*os.File, error) {
	f, err := root.OpenFile("update.lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &windows.Overlapped{}); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}
