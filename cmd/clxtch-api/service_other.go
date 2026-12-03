//go:build !windows

// Copyright (c) 2026 clxtch.dev
package main

func runAsService() (bool, error) { return false, nil }
