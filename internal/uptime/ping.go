package uptime

import (
	"context"
	"crypto/rand"
	"errors"
	"net"
	"time"

	"golang.org/x/net/icmp"
	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"
)

var errPingNotPermitted = errors.New("ping is not permitted on this server: allow unprivileged ICMP " +
	"(sysctl net.ipv4.ping_group_range) or grant CAP_NET_RAW — or use a TCP check instead")

// probePing sends one ICMP echo and waits for the reply.
//
// It first tries an unprivileged "ping socket" (udp4/udp6), which Linux
// allows when the process's group is inside net.ipv4.ping_group_range; then
// a raw socket, which needs root or CAP_NET_RAW.
func (p *Prober) probePing(ctx context.Context, host string) Result {
	start := time.Now()
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil || len(ips) == 0 {
		return Result{Duration: time.Since(start), Error: cleanErr(err)}
	}
	ip := ips[0].IP
	for _, a := range ips { // prefer IPv4
		if a.IP.To4() != nil {
			ip = a.IP
			break
		}
	}
	if p.dialer.Control != nil && isBlocked(ip) {
		return Result{Error: errBlocked.Error()}
	}
	v4 := ip.To4() != nil

	udpNet, rawNet, listen := "udp4", "ip4:icmp", "0.0.0.0"
	proto, echo, reply := 1, icmp.Type(ipv4.ICMPTypeEcho), icmp.Type(ipv4.ICMPTypeEchoReply)
	if !v4 {
		udpNet, rawNet, listen = "udp6", "ip6:ipv6-icmp", "::"
		proto, echo, reply = 58, ipv6.ICMPTypeEchoRequest, ipv6.ICMPTypeEchoReply
	}
	privileged := false
	conn, err := icmp.ListenPacket(udpNet, listen)
	if err != nil {
		if conn, err = icmp.ListenPacket(rawNet, listen); err != nil {
			return Result{Error: errPingNotPermitted.Error()}
		}
		privileged = true
	}
	defer conn.Close()

	// A random payload identifies our reply: with ping sockets the kernel
	// rewrites the echo ID, so the ID can't be used for matching.
	token := make([]byte, 16)
	rand.Read(token)
	msg := icmp.Message{Type: echo, Body: &icmp.Echo{ID: 0x5577, Seq: 1, Data: token}}
	wire, err := msg.Marshal(nil)
	if err != nil {
		return Result{Error: err.Error()}
	}
	var dst net.Addr = &net.UDPAddr{IP: ip}
	if privileged {
		dst = &net.IPAddr{IP: ip}
	}
	deadline, _ := ctx.Deadline()
	conn.SetDeadline(deadline)

	sent := time.Now()
	if _, err := conn.WriteTo(wire, dst); err != nil {
		return Result{Error: "send: " + err.Error()}
	}
	buf := make([]byte, 1500)
	for {
		n, _, err := conn.ReadFrom(buf)
		if err != nil {
			return Result{Duration: time.Since(sent), Error: "no reply (timed out)"}
		}
		m, err := icmp.ParseMessage(proto, buf[:n])
		if err != nil || m.Type != reply {
			continue
		}
		if e, ok := m.Body.(*icmp.Echo); ok && string(e.Data) == string(token) {
			return Result{OK: true, Duration: time.Since(sent)}
		}
	}
}
