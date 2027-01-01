package main

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/idna"
)

// URLs come only from the opened MIME document, never from browser input.
// The queue belongs to one authenticated message. Claim a small batch while
// holding the app lock, then perform network I/O outside it.
type imageQueue struct {
	ctx           context.Context
	cancel        context.CancelFunc
	folder        string
	uid, validity uint32
	ticket        string
	sources       []source
	embedded      map[string]picture
}

// Keep small logos in the first response. Large CID images already belong
// to this opened message. Deliver them via the same single-view tickets as
// external images, but never send them through DNS, HTTP or a shared cache.
const firstPaintImages = 96 << 10

func (a *app) openPictures(q request, v *view) {
	if a.cache != nil {
		v.includeRecent(a.cache)
	}
	left := firstPaintImages
	var embedded map[string]picture
	var keys []string
	keep := v.Images[:0]
	for _, p := range v.Images {
		// Avoid turning a collection of tiny icons into many extra calls.
		if len(p.Data) <= left || len(p.Data) < 16<<10 || len(keys) == 96 {
			left -= len(p.Data)
			keep = append(keep, p)
			continue
		}
		if embedded == nil {
			embedded = make(map[string]picture)
		}
		embedded[p.Key] = p
		keys = append(keys, p.Key)
	}
	clear(v.Images[len(keep):])
	v.Images = keep
	if len(embedded) > 0 {
		v.Remote = append(keys, v.Remote...)
	}
	if len(embedded) == 0 && len(v.remote) == 0 {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.images = &imageQueue{ctx: ctx, cancel: cancel, folder: q.Folder, uid: q.UID,
		validity: q.Validity, ticket: v.Ticket, sources: v.remote, embedded: embedded}
}

func (a *app) stopPictures() {
	if a.images != nil && a.images.cancel != nil {
		a.images.cancel()
	}
	a.images = nil
}

func (q *imageQueue) matches(r request) bool {
	return q != nil && q.ticket != "" && r.Ticket == q.ticket && q.folder == r.Folder &&
		r.UID == q.uid && r.Validity == q.validity && (len(q.sources) > 0 || len(q.embedded) > 0)
}

// The UI receives opaque, per-view keys. Repeated requests (e.g. Retry)
// cannot introduce new image URLs or cross message boundaries.
func (q *imageQueue) selectKeys(keys []string) response {
	if len(keys) == 0 || len(keys) > 8 {
		return fail("input")
	}
	available := make(map[string]source, len(q.sources))
	for _, s := range q.sources {
		available[s.key] = s
	}
	var r response
	for i, key := range keys {
		if p, local := q.embedded[key]; local {
			if slices.Contains(keys[:i], key) {
				return fail("input")
			}
			r.Images = append(r.Images, p)
			continue
		}
		s, ok := available[key]
		if !ok {
			return fail("input")
		}
		delete(available, key)
		r.batch = append(r.batch, s)
	}
	return r
}

var benchmarkNet = netip.MustParsePrefix("198.18.0.0/15")
var nonPublic = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"), benchmarkNet,
	netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"), netip.MustParsePrefix("2002::/16"),
}
var unverifiedTunnel = errors.New("image proxy tunnel unavailable")
var dnsImage = errors.New("no public destination")
var redirectImage = errors.New("unsupported image redirect")
var blockedImage = errors.New("image source unavailable")
var v6Internet = netip.MustParsePrefix("2000::/3")

func publicIP(a netip.Addr) bool {
	a = a.Unmap()
	if !a.IsGlobalUnicast() || a.IsPrivate() || a.Zone() != "" || (a.Is6() && !v6Internet.Contains(a)) {
		return false
	}
	for _, p := range nonPublic {
		if p.Contains(a) {
			return false
		}
	}
	return true
}

