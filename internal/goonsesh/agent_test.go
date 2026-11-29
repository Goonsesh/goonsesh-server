package goonsesh

import (
	"net"
	"slices"
	"testing"
)

func TestTheServerReportsItsHomeNetworkAddressNotTheVPN(t *testing.T) {
	up := net.FlagUp | net.FlagBroadcast | net.FlagMulticast
	tunnel := net.FlagUp | net.FlagPointToPoint
	candidates := []lanCandidate{
		{iface: "lo", flags: net.FlagUp | net.FlagLoopback, ip: net.ParseIP("127.0.0.1")},
		// The VPN carries the default route and comes first — the old pick.
		{iface: "proton0", flags: tunnel, ip: net.ParseIP("10.14.0.2")},
		{iface: "docker0", flags: up, ip: net.ParseIP("172.17.0.1")},
		{iface: "enp3s0", flags: up, ip: net.ParseIP("192.168.0.2")},
		{iface: "enp3s0", flags: up, ip: net.ParseIP("2a02:908::1")},
	}
	if got := pickLANHost(candidates); got != "192.168.0.2" {
		t.Fatalf("picked %s, want 192.168.0.2", got)
	}
}

func TestAVPNWithoutTunnelFlagStillLosesToTheHomeNetwork(t *testing.T) {
	up := net.FlagUp | net.FlagBroadcast
	candidates := []lanCandidate{
		{iface: "Ethernet 3", flags: up, ip: net.ParseIP("10.5.0.2")}, // a VPN adapter Windows names freely
		{iface: "Wi-Fi", flags: up, ip: net.ParseIP("192.168.178.24")},
	}
	if got := pickLANHost(candidates); got != "192.168.178.24" {
		t.Fatalf("picked %s, want 192.168.178.24", got)
	}
}

func TestAHomeNetworkOnTenDotIsFound(t *testing.T) {
	candidates := []lanCandidate{
		{iface: "en0", flags: net.FlagUp | net.FlagBroadcast, ip: net.ParseIP("10.0.0.12")},
		{iface: "bridge100", flags: net.FlagUp | net.FlagBroadcast, ip: net.ParseIP("192.168.64.1")}, // macOS VM bridge
	}
	if got := pickLANHost(candidates); got != "10.0.0.12" {
		t.Fatalf("picked %s, want 10.0.0.12", got)
	}
}

func TestNoNetworkMeansLocalhost(t *testing.T) {
	if got := pickLANHost(nil); got != "localhost" {
		t.Fatalf("picked %s, want localhost", got)
	}
}

func TestItReportsEveryWayToReachItTheHomeNetworkFirst(t *testing.T) {
	up := net.FlagUp | net.FlagBroadcast | net.FlagMulticast
	tunnel := net.FlagUp | net.FlagPointToPoint
	candidates := []lanCandidate{
		{iface: "lo", flags: net.FlagUp | net.FlagLoopback, ip: net.ParseIP("127.0.0.1")},
		{iface: "tailscale0", flags: tunnel, ip: net.ParseIP("100.101.102.103")},
		{iface: "proton0", flags: tunnel, ip: net.ParseIP("10.14.0.2")},
		{iface: "docker0", flags: up, ip: net.ParseIP("172.17.0.1")},
		{iface: "wlp2s0", flags: up, ip: net.ParseIP("10.0.0.9")},
		{iface: "enp3s0", flags: up, ip: net.ParseIP("192.168.0.2")},
		{iface: "enp3s0", flags: up, ip: net.ParseIP("2a02:908::1")},
	}
	want := []string{"http://192.168.0.2:9977", "http://10.0.0.9:9977", "http://100.101.102.103:9977", "http://localhost:9977"}
	if got := addressesFrom("", 9977, candidates); !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestAnAddressSetByHandComesFirst(t *testing.T) {
	candidates := []lanCandidate{{iface: "en0", flags: net.FlagUp, ip: net.ParseIP("192.168.0.2")}}
	want := []string{"https://library.example", "http://192.168.0.2:9977", "http://localhost:9977"}
	if got := addressesFrom("https://library.example", 9977, candidates); !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestTheOwnPortIsReported(t *testing.T) {
	candidates := []lanCandidate{{iface: "en0", flags: net.FlagUp, ip: net.ParseIP("192.168.0.2")}}
	want := []string{"http://192.168.0.2:12345", "http://localhost:12345"}
	if got := addressesFrom("", 12345, candidates); !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestNoNetworkReportsLocalhostAlone(t *testing.T) {
	want := []string{"http://localhost:9977"}
	if got := addressesFrom("", 9977, nil); !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestATailnetAloneIsEnough(t *testing.T) {
	candidates := []lanCandidate{{iface: "utun4", flags: net.FlagUp | net.FlagPointToPoint, ip: net.ParseIP("100.64.0.7")}}
	want := []string{"http://100.64.0.7:9977", "http://localhost:9977"}
	if got := addressesFrom("", 9977, candidates); !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestAddressesOutsideTheTailnetRangeAreNotCounted(t *testing.T) {
	up := net.FlagUp
	for _, ip := range []string{"100.63.255.255", "100.128.0.0", "8.8.8.8"} {
		if isTailnetAddress(lanCandidate{iface: "en0", flags: up, ip: net.ParseIP(ip)}) {
			t.Fatalf("%s counted as a tailnet address", ip)
		}
	}
	if isTailnetAddress(lanCandidate{iface: "tailscale0", flags: 0, ip: net.ParseIP("100.64.0.7")}) {
		t.Fatal("an adapter that is down counted")
	}
}

func TestAMachineFullOfAdaptersReportsAFew(t *testing.T) {
	var candidates []lanCandidate
	for i := 1; i <= 20; i++ {
		candidates = append(candidates, lanCandidate{iface: "eth", flags: net.FlagUp, ip: net.IPv4(192, 168, byte(i), 2)})
	}
	got := addressesFrom("", 9977, candidates)
	if len(got) != maxAddresses {
		t.Fatalf("reported %d addresses, want %d", len(got), maxAddresses)
	}
	if got[len(got)-1] != "http://localhost:9977" {
		t.Fatalf("localhost fell off the list: %v", got)
	}
}
