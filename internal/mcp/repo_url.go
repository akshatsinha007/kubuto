package mcp

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// validateRepoURL rejects chart repository URLs that point at loopback,
// private, link-local or otherwise non-public addresses. The MCP tool
// accepts a repo_url from the model, so without this an agent (or a
// prompt injected into one) could make the server fetch localhost or
// cloud metadata endpoints. Callers that legitimately use a local test
// repository can opt in with Options.AllowLocalRepoURLs.
func validateRepoURL(ctx context.Context, raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("invalid repo_url: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("repo_url must be an http:// or https:// chart repository URL")
	}
	host := u.Hostname()
	if host == "" {
		return fmt.Errorf("repo_url must include a host")
	}
	if isLocalHostname(host) {
		return fmt.Errorf("repo_url points to a non-public address (%s); local repositories are disabled in the MCP server", host)
	}
	if ip := net.ParseIP(host); ip != nil {
		if isBlockedIP(ip) {
			return fmt.Errorf("repo_url points to a non-public address (%s); local repositories are disabled in the MCP server", host)
		}
		return nil
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		// Let the actual fetch report the unreachable repo; DNS failures
		// are not an SSRF concern.
		return nil
	}
	for _, ipaddr := range ips {
		if isBlockedIP(ipaddr.IP) {
			return fmt.Errorf("repo_url points to a non-public address (%s resolves to %s); local repositories are disabled in the MCP server", host, ipaddr.IP)
		}
	}
	return nil
}

func isLocalHostname(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(host, "."))
	return h == "localhost" || strings.HasSuffix(h, ".localhost")
}

// isBlockedIP reports whether ip is not a globally routable unicast
// address. It errs on the side of blocking (CGNAT, multicast, etc.).
func isBlockedIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsMulticast() {
		return true
	}
	// IPv4 carrier-grade NAT range 100.64.0.0/10 is not covered by
	// net.IP.IsPrivate and is commonly internal.
	if v4 := ip.To4(); v4 != nil && v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127 {
		return true
	}
	return false
}

// safeHTTPClient returns a clone of base (or a default client when base
// is nil) whose dialer refuses non-public addresses. Re-checking at dial
// time also defeats DNS rebinding and redirects to internal addresses.
func safeHTTPClient(base *http.Client) *http.Client {
	if base == nil {
		base = &http.Client{Timeout: 60 * time.Second}
	}
	c := *base
	var tr *http.Transport
	switch t := c.Transport.(type) {
	case nil:
		tr = http.DefaultTransport.(*http.Transport).Clone()
	case *http.Transport:
		tr = t.Clone()
	default:
		// A custom RoundTripper (tests) cannot be wrapped generically;
		// the preflight validateRepoURL check still applies.
		return &c
	}
	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		if isLocalHostname(host) {
			return nil, fmt.Errorf("blocked dial to non-public address %s", addr)
		}
		var ips []net.IP
		if ip := net.ParseIP(host); ip != nil {
			ips = []net.IP{ip}
		} else {
			addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
			if err != nil {
				return nil, err
			}
			for _, a := range addrs {
				ips = append(ips, a.IP)
			}
		}
		var lastErr error
		for _, ip := range ips {
			if isBlockedIP(ip) {
				lastErr = fmt.Errorf("blocked dial to non-public address %s (%s)", host, ip)
				continue
			}
			conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
			if err == nil {
				return conn, nil
			}
			lastErr = err
		}
		if lastErr == nil {
			lastErr = fmt.Errorf("no addresses found for %s", host)
		}
		return nil, lastErr
	}
	c.Transport = tr
	return &c
}
