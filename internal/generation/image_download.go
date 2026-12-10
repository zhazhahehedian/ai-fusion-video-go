package generation

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/zhazhahehedian/ai-fusion-video-go/internal/apperr"
)

const maxResultBytes = 32 << 20

var imageDataURI = regexp.MustCompile(`(?i)^data:image/[a-z0-9.+-]+;base64$`)

func decodeImageData(value string) ([]byte, error) {
	if len(value) >= len("data:") && strings.EqualFold(value[:5], "data:") {
		header, payload, ok := strings.Cut(value, ",")
		if !ok || !imageDataURI.MatchString(header) {
			return nil, apperr.BadRequest("图片 data URI 格式无效")
		}
		value = payload
	}
	if len(value) > base64.StdEncoding.EncodedLen(maxResultBytes) {
		return nil, apperr.BadRequest("图片超过 32 MiB")
	}
	data, err := base64.StdEncoding.DecodeString(value)
	if err != nil || len(data) == 0 || len(data) > maxResultBytes {
		return nil, apperr.BadRequest("图片 Base64 无效或超出上限")
	}
	return data, nil
}

var excludedNetworks = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"), netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("2001::/32"), netip.MustParsePrefix("::/96"), netip.MustParsePrefix("fec0::/10"),
}

func publicImageAddress(addr netip.Addr) bool {
	addr = addr.Unmap()
	if !addr.IsGlobalUnicast() || addr.IsPrivate() || addr.Zone() != "" {
		return false
	}
	for _, prefix := range excludedNetworks {
		if prefix.Contains(addr) {
			return false
		}
	}
	return true
}

func effectivePort(u *url.URL) string {
	// validHTTPAddress 已验证端口是 1–65535 的十进制数。
	if port := u.Port(); port != "" {
		return strings.TrimLeft(port, "0")
	}
	if u.Scheme == "https" {
		return "443"
	}
	return "80"
}

func sameImageOrigin(a, b *url.URL) bool {
	return a.Scheme == b.Scheme && strings.EqualFold(a.Hostname(), b.Hostname()) && effectivePort(a) == effectivePort(b)
}

type imageNetwork struct {
	allowAddress func(netip.Addr) bool
	postTimeout  time.Duration
}

func productionImageNetwork() imageNetwork {
	return imageNetwork{allowAddress: publicImageAddress, postTimeout: 25 * time.Minute}
}

