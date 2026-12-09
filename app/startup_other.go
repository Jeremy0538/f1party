//go:build !windows

package main

// Start with Windows (#26) is Windows only: elsewhere the setting is hidden and nothing changes.

import "errors"

func startupSupported() bool { return false }

func startupState() (on, blocked bool) { return false, false }

func startupSet(bool) error { return errors.New("starting when you sign in is only on Windows") }

func startupRefresh() {}
