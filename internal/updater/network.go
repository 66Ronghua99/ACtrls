package updater

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// NetworkMode selects how the updater connects to release endpoints.
type NetworkMode string

const (
	NetworkModeDirect NetworkMode = "direct"
	NetworkModeProxy  NetworkMode = "proxy"
	NetworkModeMirror NetworkMode = "mirror"
)

const (
	maxNoProxyLength      = 2048
	defaultDialTimeout    = 15 * time.Second
	defaultRespHdrTimeout = 30 * time.Second
)

// NetworkConfig configures optional network acceleration (proxy or HTTPS mirror)
// shared by Hub and Agent Server.
type NetworkConfig struct {
	Mode            NetworkMode `json:"mode" yaml:"mode,omitempty"`
	ProxyURL        string      `json:"proxy_url,omitempty" yaml:"proxy_url,omitempty"`
	MirrorURL       string      `json:"mirror_url,omitempty" yaml:"mirror_url,omitempty"`
	NoProxy         string      `json:"no_proxy,omitempty" yaml:"no_proxy,omitempty"`
	ApplyToRuntimes bool        `json:"apply_to_runtimes,omitempty" yaml:"apply_to_runtimes,omitempty"`
}

var (
	thisNetworkV4Prefix = netip.MustParsePrefix("0.0.0.0/8")
	cgnatPrefix         = netip.MustParsePrefix("100.64.0.0/10")
	ietfProtoPrefix     = netip.MustParsePrefix("192.0.0.0/24")
	benchmarkPrefix     = netip.MustParsePrefix("198.18.0.0/15")
	reservedV4Prefix    = netip.MustParsePrefix("240.0.0.0/4")
)

// permanentDownloadError wraps non-retryable security or validation errors
// (such as SSRF blocks, proxy-only dial refusals, or blocked redirects).
type permanentDownloadError struct {
	err error
}

func (e *permanentDownloadError) Error() string {
	return e.err.Error()
}

func (e *permanentDownloadError) Unwrap() error {
	return e.err
}

// NormalizeNetworkConfig trims whitespace, defaults empty Mode to NetworkModeDirect,
// and strips trailing slashes from MirrorURL.
func NormalizeNetworkConfig(cfg NetworkConfig) NetworkConfig {
	mode := NetworkMode(strings.TrimSpace(string(cfg.Mode)))
	if mode == "" {
		mode = NetworkModeDirect
	}
	return NetworkConfig{
		Mode:            mode,
		ProxyURL:        strings.TrimSpace(cfg.ProxyURL),
		MirrorURL:       strings.TrimRight(strings.TrimSpace(cfg.MirrorURL), "/"),
		NoProxy:         strings.TrimSpace(cfg.NoProxy),
		ApplyToRuntimes: cfg.ApplyToRuntimes,
	}
}

func hasControlChars(s string) bool {
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b == '\r' || b == '\n' || b == '\x00' || (b < 0x20 && b != '\t') || b == 0x7f {
			return true
		}
	}
	return false
}

func validatePortIfPresent(u *url.URL, fieldName string) error {
	if strings.HasSuffix(u.Host, ":") {
		return fmt.Errorf("%s has empty port", fieldName)
	}
	portStr := u.Port()
	if portStr == "" {
		return nil
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return fmt.Errorf("%s port %q must be between 1 and 65535", fieldName, portStr)
	}
	return nil
}

func parseAndValidateProxyURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		// Never embed raw proxy URL (may contain credentials) in error output.
		var uErr *url.Error
		if errors.As(err, &uErr) && uErr.Err != nil {
			return nil, fmt.Errorf("invalid proxy_url: %v", uErr.Err)
		}
		return nil, fmt.Errorf("invalid proxy_url")
	}
	if u.Opaque != "" {
		return nil, fmt.Errorf("proxy_url must use standard authority format")
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https", "socks5", "socks5h":
	default:
		return nil, fmt.Errorf("unsupported proxy_url scheme %q (must be http, https, socks5, or socks5h)", u.Scheme)
	}
	if u.Host == "" || strings.TrimSpace(u.Hostname()) == "" {
		return nil, fmt.Errorf("proxy_url must have a non-empty hostname")
	}
	if u.RawQuery != "" || u.ForceQuery {
		return nil, fmt.Errorf("proxy_url must not contain a query string")
	}
	if u.Fragment != "" || u.RawFragment != "" {
		return nil, fmt.Errorf("proxy_url must not contain a fragment")
	}
	if err := validatePortIfPresent(u, "proxy_url"); err != nil {
		return nil, err
	}
	return u, nil
}

