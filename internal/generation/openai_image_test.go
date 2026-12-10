package generation

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zhazhahehedian/ai-fusion-video-go/internal/apperr"
	"github.com/zhazhahehedian/ai-fusion-video-go/internal/sqlcdb"
)

func testImageNetwork() imageNetwork {
	n := productionImageNetwork()
	n.allowAddress = func(addr netip.Addr) bool { return addr.IsLoopback() }
	return n
}

func testProvider(t *testing.T, server string) imageProvider {
	t.Helper()
	u, err := url.Parse(server)
	if err != nil {
		t.Fatal(err)
	}
	return imageProvider{endpoint: u, key: "test-provider-token"}
}

func TestOpenAIImageEndpoint(t *testing.T) {
	for _, tc := range []struct {
		base, platform string
		auto           bool
		want           string
	}{
		{"  ", "", true, "https://api.openai.com/v1/images/generations"},
		{" HTTP://example.org/V1/IMAGES/GENERATIONS/ ", "", true, "http://example.org/V1/IMAGES/GENERATIONS"},
		{"https://example.org/API/v1/", "openai_compatible", false, "https://example.org/API/v1/images/generations"},
		{"https://example.org/api", "OPENAI_COMPATIBLE", false, "https://example.org/api/images/generations"},
		{"https://example.org/api", "openai_compatible", true, "https://example.org/api/v1/images/generations"},
		{"https://example.org/api", "openai", false, "https://example.org/api/v1/images/generations"},
		{"bad", "", false, ""}, {"ftp://example.org", "", true, ""}, {"https://example.org:65536", "", true, ""},
		{"https://user:pass@example.org", "", true, ""}, {"https://example.org?key=hidden", "", true, ""},
	} {
		u, err := imageEndpoint(tc.base, tc.platform, tc.auto)
		if tc.want == "" {
			if err == nil {
				t.Errorf("无效 URL 被接受: %s", tc.base)
			}
		} else if err != nil || u.String() != tc.want {
			t.Errorf("URL %q: %v %v", tc.base, u, err)
		}
	}
}

func TestOpenAIImageFields(t *testing.T) {
	var cfg map[string]json.RawMessage
	if err := json.Unmarshal([]byte(`{"defaultSize":"1536*1024","outputFormat":"webp","outputCompression":"85","responseFormat":"url","style":"natural","imageQuality":"high","background":"auto","moderation":"low","endUser":"actor","api_key":"never","n":19}`), &cfg); err != nil {
		t.Fatal(err)
	}
	for _, model := range []string{"gateway/gpt-image-2", "gpt-image-1", "legacy"} {
		body, err := imageRequestBody(imageSnapshot{Code: model, Config: cfg}, "test", 2)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]any
		if err := json.Unmarshal(body, &fields); err != nil {
			t.Fatal(err)
		}
		gpt := model != "legacy"
		if fields["model"] != model || fields["prompt"] != "test" || fields["n"] != float64(2) || fields["size"] != "1536x1024" || fields["user"] != "actor" ||
			fields["quality"] != "high" || fields["moderation"] != "low" || fields["background"] != "auto" || fields["output_format"] != "webp" ||
			fields["output_compression"] != float64(85) || fields["api_key"] != nil || (fields["style"] == nil) != gpt || (fields["response_format"] == nil) != gpt {
			t.Fatalf("协议字段不符: %s", body)
		}
	}
	cfg["outputFormat"] = json.RawMessage(`"png"`)
	body, err := imageRequestBody(imageSnapshot{Code: "legacy", Config: cfg}, "test", 1)
	if err != nil || bytes.Contains(body, []byte("output_compression")) {
		t.Fatalf("PNG 压缩字段: %s %v", body, err)
	}
	cfg["asyncTaskMode"] = json.RawMessage(`"true"`)
	if _, err := imageRequestBody(imageSnapshot{Code: "legacy", Config: cfg}, "test", 1); err == nil {
		t.Fatal("异步配置未被拦截")
	}
}

func imageTestString(v string) sql.NullString { return sql.NullString{Valid: true, String: v} }

func TestImageProviderConfiguration(t *testing.T) {
	for _, tc := range []struct {
		key, kind, host string
		port            int32
		ok              bool
	}{
		{"", "none", "", 0, false}, {"key", "", "", 0, true}, {"key", " NONE ", "", 0, true},
		{"key", " HTTP ", "proxy.example", 65535, true}, {"key", "http", "", 80, false}, {"key", "http", "proxy.example", 65536, false},
		{"key", "http", "a/b", 80, false}, {"key", "socks5", "proxy.example", 80, false}, {"key", "unknown", "", 0, false},
	} {
		p, err := configuredProvider(sqlcdb.GetImageProviderRow{ApiKey: imageTestString(tc.key), ProxyType: imageTestString(tc.kind), ProxyHost: imageTestString(tc.host), ProxyPort: sql.NullInt32{Valid: true, Int32: tc.port}})
		if (err == nil) != tc.ok || (err == nil && strings.TrimSpace(tc.kind) == "HTTP" && p.proxy == nil) {
			t.Fatalf("代理类型 %q 校验错误: %v", tc.kind, err)
		}
	}
}