func safeHost(host string) bool {
	h := strings.TrimSuffix(strings.ToLower(host), ".")
	if ip, err := netip.ParseAddr(h); err == nil {
		return publicIP(ip)
	}
	h, err := idna.Lookup.ToASCII(h)
	if err != nil {
		return false
	}
	h = strings.TrimSuffix(h, ".")
	// Exclude ambiguous numeric hostnames (including non-canonical IPv4)
	// before asking a system proxy to resolve a public DNS name.
	last := h[strings.LastIndex(h, ".")+1:]
	if last == "" || strings.Trim(last, "0123456789") == "" || strings.HasPrefix(last, "0x") {
		return false
	}
	if !strings.Contains(h, ".") || strings.ContainsAny(h, "@%:/\\") {
		return false
	}
	for _, suffix := range []string{".local", ".localhost", ".lan", ".internal", ".home.arpa"} {
		if strings.HasSuffix(h, suffix) {
			return false
		}
	}
	return true
}

func imageAddress(u *url.URL) bool {
	return u != nil && u.Scheme == "https" && u.User == nil && (u.Port() == "" || u.Port() == "443") && safeHost(u.Hostname())
}

// Virtual addresses must never pass the public-IP check. A platform
// adapter can instead select a socket bound to a verified local TUN route.
var imageTunnel = func(netip.Addr) *net.Dialer { return nil }

// A literal, mixed DNS response, gateway or broadcast is never a proxy
// mapping. A fake-IP resolver allocates one synthetic IPv4 address per name.
func syntheticImageIP(host string, ips []netip.Addr) (netip.Addr, bool) {
	if len(ips) != 1 || !safeHost(host) {
		return netip.Addr{}, false
	}
	if _, err := netip.ParseAddr(strings.TrimSuffix(host, ".")); err == nil {
		return netip.Addr{}, false
	}
	ip := ips[0].Unmap()
	if !benchmarkNet.Contains(ip) {
		return netip.Addr{}, false
	}
	v := ip.As4()
	if v[2] == 0 && v[3] < 4 || v[2] == 255 && v[3] == 255 {
		return netip.Addr{}, false
	}
	return ip, true
}

