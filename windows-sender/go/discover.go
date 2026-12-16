package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/grandcat/zeroconf"
)

// discover finds an OpenDisplay receiver by Bonjour (_opensidecar._tcp).
func discover(filter string, timeout time.Duration) (string, int, error) {
	r, err := zeroconf.NewResolver(nil)
	if err != nil {
		return "", 0, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	ch := make(chan *zeroconf.ServiceEntry)
	if err := r.Browse(ctx, "_opensidecar._tcp", "local.", ch); err != nil {
		return "", 0, err
	}
	for {
		select {
		case e := <-ch:
			if e == nil || len(e.AddrIPv4) == 0 {
				continue
			}
			if filter != "" && !strings.Contains(strings.ToLower(e.Instance), strings.ToLower(filter)) {
				continue
			}
			logf("Wi-Fi: receiver '%s' trouvé à %s:%d", e.Instance, e.AddrIPv4[0], e.Port)
			return e.AddrIPv4[0].String(), e.Port, nil
		case <-ctx.Done():
			return "", 0, fmt.Errorf("aucun receiver OpenDisplay trouvé sur le réseau")
		}
	}
}
