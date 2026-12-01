package media

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"strings"
	"time"
)

const (
	// MaxImageBytes is the largest image the host will download or upload.
	MaxImageBytes = 20 << 20
	mediaTimeout  = 45 * time.Second
)

var mediaClient = newSafeHTTPClient()

// Fetch downloads an image from WeChat's CDN. It rejects private, loopback,
// link-local and metadata destinations so a crafted quoted message cannot turn
// the host into an SSRF proxy.
func Fetch(ctx context.Context, rawURL string) ([]byte, string, error) {
	parsed, err := ValidateURL(rawURL)
	if err != nil {
		return nil, "", err
	}
	if parsed.Scheme == "http" || parsed.Scheme == "https" {
		// Validate the literal host early for clear errors; the transport
		// repeats the check against every resolved address.
		if ip := net.ParseIP(parsed.Hostname()); ip != nil && !publicIP(ip) {
			return nil, "", errors.New("media URL points to a non-public address")
		}
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		return nil, "", err
	}
	request.Header.Set("Accept", "image/*,*/*;q=0.8")
	response, err := mediaClient.Do(request)
	if err != nil {
		return nil, "", fmt.Errorf("download image: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4<<10))
		return nil, "", fmt.Errorf("image download returned HTTP %d", response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, MaxImageBytes+1))
	if err != nil {
		return nil, "", fmt.Errorf("read image: %w", err)
	}
	if len(body) > MaxImageBytes {
		return nil, "", errors.New("image is too large")
	}
	if len(body) == 0 {
		return nil, "", errors.New("image is empty")
	}
	contentType, _, _ := mime.ParseMediaType(response.Header.Get("Content-Type"))
	detected := http.DetectContentType(body)
	if strings.HasPrefix(contentType, "image/") {
		return body, contentType, nil
	}
	if strings.HasPrefix(detected, "image/") {
		return body, detected, nil
	}
	return nil, "", errors.New("downloaded content is not an image")
}

func newSafeHTTPClient() *http.Client {
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	transport := &http.Transport{
		Proxy:                 nil,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          8,
		IdleConnTimeout:       30 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 20 * time.Second,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(address)
			if err != nil {
				return nil, err
			}
			addresses, err := net.DefaultResolver.LookupIPAddr(ctx, host)
			if err != nil {
				return nil, err
			}
			for _, address := range addresses {
				if !publicIP(address.IP) {
					return nil, fmt.Errorf("refusing to connect to non-public address %s", address.IP)
				}
			}
			lastErr := errors.New("no public address")
			for _, address := range addresses {
				connection, dialErr := dialer.DialContext(ctx, network, net.JoinHostPort(address.IP.String(), port))
				if dialErr == nil {
					return connection, nil
				}
				lastErr = dialErr
			}
			return nil, lastErr
		},
	}
	return &http.Client{
		Transport: transport,
		Timeout:   mediaTimeout,
		CheckRedirect: func(request *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return errors.New("too many image redirects")
			}
			if _, err := ValidateURL(request.URL.String()); err != nil {
				return err
			}
			return nil
		},
	}
}

func publicIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	// Carrier-grade NAT and documentation ranges are not useful CDN targets.
	if ip4 := ip.To4(); ip4 != nil {
		if ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127 {
			return false
		}
	}
	return true
}
