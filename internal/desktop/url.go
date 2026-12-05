package desktop

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"
)

// PanelURL builds the browser base URL for an explicit or resolved listen
// address. Wildcard bind addresses are rewritten to loopback so the browser
// can reach the panel.
func PanelURL(listen string) (string, error) {
	listen = strings.TrimSpace(listen)
	if IsAutoListen(listen) {
		return "", errors.New("listen is auto; the actual port is not known yet")
	}
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return "", fmt.Errorf("listen %q must be host:port: %w", listen, err)
	}
	if port == "" {
		return "", fmt.Errorf("listen %q is missing a port", listen)
	}
	host = strings.Trim(host, "[]")
	switch {
	case host == "" || host == "0.0.0.0" || host == "::":
		host = "127.0.0.1"
	case strings.EqualFold(host, "localhost"):
		host = "localhost"
	}
	return "http://" + net.JoinHostPort(host, port), nil
}

// SetupURL reads the first-run setup token and builds the tokenised setup URL
// on the host's resolved listen address.
func SetupURL(layout Layout, runtimeListen string) (string, error) {
	base, err := PanelURL(runtimeListen)
	if err != nil {
		return "", err
	}
	token, err := ReadSetupToken(layout.SetupTokenPath)
	if err != nil {
		return "", err
	}
	return base + "/setup?token=" + url.QueryEscape(token), nil
}

// ReadSetupToken reads <data>/setup-token.txt, trimming surrounding
// whitespace.
func ReadSetupToken(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read setup token %s: %w", path, err)
	}
	token := strings.TrimSpace(string(raw))
	if token == "" {
		return "", fmt.Errorf("setup token %s is empty", path)
	}
	return token, nil
}

// StartURL chooses the URL the shell should open after the host is healthy.
// When setup is required and the token file exists, the tokenised /setup URL is
// returned; otherwise the panel root is returned.
func StartURL(layout Layout, runtime Runtime) (string, error) {
	base, err := PanelURL(runtime.Listen)
	if err != nil {
		return "", err
	}
	if !runtime.SetupRequired {
		return base + "/", nil
	}
	token, err := ReadSetupToken(layout.SetupTokenPath)
	if err != nil {
		return "", err
	}
	return base + "/setup?token=" + url.QueryEscape(token), nil
}
