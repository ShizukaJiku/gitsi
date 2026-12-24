package testhome

import (
	"math/rand/v2"
	"net"
	"strconv"
)

// FreePort is a loopback port nothing listens on. It is below the ports the system gives by itself, so another process of the
// machine does not get it between this check and its use.
func FreePort() int {
	for {
		port := 10000 + rand.IntN(20000)
		if l, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port)); err == nil {
			l.Close()
			return port
		}
	}
}

// FreeAddress is the address of a FreePort.
func FreeAddress() string { return "127.0.0.1:" + strconv.Itoa(FreePort()) }
