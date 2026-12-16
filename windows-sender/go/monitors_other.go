//go:build !windows

package main

import "syscall"

type monitor struct {
	name       string
	x, y, w, h int
	primary    bool
}

func setVirtualMode(w, h int) error    { return nil }
func enumMonitors() []monitor          { return nil }
func hideWindow() *syscall.SysProcAttr { return nil }

func injectMouse(phase string, px, py int) {}
func injectWheel(dx, dy float64)           {}
