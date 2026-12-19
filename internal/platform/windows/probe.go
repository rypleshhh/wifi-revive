//go:build windows

package windows

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/rypleshhh/wifi-revive/internal/core"
	"golang.org/x/sys/windows"
)

var (
	iphlpapi    = windows.NewLazySystemDLL("iphlpapi.dll")
	procSendARP = iphlpapi.NewProc("SendARP")
)

const (
	probeTotalTimeout = 3 * time.Second
	probeStepTimeout  = 2 * time.Second
	probeHTTPTimeout  = 2500 * time.Millisecond
)

func ensureIphlpapiLoaded() error {
	if err := iphlpapi.Load(); err != nil {
		return fmt.Errorf("загрузка iphlpapi.dll: %w", err)
	}
	if err := procSendARP.Find(); err != nil {
		return fmt.Errorf("поиск SendARP в iphlpapi.dll: %w", err)
	}
	return nil
}

func probeAll(ctx context.Context, arpSem chan struct{}, snap core.WifiSnapshot) core.ProbeResult {
	opCtx, cancel := context.WithTimeout(ctx, probeTotalTimeout)
	defer cancel()

	var res core.ProbeResult
	var wg sync.WaitGroup

	if snap.Gateway.IsValid() && snap.IPv4.IsValid() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res.GatewayARP = sendARP(opCtx, arpSem, snap.Gateway, snap.IPv4)
		}()
	}
	if snap.IPv4.IsValid() && !snap.IPv4.IsLinkLocalUnicast() {
		wg.Add(2)
		go func() {
			defer wg.Done()
			res.WifiDNS = probeWifiDNS(opCtx, snap)
		}()
		go func() {
			defer wg.Done()
			res.ExternalOK = probeExternalHTTP(opCtx)
		}()
	}

	wg.Wait()
	return res
}

func ipToUint32(addr netip.Addr) uint32 {
	b := addr.As4()
	return binary.LittleEndian.Uint32(b[:])
}

func sendARP(ctx context.Context, arpSem chan struct{}, dst, src netip.Addr) bool {
	if !dst.Is4() || !src.Is4() {
		return false
	}
	select {
	case arpSem <- struct{}{}:
	default:
		// Не плодим новые блокирующие OS-треды, если предыдущий SendARP ещё висит.
		return false
	}

	opCtx, cancel := context.WithTimeout(ctx, probeStepTimeout)
	defer cancel()

	ch := make(chan bool, 1)
	go func() {
		defer func() { <-arpSem }()
		// MSDN требует буфер минимум из двух ULONG с выравниванием 4 байта.
		var mac [2]uint32
		macLen := uint32(unsafe.Sizeof(mac))
		r1, _, _ := procSendARP.Call(
			uintptr(ipToUint32(dst)), uintptr(ipToUint32(src)),
			uintptr(unsafe.Pointer(&mac[0])), uintptr(unsafe.Pointer(&macLen)),
		)
		ch <- (r1 == 0 && macLen == 6)
	}()

	select {
	case ok := <-ch:
		return ok
	case <-opCtx.Done():
		return false
	}
}

func probeWifiDNS(ctx context.Context, snap core.WifiSnapshot) bool {
	dnsServer := netip.MustParseAddr("8.8.8.8")
	for _, d := range snap.DNS {
		if d.Is4() {
			dnsServer = d
			break
		}
	}

	opCtx, cancel := context.WithTimeout(ctx, probeStepTimeout)
	defer cancel()

	dialer := &net.Dialer{
		Timeout:   probeStepTimeout,
		LocalAddr: &net.UDPAddr{IP: snap.IPv4.AsSlice()},
	}
	target := net.JoinHostPort(dnsServer.String(), "53")
	resolver := &net.Resolver{
		PreferGo: true,
		Dial: func(dCtx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(dCtx, "udp4", target)
		},
	}
	ips, err := resolver.LookupIPAddr(opCtx, "www.msftconnecttest.com")
	return err == nil && len(ips) > 0
}

func isConnectTestBody(body []byte) bool {
	return strings.HasPrefix(strings.TrimSpace(string(body)), "Microsoft Connect Test")
}

func probeExternalHTTP(ctx context.Context) bool {
	opCtx, cancel := context.WithTimeout(ctx, probeHTTPTimeout)
	defer cancel()

	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	req, err := http.NewRequestWithContext(opCtx, http.MethodGet, "http://www.msftconnecttest.com/connecttest.txt", nil)
	if err != nil {
		return false
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	var head [64]byte
	n, _ := io.ReadFull(resp.Body, head[:])
	return isConnectTestBody(head[:n])
}
