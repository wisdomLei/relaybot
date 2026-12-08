package scriptplugin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/wisdomLei/relaybot/internal/hostlimits"
)

// fetchRequest is the ctx.http.fetch argument.
type fetchRequest struct {
	URL       string            `json:"url"`
	Method    string            `json:"method"`
	Headers   map[string]string `json:"headers"`
	Body      string            `json:"body"`
	TimeoutMs int               `json:"timeoutMs"`
}

// fetchResponse is the object returned to the script.
type fetchResponse struct {
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers"`
	Body    string            `json:"body"`
}

// NetworkPolicy is the manifest allowlist. Matching is exact on the hostname;
// a port in the rule narrows the match, a rule without a port allows any port.
type NetworkPolicy struct {
	rules []hostRule
}

type hostRule struct {
	host string
	port string
}

// ParseNetworkPolicy validates and normalises the manifest allowlist.
func ParseNetworkPolicy(hosts []string) (NetworkPolicy, error) {
	policy := NetworkPolicy{rules: make([]hostRule, 0, len(hosts))}
	for _, raw := range hosts {
		rule, err := parseHostRule(raw)
		if err != nil {
			return NetworkPolicy{}, err
		}
		policy.rules = append(policy.rules, rule)
	}
	return policy, nil
}

func parseHostRule(raw string) (hostRule, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 255 {
		return hostRule{}, fmt.Errorf("script network: invalid host %q", raw)
	}
	if strings.ContainsAny(raw, `/\@?#*`) {
		return hostRule{}, fmt.Errorf("script network: invalid host %q", raw)
	}
	if ip := net.ParseIP(raw); ip != nil {
		return hostRule{host: strings.ToLower(raw)}, nil
	}
	host, port, err := net.SplitHostPort(raw)
	if err == nil {
		if host == "" {
			return hostRule{}, fmt.Errorf("script network: invalid host %q", raw)
		}
		number, err := strconv.Atoi(port)
		if err != nil || number < 1 || number > 65535 {
			return hostRule{}, fmt.Errorf("script network: invalid port in %q", raw)
		}
		return hostRule{host: normaliseHost(host), port: strconv.Itoa(number)}, nil
	}
	if strings.Contains(raw, ":") {
		return hostRule{}, fmt.Errorf("script network: invalid host %q", raw)
	}
	return hostRule{host: normaliseHost(raw)}, nil
}

func normaliseHost(host string) string {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if ip := net.ParseIP(host); ip != nil {
		return ip.String()
	}
	return host
}

// Allows reports whether a URL host and effective port match a manifest rule.
func (p NetworkPolicy) Allows(host, port string) bool {
	host = normaliseHost(host)
	if host == "" {
		return false
	}
	for _, rule := range p.rules {
		if rule.host != host {
			continue
		}
		if rule.port == "" || rule.port == port {
			return true
		}
	}
	return false
}

// explicitPrivateHost reports whether the allowlist names this exact address
// literally. A hostname that merely resolves to a private address is not
// enough: that would let DNS rebinding reach the local network.
func (p NetworkPolicy) explicitPrivateHost(host string) bool {
	host = normaliseHost(host)
	if host == "localhost" {
		return p.Allows(host, "")
	}
	if ip := net.ParseIP(host); ip != nil {
		for _, rule := range p.rules {
			if rule.host == ip.String() {
				return true
			}
		}
	}
	return false
}

func (p NetworkPolicy) validateURL(raw string) (*url.URL, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Host == "" {
		return nil, invalidArgs("script network: invalid URL %q", raw)
	}
	host := parsed.Hostname()
	if host == "" || parsed.User != nil {
		return nil, invalidArgs("script network: invalid URL %q", raw)
	}
	port := parsed.Port()
	if port == "" {
		switch parsed.Scheme {
		case "https":
			port = "443"
		case "http":
			port = "80"
		default:
			return nil, withCode(ScriptNetworkBlocked, errors.New("script network: URL must use https"))
		}
	}
	if !p.Allows(host, port) {
		return nil, withCode(ScriptNetworkBlocked,
			fmt.Errorf("script network: host %q is not in the manifest allowlist", host))
	}
	switch parsed.Scheme {
	case "https":
	case "http":
		if !isLoopbackHost(host) {
			return nil, withCode(ScriptNetworkBlocked,
				errors.New("script network: URL must use https unless it targets loopback"))
		}
	default:
		return nil, withCode(ScriptNetworkBlocked, errors.New("script network: URL must use https"))
	}
	if err := p.checkAddresses(host); err != nil {
		return nil, err
	}
	return parsed, nil
}

