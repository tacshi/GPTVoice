//go:build darwin

package main

import (
	"context"
	"net/http"
	"net/netip"
	"net/url"
	"os/exec"
	"strings"
	"sync"
	"time"
)

type systemProxyConfig struct {
	httpsProxy string
	httpProxy  string
	socksProxy string
	exceptions []string
	excludeSim bool
}

var (
	proxyCacheMu sync.Mutex
	proxyCacheAt time.Time
	proxyCache   systemProxyConfig
)

// systemProxyFunc returns a proxy URL for req: it respects environment
// variables (HTTPS_PROXY / HTTP_PROXY / ALL_PROXY) first, and falls back to
// macOS System Settings proxy (scutil --proxy) when launched as a .app bundle
// without shell environment variables.
func systemProxyFunc(req *http.Request) (*url.URL, error) {
	if u, err := http.ProxyFromEnvironment(req); u != nil || err != nil {
		return u, err
	}
	cfg := getSystemProxyConfig()
	return cfg.proxyForURL(req.URL)
}

func getSystemProxyConfig() systemProxyConfig {
	proxyCacheMu.Lock()
	defer proxyCacheMu.Unlock()
	if time.Since(proxyCacheAt) < 10*time.Second {
		return proxyCache
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/sbin/scutil", "--proxy").Output()
	if err == nil {
		proxyCache = parseScutilProxy(string(out))
	}
	proxyCacheAt = time.Now()
	return proxyCache
}

func parseScutilProxy(out string) systemProxyConfig {
	vals := map[string]string{}
	var exceptions []string
	inExceptions := false
	for _, raw := range strings.Split(out, "\n") {
		line := strings.TrimSpace(raw)
		if inExceptions {
			if line == "}" {
				inExceptions = false
				continue
			}
			if _, v, ok := strings.Cut(line, ":"); ok {
				if v = strings.TrimSpace(v); v != "" {
					exceptions = append(exceptions, v)
				}
			}
			continue
		}
		if strings.HasPrefix(line, "ExceptionsList") && strings.Contains(line, "<array>") {
			inExceptions = true
			continue
		}
		if k, v, ok := strings.Cut(line, ":"); ok {
			vals[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}

	var cfg systemProxyConfig
	cfg.exceptions = exceptions
	cfg.excludeSim = vals["ExcludeSimpleHostnames"] == "1"
	if vals["HTTPSEnable"] == "1" && vals["HTTPSProxy"] != "" && vals["HTTPSPort"] != "" {
		cfg.httpsProxy = "http://" + joinHostPort(vals["HTTPSProxy"], vals["HTTPSPort"])
	}
	if vals["HTTPEnable"] == "1" && vals["HTTPProxy"] != "" && vals["HTTPPort"] != "" {
		cfg.httpProxy = "http://" + joinHostPort(vals["HTTPProxy"], vals["HTTPPort"])
	}
	if vals["SOCKSEnable"] == "1" && vals["SOCKSProxy"] != "" && vals["SOCKSPort"] != "" {
		cfg.socksProxy = "socks5://" + joinHostPort(vals["SOCKSProxy"], vals["SOCKSPort"])
	}
	return cfg
}

func joinHostPort(host, port string) string {
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		return "[" + host + "]:" + port
	}
	return host + ":" + port
}

func (c systemProxyConfig) proxyForURL(u *url.URL) (*url.URL, error) {
	if u == nil {
		return nil, nil
	}
	host := strings.ToLower(u.Hostname())
	if c.excludeSim && !strings.Contains(host, ".") {
		return nil, nil
	}
	_, hostErr := netip.ParseAddr(host)
	hostIsIP := hostErr == nil
	for _, ex := range c.exceptions {
		ex = strings.ToLower(strings.TrimSpace(ex))
		if ex == "" {
			continue
		}
		if ex == "<local>" {
			// macOS special token: bypass proxy for local hostnames
			// (no dot, or ending in .local).
			if !strings.Contains(host, ".") || strings.HasSuffix(host, ".local") {
				return nil, nil
			}
			continue
		}
		if strings.Contains(ex, "/") {
			if prefix, err := netip.ParsePrefix(ex); err == nil {
				if addr, err := netip.ParseAddr(host); err == nil && prefix.Contains(addr) {
					return nil, nil
				}
			}
			continue
		}
		if ex == host {
			return nil, nil
		}
		if strings.HasPrefix(ex, "*.") && strings.HasSuffix(host, ex[1:]) {
			return nil, nil
		}
		// Bare domain exceptions match subdomains too, like macOS.
		if !strings.Contains(ex, "*") && strings.Contains(ex, ".") && !hostIsIP && strings.HasSuffix(host, "."+ex) {
			return nil, nil
		}
	}
	var raw string
	switch strings.ToLower(u.Scheme) {
	case "https":
		if c.httpsProxy != "" {
			raw = c.httpsProxy
		} else if c.socksProxy != "" {
			raw = c.socksProxy
		}
	case "http":
		if c.httpProxy != "" {
			raw = c.httpProxy
		} else if c.socksProxy != "" {
			raw = c.socksProxy
		}
	default:
		if c.socksProxy != "" {
			raw = c.socksProxy
		}
	}
	if raw == "" {
		return nil, nil
	}
	return url.Parse(raw)
}