func TestPaidImagePost(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   int
		response string
		valid    bool
	}{
		{"mixed", 200, `{"data":[{"url":"https://example.org/a","b64_json":{"unused":true}},{},{"b64_json":"YQ=="},{"b64_json":"data:image/png;base64,Yg=="}]}`, true},
		{"empty", 200, `{"data":[]}`, false}, {"error", 200, `{"error":{"message":"test-provider-token"},"data":[{"url":"ignore"}]}`, false},
		{"alias", 200, `{"data":[{"image_url":"ignore"}]}`, false}, {"invalid", 200, "not json", false},
		{"bad-request", 400, "test-provider-token", false}, {"rate", 429, "test-provider-token", false}, {"server", 503, "test-provider-token", false},
		{"redirect-get", 303, "", false}, {"redirect", 307, "", false}, {"permanent-redirect", 308, "", false}, {"timeout", 200, "", false}, {"disconnect", 200, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			release := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method != "POST" || r.Header.Get("Authorization") != "Bearer test-provider-token" || r.Header.Get("Content-Type") != "application/json" {
					t.Error("付费请求头或方法错误")
				}
				if tc.name == "disconnect" {
					conn, _, err := w.(http.Hijacker).Hijack()
					if err != nil {
						t.Error(err)
						return
					}
					if err := conn.Close(); err != nil {
						t.Error(err)
					}
					return
				}
				if tc.name == "timeout" {
					<-release
					return
				}
				w.Header().Set("Location", "/another?secret=test-provider-token")
				w.WriteHeader(tc.status)
				if _, err := io.WriteString(w, tc.response); err != nil {
					t.Error(err)
				}
			}))
			defer server.Close()
			defer close(release)
			p := testProvider(t, server.URL)
			timeout := time.Second
			if tc.name == "timeout" {
				timeout = 250 * time.Millisecond
			}
			got, err := p.submit(t.Context(), []byte("{}"), timeout)
			if (err == nil) != tc.valid || calls.Load() != 1 {
				t.Fatalf("POST 次数=%d 错误=%v", calls.Load(), err)
			}
			if err != nil && strings.Contains(err.Error(), p.key) {
				t.Fatal("错误泄露了供应商凭据")
			}
			if tc.valid {
				if len(got.Outputs) != 3 || got.Outputs[0].Base64 != "" || got.Outputs[0].URL != "https://example.org/a" {
					t.Fatalf("解析结果: %+v", got)
				}
				for i, want := range []string{"a", "b"} {
					b, err := decodeImageData(got.Outputs[i+1].Base64)
					if err != nil || string(b) != want {
						t.Fatalf("Base64 输出: %q %v", b, err)
					}
				}
			}
		})
	}
}

func TestImageDownloadCredentials(t *testing.T) {
	n := testImageNetwork()
	var otherCalls atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		otherCalls.Add(1)
		if r.Header.Get("Authorization") != "" || r.Header.Get("Proxy-Authorization") != "" {
			t.Error("跨源携带凭据")
		}
		if _, err := w.Write([]byte("other")); err != nil {
			t.Error(err)
		}
	}))
	defer other.Close()
	same := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/loop" && (r.Header.Get("Authorization") == "Bearer test-provider-token") != (r.URL.Path != "/final") {
			t.Error("同源请求或跳转后认证错误")
		}
		switch r.URL.Path {
		case "/same":
			http.Redirect(w, r, "/final", 307)
		case "/cross":
			http.Redirect(w, r, other.URL, 302)
		case "/loop":
			http.Redirect(w, r, "/loop", 301)
		default:
			if _, err := w.Write([]byte("same")); err != nil {
				t.Error(err)
			}
		}
	}))
	defer same.Close()
	p := testProvider(t, same.URL)
	for address, want := range map[string]string{same.URL + "/same": "same", same.URL + "/cross": "other", other.URL: "other"} {
		data, err := n.download(t.Context(), p, address)
		if err != nil || string(data) != want {
			t.Fatalf("结果 %q %v", data, err)
		}
	}
	if otherCalls.Load() != 2 {
		t.Fatal("目标站请求次数不符")
	}
	if _, err := n.download(t.Context(), p, same.URL+"/loop"); err == nil {
		t.Fatal("未限制重定向次数")
	}
	if _, err := productionImageNetwork().download(t.Context(), p, same.URL+"/?ticket=signed-secret"); err == nil || strings.Contains(err.Error(), "signed-secret") {
		t.Fatal("生产下载未拒绝本地地址或泄露签名 URL")
	}
}

