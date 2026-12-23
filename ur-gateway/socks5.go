package main

import (
	"context"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"sync"
	"time"
)

const (
	socksVersion5 = 0x05

	socksMethodNoAuth       = 0x00
	socksMethodUserPass     = 0x02
	socksMethodNoAcceptable = 0xFF

	socksUserPassVersion = 0x01

	socksCmdConnect = 0x01

	socksAtypIPv4   = 0x01
	socksAtypDomain = 0x03
	socksAtypIPv6   = 0x04

	socksRepSucceeded            = 0x00
	socksRepGeneralFailure       = 0x01
	socksRepConnectionRefused    = 0x05
	socksRepCommandNotSupported  = 0x07
	socksRepAddrTypeNotSupported = 0x08
)

// SocksDialFunc dials target ("host:port") through the exit selected by username.
type SocksDialFunc func(ctx context.Context, username, target string) (net.Conn, error)

// SocksServer is a minimal RFC 1928 / RFC 1929 TCP SOCKS5 server where the
// username selects which URnetwork exit (or residential pool) to dial through.
type SocksServer struct {
	Password string
	Dial     SocksDialFunc
	Timeout  time.Duration
}

func (s *SocksServer) Serve(ctx context.Context, ln net.Listener) error {
	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			continue
		}
		go s.handleConn(ctx, conn)
	}
}

func (s *SocksServer) handleConn(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))

	username, ok := s.handshake(conn)
	if !ok {
		return
	}

	target, repErr := readSocksConnectRequest(conn)
	if repErr != 0 {
		_ = writeSocksReply(conn, repErr)
		return
	}

	_ = conn.SetDeadline(time.Time{})

	dialTimeout := s.Timeout
	if dialTimeout <= 0 {
		dialTimeout = 20 * time.Second
	}
	dialCtx, cancel := context.WithTimeout(ctx, dialTimeout)
	up, err := s.Dial(dialCtx, username, target)
	cancel()
	if err != nil {
		_ = writeSocksReply(conn, socksRepGeneralFailure)
		return
	}
	defer up.Close()

	if err := writeSocksReply(conn, socksRepSucceeded); err != nil {
		return
	}

	relayBidirectional(conn, up)
}

func (s *SocksServer) handshake(conn net.Conn) (string, bool) {
	var hdr [2]byte
	if _, err := io.ReadFull(conn, hdr[:]); err != nil {
		return "", false
	}
	if hdr[0] != socksVersion5 || hdr[1] == 0 {
		return "", false
	}
	methods := make([]byte, hdr[1])
	if _, err := io.ReadFull(conn, methods); err != nil {
		return "", false
	}

	hasUserPass := false
	hasNoAuth := false
	for _, m := range methods {
		if m == socksMethodUserPass {
			hasUserPass = true
		}
		if m == socksMethodNoAuth {
			hasNoAuth = true
		}
	}

	// Prefer Username/Password so the caller specifies which exit line to use.
	if hasUserPass {
		if _, err := conn.Write([]byte{socksVersion5, socksMethodUserPass}); err != nil {
			return "", false
		}
		return s.readUserPass(conn)
	}

	// Only allow no-auth when no password is configured (defaults to auto-res pool).
	if s.Password == "" && hasNoAuth {
		if _, err := conn.Write([]byte{socksVersion5, socksMethodNoAuth}); err != nil {
			return "", false
		}
		return autoResID, true
	}

	_, _ = conn.Write([]byte{socksVersion5, socksMethodNoAcceptable})
	return "", false
}

func (s *SocksServer) readUserPass(conn net.Conn) (string, bool) {
	var verLen [2]byte
	if _, err := io.ReadFull(conn, verLen[:]); err != nil {
		return "", false
	}
	if verLen[0] != socksUserPassVersion {
		_, _ = conn.Write([]byte{socksUserPassVersion, 0x01})
		return "", false
	}
	userBuf := make([]byte, verLen[1])
	if _, err := io.ReadFull(conn, userBuf); err != nil {
		return "", false
	}
	var pLen [1]byte
	if _, err := io.ReadFull(conn, pLen[:]); err != nil {
		return "", false
	}
	passBuf := make([]byte, pLen[0])
	if _, err := io.ReadFull(conn, passBuf); err != nil {
		return "", false
	}

	if s.Password != "" && subtle.ConstantTimeCompare(passBuf, []byte(s.Password)) != 1 {
		_, _ = conn.Write([]byte{socksUserPassVersion, 0x01})
		return "", false
	}
	if _, err := conn.Write([]byte{socksUserPassVersion, 0x00}); err != nil {
		return "", false
	}
	user := string(userBuf)
	if user == "" {
		user = autoResID
	}
	return user, true
}

func readSocksConnectRequest(conn net.Conn) (string, byte) {
	var hdr [4]byte
	if _, err := io.ReadFull(conn, hdr[:]); err != nil {
		return "", socksRepGeneralFailure
	}
	if hdr[0] != socksVersion5 {
		return "", socksRepGeneralFailure
	}
	if hdr[1] != socksCmdConnect {
		return "", socksRepCommandNotSupported
	}

	var host string
	switch hdr[3] {
	case socksAtypIPv4:
		var ip [4]byte
		if _, err := io.ReadFull(conn, ip[:]); err != nil {
			return "", socksRepGeneralFailure
		}
		host = net.IP(ip[:]).String()
	case socksAtypDomain:
		var dLen [1]byte
		if _, err := io.ReadFull(conn, dLen[:]); err != nil {
			return "", socksRepGeneralFailure
		}
		dom := make([]byte, dLen[0])
		if _, err := io.ReadFull(conn, dom); err != nil {
			return "", socksRepGeneralFailure
		}
		host = string(dom)
	case socksAtypIPv6:
		var ip [16]byte
		if _, err := io.ReadFull(conn, ip[:]); err != nil {
			return "", socksRepGeneralFailure
		}
		host = net.IP(ip[:]).String()
	default:
		return "", socksRepAddrTypeNotSupported
	}

	var portBuf [2]byte
	if _, err := io.ReadFull(conn, portBuf[:]); err != nil {
		return "", socksRepGeneralFailure
	}
	port := binary.BigEndian.Uint16(portBuf[:])
	return net.JoinHostPort(host, strconv.Itoa(int(port))), 0
}

func writeSocksReply(conn net.Conn, rep byte) error {
	// VER=5, REP=rep, RSV=0, ATYP=1(IPv4), BND.ADDR=0.0.0.0, BND.PORT=0
	_, err := conn.Write([]byte{socksVersion5, rep, 0x00, socksAtypIPv4, 0, 0, 0, 0, 0, 0})
	return err
}

func relayBidirectional(a, b net.Conn) {
	var wg sync.WaitGroup
	wg.Add(2)
	copyHalf := func(dst, src net.Conn) {
		defer wg.Done()
		buf := make([]byte, 32*1024)
		_, _ = io.CopyBuffer(dst, src, buf)
		if cw, ok := dst.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		} else {
			_ = dst.Close()
		}
	}
	go copyHalf(b, a)
	go copyHalf(a, b)
	wg.Wait()
}

func formatLineError(target string, err error) error {
	return fmt.Errorf("dial via %s failed: %w", target, err)
}
