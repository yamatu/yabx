package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net"
	"testing"
	"time"
)

func startEchoServer(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_, _ = io.Copy(c, c)
			}()
		}
	}()
	return ln.Addr().String()
}

func TestSocks5AuthAndUsernameRouting(t *testing.T) {
	echoAddr := startEchoServer(t)
	var gotUser, gotTarget string

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	srv := &SocksServer{
		Password: "secret-pass",
		Dial: func(ctx context.Context, username, target string) (net.Conn, error) {
			gotUser = username
			gotTarget = target
			return (&net.Dialer{}).DialContext(ctx, "tcp", echoAddr)
		},
		Timeout: 5 * time.Second,
	}
	go srv.Serve(ctx, ln)

	// 1. Valid user/pass + domain target.
	c, err := net.DialTimeout("tcp", ln.Addr().String(), 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))

	// Greeting: VER=5, NMETHODS=1, USERPASS=2
	_, _ = c.Write([]byte{0x05, 0x01, 0x02})
	var methodResp [2]byte
	if _, err := io.ReadFull(c, methodResp[:]); err != nil {
		t.Fatal(err)
	}
	if methodResp != [2]byte{0x05, 0x02} {
		t.Fatalf("methodResp = %v, want [5 2]", methodResp)
	}

	// Auth: VER=1, ULEN, USER, PLEN, PASS
	user := "us-1"
	pass := "secret-pass"
	authReq := append([]byte{0x01, byte(len(user))}, []byte(user)...)
	authReq = append(authReq, byte(len(pass)))
	authReq = append(authReq, []byte(pass)...)
	_, _ = c.Write(authReq)
	var authResp [2]byte
	if _, err := io.ReadFull(c, authResp[:]); err != nil {
		t.Fatal(err)
	}
	if authResp != [2]byte{0x01, 0x00} {
		t.Fatalf("authResp = %v, want [1 0]", authResp)
	}

	// CONNECT domain "openai.com":443
	domain := "openai.com"
	req := []byte{0x05, 0x01, 0x00, 0x03, byte(len(domain))}
	req = append(req, []byte(domain)...)
	var portBuf [2]byte
	binary.BigEndian.PutUint16(portBuf[:], 443)
	req = append(req, portBuf[:]...)
	_, _ = c.Write(req)

	var rep [10]byte
	if _, err := io.ReadFull(c, rep[:]); err != nil {
		t.Fatal(err)
	}
	if rep[0] != 0x05 || rep[1] != 0x00 {
		t.Fatalf("connect reply = %v, want success", rep)
	}

	payload := []byte("hello residential exit")
	_, _ = c.Write(payload)
	got := make([]byte, len(payload))
	if _, err := io.ReadFull(c, got); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("echo = %q, want %q", got, payload)
	}
	if gotUser != "us-1" || gotTarget != "openai.com:443" {
		t.Fatalf("routed (user=%q, target=%q), want (us-1, openai.com:443)", gotUser, gotTarget)
	}

	// 2. Wrong password must be rejected.
	c2, err := net.DialTimeout("tcp", ln.Addr().String(), 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	_ = c2.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = c2.Write([]byte{0x05, 0x01, 0x02})
	_, _ = io.ReadFull(c2, methodResp[:])
	bad := []byte{0x01, 4, 'u', 's', '-', '1', 5, 'w', 'r', 'o', 'n', 'g'}
	_, _ = c2.Write(bad)
	if _, err := io.ReadFull(c2, authResp[:]); err != nil {
		t.Fatal(err)
	}
	if authResp[1] == 0x00 {
		t.Fatalf("wrong password was accepted")
	}
}
