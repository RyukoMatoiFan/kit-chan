//go:build windows

package main

import (
	"context"
	"encoding/binary"
	"net"
	"net/http"
	"net/url"
	"syscall"
	"time"
	"unsafe"
)

type netDiagStage int

const (
	netStageAllOK netDiagStage = iota
	netStageNoAdapter
	netStageNoGateway
	netStageDNSFailed
	netStageHTTPSFailed
)

type netDiagResult struct {
	Stage       netDiagStage
	Message     string
	SuggestWiFi bool
}

type netDiagProbes struct {
	hasAdapter   func() bool
	gatewayReach func(ctx context.Context) bool
	dnsResolve   func(ctx context.Context) bool
	httpsReach   func(ctx context.Context) bool
}

var (
	iphlpapi         = syscall.NewLazyDLL("iphlpapi.dll")
	procGetBestRoute = iphlpapi.NewProc("GetBestRoute")
	procIcmpCreate   = iphlpapi.NewProc("IcmpCreateFile")
	procIcmpClose    = iphlpapi.NewProc("IcmpCloseHandle")
	procIcmpSendEcho = iphlpapi.NewProc("IcmpSendEcho")
)

type mibIPForwardRow struct {
	Dest      uint32
	Mask      uint32
	Policy    uint32
	NextHop   uint32
	IfIndex   uint32
	Type      uint32
	Proto     uint32
	Age       uint32
	NextHopAS uint32
	Metric1   uint32
	Metric2   uint32
	Metric3   uint32
	Metric4   uint32
	Metric5   uint32
}

// runNetDiag executes the 4-step offline network diagnosis without calling any LLM.
func runNetDiag(ctx context.Context, endpoint string) netDiagResult {
	host := "api.deepseek.com"
	probeURL := "https://api.deepseek.com/"
	if u, err := url.Parse(endpoint); err == nil && u.Hostname() != "" {
		host = u.Hostname()
		probeURL = u.Scheme + "://" + u.Host + "/"
	}
	return runNetDiagWith(ctx, netDiagProbes{
		hasAdapter:   hasActiveNetworkAdapter,
		gatewayReach: pingDefaultGateway,
		dnsResolve: func(c context.Context) bool {
			return checkDNSResolve(c, host)
		},
		httpsReach: func(c context.Context) bool {
			return checkHTTPSReach(c, probeURL)
		},
	})
}

func runNetDiagWith(ctx context.Context, p netDiagProbes) netDiagResult {
	if p.hasAdapter != nil && !p.hasAdapter() {
		return netDiagResult{
			Stage:       netStageNoAdapter,
			Message:     T("netdiag.no_adapter"),
			SuggestWiFi: true,
		}
	}
	if p.gatewayReach != nil && !p.gatewayReach(ctx) {
		return netDiagResult{
			Stage:   netStageNoGateway,
			Message: T("netdiag.no_gateway"),
		}
	}
	if p.dnsResolve != nil && !p.dnsResolve(ctx) {
		return netDiagResult{
			Stage:   netStageDNSFailed,
			Message: T("netdiag.dns_failed"),
		}
	}
	if p.httpsReach != nil && !p.httpsReach(ctx) {
		return netDiagResult{
			Stage:   netStageHTTPSFailed,
			Message: T("netdiag.https_failed"),
		}
	}
	return netDiagResult{
		Stage:   netStageAllOK,
		Message: T("netdiag.all_ok"),
	}
}

func hasActiveNetworkAdapter() bool {
	ifaces, err := net.Interfaces()
	if err != nil {
		return false
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			var ip net.IP
			switch v := a.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			if ip == nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
				continue
			}
			return true
		}
	}
	return false
}

// pingDefaultGateway resolves the default IPv4 gateway via GetBestRoute and
// sends a single native ICMP echo (no cmd/ping.exe subprocess).
// If no IPv4 default gateway can be inspected (e.g. IPv6-only or ICMP blocked),
// it falls back gracefully rather than misdiagnosing a working link.
func pingDefaultGateway(ctx context.Context) bool {
	if ctx.Err() != nil {
		return false
	}
	if procGetBestRoute.Find() != nil || procIcmpCreate.Find() != nil || procIcmpSendEcho.Find() != nil {
		return true
	}
	// Destination 1.1.1.1 in network byte order (0x01010101).
	dest := binary.LittleEndian.Uint32([]byte{1, 1, 1, 1})
	var row mibIPForwardRow
	r, _, _ := procGetBestRoute.Call(uintptr(dest), 0, uintptr(unsafe.Pointer(&row)))
	if r != 0 {
		// No route to internet (ERROR_NETWORK_UNREACHABLE etc.)
		return false
	}
	if row.NextHop == 0 {
		// Direct/point-to-point interface (e.g. VPN/mobile tether) without gateway IP.
		return true
	}
	hIcmp, _, _ := procIcmpCreate.Call()
	if hIcmp == 0 || hIcmp == ^uintptr(0) {
		return true
	}
	defer procIcmpClose.Call(hIcmp)

	payload := []byte("kit-chan")
	replyBuf := make([]byte, 256)
	ret, _, _ := procIcmpSendEcho.Call(
		hIcmp,
		uintptr(row.NextHop),
		uintptr(unsafe.Pointer(&payload[0])),
		uintptr(len(payload)),
		0,
		uintptr(unsafe.Pointer(&replyBuf[0])),
		uintptr(len(replyBuf)),
		uintptr(1500),
	)
	if ret > 0 {
		return true
	}
	// Some routers drop ICMP echo; double-check with a quick TCP connect to port 53/80/443 on the gateway.
	var gwIP [4]byte
	binary.LittleEndian.PutUint32(gwIP[:], row.NextHop)
	gwStr := net.IP(gwIP[:]).String()
	for _, port := range []string{"80", "443", "53"} {
		d := net.Dialer{Timeout: 800 * time.Millisecond}
		conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(gwStr, port))
		if err == nil {
			conn.Close()
			return true
		}
	}
	return false
}

func checkDNSResolve(ctx context.Context, host string) bool {
	c, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	addrs, err := net.DefaultResolver.LookupHost(c, host)
	if err == nil && len(addrs) > 0 {
		return true
	}
	if host != "example.com" {
		addrs2, err2 := net.DefaultResolver.LookupHost(c, "example.com")
		if err2 == nil && len(addrs2) > 0 {
			return true
		}
	}
	return false
}

func checkHTTPSReach(ctx context.Context, probeURL string) bool {
	c, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(c, http.MethodHead, probeURL, nil)
	if err != nil {
		return false
	}
	client := &http.Client{Timeout: 4 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	// Any HTTP status (200/401/403/404/405) confirms TLS + HTTP reachability to the server.
	return resp.StatusCode > 0 && resp.StatusCode < 500
}
