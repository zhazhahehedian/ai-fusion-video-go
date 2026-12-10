package generation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/zhazhahehedian/ai-fusion-video-go/internal/apperr"
	"github.com/zhazhahehedian/ai-fusion-video-go/internal/sqlcdb"
)

type imageSnapshot struct {
	ID          int64                      `json:"id"`
	Code        string                     `json:"code"`
	ModelType   int                        `json:"modelType"`
	Protocol    string                     `json:"modelProtocol"`
	APIConfigID int64                      `json:"apiConfigId"`
	Config      map[string]json.RawMessage `json:"config"`
}

type imageProvider struct {
	endpoint *url.URL
	key      string
	proxy    *url.URL
}

func validHost(host string) bool {
	if addr, err := netip.ParseAddr(host); err == nil {
		return addr.Zone() == ""
	}
	host = strings.TrimSuffix(host, ".")
	if len(host) == 0 || len(host) > 253 {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, c := range strings.ToLower(label) {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return true
}

func validHTTPAddress(u *url.URL) bool {
	if (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.Fragment != "" || !validHost(u.Hostname()) || strings.HasSuffix(u.Host, ":") {
		return false
	}
	if strings.HasPrefix(u.Host, "[") {
		ip, err := netip.ParseAddr(u.Hostname())
		if err != nil || !ip.Is6() {
			return false
		}
	} else if strings.Count(u.Host, ":") > 1 {
		return false
	}
	if port := u.Port(); port != "" {
		p, err := strconv.ParseUint(port, 10, 16)
		return err == nil && p != 0
	}
	return true
}

func imageEndpoint(raw, platform string, appendV1 bool) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		raw = "https://api.openai.com"
	}
	u, err := url.Parse(raw)
	if err != nil || !validHTTPAddress(u) || u.RawQuery != "" || u.ForceQuery || strings.ContainsAny(raw, "#\\ \t\r\n") {
		return nil, errors.New("图片供应商 API 地址无效")
	}
	root := strings.TrimRight(raw, "/")
	switch lower := strings.ToLower(root); {
	case strings.HasSuffix(lower, "/images/generations"):
	case strings.HasSuffix(lower, "/v1") || (strings.EqualFold(strings.TrimSpace(platform), "openai_compatible") && !appendV1):
		root += "/images/generations"
	default:
		root += "/v1/images/generations"
	}
	return url.Parse(root)
}

func configuredProvider(row sqlcdb.GetImageProviderRow) (imageProvider, error) {
	endpoint, err := imageEndpoint(row.ApiUrl.String, row.Platform.String, row.AutoAppendV1Path != 0)
	if err != nil {
		return imageProvider{}, err
	}
	key := strings.TrimSpace(row.ApiKey.String)
	if key == "" || strings.IndexFunc(key, func(c rune) bool { return c < 33 || c > 126 }) >= 0 {
		return imageProvider{}, errors.New("图片供应商 API 密钥缺失或无效")
	}
	p := imageProvider{endpoint: endpoint, key: key}
	switch strings.ToLower(strings.TrimSpace(row.ProxyType.String)) {
	case "", "none":
		return p, nil
	case "http":
		host := strings.TrimSpace(row.ProxyHost.String)
		port := row.ProxyPort.Int32
		if !validHost(host) || !row.ProxyPort.Valid || port < 1 || port > 65535 {
			return imageProvider{}, errors.New("图片供应商 HTTP 代理地址无效")
		}
		p.proxy = &url.URL{Scheme: "http", Host: net.JoinHostPort(host, strconv.Itoa(int(port)))}
		user := strings.TrimSpace(row.ProxyUsername.String)
		if strings.Contains(user, ":") || (user == "" && row.ProxyPassword.String != "") {
			return imageProvider{}, errors.New("图片供应商代理认证配置无效")
		}
		if user != "" {
			p.proxy.User = url.UserPassword(user, row.ProxyPassword.String)
		}
		return p, nil
	default:
		return imageProvider{}, errors.New("不支持该图片供应商代理类型")
	}
}

func configText(cfg map[string]json.RawMessage, keys ...string) (string, error) {
	for _, key := range keys {
		raw := cfg[key]
		if len(raw) == 0 || string(raw) == "null" {
			continue
		}
		var value string
		if err := json.Unmarshal(raw, &value); err != nil {
			return "", fmt.Errorf("模型配置 %s 必须是字符串", key)
		}
		if v := strings.TrimSpace(value); v != "" {
			return v, nil
		}
	}
	return "", nil
}

func configInt(cfg map[string]json.RawMessage, keys ...string) (int, bool, error) {
	for _, key := range keys {
		raw := cfg[key]
		if len(raw) == 0 || string(raw) == "null" {
			continue
		}
		var number json.Number
		if err := json.Unmarshal(raw, &number); err != nil {
			return 0, false, fmt.Errorf("模型配置 %s 必须是整数", key)
		}
		n, err := strconv.Atoi(number.String())
		if err != nil {
			return 0, false, fmt.Errorf("模型配置 %s 必须是整数", key)
		}
		return n, true, nil
	}
	return 0, false, nil
}

var pixelSize = regexp.MustCompile(`^[1-9][0-9]*x[1-9][0-9]*$`)

func normalizeSize(s string) string {
	return strings.ReplaceAll(strings.ToLower(strings.TrimSpace(s)), "*", "x")
}

// 按冻结 JSON 中的声明顺序遍历档位及比例，只读取值。
func firstImageSize(d *json.Decoder) (string, error) {
	t, err := d.Token()
	if err != nil {
		return "", err
	}
	switch v := t.(type) {
	case string:
		if size := normalizeSize(v); pixelSize.MatchString(size) {
			return size, nil
		}
	case json.Delim:
		for d.More() {
			if v == '{' {
				if _, err := d.Token(); err != nil {
					return "", err
				}
			}
			size, err := firstImageSize(d)
			if err != nil || size != "" {
				return size, err
			}
		}
		_, err = d.Token()
	}
	return "", err
}

// 档位和比例来自模型冻结配置。一个档位有多个比例时沿用声明次序。
func tierImageSize(raw json.RawMessage, tier, ratio string) (string, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	if token, err := d.Token(); err != nil || token != json.Delim('{') {
		return "", errors.New("模型图片尺寸档位必须是对象")
	}
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return "", err
		}
		var sizes json.RawMessage
		if err := d.Decode(&sizes); err != nil {
			return "", err
		}
		if !strings.EqualFold(key.(string), tier) {
			continue
		}
		ratios := json.NewDecoder(bytes.NewReader(sizes))
		if token, err := ratios.Token(); err != nil || token != json.Delim('{') {
			return "", errors.New("模型档位的画面比例必须是对象")
		}
		first := ""
		for ratios.More() {
			key, err := ratios.Token()
			if err != nil {
				return "", err
			}
			var value string
			if err := ratios.Decode(&value); err != nil {
				return "", errors.New("模型档位的图片尺寸无效")
			}
			size := normalizeSize(value)
			if !pixelSize.MatchString(size) {
				return "", errors.New("模型档位的图片尺寸无效")
			}
			if ratio != "" && strings.EqualFold(key.(string), ratio) {
				return size, nil
			}
			if first == "" {
				first = size
			}
		}
		if first != "" && ratio == "" {
			return first, nil
		}
	}
	return "", errors.New("默认图片档位或画面比例未配置对应尺寸")
}

