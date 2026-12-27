package main

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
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

func directTLS(origin string, files tlsFiles) (*tls.Config, error) {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Path != "" ||
		u.RawQuery != "" || u.ForceQuery || strings.Contains(origin, "#") {
		return nil, errors.New("单容器部署需要 AISSH_ORIGIN=https://域名:端口")
	}
	if port := u.Port(); port != "" || strings.HasSuffix(u.Host, ":") {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return nil, errors.New("AISSH_ORIGIN 的端口应在 1 到 65535 之间")
		}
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