// 下载固定到本次校验的 IP。即便经过 HTTP 代理，也只要求代理 CONNECT 到已核验的数值地址。
// 上层 HTTP Host 和 HTTPS 证书验证继续使用原主机名。
func (n imageNetwork) download(ctx context.Context, p imageProvider, source string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	target, err := url.Parse(source)
	if err != nil {
		return nil, apperr.BadRequest("图片下载地址无效")
	}
	for hop := 0; ; hop++ {
		if !validHTTPAddress(target) {
			return nil, apperr.BadRequest("图片下载地址无效")
		}
		addrs, err := net.DefaultResolver.LookupNetIP(ctx, "ip", target.Hostname())
		if err != nil || len(addrs) == 0 {
			return nil, errors.New("解析图片下载地址失败")
		}
		for _, addr := range addrs {
			if !n.allowAddress(addr.Unmap()) {
				return nil, apperr.BadRequest("图片下载地址不在允许的网络范围")
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
		if err != nil {
			return nil, apperr.BadRequest("图片下载地址无效")
		}
		req.Header.Set("Accept-Encoding", "identity")
		if hop == 0 && sameImageOrigin(p.endpoint, target) {
			req.Header.Set("Authorization", "Bearer "+p.key)
		}
		dst := net.JoinHostPort(addrs[0].Unmap().String(), effectivePort(target))
		tr := &http.Transport{DisableKeepAlives: true, DisableCompression: true, TLSHandshakeTimeout: 15 * time.Second,
			DialContext: func(dialCtx context.Context, network, _ string) (net.Conn, error) {
				return dialImageTarget(dialCtx, network, dst, p.proxy)
			},
		}
		resp, err := tr.RoundTrip(req)
		if err != nil {
			var rejected *apperr.Error
			if errors.As(err, &rejected) {
				return nil, rejected
			}
			return nil, errors.New("图片下载连接失败")
		}
		switch resp.StatusCode {
		case 301, 302, 303, 307, 308:
			location := resp.Header.Get("Location")
			if err := closeImageBody(resp); err != nil {
				return nil, err
			}
			if hop == 5 || location == "" {
				return nil, apperr.BadRequest("图片下载重定向无效")
			}
			next, err := target.Parse(location)
			if err != nil {
				return nil, apperr.BadRequest("图片下载重定向无效")
			}
			target = next
		case http.StatusOK:
			if resp.ContentLength > maxResultBytes {
				return nil, errors.Join(apperr.BadRequest("图片超过 32 MiB"), closeImageBody(resp))
			}
			data, readErr := boundedRead(resp.Body, maxResultBytes)
			if err := resp.Body.Close(); err != nil && readErr == nil {
				return nil, errors.New("图片下载未能完整结束")
			}
			return data, readErr
		default:
			if err := closeImageBody(resp); err != nil {
				return nil, err
			}
			msg := fmt.Sprintf("图片下载返回 HTTP %d", resp.StatusCode)
			if resp.StatusCode == 408 || resp.StatusCode == 429 || resp.StatusCode >= 500 {
				return nil, errors.New(msg)
			}
			return nil, apperr.BadRequest(msg)
		}
	}
}

func closeImageBody(resp *http.Response) error {
	if err := resp.Body.Close(); err != nil {
		return errors.New("关闭图片下载响应失败")
	}
	return nil
}

type tunnelConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c *tunnelConn) Read(p []byte) (int, error) { return c.reader.Read(p) }

func dialImageTarget(ctx context.Context, network, target string, proxy *url.URL) (net.Conn, error) {
	dialer := net.Dialer{Timeout: 15 * time.Second}
	if proxy == nil {
		return dialer.DialContext(ctx, network, target)
	}
	conn, err := dialer.DialContext(ctx, network, proxy.Host)
	if err != nil {
		return nil, err
	}
	tunnel, err := connectImageProxy(ctx, conn, target, proxy.User)
	if err != nil {
		return nil, errors.Join(err, conn.Close())
	}
	return tunnel, nil
}

func connectImageProxy(ctx context.Context, conn net.Conn, target string, user *url.Userinfo) (tunnel net.Conn, err error) {
	if err := conn.SetDeadline(time.Now().Add(15 * time.Second)); err != nil {
		return nil, err
	}
	// 取消握手时唤醒阻塞的读写；返回前等待截止时间更新，避免影响接管隧道的 Transport。
	interrupted := make(chan error, 1)
	stop := context.AfterFunc(ctx, func() { interrupted <- conn.SetDeadline(time.Now()) })
	defer func() {
		if !stop() {
			tunnel = nil
			err = errors.Join(err, ctx.Err(), <-interrupted)
		}
	}()
	req := http.Request{Method: http.MethodConnect, URL: &url.URL{Opaque: target}, Host: target, Header: make(http.Header)}
	if user != nil {
		password, _ := user.Password()
		token := base64.StdEncoding.EncodeToString([]byte(user.Username() + ":" + password))
		req.Header.Set("Proxy-Authorization", "Basic "+token)
	}
	if err := req.Write(conn); err != nil {
		return nil, err
	}
	reader := bufio.NewReader(conn)
	resp, err := http.ReadResponse(reader, &req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusProxyAuthRequired || resp.StatusCode == http.StatusForbidden {
			return nil, apperr.BadRequest("HTTP 代理未授权图片下载")
		}
		return nil, errors.New("HTTP 代理未能建立图片下载隧道")
	}
	if err := conn.SetDeadline(time.Time{}); err != nil {
		return nil, err
	}
	return &tunnelConn{Conn: conn, reader: reader}, nil
}
