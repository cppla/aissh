package main

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const standaloneChannels = "/run/aissh/channels"

// The root launcher reads the read-only certificate mount once. Only the
// unprivileged HTTPS worker receives its contents, over a private stdin pipe.
type tlsFiles struct {
	Certificate []byte
	Key         []byte
}

type workerInput struct {
	TLS   tlsFiles
	Admin *initialAdmin
}

// The native server, Compose proxy and HTTPS worker must agree on the public URL.
func parseHTTPSOrigin(origin string) (*url.URL, error) {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Path != "" ||
		u.RawQuery != "" || u.ForceQuery || strings.Contains(origin, "#") {
		return nil, errors.New("AISSH_ORIGIN 应为 https://ssh.example.com 或 https://ssh.example.com:8443")
	}
	if port := u.Port(); port != "" || strings.HasSuffix(u.Host, ":") {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return nil, errors.New("AISSH_ORIGIN 的端口应在 1 到 65535 之间")
		}
		// Browsers strip leading zeroes when serializing an origin.
		u.Host = net.JoinHostPort(u.Hostname(), strconv.FormatUint(n, 10))
	}
	return u, nil
}

func directTLS(origin string, files tlsFiles) (*tls.Config, error) {
	u, err := parseHTTPSOrigin(origin)
	if err != nil {
		return nil, err
	}
	pair, err := tls.X509KeyPair(files.Certificate, files.Key)
	if err != nil {
		return nil, fmt.Errorf("HTTPS 证书或私钥格式错误，或证书与私钥不匹配: %w", err)
	}
	if pair.Leaf == nil {
		pair.Leaf, err = x509.ParseCertificate(pair.Certificate[0])
		if err != nil {
			return nil, err
		}
	}
	if err := pair.Leaf.VerifyHostname(u.Hostname()); err != nil {
		return nil, fmt.Errorf("证书与 AISSH_ORIGIN 的域名不符: %w", err)
	}
	t := time.Now()
	if t.Before(pair.Leaf.NotBefore) || t.After(pair.Leaf.NotAfter) {
		return nil, errors.New("HTTPS 证书尚未生效或已过期")
	}
	return &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{pair}}, nil
}
