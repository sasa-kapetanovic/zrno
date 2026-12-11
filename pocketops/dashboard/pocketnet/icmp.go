package pocketnet

// Unprivileged ICMP for ping and traceroute: Linux "ping sockets"
// (SOCK_DGRAM + IPPROTO_ICMP), allowed for the groups in
// net.ipv4.ping_group_range — every group on Raspberry Pi OS. No root, no
// setuid binary, no raw sockets. The kernel fills in the echo id and
// checksum and only hands this socket the replies meant for it.
//
// Traceroute sends the same echo requests with a growing TTL. The routers'
// "time exceeded" answers arrive on the socket's error queue (IP_RECVERR),
// together with the address of the router that sent them; the final hop
// answers with a normal echo reply.

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"time"

	"golang.org/x/sys/unix"
)

type icmpSock struct {
	fd       int
	buf, oob []byte
}

func openICMP() (*icmpSock, error) {
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, unix.IPPROTO_ICMP)
	if err != nil {
		return nil, fmt.Errorf("ping socket: %w (is the service's group in net.ipv4.ping_group_range?)", err)
	}
	for _, opt := range []int{unix.IP_RECVERR, unix.IP_RECVTTL} {
		if err := unix.SetsockoptInt(fd, unix.IPPROTO_IP, opt, 1); err != nil {
			unix.Close(fd)
			return nil, err
		}
	}
	return &icmpSock{fd: fd, buf: make([]byte, 1500), oob: make([]byte, 512)}, nil
}

func (s *icmpSock) Close() error { return unix.Close(s.fd) }

const echoPayload = "zrno pocketnet echo 0123456789ab" // 32 bytes of payload

// send an echo request with this sequence number and TTL.
func (s *icmpSock) send(dst net.IP, seq, ttl int) error {
	if err := unix.SetsockoptInt(s.fd, unix.IPPROTO_IP, unix.IP_TTL, ttl); err != nil {
		return err
	}
	msg := make([]byte, 8+len(echoPayload))
	msg[0] = 8 // echo request
	binary.BigEndian.PutUint16(msg[6:], uint16(seq))
	copy(msg[8:], echoPayload)
	var sa unix.SockaddrInet4
	copy(sa.Addr[:], dst.To4())
	s.drainErrors() // an old error would otherwise fail this send
	err := unix.Sendto(s.fd, msg, 0, &sa)
	if isAsyncNetErr(err) { // a late error from an earlier probe surfaced here: send again
		err = unix.Sendto(s.fd, msg, 0, &sa)
	}
	return err
}

func isAsyncNetErr(err error) bool {
	return errors.Is(err, unix.EHOSTUNREACH) || errors.Is(err, unix.ENETUNREACH) ||
		errors.Is(err, unix.ECONNREFUSED) || errors.Is(err, unix.EHOSTDOWN)
}

// drainErrors drops queued errors from earlier probes.
func (s *icmpSock) drainErrors() {
	for {
		if _, _, _, _, err := unix.Recvmsg(s.fd, s.buf, s.oob, unix.MSG_ERRQUEUE|unix.MSG_DONTWAIT); err != nil {
			return
		}
	}
}

// icmpAnswer is one answer to one of our probes.
type icmpAnswer struct {
	Kind string // reply | exceeded | unreachable
	From net.IP
	Seq  int
	TTL  int // of an echo reply: hints at the OS (64 Linux/macOS, 128 Windows, 255 network gear)
	Code int // of unreachable: 0 net, 1 host, 3 port, 13 filtered …
}

// wait returns the answer to probe seq, or ok=false when none came within d.
// Answers to other (older) probes are skipped.
func (s *icmpSock) wait(seq int, d time.Duration) (a icmpAnswer, ok bool, err error) {
	deadline := time.Now().Add(d)
	for {
		left := time.Until(deadline)
		if left <= 0 {
			return a, false, nil
		}
		fds := []unix.PollFd{{Fd: int32(s.fd), Events: unix.POLLIN}}
		n, err := unix.Poll(fds, int(left/time.Millisecond)+1)
		if errors.Is(err, unix.EINTR) || n == 0 {
			continue
		}
		if err != nil {
			return a, false, err
		}
		if fds[0].Revents&unix.POLLERR != 0 {
			if a, ok := s.readError(); ok && a.Seq == seq {
				return a, true, nil
			}
			continue
		}
		if fds[0].Revents&unix.POLLIN != 0 {
			if a, ok := s.readReply(); ok && a.Seq == seq {
				return a, true, nil
			}
		}
	}
}

func (s *icmpSock) readReply() (icmpAnswer, bool) {
	n, oobn, _, from, err := unix.Recvmsg(s.fd, s.buf, s.oob, unix.MSG_DONTWAIT)
	if err != nil || n < 8 || s.buf[0] != 0 { // 0 = echo reply
		return icmpAnswer{}, false
	}
	a := icmpAnswer{Kind: "reply", Seq: int(binary.BigEndian.Uint16(s.buf[6:8]))}
	if sa, ok := from.(*unix.SockaddrInet4); ok {
		a.From = net.IPv4(sa.Addr[0], sa.Addr[1], sa.Addr[2], sa.Addr[3])
	}
	if cms, err := unix.ParseSocketControlMessage(s.oob[:oobn]); err == nil {
		for _, c := range cms {
			if c.Header.Level == unix.IPPROTO_IP && c.Header.Type == unix.IP_TTL && len(c.Data) >= 4 {
				a.TTL = int(int32(nativeEndian.Uint32(c.Data)))
			}
		}
	}
	return a, true
}

// readError takes one ICMP error from the queue. The payload is our own
// echo request (so the seq tells which probe it answers); the control
// message is a sock_extended_err followed by the sender's address.
func (s *icmpSock) readError() (icmpAnswer, bool) {
	n, oobn, _, _, err := unix.Recvmsg(s.fd, s.buf, s.oob, unix.MSG_ERRQUEUE|unix.MSG_DONTWAIT)
	if err != nil || n < 8 {
		return icmpAnswer{}, false
	}
	cms, err := unix.ParseSocketControlMessage(s.oob[:oobn])
	if err != nil {
		return icmpAnswer{}, false
	}
	for _, c := range cms {
		if c.Header.Level != unix.IPPROTO_IP || c.Header.Type != unix.IP_RECVERR || len(c.Data) < 24 {
			continue
		}
		d := c.Data
		// sock_extended_err: errno u32, origin u8, type u8, code u8, pad u8, info u32, data u32
		// then sockaddr_in of the offender: family u16, port u16, addr [4]
		if d[4] != unix.SO_EE_ORIGIN_ICMP {
			continue // a local error (e.g. message too long), not an answer
		}
		a := icmpAnswer{
			Seq:  int(binary.BigEndian.Uint16(s.buf[6:8])),
			From: net.IPv4(d[20], d[21], d[22], d[23]),
			Code: int(d[6]),
		}
		switch d[5] {
		case 11:
			a.Kind = "exceeded"
		case 3:
			a.Kind = "unreachable"
		default:
			continue
		}
		return a, true
	}
	return icmpAnswer{}, false
}
