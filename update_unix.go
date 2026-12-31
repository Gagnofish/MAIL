//go:build unix

package main

import (
	"os"

	"golang.org/x/sys/unix"
)

func lockUpdate(root *os.Root) (*os.File, error) {
	f, err := root.OpenFile("update.lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}
