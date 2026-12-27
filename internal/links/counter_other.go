//go:build !linux

package links

import (
	"errors"
	"net/netip"
)

// NewCounter needs Linux.
func NewCounter(netip.Prefix) (*Counter, error) {
	return nil, errors.New("counting traffic between apps needs Linux")
}