func TestDownloadViaHTTPProxy(t *testing.T) {
	// 代理只在本测试连接上模拟单次握手及响应，不转发外部流量。
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "CONNECT" || r.Host != "127.0.0.1:8091" || r.Header.Get("Authorization") != "" ||
			r.Header.Get("Proxy-Authorization") != "Basic "+base64.StdEncoding.EncodeToString([]byte("u:p")) {
			t.Error("代理隧道或认证不符")
		}
		conn, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer func() {
			if err := conn.Close(); err != nil {
				t.Error(err)
			}
		}()
		if _, err := fmt.Fprint(conn, "HTTP/1.1 200 OK\r\n\r\n"); err != nil {
			t.Error(err)
			return
		}
		get, err := http.ReadRequest(rw.Reader)
		if err != nil {
			t.Error(err)
			return
		}
		if get.Method != "GET" || get.Host != "127.0.0.1:8091" || get.Header.Get("Proxy-Authorization") != "" || get.Header.Get("Authorization") != "Bearer test-provider-token" {
			t.Error("供应商请求头不符")
		}
		if _, err := fmt.Fprint(conn, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok"); err != nil {
			t.Error(err)
		}
	}))
	defer proxy.Close()
	p := testProvider(t, "http://127.0.0.1:8091")
	proxyURL, err := url.Parse(proxy.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxyURL.User = url.UserPassword("u", "p")
	p.proxy = proxyURL
	data, err := testImageNetwork().download(context.Background(), p, p.endpoint.String())
	if err != nil || string(data) != "ok" {
		t.Fatalf("代理下载失败: %q %v", data, err)
	}
}

func TestImageDefaultTier(t *testing.T) {
	cfg := map[string]json.RawMessage{
		"defaultResolutionTier": json.RawMessage(`"2K"`),
		"defaultAspectRatio":    json.RawMessage(`"3:2"`),
		"supportedSizes":        json.RawMessage(`{"1K":{"1:1":"1024x1024"},"2k":{"1:1":"2048x2048","3:2":"2048x1360"}}`),
	}
	size, err := defaultImageSize(cfg)
	if err != nil || size != "2048x1360" {
		t.Fatalf("模型默认档位与画面比例: %s %v", size, err)
	}
}

func TestImageDownloadBoundaries(t *testing.T) {
	for _, address := range []string{"127.0.0.1", "::1", "10.1.2.3", "169.254.169.254", "::ffff:192.168.1.1", "fe80::1", "fc00::1"} {
		if publicImageAddress(netip.MustParseAddr(address)) {
			t.Fatalf("下载允许非公网地址 %s", address)
		}
	}
	n := testImageNetwork()
	n.allowAddress = func(addr netip.Addr) bool { return addr == netip.MustParseAddr("127.0.0.1") }
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://127.0.0.2/private?ticket=private-signature", 302)
	}))
	defer server.Close()
	_, err := n.download(t.Context(), testProvider(t, server.URL), server.URL)
	var invalid *apperr.Error
	if !errors.As(err, &invalid) || invalid.HTTPStatus != 400 || strings.Contains(err.Error(), "private-signature") {
		t.Fatal("重定向目标未重新校验或错误泄露签名")
	}
	if _, err := boundedRead(strings.NewReader("abcd"), 3); !errors.As(err, &invalid) {
		t.Fatal("未按实际字节数拒绝超长响应")
	}
}

func TestPaidImagePostViaProxy(t *testing.T) {
	var calls atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if !r.URL.IsAbs() || r.URL.Host != "provider.invalid" || r.Method != http.MethodPost ||
			r.Header.Get("Proxy-Authorization") != "Basic "+base64.StdEncoding.EncodeToString([]byte("proxy:password")) ||
			r.Header.Get("Authorization") != "Bearer test-provider-token" {
			t.Error("付费 POST 没有使用配置的 HTTP 代理或没有区分两种凭据")
		}
		w.WriteHeader(http.StatusProxyAuthRequired)
	}))
	defer proxy.Close()
	p := testProvider(t, "http://provider.invalid")
	u, err := url.Parse(proxy.URL)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword("proxy", "password")
	p.proxy = u
	if _, err := p.submit(t.Context(), []byte("{}"), time.Second); err == nil || calls.Load() != 1 {
		t.Fatalf("代理认证失败后请求次数=%d err=%v", calls.Load(), err)
	}
}
