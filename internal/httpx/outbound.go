package httpx

import (
	"fmt"
	"net"
	"net/http"
	"syscall"
	"time"
)

// awsIMDSv6 is the IPv6 address of the AWS instance metadata service.
var awsIMDSv6 = net.ParseIP("fd00:ec2::254")

// OutboundDialer dials the addresses that people configure: proxy remotes, Nexus, identity
// providers, IP list sources. It refuses, after DNS, the addresses that no such server has and
// that cloud metadata services answer on (link-local 169.254.0.0/16 and fe80::/10, AWS's
// fd00:ec2::254), and the unspecified and multicast ones. Checking the address at dial time also
// covers a redirect and a DNS answer that change after the address was checked.
func OutboundDialer(timeout, keepAlive time.Duration) *net.Dialer {
	return &net.Dialer{Timeout: timeout, KeepAlive: keepAlive, Control: refuseMetadata}
}

func refuseMetadata(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return nil
	}
	if ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast() || ip.Equal(awsIMDSv6) {
		return fmt.Errorf("%s is a link-local or metadata address, which a remote never has", ip)
	}
	return nil
}

// OutboundTransport is http.DefaultTransport with OutboundDialer.
func OutboundTransport() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DialContext = OutboundDialer(30*time.Second, 30*time.Second).DialContext
	return t
}
