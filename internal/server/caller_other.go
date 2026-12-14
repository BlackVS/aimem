//go:build !linux && !darwin && !windows

package server

import "net"

// osProcs reads no calling process here, so an operator's command guarded
// by rule W4 is refused on this platform.
type osProcs struct{}

const ancestorsOnly = false

func (osProcs) peerPID(net.Conn) (int, error) { return 0, errNoPeer }

func (osProcs) read(int, bool, int) (proc, error) { return proc{}, errNoPeer }
