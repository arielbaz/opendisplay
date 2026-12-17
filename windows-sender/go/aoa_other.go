//go:build !windows

package main

import (
	"errors"
	"net"
	"time"
)

func openAOA(timeout time.Duration) (net.Conn, error) {
	return nil, errors.New("AOA: Windows uniquement")
}
