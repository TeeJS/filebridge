package netguard

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"testing"
)

type fixedResolver []netip.Addr

func (r fixedResolver) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	return r, nil
}
func TestPrivateAndEmbeddedTargetsAreRejected(t *testing.T) {
	for _, address := range []string{"127.0.0.1", "10.2.3.4", "192.168.1.25", "169.254.169.254", "100.100.100.100", "0.0.0.1", "::1", "fc00::1", "fe80::1", "::ffff:127.0.0.1", "64:ff9b::a00:1", "2002:c0a8:101::1", "198.51.100.1"} {
		if PublicAddress(netip.MustParseAddr(address)) {
			t.Fatalf("accepted %s", address)
		}
	}
	for _, address := range []string{"8.8.8.8", "1.1.1.1", "2606:4700:4700::1111"} {
		if !PublicAddress(netip.MustParseAddr(address)) {
			t.Fatalf("rejected public %s", address)
		}
	}
}
func TestDNSIsPinnedAndMixedPrivateAnswerNeverDials(t *testing.T) {
	for _, private := range []bool{false, true} {
		ips := fixedResolver{netip.MustParseAddr("8.8.8.8")}
		if private {
			ips = append(ips, netip.MustParseAddr("127.0.0.1"))
		}
		var target string
		c := client(Policy{Hosts: []string{"source.example"}}, ips, func(_ context.Context, _ string, address string) (net.Conn, error) {
			target = address
			return nil, errors.New("fixture has no network")
		})
		u, _ := url.Parse("https://source.example/archive.zip")
		req, _ := http.NewRequest("GET", u.String(), nil)
		_, _ = c.Do(req)
		if private && target != "" {
			t.Fatal("private DNS answer reached dialer")
		}
		if !private && target != "8.8.8.8:443" {
			t.Fatalf("hostname was not pinned: %s", target)
		}
	}
}
func TestRedirectCannotLeakBearerOrEscapeHosts(t *testing.T) {
	c := NewClient(Policy{Hosts: []string{"source.example", "cdn.example"}})
	via, _ := http.NewRequest("GET", "https://source.example/file", nil)
	next, _ := http.NewRequest("GET", "https://cdn.example/file", nil)
	next.Header.Set("Authorization", "Bearer fixture-secret")
	next.Header.Set("Cookie", "session=fixture")
	if err := c.CheckRedirect(next, []*http.Request{via}); err != nil {
		t.Fatal(err)
	}
	if next.Header.Get("Authorization") != "" || next.Header.Get("Cookie") != "" {
		t.Fatal("credential forwarded to another origin")
	}
	bad, _ := http.NewRequest("GET", "https://localhost/file", nil)
	if c.CheckRedirect(bad, []*http.Request{via}) == nil {
		t.Fatal("redirect escaped host policy")
	}
}