func parseAndValidateMirrorURL(raw string, allowInsecureTestHTTP bool) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid mirror_url: %w", err)
	}
	if u.Opaque != "" {
		return nil, fmt.Errorf("mirror_url must use standard authority format")
	}
	scheme := strings.ToLower(u.Scheme)
	if allowInsecureTestHTTP {
		if scheme != "https" && scheme != "http" {
			return nil, fmt.Errorf("mirror_url scheme %q must be https or http", u.Scheme)
		}
	} else if scheme != "https" {
		return nil, fmt.Errorf("mirror_url scheme %q must be https", u.Scheme)
	}
	if u.User != nil {
		return nil, fmt.Errorf("mirror_url must not contain userinfo")
	}
	if u.RawQuery != "" || u.ForceQuery {
		return nil, fmt.Errorf("mirror_url must not contain a query string")
	}
	if u.Fragment != "" || u.RawFragment != "" {
		return nil, fmt.Errorf("mirror_url must not contain a fragment")
	}
	if hasPathTraversalSegment(u.Path) || hasPathTraversalSegment(u.RawPath) {
		return nil, fmt.Errorf("mirror_url must not contain path traversal segments")
	}
	host := normalizeHost(u.Hostname())
	if u.Host == "" || host == "" {
		return nil, fmt.Errorf("mirror_url must have a non-empty hostname")
	}
	if err := validatePortIfPresent(u, "mirror_url"); err != nil {
		return nil, err
	}
	if !allowInsecureTestHTTP {
		if addr, err := netip.ParseAddr(host); err == nil {
			if isBlockedAddr(addr) {
				return nil, fmt.Errorf("mirror_url host %q is a non-public IP address", host)
			}
		} else if ip := net.ParseIP(host); ip != nil && isBlockedIP(ip) {
			return nil, fmt.Errorf("mirror_url host %q is a non-public IP address", host)
		}
	}
	return u, nil
}

// ValidateNetworkConfig validates a NetworkConfig for structural integrity and
// SSRF/injection safety.
func ValidateNetworkConfig(cfg NetworkConfig, allowInsecureTestHTTP bool) error {
	if hasControlChars(string(cfg.Mode)) {
		return fmt.Errorf("network mode contains control characters")
	}
	if hasControlChars(cfg.ProxyURL) {
		return fmt.Errorf("proxy_url contains control characters")
	}
	if hasControlChars(cfg.MirrorURL) {
		return fmt.Errorf("mirror_url contains control characters")
	}
	if hasControlChars(cfg.NoProxy) {
		return fmt.Errorf("no_proxy contains control characters")
	}
	if len(cfg.NoProxy) > maxNoProxyLength {
		return fmt.Errorf("no_proxy exceeds maximum length of %d characters", maxNoProxyLength)
	}

	mode := NetworkMode(strings.TrimSpace(string(cfg.Mode)))
	switch mode {
	case "", NetworkModeDirect, NetworkModeProxy, NetworkModeMirror:
	default:
		return fmt.Errorf("invalid network mode %q", cfg.Mode)
	}

	proxyRaw := strings.TrimSpace(cfg.ProxyURL)
	if mode == NetworkModeProxy && proxyRaw == "" {
		return fmt.Errorf("proxy_url is required when mode is %q", NetworkModeProxy)
	}
	if proxyRaw != "" {
		if _, err := parseAndValidateProxyURL(proxyRaw); err != nil {
			return err
		}
	}

	mirrorRaw := strings.TrimSpace(cfg.MirrorURL)
	if mode == NetworkModeMirror && mirrorRaw == "" {
		return fmt.Errorf("mirror_url is required when mode is %q", NetworkModeMirror)
	}
	if mirrorRaw != "" {
		if _, err := parseAndValidateMirrorURL(mirrorRaw, allowInsecureTestHTTP); err != nil {
			return err
		}
	}

	return nil
}

