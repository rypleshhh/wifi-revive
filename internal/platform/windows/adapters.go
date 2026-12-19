//go:build windows

package windows

import (
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unsafe"

	"golang.org/x/sys/windows"
)

type adapterSnapshot struct {
	FriendlyName   string
	GUID           windows.GUID
	HasGUID        bool
	OperUp         bool
	IPv4           netip.Addr
	Gateway        netip.Addr
	DNS            []netip.Addr
	LeaseRemaining time.Duration
	VPNActive      bool
	VPNName        string
}

func readAdapters() (adapterSnapshot, error) {
	bufLen := uint32(15 * 1024)
	var buf []byte
	const flags = windows.GAA_FLAG_INCLUDE_PREFIX | windows.GAA_FLAG_INCLUDE_GATEWAYS
	minSize := uint32(unsafe.Sizeof(windows.IpAdapterAddresses{}))

	var err error
	for attempt := 0; attempt < 3; attempt++ {
		buf = make([]byte, bufLen)
		err = windows.GetAdaptersAddresses(windows.AF_UNSPEC, flags, 0, (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0])), &bufLen)
		if err == nil {
			if bufLen == 0 {
				return adapterSnapshot{}, nil
			}
			if bufLen < minSize {
				return adapterSnapshot{}, fmt.Errorf("GetAdaptersAddresses: слишком короткий ответ (%d < %d)", bufLen, minSize)
			}
			break
		}
		if !errors.Is(err, windows.ERROR_BUFFER_OVERFLOW) {
			return adapterSnapshot{}, fmt.Errorf("GetAdaptersAddresses: %w", err)
		}
		if bufLen <= uint32(len(buf)) || bufLen < minSize {
			return adapterSnapshot{}, fmt.Errorf("GetAdaptersAddresses: некорректный размер буфера %d", bufLen)
		}
	}
	if err != nil {
		return adapterSnapshot{}, fmt.Errorf("GetAdaptersAddresses overflow: %w", err)
	}

	var wifi *windows.IpAdapterAddresses
	var vpnName string
	for aa := (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0])); aa != nil; aa = aa.Next {
		name := windows.UTF16PtrToString(aa.FriendlyName)
		desc := windows.UTF16PtrToString(aa.Description)

		if aa.OperStatus == windows.IfOperStatusUp && isVPNName(name, desc) && vpnName == "" {
			if name != "" {
				vpnName = name
			} else {
				vpnName = desc
			}
		}
		if aa.IfType == windows.IF_TYPE_IEEE80211 && isPhysicalWifiDesc(desc) {
			if wifi == nil || (aa.OperStatus == windows.IfOperStatusUp && wifi.OperStatus != windows.IfOperStatusUp) {
				wifi = aa
			}
		}
	}

	res := adapterSnapshot{VPNActive: vpnName != "", VPNName: vpnName}
	if wifi == nil {
		return res, nil
	}

	res.FriendlyName = windows.UTF16PtrToString(wifi.FriendlyName)
	res.OperUp = wifi.OperStatus == windows.IfOperStatusUp
	if wifi.AdapterName != nil {
		guidStr := windows.BytePtrToString((*byte)(unsafe.Pointer(wifi.AdapterName)))
		if guid, gErr := windows.GUIDFromString(guidStr); gErr == nil {
			res.GUID = guid
			res.HasGUID = true
		}
	}

	var fallbackIP netip.Addr
	var fallbackLease time.Duration
	for ua := wifi.FirstUnicastAddress; ua != nil; ua = ua.Next {
		addr, ok := sockaddrToIPv4(ua.Address)
		if !ok {
			continue
		}
		var lease time.Duration
		if ua.ValidLifetime > 0 && ua.ValidLifetime != 0xFFFFFFFF {
			lease = time.Duration(ua.ValidLifetime) * time.Second
		}
		if ua.DadState == windows.IpDadStatePreferred {
			res.IPv4 = addr
			res.LeaseRemaining = lease
			break
		}
		if !fallbackIP.IsValid() {
			fallbackIP = addr
			fallbackLease = lease
		}
	}
	if !res.IPv4.IsValid() && fallbackIP.IsValid() {
		res.IPv4 = fallbackIP
		res.LeaseRemaining = fallbackLease
	}

	for ga := wifi.FirstGatewayAddress; ga != nil; ga = ga.Next {
		if addr, ok := sockaddrToIPv4(ga.Address); ok {
			res.Gateway = addr
			break
		}
	}
	for da := wifi.FirstDnsServerAddress; da != nil; da = da.Next {
		if addr, ok := sockaddrToIPv4(da.Address); ok {
			res.DNS = append(res.DNS, addr)
		}
	}
	return res, nil
}

func isPhysicalWifiDesc(desc string) bool {
	lower := strings.ToLower(desc)
	return !strings.Contains(lower, "wi-fi direct") && !strings.Contains(lower, "virtual")
}

func isVPNName(name, desc string) bool {
	combined := strings.ToLower(name + " " + desc)
	for _, excluded := range []string{"hyper-v", "virtualbox", "teredo", "6to4", "ip-https", "isatap", "loopback", "kernel debug"} {
		if strings.Contains(combined, excluded) {
			return false
		}
	}
	for _, m := range []string{"wintun", "sing-tun", "wireguard", "openvpn", "warp", "vpn", "outline", "amnezia", "tailscale", "zerotier", "hiddify", "clash", "nekoray"} {
		if strings.Contains(combined, m) {
			return true
		}
	}
	tokens := strings.FieldsFunc(combined, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	for _, tok := range tokens {
		if isTunTapToken(tok) {
			return true
		}
	}
	return false
}

func isTunTapToken(tok string) bool {
	for _, prefix := range []string{"utun", "tun", "tap"} {
		if rest, ok := strings.CutPrefix(tok, prefix); ok {
			if rest == "" {
				return true
			}
			allDigits := true
			for _, r := range rest {
				if !unicode.IsDigit(r) {
					allDigits = false
					break
				}
			}
			if allDigits {
				return true
			}
		}
	}
	return false
}

func sockaddrToIPv4(sa windows.SocketAddress) (netip.Addr, bool) {
	if sa.Sockaddr == nil || sa.SockaddrLength < int32(unsafe.Sizeof(syscall.RawSockaddrInet4{})) {
		return netip.Addr{}, false
	}
	// Сначала читаем 2-байтный sa_family, чтобы не кастить 16-байтный SOCKADDR_IN в 116-байтный RawSockaddrAny.
	if *(*uint16)(unsafe.Pointer(sa.Sockaddr)) != windows.AF_INET {
		return netip.Addr{}, false
	}
	return netip.AddrFrom4((*syscall.RawSockaddrInet4)(unsafe.Pointer(sa.Sockaddr)).Addr), true
}
