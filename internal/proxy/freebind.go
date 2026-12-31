package proxy

import (
	"net"
	"syscall"

	"golang.org/x/sys/unix"
)

func freebindDialer(d *net.Dialer) *net.Dialer {
	d.Control = func(network, address string, c syscall.RawConn) error {
		var setErr error
		err := c.Control(func(fd uintptr) {
			setErr = unix.SetsockoptInt(int(fd), unix.IPPROTO_IPV6, unix.IPV6_FREEBIND, 1)
		})
		if err != nil {
			return err
		}
		return setErr
	}
	return d
}
