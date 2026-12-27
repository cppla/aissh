package main

import (
	"bytes"
	"context"
	"net"
	"time"

	"golang.org/x/net/icmp"
	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"
)

// Probe only the established SSH peer. Datagram ICMP needs no raw socket.
// A nil sample means unavailable, distinct from a sub-millisecond response.
func icmpLatency(ctx context.Context, peer net.Addr) *int64 {
	addr, ok := peer.(*net.TCPAddr)
	if !ok || ctx.Err() != nil {
		return nil
	}
	network, bind := "udp4", "0.0.0.0"
	var request, reply icmp.Type = ipv4.ICMPTypeEcho, ipv4.ICMPTypeEchoReply
	if addr.IP.To4() == nil {
		network, bind = "udp6", "::"
		request, reply = ipv6.ICMPTypeEchoRequest, ipv6.ICMPTypeEchoReply
	}
	conn, err := icmp.ListenPacket(network, bind)
	if err != nil {
		return nil
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()

	// The kernel can rewrite the echo ID. Match a fresh payload instead.
	data := []byte(randomID(12))
	msg := icmp.Message{Type: request, Body: &icmp.Echo{Seq: 1, Data: data}}
	packet, err := msg.Marshal(nil)
	if err != nil || conn.SetDeadline(time.Now().Add(2*time.Second)) != nil {
		return nil
	}
	dst := &net.UDPAddr{IP: addr.IP, Zone: addr.Zone}
	start := time.Now()
	if _, err := conn.WriteTo(packet, dst); err != nil {
		return nil
	}
	var buf [512]byte
	for {
		n, from, err := conn.ReadFrom(buf[:])
		if err != nil {
			return nil
		}
		src, ok := from.(*net.UDPAddr)
		if !ok || !src.IP.Equal(addr.IP) {
			continue
		}
		if matchesEcho(reply, buf[:n], data) {
			return new(time.Since(start).Milliseconds())
		}
	}
}

func matchesEcho(reply icmp.Type, packet, data []byte) bool {
	m, err := icmp.ParseMessage(reply.Protocol(), packet)
	if err != nil || m.Type != reply || m.Code != 0 {
		return false
	}
	echo, ok := m.Body.(*icmp.Echo)
	return ok && echo.Seq == 1 && bytes.Equal(echo.Data, data)
}