func (p NetworkPolicy) checkAddresses(host string) error {
	if ip := net.ParseIP(host); ip != nil {
		if blockedIP(ip) && !p.explicitPrivateHost(host) {
			return withCode(ScriptNetworkBlocked,
				fmt.Errorf("script network: address %s is private", ip))
		}
		return nil
	}
	if isLoopbackHost(host) {
		if !p.explicitPrivateHost(host) {
			return withCode(ScriptNetworkBlocked,
				fmt.Errorf("script network: host %q is loopback", host))
		}
		return nil
	}
	addresses, err := net.LookupIP(host)
	if err != nil {
		return fmt.Errorf("script network: resolve %q: %w", host, err)
	}
	for _, ip := range addresses {
		if blockedIP(ip) && !p.explicitPrivateHost(host) {
			return withCode(ScriptNetworkBlocked,
				fmt.Errorf("script network: host %q resolves to a private address", host))
		}
	}
	return nil
}

func blockedIP(ip net.IP) bool {
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast()
}

func isLoopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// fetch performs one policy-checked request. Redirects are checked with the
// same policy, so a public URL cannot bounce the script into the local network.
func (p NetworkPolicy) fetch(ctx context.Context, client *http.Client, request fetchRequest,
	maxBody int) (fetchResponse, error) {
	if maxBody <= 0 {
		maxBody = defaultResponseBytes
	}
	parsed, err := p.validateURL(request.URL)
	if err != nil {
		return fetchResponse{}, err
	}
	method := strings.TrimSpace(request.Method)
	if method == "" {
		method = http.MethodGet
	}
	body := request.Body
	if len(body) > maxBody {
		return fetchResponse{}, withCode(ScriptQuotaExceeded,
			fmt.Errorf("script network: request body exceeds %d bytes", maxBody))
	}
	timeout := defaultTimeout
	if request.TimeoutMs > 0 {
		timeout = time.Duration(request.TimeoutMs) * time.Millisecond
		if timeout < minTimeout {
			timeout = minTimeout
		}
		if timeout > maxRequestTimeout {
			timeout = maxRequestTimeout
		}
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	httpRequest, err := http.NewRequestWithContext(callCtx, method, parsed.String(), strings.NewReader(body))
	if err != nil {
		return fetchResponse{}, fmt.Errorf("script network: build request: %w", err)
	}
	for key, value := range request.Headers {
		if strings.TrimSpace(key) == "" || len(value) > hostlimits.HTTPHeaderValueMaxBytes {
			continue
		}
		httpRequest.Header.Set(key, value)
	}
	redirects := 0
	base := *client
	base.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		redirects++
		if redirects > hostlimits.HTTPMaxRedirects {
			return withCode(ScriptNetworkBlocked, errors.New("script network: too many redirects"))
		}
		_, err := p.validateURL(next.URL.String())
		return err
	}
	response, err := base.Do(httpRequest)
	if err != nil {
		return fetchResponse{}, err
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, int64(maxBody)+1))
	if err != nil {
		return fetchResponse{}, fmt.Errorf("script network: read response: %w", err)
	}
	if len(data) > maxBody {
		return fetchResponse{}, withCode(ScriptQuotaExceeded,
			fmt.Errorf("script network: response exceeds %d bytes", maxBody))
	}
	headers := make(map[string]string, len(response.Header))
	for key, values := range response.Header {
		if len(values) > 0 {
			headers[key] = values[0]
		}
	}
	return fetchResponse{Status: response.StatusCode, Headers: headers, Body: string(data)}, nil
}
