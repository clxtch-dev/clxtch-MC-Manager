//go:build !linux

// Copyright (c) 2026 clxtch.dev
package agent

import "errors"

func exchangeDirectories(first, second string) error {
	return errors.New("atomic generation exchange requires Linux")
}

func syncParent(child string) error {
	return errors.New("durable generation exchange requires Linux")
}