func defaultImageSize(cfg map[string]json.RawMessage) (string, error) {
	tier, err := configText(cfg, "defaultSizeTier", "defaultResolutionTier")
	if err != nil {
		return "", err
	}
	if tier != "" {
		ratio, err := configText(cfg, "defaultAspectRatio")
		if err != nil {
			return "", err
		}
		return tierImageSize(cfg["supportedSizes"], tier, ratio)
	}
	size, err := configText(cfg, "defaultSize")
	if err != nil {
		return "", err
	}
	if size != "" {
		size = normalizeSize(size)
		if !pixelSize.MatchString(size) {
			return "", errors.New("图片模型默认尺寸无效")
		}
		return size, nil
	}
	w, hasW, err := configInt(cfg, "defaultWidth", "width")
	if err != nil {
		return "", err
	}
	h, hasH, err := configInt(cfg, "defaultHeight", "height")
	if err != nil {
		return "", err
	}
	if hasW || hasH {
		if w <= 0 || h <= 0 {
			return "", errors.New("图片模型默认宽高无效")
		}
		return fmt.Sprintf("%dx%d", w, h), nil
	}
	if raw := cfg["supportedSizes"]; len(raw) != 0 && string(raw) != "null" {
		size, err := firstImageSize(json.NewDecoder(bytes.NewReader(raw)))
		if err != nil || size == "" {
			return "", errors.New("图片模型尺寸列表无有效尺寸")
		}
		return size, nil
	}
	return "1024x1024", nil
}

