//go:build !linux && !darwin

package ipc

import "net"

// checkPeer: on Windows the socket sits in %LOCALAPPDATA%, whose ACL already limits it to the
// user (and administrators); AF_UNIX there has no portable peer-credential call.
func checkPeer(net.Conn) error { return nil }