// RedactProxyURL masks any credentials in a proxy URL without percent-encoding "***".
// It returns (masked, hasCredentials).
func RedactProxyURL(raw string) (masked string, hasCredentials bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		// Fall back to safe authority masking if the malformed URL contains '@'.
		if idx := strings.Index(trimmed, "://"); idx >= 0 {
			rest := trimmed[idx+3:]
			end := len(rest)
			for _, sep := range []string{"/", "?", "#"} {
				if p := strings.Index(rest, sep); p >= 0 && p < end {
					end = p
				}
			}
			authority := rest[:end]
			if at := strings.LastIndex(authority, "@"); at >= 0 {
				return trimmed[:idx+3] + "***@" + rest[at+1:], true
			}
		}
		if strings.Contains(trimmed, "@") {
			return "***", true
		}
		return trimmed, false
	}
	if u.User == nil {
		return trimmed, false
	}

	maskedUser := maskedUserInfoString(u.User)
	uNoUser := *u
	uNoUser.User = nil
	rendered := uNoUser.String()
	prefix := uNoUser.Scheme + "://"
	if uNoUser.Scheme != "" && strings.HasPrefix(rendered, prefix) {
		return prefix + maskedUser + "@" + strings.TrimPrefix(rendered, prefix), true
	}
	if strings.HasPrefix(rendered, "//") {
		return "//" + maskedUser + "@" + strings.TrimPrefix(rendered, "//"), true
	}
	return maskedUser + "@" + rendered, true
}

func maskedUserInfoString(user *url.Userinfo) string {
	if user == nil {
		return ""
	}
	username := user.Username()
	_, hasPass := user.Password()
	if hasPass {
		if username == "" {
			return ":***"
		}
		return url.User(username).String() + ":***"
	}
	return "***"
}

// sanitizeProxyError redacts any proxy credentials that might appear in an error string.
func sanitizeProxyError(err error, proxyRaw string) error {
	if err == nil {
		return nil
	}
	proxyTrimmed := strings.TrimSpace(proxyRaw)
	if proxyTrimmed == "" {
		return err
	}
	masked, hasCreds := RedactProxyURL(proxyTrimmed)
	if !hasCreds {
		return err
	}

	msg := err.Error()
	replaced := strings.ReplaceAll(msg, proxyTrimmed, masked)
	if u, parseErr := url.Parse(proxyTrimmed); parseErr == nil && u.User != nil {
		maskedUser := maskedUserInfoString(u.User)
		replaced = strings.ReplaceAll(replaced, u.String(), masked)
		replaced = strings.ReplaceAll(replaced, u.Redacted(), masked)
		if rawUser := u.User.String(); rawUser != "" {
			replaced = strings.ReplaceAll(replaced, rawUser+"@", maskedUser+"@")
		}
		if username := u.User.Username(); username != "" {
			if pass, hasPass := u.User.Password(); hasPass {
				replaced = strings.ReplaceAll(replaced, username+":"+pass+"@", maskedUser+"@")
			} else {
				replaced = strings.ReplaceAll(replaced, username+"@", maskedUser+"@")
			}
		}
	}
	if replaced == msg {
		return err
	}
	return errors.New(replaced)
}