func imageRequestBody(model imageSnapshot, prompt string, n int) ([]byte, error) {
	async, err := imageConfigBool(model.Config, "asyncMode", "useAsyncMode", "asyncTaskMode", "enableAsyncTask", "asyncEnabled")
	if err != nil {
		return nil, err
	}
	if async {
		return nil, errors.New("同步 OpenAI 图片协议不支持异步模式")
	}
	size, err := defaultImageSize(model.Config)
	if err != nil {
		return nil, err
	}
	body := map[string]any{"model": model.Code, "prompt": prompt, "n": n, "size": size}
	fields := [][]string{{"quality", "quality", "imageQuality"}, {"background", "background"}, {"moderation", "moderation"},
		{"output_format", "outputFormat", "output_format"}, {"user", "user", "endUser", "end_user"}}
	if !strings.HasPrefix(strings.ToLower(path.Base(strings.TrimSpace(model.Code))), "gpt-image-") {
		fields = append(fields, []string{"response_format", "responseFormat", "response_format"}, []string{"style", "style"})
	}
	for _, field := range fields {
		v, err := configText(model.Config, field[1:]...)
		if err != nil {
			return nil, err
		}
		if v != "" {
			body[field[0]] = v
		}
	}
	format, _ := body["output_format"].(string)
	if strings.EqualFold(format, "jpeg") || strings.EqualFold(format, "webp") {
		n, ok, err := configInt(model.Config, "outputCompression", "output_compression")
		if err != nil {
			return nil, err
		}
		if ok {
			if n < 0 || n > 100 {
				return nil, errors.New("图片输出压缩率无效")
			}
			body["output_compression"] = n
		}
	}
	return json.Marshal(body)
}

// 回执只持久化提取的输出，不保存头、凭据或供应商的错误正文。
type imageSource struct {
	URL    string `json:"url,omitempty"`
	Base64 string `json:"b64_json,omitempty"`
}

type imageReceipt struct {
	Outputs []imageSource `json:"outputs"`
}

func parseImageResponse(data []byte) (imageReceipt, error) {
	var envelope struct {
		Error json.RawMessage `json:"error"`
		Data  json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil {
		return imageReceipt{}, errors.New("图片供应商响应不是有效 JSON")
	}
	if len(envelope.Error) != 0 && string(envelope.Error) != "null" {
		return imageReceipt{}, errors.New("图片供应商返回错误")
	}
	entries := json.NewDecoder(bytes.NewReader(envelope.Data))
	if token, err := entries.Token(); err != nil || token != json.Delim('[') {
		return imageReceipt{}, errors.New("图片供应商输出格式错误")
	}
	var receipt imageReceipt
	for entries.More() {
		var entry struct {
			URL    string          `json:"url"`
			Base64 json.RawMessage `json:"b64_json"`
		}
		if err := entries.Decode(&entry); err != nil {
			return imageReceipt{}, errors.New("图片供应商输出项格式错误")
		}
		if link := strings.TrimSpace(entry.URL); link != "" {
			receipt.Outputs = append(receipt.Outputs, imageSource{URL: link})
			continue
		}
		if len(entry.Base64) != 0 {
			var encoded string
			if err := json.Unmarshal(entry.Base64, &encoded); err != nil {
				return imageReceipt{}, errors.New("图片供应商 Base64 字段格式错误")
			}
			if encoded = strings.TrimSpace(encoded); encoded != "" {
				receipt.Outputs = append(receipt.Outputs, imageSource{Base64: encoded})
			}
		}
	}
	if len(receipt.Outputs) == 0 {
		return receipt, errors.New("图片供应商未返回有效输出")
	}
	return receipt, nil
}

func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

func boundedRead(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, errors.New("读取远端响应中断")
	}
	if int64(len(data)) > limit {
		return nil, apperr.BadRequest("远端响应超过大小上限")
	}
	return data, nil
}

func (p imageProvider) submit(ctx context.Context, body []byte, timeout time.Duration) (receipt imageReceipt, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpoint.String(), bytes.NewReader(body))
	if err != nil {
		return receipt, errors.New("创建图片供应商请求失败")
	}
	req.GetBody = nil
	req.Header.Set("Authorization", "Bearer "+p.key)
	req.Header.Set("Content-Type", "application/json")
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	tr := &http.Transport{Protocols: protocols, DisableKeepAlives: true, TLSHandshakeTimeout: 15 * time.Second}
	if p.proxy != nil {
		tr.Proxy = http.ProxyURL(p.proxy)
	}
	client := http.Client{Timeout: timeout, Transport: tr, CheckRedirect: noRedirect}
	resp, err := client.Do(req)
	if err != nil {
		return receipt, errors.New("图片供应商请求未得到确认")
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil && err == nil {
			err = errors.New("图片供应商响应未完整接收")
		}
	}()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return receipt, fmt.Errorf("图片供应商返回 HTTP %d", resp.StatusCode)
	}
	data, err := boundedRead(resp.Body, 64<<20)
	if err != nil {
		return receipt, err
	}
	return parseImageResponse(data)
}
