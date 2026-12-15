// Package netguard gives internet providers a pinned, public-address-only HTTPS
// client. Control-plane worker endpoints use a separate operator-configured client.
package netguard

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"sort"
	"strings"
	"time"
)

type Resolver interface {
	LookupNetIP(context.Context, string, string) ([]netip.Addr, error)
}
type Policy struct {
	Hosts           []string
	ServiceSuffixes []string
	// AnyPublicHost accepts every name that resolves to public addresses only, for a
	// provider that sends downloads to servers it does not list.
	AnyPublicHost bool
}

func (p Policy) allows(host string) bool {
	if p.AnyPublicHost {
		return true
	}
	for _, value := range p.Hosts {
		if strings.EqualFold(host, value) {
			return true
		}
	}
	for _, suffix := range p.ServiceSuffixes {
		if strings.EqualFold(host, suffix) || strings.HasSuffix(strings.ToLower(host), "."+strings.ToLower(suffix)) {
			return true
		}
	}
	return false
}

var denied = []netip.Prefix{
	netip.MustParsePrefix("::/96"), netip.MustParsePrefix("2001:db8::/32"), netip.MustParsePrefix("192.88.99.0/24"), netip.MustParsePrefix("2001:2::/48"), netip.MustParsePrefix("2001:10::/28"), netip.MustParsePrefix("2001:20::/28"), netip.MustParsePrefix("3fff::/20"),
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"), netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("fec0::/10"), netip.MustParsePrefix("2001::/32"), netip.MustParsePrefix("64:ff9b:1::/48"),
}

func PublicAddress(ip netip.Addr) bool {
	if !ip.IsValid() || ip.Zone() != "" {
		return false
	}
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
		return false
	}
	for _, prefix := range denied {
		if prefix.Contains(ip) {
			return false
		}
	}
	if ip.Is6() {
		b := ip.As16()
		// Well-known NAT64 and 6to4 prefixes can embed private IPv4 targets.
		if netip.MustParsePrefix("64:ff9b::/96").Contains(ip) {
			return PublicAddress(netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]}))
		}
		if netip.MustParsePrefix("2002::/16").Contains(ip) {
			return PublicAddress(netip.AddrFrom4([4]byte{b[2], b[3], b[4], b[5]}))
		}
	}
	return true
}

func (p Policy) ValidateURL(u *url.URL) error {
	if u == nil || u.Scheme != "https" || u.User != nil || u.Hostname() == "" || (u.Port() != "" && u.Port() != "443") || !p.allows(u.Hostname()) {
		return errors.New("internet source is outside the permitted HTTPS hosts")
	}
	if ip, err := netip.ParseAddr(u.Hostname()); err == nil && !PublicAddress(ip) {
		return errors.New("internet source resolves to a private or reserved address")
	}
	return nil
}

func NewClient(policy Policy) *http.Client {
	return client(policy, net.DefaultResolver, (&net.Dialer{Timeout: 20 * time.Second, KeepAlive: 30 * time.Second}).DialContext)
}

func client(policy Policy, resolver Resolver, dial func(context.Context, string, string) (net.Conn, error)) *http.Client {
	transport := &http.Transport{
		Proxy: nil, ForceAttemptHTTP2: true, MaxIdleConns: 16, MaxIdleConnsPerHost: 4, IdleConnTimeout: 90 * time.Second, TLSHandshakeTimeout: 15 * time.Second, ResponseHeaderTimeout: 45 * time.Second, ExpectContinueTimeout: time.Second,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
			defer cancel()
			host, port, err := net.SplitHostPort(address)
			if err != nil {
				return nil, err
			}
			if port != "443" || !policy.allows(host) {
				return nil, errors.New("blocked internet destination")
			}
			ips, err := resolver.LookupNetIP(ctx, "ip", host)
			if err != nil {
				return nil, errors.New("source hostname could not be resolved")
			}
			if len(ips) == 0 {
				return nil, errors.New("source hostname has no usable addresses")
			}
			for _, ip := range ips {
				if !PublicAddress(ip) {
					return nil, errors.New("source hostname includes a private or reserved address")
				}
			}
			sort.SliceStable(ips, func(i, j int) bool { return ips[i].Is4() && !ips[j].Is4() })
			var last error
			for _, ip := range ips {
				attempt, stop := context.WithTimeout(ctx, 4*time.Second)
				connection, err := dial(attempt, network, net.JoinHostPort(ip.String(), port))
				stop()
				if err == nil {
					return connection, nil
				}
				last = err
			}
			return nil, fmt.Errorf("source connection failed: %w", last)
		},
	}
	return &http.Client{Transport: checkedTransport{policy: policy, next: transport}, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("too many download redirects")
		}
		if err := policy.ValidateURL(req.URL); err != nil {
			return err
		}
		if len(via) > 0 && !strings.EqualFold(req.URL.Host, via[len(via)-1].URL.Host) {
			req.Header.Del("Authorization")
			req.Header.Del("Cookie")
			req.Header.Del("Proxy-Authorization")
		}
		return nil
	}}
}

type checkedTransport struct {
	policy Policy
	next   http.RoundTripper
}

func (t checkedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := t.policy.ValidateURL(req.URL); err != nil {
		return nil, err
	}
	return t.next.RoundTrip(req)
}