// RewriteMirrorURL validates mirrorBase and targetURL (no control chars, userinfo,
// or path traversal) and returns "<mirrorBase>/<targetURL>" with trailing slashes
// stripped from mirrorBase. Callers enforcing production HTTPS/IP policy must
// validate mirrorBase via ValidateNetworkConfig(..., allowInsecureTestHTTP) first.
func RewriteMirrorURL(mirrorBase, targetURL string) (string, error) {
	if hasControlChars(mirrorBase) {
		return "", fmt.Errorf("mirror_url contains control characters")
	}
	if hasControlChars(targetURL) {
		return "", fmt.Errorf("target URL contains control characters")
	}
	base := strings.TrimSpace(mirrorBase)
	target := strings.TrimSpace(targetURL)
	if base == "" {
		return "", fmt.Errorf("mirror_url is required")
	}
	if target == "" {
		return "", fmt.Errorf("target URL is required")
	}

	baseURL, err := parseAndValidateMirrorURL(base, true)
	if err != nil {
		return "", err
	}
	_ = baseURL

	targetParsed, err := url.Parse(target)
	if err != nil {
		return "", fmt.Errorf("invalid target URL: %w", err)
	}
	if targetParsed.Opaque != "" {
		return "", fmt.Errorf("target URL must use standard authority format")
	}
	tScheme := strings.ToLower(targetParsed.Scheme)
	if tScheme != "https" && tScheme != "http" {
		return "", fmt.Errorf("target URL scheme %q must be https or http", targetParsed.Scheme)
	}
	if targetParsed.Host == "" || strings.TrimSpace(targetParsed.Hostname()) == "" {
		return "", fmt.Errorf("target URL must have a non-empty host")
	}
	if targetParsed.User != nil {
		return "", fmt.Errorf("target URL must not contain userinfo")
	}
	if targetParsed.Fragment != "" || targetParsed.RawFragment != "" {
		return "", fmt.Errorf("target URL must not contain a fragment")
	}
	if hasPathTraversalSegment(targetParsed.Path) || hasPathTraversalSegment(targetParsed.RawPath) {
		return "", fmt.Errorf("target URL must not contain path traversal segments")
	}

	return strings.TrimRight(base, "/") + "/" + target, nil
}

// MirrorHost returns the normalized lowercase hostname (without trailing dot)
// of mirrorBase, or "" if mirrorBase is invalid.
func MirrorHost(mirrorBase string) string {
	if hasControlChars(mirrorBase) {
		return ""
	}
	trimmed := strings.TrimSpace(mirrorBase)
	if trimmed == "" {
		return ""
	}
	u, err := parseAndValidateMirrorURL(trimmed, true)
	if err != nil {
		return ""
	}
	return normalizeHost(u.Hostname())
}

func isBlockedAddr(addr netip.Addr) bool {
	if !addr.IsValid() {
		return true
	}
	if addr.Zone() != "" {
		return true
	}
	addr = addr.Unmap()
	if addr.IsLoopback() ||
		addr.IsPrivate() ||
		addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() ||
		addr.IsMulticast() ||
		addr.IsUnspecified() {
		return true
	}
	if addr.Is4() {
		if thisNetworkV4Prefix.Contains(addr) ||
			cgnatPrefix.Contains(addr) ||
			ietfProtoPrefix.Contains(addr) ||
			benchmarkPrefix.Contains(addr) ||
			reservedV4Prefix.Contains(addr) {
			return true
		}
	}
	return false
}

func isBlockedIP(ip net.IP) bool {
	if len(ip) == 0 {
		return true
	}
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return true
	}
	return isBlockedAddr(addr)
}

func newSafePublicDialContext(dialTimeout time.Duration) func(ctx context.Context, network, address string) (net.Conn, error) {
	if dialTimeout <= 0 {
		dialTimeout = defaultDialTimeout
	}
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, &permanentDownloadError{err: fmt.Errorf("invalid dial address %q: %w", address, err)}
		}

		var ips []net.IP
		if addr, parseErr := netip.ParseAddr(host); parseErr == nil {
			if isBlockedAddr(addr) {
				return nil, &permanentDownloadError{err: fmt.Errorf("refusing connection to non-public IP %s for host %q", addr.String(), host)}
			}
			ips = []net.IP{net.IP(addr.AsSlice())}
		} else if parsed := net.ParseIP(host); parsed != nil {
			ips = []net.IP{parsed}
		} else {
			resolved, err := net.DefaultResolver.LookupIPAddr(ctx, host)
			if err != nil {
				return nil, fmt.Errorf("resolve host %q: %w", host, err)
			}
			if len(resolved) == 0 {
				return nil, fmt.Errorf("no IP addresses resolved for %q", host)
			}
			ips = make([]net.IP, 0, len(resolved))
			for _, r := range resolved {
				if r.Zone != "" {
					return nil, &permanentDownloadError{err: fmt.Errorf("refusing connection to scoped non-public IP %s%%%s for host %q", r.IP.String(), r.Zone, host)}
				}
				ips = append(ips, r.IP)
			}
		}

		// Reject the entire connection if any resolved IP is non-public (SSRF / DNS rebinding defense).
		for _, ip := range ips {
			if isBlockedIP(ip) {
				return nil, &permanentDownloadError{err: fmt.Errorf("refusing connection to non-public IP %s for host %q", ip.String(), host)}
			}
		}

		dialer := &net.Dialer{
			Timeout:   dialTimeout,
			KeepAlive: 30 * time.Second,
		}
		var lastErr error
		for _, ip := range ips {
			conn, dialErr := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
			if dialErr == nil {
				return conn, nil
			}
			lastErr = dialErr
		}
		return nil, lastErr
	}
}

