//go:build linux

package xray

import (
	"context"
	stdnet "net"
	"syscall"
	"testing"

	conf2 "github.com/InazumaV/V2bX/conf"
	"github.com/xtls/xray-core/transport/internet"
)

func TestAcceptedConnectionsHaveTCPKeepAlive(t *testing.T) {
	options := &conf2.Options{ListenIP: "0.0.0.0", XrayOptions: conf2.NewXrayOptions()}
	ss := builtSocketSettings(t, options, vlessNode("xhttp", `{"path":"/x"}`))

	ln, err := internet.ListenSystem(context.Background(), &stdnet.TCPAddr{IP: stdnet.IPv4(127, 0, 0, 1)}, ss)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	client, err := stdnet.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer client.Close()
	conn, err := ln.Accept()
	if err != nil {
		t.Fatalf("accept: %v", err)
	}
	defer conn.Close()

	raw, err := conn.(syscall.Conn).SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var keepAlive, idle, interval int
	var sockErr error
	if err := raw.Control(func(fd uintptr) {
		if keepAlive, sockErr = syscall.GetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_KEEPALIVE); sockErr != nil {
			return
		}
		if idle, sockErr = syscall.GetsockoptInt(int(fd), syscall.IPPROTO_TCP, syscall.TCP_KEEPIDLE); sockErr != nil {
			return
		}
		interval, sockErr = syscall.GetsockoptInt(int(fd), syscall.IPPROTO_TCP, syscall.TCP_KEEPINTVL)
	}); err != nil {
		t.Fatal(err)
	}
	if sockErr != nil {
		t.Fatal(sockErr)
	}
	if keepAlive != 1 || idle != 300 || interval != 30 {
		t.Fatalf("SO_KEEPALIVE/TCP_KEEPIDLE/TCP_KEEPINTVL = %d/%d/%d, want 1/300/30", keepAlive, idle, interval)
	}
}
