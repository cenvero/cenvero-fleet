// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

package transport

import (
	"net"
	"net/netip"
	"sync"
)

// ConnLimiter counts connections by who has them, with a limit for each and one for
// all together.
type ConnLimiter struct {
	mu       sync.Mutex
	total    int
	byID     map[string]int
	maxTotal int
	maxPerID int
}

func NewConnLimiter(maxTotal, maxPerID int) *ConnLimiter {
	return &ConnLimiter{byID: make(map[string]int), maxTotal: maxTotal, maxPerID: maxPerID}
}

// Acquire counts one more for id, or reports false when there are too many.
func (l *ConnLimiter) Acquire(id string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if id == "" || l.total >= l.maxTotal || l.byID[id] >= l.maxPerID {
		return false
	}
	l.total++
	l.byID[id]++
	return true
}

// Release takes back one Acquire.
func (l *ConnLimiter) Release(id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.byID[id] <= 0 {
		return
	}
	l.total--
	l.byID[id]--
	if l.byID[id] == 0 {
		delete(l.byID, id)
	}
}

// SourceOf is what the connections of one host are counted under: its address, and
// for IPv6 the network it is in, as a host can take any address of its /64.
func SourceOf(addr net.Addr) string {
	if addr == nil {
		return "unknown"
	}
	ap, err := netip.ParseAddrPort(addr.String())
	if err != nil {
		return addr.Network() + ":" + addr.String()
	}
	ip := ap.Addr().Unmap().WithZone("")
	if ip.Is6() {
		if network, err := ip.Prefix(64); err == nil {
			return network.String()
		}
	}
	return ip.String()
}
