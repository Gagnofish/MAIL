package main

import (
	"net/url"
	"strings"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

func init() { userProxy = windowsImageProxy }

// Windows may have a manual proxy, an explicitly configured PAC, or both.
// Never discover proxy scripts on the network or send Windows credentials.
type userInternetSettings struct {
	autoDetect             uint32
	script, server, except *uint16
}

func windowsImageProxy(host string) (*url.URL, error) {
	var cfg userInternetSettings
	ok, _, _ := winSettings.Call(uintptr(unsafe.Pointer(&cfg)))
	if ok == 0 {
		return nil, nil
	}
	for _, p := range []*uint16{cfg.script, cfg.server, cfg.except} {
		if p != nil {
			defer globalFree.Call(uintptr(unsafe.Pointer(p)))
		}
	}
	if cfg.script != nil {
		if endpoint, ok := scriptProxy(host, windows.UTF16PtrToString(cfg.script)); ok {
			return endpoint, nil
		}
	}
	if cfg.server == nil {
		return nil, nil
	}
	return manualProxy(host, windows.UTF16PtrToString(cfg.server), windows.UTF16PtrToString(cfg.except))
}

var (
	winhttp     = windows.NewLazySystemDLL("winhttp.dll")
	winSettings = winhttp.NewProc("WinHttpGetIEProxyConfigForCurrentUser")
	winOpen     = winhttp.NewProc("WinHttpOpen")
	winProxy    = winhttp.NewProc("WinHttpGetProxyForUrl")
	winTimeout  = winhttp.NewProc("WinHttpSetTimeouts")
	globalFree  = windows.NewLazySystemDLL("kernel32.dll").NewProc("GlobalFree")
	// Share WinHTTP's per-session script cache for the process lifetime.
	pacSession = sync.OnceValue(func() uintptr {
		h, _, _ := winOpen.Call(0, 1, 0, 0, 0) // WINHTTP_ACCESS_TYPE_NO_PROXY
		if h != 0 {
			winTimeout.Call(h, 2000, 2500, 2500, 3000)
		}
		return h
	})
)

type autoProxyOptions struct {
	flags, detect            uint32
	script                   *uint16
	reserved                 uintptr
	reservedFlags, autoLogon uint32
}
type proxyInfo struct {
	access         uint32
	server, except *uint16
}

func scriptProxy(host, script string) (*url.URL, bool) {
	config, err := url.Parse(script)
	if err != nil || config.Hostname() == "" || config.User != nil || (config.Scheme != "http" && config.Scheme != "https") {
		return nil, false
	}
	session := pacSession()
	if session == 0 {
		return nil, false
	}
	// Use only the origin. A message path and its query can contain private tokens.
	target := (&url.URL{Scheme: "https", Host: host, Path: "/"}).String()
	if strings.Contains(host, ":") {
		target = "https://[" + host + "]/"
	}
	origin := wide(target)
	opts := autoProxyOptions{flags: 2, script: wide(script)} // WINHTTP_AUTOPROXY_CONFIG_URL
	var info proxyInfo
	ok, _, _ := winProxy.Call(session, uintptr(unsafe.Pointer(origin)), uintptr(unsafe.Pointer(&opts)), uintptr(unsafe.Pointer(&info)))
	if ok == 0 {
		return nil, false
	}
	if info.server != nil {
		defer globalFree.Call(uintptr(unsafe.Pointer(info.server)))
	}
	if info.except != nil {
		defer globalFree.Call(uintptr(unsafe.Pointer(info.except)))
	}
	if info.access == 1 {
		return nil, true
	}
	if info.access != 3 || info.server == nil {
		return nil, false
	}
	endpoint, err := manualProxy(host, windows.UTF16PtrToString(info.server), windows.UTF16PtrToString(info.except))
	return endpoint, err == nil
}