// SafePublicDialContext is an SSRF-safe dialer that blocks loopback, private,
// link-local, multicast, unspecified, 0.0.0.0/8, CGNAT, IETF protocol,
// benchmark, and reserved IP ranges.
func SafePublicDialContext(ctx context.Context, network, address string) (net.Conn, error) {
	return newSafePublicDialContext(defaultDialTimeout)(ctx, network, address)
}

func safePublicDialContext(ctx context.Context, network, address string) (net.Conn, error) {
	return SafePublicDialContext(ctx, network, address)
}

func defaultProxyPort(scheme string) string {
	switch strings.ToLower(scheme) {
	case "http":
		return "80"
	case "https":
		return "443"
	case "socks5", "socks5h":
		return "1080"
	default:
		return ""
	}
}

func canonicalDialHost(host string) string {
	h := normalizeHost(host)
	if addr, err := netip.ParseAddr(h); err == nil {
		return addr.String()
	}
	return h
}

func proxyOnlyDialContext(proxyURL *url.URL, dialTimeout time.Duration) func(ctx context.Context, network, address string) (net.Conn, error) {
	if dialTimeout <= 0 {
		dialTimeout = defaultDialTimeout
	}
	expectedHost := canonicalDialHost(proxyURL.Hostname())
	expectedPort := proxyURL.Port()
	if expectedPort == "" {
		expectedPort = defaultProxyPort(proxyURL.Scheme)
	}
	allowedAddr := net.JoinHostPort(expectedHost, expectedPort)

	return func(ctx context.Context, network, address string) (net.Conn, error) {
		switch network {
		case "tcp", "tcp4", "tcp6":
		default:
			return nil, &permanentDownloadError{err: fmt.Errorf("refusing unsupported proxy dial network %q", network)}
		}
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, &permanentDownloadError{err: fmt.Errorf("invalid dial address %q: %w", address, err)}
		}
		if canonicalDialHost(host) != expectedHost || port != expectedPort {
			return nil, &permanentDownloadError{err: fmt.Errorf("refusing direct dial to %s: only configured proxy %s is allowed", address, allowedAddr)}
		}
		dialer := &net.Dialer{
			Timeout:   dialTimeout,
			KeepAlive: 30 * time.Second,
		}
		return dialer.DialContext(ctx, network, allowedAddr)
	}
}

// NewHTTPTransport builds a hardened *http.Transport configured according to cfg.
func NewHTTPTransport(cfg NetworkConfig, allowInsecureTestHTTP bool, dialTimeout, responseHeaderTimeout time.Duration) (*http.Transport, error) {
	if err := ValidateNetworkConfig(cfg, allowInsecureTestHTTP); err != nil {
		return nil, err
	}
	norm := NormalizeNetworkConfig(cfg)
	if dialTimeout <= 0 {
		dialTimeout = defaultDialTimeout
	}
	if responseHeaderTimeout <= 0 {
		responseHeaderTimeout = defaultRespHdrTimeout
	}

	tr := &http.Transport{
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          4,
		MaxIdleConnsPerHost:   4,
		IdleConnTimeout:       30 * time.Second,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: responseHeaderTimeout,
		TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS12,
		},
	}

	switch norm.Mode {
	case NetworkModeDirect, NetworkModeMirror:
		tr.Proxy = nil
		tr.DialContext = newSafePublicDialContext(dialTimeout)
	case NetworkModeProxy:
		parsedProxy, err := parseAndValidateProxyURL(norm.ProxyURL)
		if err != nil {
			return nil, err
		}
		tr.Proxy = http.ProxyURL(parsedProxy)
		tr.DialContext = proxyOnlyDialContext(parsedProxy, dialTimeout)
	default:
		return nil, fmt.Errorf("invalid network mode %q", norm.Mode)
	}

	return tr, nil
}
