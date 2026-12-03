// Copyright (c) 2026 clxtch.dev
package agent

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

func exchangeDirectories(first, second string) error {
	return unix.Renameat2(unix.AT_FDCWD, first, unix.AT_FDCWD, second, unix.RENAME_EXCHANGE)
}

func syncParent(child string) error {
	parent, e := os.Open(filepath.Dir(child))
	if e != nil {
		return e
	}
	defer parent.Close()
	return parent.Sync()
}
