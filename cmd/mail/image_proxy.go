package main

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"time"
)

// Only the machine's settings can nominate a proxy. The mail document
// cannot choose one, even on redirects. Never use this for IMAP or SMTP.
var userProxy = func(host string) (*url.URL, error) { return nil, nil }

func imageProxy(req *http.Request) (*url.URL, error) {
	if os.Getenv("HTTPS_PROXY") != "" || os.Getenv("https_proxy") != "" {
		return http.ProxyFromEnvironment(req) // also honors NO_PROXY
	}
	return userProxy(req.URL.Hostname())
}

var invalidProxy = errors.New("invalid proxy setting")

func manualProxy(host, servers, exceptions string) (*url.URL, error) {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	for _, rule := range strings.Split(strings.ToLower(exceptions), ";") {
		rule = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(rule), "https://"))
		rule = strings.TrimSuffix(rule, ":443")
		if match, _ := path.Match(rule, host); match || (rule == "<local>" && !strings.Contains(host, ".")) {
			return nil, nil
		}
	}
	var server string
	for _, item := range strings.Split(servers, ";") {
		scheme, value, specific := strings.Cut(strings.TrimSpace(item), "=")
		if !specific && server == "" {
			server = scheme
		} else if specific && strings.EqualFold(strings.TrimSpace(scheme), "https") {
			server = strings.TrimSpace(value)
			break
		}
	}
	if server == "" {
		return nil, nil
	}
	if !strings.Contains(server, "://") {
		server = "http://" + server
	}
	u, err := url.Parse(server)
	if err != nil || u.Hostname() == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return nil, invalidProxy
	}
	switch u.Scheme {
	case "http", "https", "socks5", "socks5h":
		return u, nil
	}
	return nil, invalidProxy
}

// Direct connections always pin an approved numeric address. A separate
// transport may dial a local system proxy, but never a mail-supplied host
// directly. Resolve the route once per hop, including following redirects.
type proxyKey struct{}
type imageRoutes struct {
	direct, via *http.Transport
	choose      func(*http.Request) (*url.URL, error)
}

func newImageRoutes() *imageRoutes {
	direct := &http.Transport{DialContext: imageDial, MaxConnsPerHost: 5, MaxIdleConns: 8,
		IdleConnTimeout: 40 * time.Second, TLSHandshakeTimeout: 5 * time.Second,
		TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12}, MaxResponseHeaderBytes: 64 << 10}
	via := direct.Clone()
	via.DialContext = (&net.Dialer{Timeout: 5 * time.Second}).DialContext
	via.Proxy = func(r *http.Request) (*url.URL, error) {
		endpoint, _ := r.Context().Value(proxyKey{}).(*url.URL)
		if endpoint == nil {
			return nil, blockedImage
		}
		return endpoint, nil
	}
	return &imageRoutes{direct: direct, via: via, choose: imageProxy}
}

func (t *imageRoutes) RoundTrip(r *http.Request) (*http.Response, error) {
	if !imageAddress(r.URL) {
		return nil, blockedImage
	}
	endpoint, err := t.choose(r)
	if err != nil {
		return nil, err
	}
	if endpoint == nil {
		return t.direct.RoundTrip(r)
	}
	return t.via.RoundTrip(r.WithContext(context.WithValue(r.Context(), proxyKey{}, endpoint)))
}