func imageDial(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil || port != "443" || !safeHost(host) {
		return nil, blockedImage
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	if ip, ok := syntheticImageIP(host, ips); ok {
		if d := imageTunnel(ip); d != nil {
			// The HTTPS transport still validates the original host name.
			return d.DialContext(ctx, "tcp4", net.JoinHostPort(ip.String(), port))
		}
		return nil, unverifiedTunnel
	}
	var lastErr error = dnsImage
	for _, ip := range ips {
		if !publicIP(ip) {
			continue
		}
		// Dial the approved numeric address so a second DNS lookup cannot
		// change the destination. TLS still verifies the original hostname.
		d := net.Dialer{Timeout: 3 * time.Second}
		conn, err := d.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

var imageClient = &http.Client{
	Timeout:   10 * time.Second,
	Transport: newImageRoutes(),
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 6 {
			return redirectImage
		}
		upgradeImage(req.URL)
		if !imageAddress(req.URL) {
			return blockedImage
		}
		req.Header.Del("Referer")
		return nil
	},
}

type imageFailure struct {
	Public string `json:"public,omitempty"`
	Key    string `json:"key"`
	Reason string `json:"reason"`
}

// Offer the browser a second route only for a small set of public static
// assets. Do not expose other source URLs, beacon paths or tracking queries.
func publicArtwork(address string) string {
	u, err := url.Parse(address)
	if err != nil || !imageAddress(u) || u.RawPath != "" || u.Fragment != "" ||
		strings.Contains(u.Path, "..") || strings.ContainsAny(u.Path, "\\%") || len(address) > 2048 {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if host == "avatars.githubusercontent.com" {
		if !avatarPath.MatchString(u.Path) {
			return ""
		}
		args, err := url.ParseQuery(u.RawQuery)
		if err != nil {
			return ""
		}
		for name, values := range args {
			if (name != "s" && name != "v" && name != "size") || len(values) != 1 || !avatarArg.MatchString(values[0]) {
				return ""
			}
		}
		return u.String()
	}
	if u.RawQuery != "" || !publicRaster.MatchString(u.Path) {
		return ""
	}
	switch host {
	case "www.gstatic.com", "ssl.gstatic.com":
		return u.String()
	case "www.google.com":
		if strings.HasPrefix(u.Path, "/images/branding/") {
			return u.String()
		}
	case "services.google.com":
		if strings.HasPrefix(u.Path, "/fh/files/emails/") {
			return u.String()
		}
	}
	return ""
}

var avatarPath = regexp.MustCompile("^/(u|in|oa|ml)/[0-9]{1,15}$")
var avatarArg = regexp.MustCompile("^[0-9]{1,5}$")
var publicRaster = regexp.MustCompile("(?i)^/[a-z0-9_./-]+[.](png|webp|gif|jpe?g|avif)$")

func imageError(err error) string {
	if errors.Is(err, invalidProxy) {
		return "proxy"
	}
	if errors.Is(err, unverifiedTunnel) {
		return "tunnel"
	}
	if errors.Is(err, dnsImage) {
		return "dns"
	}
	if errors.Is(err, redirectImage) {
		return "redirect"
	}
	if errors.Is(err, blockedImage) {
		return "blocked"
	}
	if errors.Is(err, context.DeadlineExceeded) || os.IsTimeout(err) {
		return "timeout"
	}
	return "network"
}

func upgradeImage(u *url.URL) {
	if u.Scheme != "http" {
		return
	}
	if u.Port() == "80" {
		host := u.Hostname()
		if strings.Contains(host, ":") {
			host = "[" + host + "]"
		}
		u.Host = host
	}
	u.Scheme = "https"
}

func getImage(ctx context.Context, client *http.Client, s source) (picture, string) {
	return fetchImage(ctx, client, s, nil)
}
func fetchImage(ctx context.Context, client *http.Client, s source, cache *imageCache) (picture, string) {
	u, err := url.Parse(s.address)
	if err != nil {
		return picture{}, "blocked"
	}
	upgradeImage(u)
	if !imageAddress(u) {
		return picture{}, "blocked"
	}
	if hit := cache.lookup(s); hit.Type != "" {
		return hit, ""
	}
	req, err := http.NewRequestWithContext(ctx, "GET", u.String(), nil)
	if err != nil {
		return picture{}, "blocked"
	}
	req.Header.Set("Accept", "image/avif,image/webp,image/png,image/jpeg,image/gif,image/*")
	res, err := client.Do(req)
	if err != nil {
		return picture{}, imageError(err)
	}
	defer res.Body.Close()
	const limit = 6 << 20
	if res.StatusCode != 200 {
		return picture{}, "http"
	}
	if res.ContentLength > limit {
		return picture{}, "size"
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		return picture{}, imageError(err)
	}
	if len(data) > limit {
		return picture{}, "size"
	}
	t := pictureType(data)
	if t == "" {
		return picture{}, "format"
	}
	p := picture{Key: s.key, Type: t, Data: data}
	if res.Request != nil && res.Request.URL.String() == req.URL.String() {
		cache.put(s, p, imageExpiry(res.Header, time.Now()))
	}
	return p, ""
}

func (r *response) loadBatch(ctx context.Context, client *http.Client) {
	if r.viewCtx != nil {
		if r.viewCtx.Err() != nil {
			r.Images = nil
			r.Error = "cancel"
			return
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		defer cancel()
		stop := context.AfterFunc(r.viewCtx, cancel)
		defer stop()
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	total := 0
	for _, p := range r.Images {
		total += len(p.Data)
	}
	for _, s := range r.batch {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p, reason := fetchImage(ctx, client, s, r.cache)
			mu.Lock()
			defer mu.Unlock()
			if total+len(p.Data) > 12<<20 {
				reason = "size"
			}
			if reason != "" {
				problem := imageFailure{Key: s.key, Reason: reason}
				if reason == "dns" || reason == "tunnel" || reason == "network" || reason == "timeout" {
					problem.Public = publicArtwork(s.address)
				}
				r.Failures = append(r.Failures, problem)
				return
			}
			total += len(p.Data)
			r.Images = append(r.Images, p)
		}()
	}
	wg.Wait()
	if ctx.Err() != nil {
		r.Images = nil
		r.Failures = nil
		r.Error = "cancel"
	}
}
