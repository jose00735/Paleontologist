//go:build !linux

package main

import "errors"

var errLinux = errors.New("this command is for Linux")

func cmdMountLinux([]string) error { return errLinux }
func cmdUmount([]string) error     { return errLinux }
func cmdMounts([]string) error     { return errLinux }
func openWindow([]string) error    { return errLinux }
func cmdAPI() error                { return errLinux }
