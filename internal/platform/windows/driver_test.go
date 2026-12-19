//go:build windows

package windows

import (
	"net/netip"
	"syscall"
	"testing"
	"unsafe"

	"github.com/rypleshhh/wifi-revive/internal/core"
	"golang.org/x/sys/windows"
)

func TestWinStructSizesAndOffsets(t *testing.T) {
	connParamsWant := uintptr(24)
	if unsafe.Sizeof(uintptr(0)) == 8 {
		connParamsWant = 40
	}
	tests := []struct {
		name string
		got  uintptr
		want uintptr
	}{
		{name: "wlanInterfaceInfo", got: unsafe.Sizeof(wlanInterfaceInfo{}), want: 532},
		{name: "dot11SSID", got: unsafe.Sizeof(dot11SSID{}), want: 36},
		{name: "wlanAssociationAttributes", got: unsafe.Sizeof(wlanAssociationAttributes{}), want: 68},
		{name: "wlanSecurityAttributes", got: unsafe.Sizeof(wlanSecurityAttributes{}), want: 16},
		{name: "wlanConnectionAttributes", got: unsafe.Sizeof(wlanConnectionAttributes{}), want: 604},
		{name: "wlanProfileInfo", got: unsafe.Sizeof(wlanProfileInfo{}), want: 516},
		{name: "wlanConnectionParameters", got: unsafe.Sizeof(wlanConnectionParameters{}), want: connParamsWant},
		{name: "offset(ConnectionAttributes.Assoc)", got: unsafe.Offsetof(wlanConnectionAttributes{}.Assoc), want: 520},
		{name: "offset(AssociationAttributes.SignalQuality)", got: unsafe.Offsetof(wlanAssociationAttributes{}.SignalQuality), want: 56},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.got != tc.want {
				t.Fatalf("%s = %d, want %d", tc.name, tc.got, tc.want)
			}
		})
	}
}

func TestIPToUint32(t *testing.T) {
	addr := netip.MustParseAddr("10.255.100.1")
	if got, want := ipToUint32(addr), uint32(0x0164ff0a); got != want {
		t.Fatalf("ipToUint32(%s) = 0x%08x, want 0x%08x", addr, got, want)
	}
}

func TestIsVPNName(t *testing.T) {
	tests := []struct {
		name string
		desc string
		want bool
	}{
		{"happ-tun", "sing-tun Tunnel", true},
		{"wg0", "WireGuard Tunnel", true},
		{"outline-tap0", "TAP-Windows Adapter V9", true},
		{"Teredo Tunneling Pseudo-Interface", "Microsoft Teredo Tunneling Adapter", false},
		{"vEthernet (Default Switch)", "Hyper-V Virtual Ethernet Adapter", false},
		{"Ethernet", "Realtek PCIe GbE Family Controller", false},
	}
	for _, tc := range tests {
		if got := isVPNName(tc.name, tc.desc); got != tc.want {
			t.Fatalf("isVPNName(%q, %q) = %v, want %v", tc.name, tc.desc, got, tc.want)
		}
	}
}

func TestIsPhysicalWifiDesc(t *testing.T) {
	if !isPhysicalWifiDesc("Realtek RTL8852BE WiFi 6 802.11ax PCIe Adapter") {
		t.Fatal("expected physical Wi-Fi adapter to match")
	}
	if isPhysicalWifiDesc("Microsoft Wi-Fi Direct Virtual Adapter") {
		t.Fatal("expected Wi-Fi Direct virtual adapter to be excluded")
	}
}

func TestValidateAdapterName(t *testing.T) {
	if err := validateAdapterName("Беспроводная сеть"); err != nil {
		t.Fatalf("unexpected error for valid name: %v", err)
	}
	for _, bad := range []string{"", "   ", "Подключение по локальной сети* 9", "foo?bar", "/all", "-release", "bad\"name", "line\nbreak"} {
		if err := validateAdapterName(bad); err == nil {
			t.Fatalf("expected error for %q", bad)
		}
	}
}

func TestIsConnectTestBody(t *testing.T) {
	if !isConnectTestBody([]byte("Microsoft Connect Test")) {
		t.Fatal("expected valid Microsoft Connect Test body")
	}
	if isConnectTestBody([]byte("<html><body>Captive Portal Login</body></html>")) {
		t.Fatal("expected captive portal HTML to be rejected")
	}
}

func TestMapWlanState(t *testing.T) {
	if mapWlanState(wlanStateConnected) != core.LinkConnected {
		t.Fatal("expected LinkConnected")
	}
	if mapWlanState(wlanStateAssociating) != core.LinkConnecting || mapWlanState(wlanStateAuthenticating) != core.LinkConnecting {
		t.Fatal("expected LinkConnecting")
	}
	if mapWlanState(0) != core.LinkDisconnected {
		t.Fatal("expected LinkDisconnected")
	}
}

func TestSockaddrToIPv4(t *testing.T) {
	if _, ok := sockaddrToIPv4(windows.SocketAddress{}); ok {
		t.Fatal("expected false for nil sockaddr")
	}
	raw4 := syscall.RawSockaddrInet4{Family: windows.AF_INET, Addr: [4]byte{10, 255, 100, 1}}
	saShort := windows.SocketAddress{Sockaddr: (*syscall.RawSockaddrAny)(unsafe.Pointer(&raw4)), SockaddrLength: 4}
	if _, ok := sockaddrToIPv4(saShort); ok {
		t.Fatal("expected false for short SockaddrLength")
	}
	saValid := windows.SocketAddress{Sockaddr: (*syscall.RawSockaddrAny)(unsafe.Pointer(&raw4)), SockaddrLength: int32(unsafe.Sizeof(raw4))}
	ip, ok := sockaddrToIPv4(saValid)
	if !ok || ip != netip.MustParseAddr("10.255.100.1") {
		t.Fatalf("got (%v, %v), want 10.255.100.1", ip, ok)
	}
	raw6 := syscall.RawSockaddrInet6{Family: windows.AF_INET6}
	sa6 := windows.SocketAddress{Sockaddr: (*syscall.RawSockaddrAny)(unsafe.Pointer(&raw6)), SockaddrLength: int32(unsafe.Sizeof(raw6))}
	if _, ok := sockaddrToIPv4(sa6); ok {
		t.Fatal("expected false for AF_INET6")
	}
}
