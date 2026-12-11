package main

// Regression (VG-4): the gateway carve-out covers only TCP/UDP :53 on
// 192.168.127.1. Any other traffic to .1 is not served by the netstack (the
// forwarders would dial it verbatim on the host), so it is classed LAN and
// goes through the profile, the allowlist and denyAll like any LAN address.

import "testing"

func TestGatewayCarveOutOnlyDNS(t *testing.T) {
	pinSelf(t)
	g := "vg4-regress"
	allowSlot(g).Store(&allowPolicy{denyAll: true})
	t.Cleanup(func() { liveAllow.Delete(g) })
	e := newConn(g, fcNetWAN)
	frames := [][]byte{
		guestTCP(fcNetGatewayIP, 22, nil),                                       // ssh on the real .1
		ipv4Frame(fcNetGuestIP, fcNetGatewayIP, 17, 40000, 161, []byte("snmp")), // UDP non-53
		ipv4Frame(fcNetGuestIP, fcNetGatewayIP, 17, 40000, 67, []byte("dhcp")),  // no DHCP exception
		guestTCP(fcNetGatewayIP, 53, nil),                                       // DNS over TCP: carve-out
		guestTCP("192.168.127.2", 22, nil),                                      // rest of /24: LAN
		guestTCP("1.1.1.1", 443, nil),                                           // denyAll drops WAN
	}
	got := pump(t, e, frames...)
	want := []bool{false, false, false, true, false, false}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("wan + denyAll pass pattern %v, want %v", got, want)
		}
	}
}

func TestGatewayNonDNSFollowsProfile(t *testing.T) {
	pinSelf(t)
	ssh := guestTCP(fcNetGatewayIP, 22, nil)
	dnsU := ipv4Frame(fcNetGuestIP, fcNetGatewayIP, 17, 33333, 53, []byte("q"))
	for _, c := range []struct {
		prof     string
		ssh, dns bool
	}{
		{fcNetWAN, false, true},
		{fcNetLAN, true, true},
		{fcNetFull, true, true},
	} {
		if got := fcFrameAllowed(ssh, c.prof); got != c.ssh {
			t.Errorf("TCP/22 to gateway under %s: allowed=%v, want %v", c.prof, got, c.ssh)
		}
		if got := fcFrameAllowed(dnsU, c.prof); got != c.dns {
			t.Errorf("UDP/53 to gateway under %s: allowed=%v, want %v", c.prof, got, c.dns)
		}
	}
	// A frame whose transport cannot be read (no valid IPv4 header) gets no
	// carve-out either: the bare address is LAN.
	if fcFrameAllowed(ethFrame(fcNetGatewayIP), fcNetWAN) {
		t.Error("unparseable frame to the gateway allowed under wan")
	}
	// An allowlist naming nothing on .1 drops non-DNS to it even under lan.
	g := "vg4-regress-lan"
	allowSlot(g).Store(&allowPolicy{denyAll: true})
	t.Cleanup(func() { liveAllow.Delete(g) })
	got := pump(t, newConn(g, fcNetLAN), ssh, guestTCP(fcNetGatewayIP, 53, nil))
	if got[0] || !got[1] {
		t.Fatalf("lan + denyAll: [ssh dns] = %v, want [false true]", got)
	}
}
