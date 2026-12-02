// Package netutil 提供出站 URL 校验与 SSRF 防护工具：
// 仅允许公网 http/https 地址，并在真正拨号时固定已校验的 IP，
// 消除“校验时解析”与“连接时解析”之间的 DNS 重绑定窗口。
package netutil

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"time"
)

// IsPrivateIP 判断 IP 是否属于回环、内网、链路本地或未指定地址。
func IsPrivateIP(ip net.IP) bool {
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsUnspecified()
}

// IsAllowedURL 校验 URL 为 http/https 且不指向私有/回环地址。
// 对域名会解析并检查全部 IP。注意：校验与实际连接之间存在 DNS 重绑定
// 窗口，发起请求请配合 NewSafeClient 使用。
func IsAllowedURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	host := u.Hostname()
	if host == "" {
		return false
	}
	if ip := net.ParseIP(host); ip != nil {
		return !IsPrivateIP(ip)
	}
	ips, err := net.LookupIP(host)
	if err != nil || len(ips) == 0 {
		return false
	}
	for _, ip := range ips {
		if IsPrivateIP(ip) {
			return false
		}
	}
	return true
}

// NewSafeClient 返回一个在拨号阶段二次校验目标 IP 的 http.Client。
// 即使 URL 在校验后发生 DNS 重绑定，连接也会被拒绝。
func NewSafeClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			Proxy:       http.ProxyFromEnvironment,
			DialContext: safeDialContext,
		},
	}
}

// safeDialContext 在拨号前解析主机名并拒绝任何解析到私有地址的目标，
// 然后直接连接该次解析得到的 IP，保证校验与连接使用同一地址。
func safeDialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}

	if ip := net.ParseIP(host); ip != nil {
		if IsPrivateIP(ip) {
			return nil, fmt.Errorf("拒绝连接私有地址 %s", host)
		}
		var d net.Dialer
		return d.DialContext(ctx, network, addr)
	}

	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	var lastErr error
	for _, ia := range ips {
		if IsPrivateIP(ia.IP) {
			return nil, fmt.Errorf("主机 %s 解析到私有地址 %s，已拒绝连接", host, ia.IP)
		}
		var d net.Dialer
		conn, dialErr := d.DialContext(ctx, network, net.JoinHostPort(ia.IP.String(), port))
		if dialErr == nil {
			return conn, nil
		}
		lastErr = dialErr
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("主机 %s 没有可用地址", host)
	}
	return nil, lastErr
}
