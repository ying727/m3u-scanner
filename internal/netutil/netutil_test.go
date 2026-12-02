package netutil

// 全部使用 IP 字面量构造用例，避免测试依赖 DNS 查询。

import (
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func mustParseIP(t *testing.T, s string) net.IP {
	t.Helper()
	ip := net.ParseIP(s)
	if ip == nil {
		t.Fatalf("无法解析测试 IP %q", s)
	}
	return ip
}

func TestIsPrivateIP(t *testing.T) {
	tests := []struct {
		ip      string
		private bool
	}{
		{"127.0.0.1", true},
		{"10.0.0.1", true},
		{"192.168.1.1", true},
		{"172.16.0.1", true},
		{"169.254.1.1", true},
		{"0.0.0.0", true},
		{"::1", true},
		{"8.8.8.8", false},
		{"1.1.1.1", false},
		{"2606:4700::1111", false},
	}
	for _, tt := range tests {
		if got := IsPrivateIP(mustParseIP(t, tt.ip)); got != tt.private {
			t.Errorf("IsPrivateIP(%s) = %v, 期望 %v", tt.ip, got, tt.private)
		}
	}
}

func TestIsAllowedURL(t *testing.T) {
	tests := []struct {
		raw     string
		allowed bool
	}{
		{"http://8.8.8.8/live.m3u8", true},
		{"https://1.1.1.1/x", true},
		{"http://127.0.0.1:8080/api", false},
		{"http://localhost/x", false},
		{"http://10.0.0.1/x", false},
		{"http://192.168.1.1/x", false},
		{"http://169.254.169.254/latest/meta-data", false},
		{"http://[::1]/x", false},
		{"https://[fe80::1]/x", false},
		{"ftp://8.8.8.8/x", false},
		{"javascript:alert(1)", false},
		{"file:///C:/Windows/system.ini", false},
		{"", false},
	}
	for _, tt := range tests {
		if got := IsAllowedURL(tt.raw); got != tt.allowed {
			t.Errorf("IsAllowedURL(%q) = %v, 期望 %v", tt.raw, got, tt.allowed)
		}
	}
}

// NewSafeClient 必须拒绝连接回环地址，即使 URL 已经通过了某种校验。
func TestSafeClientBlocksLoopback(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("ok"))
	}))
	defer ts.Close()

	client := NewSafeClient(2 * time.Second)
	resp, err := client.Get(ts.URL)
	if err == nil {
		resp.Body.Close()
		t.Fatal("安全客户端不应连接回环地址")
	}
}
