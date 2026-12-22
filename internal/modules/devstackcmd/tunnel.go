package devstackcmd

import (
	"fmt"
	"net"
	"strconv"
)

// freeLoopbackPort is want when nothing listens on it here, else a free port the system picks.
func freeLoopbackPort(want int) (int, error) {
	for _, port := range []int{want, 0} {
		l, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		if err == nil {
			defer l.Close()
			return l.Addr().(*net.TCPAddr).Port, nil
		}
	}
	return 0, fmt.Errorf("no free loopback port for the debugger tunnel")
}
