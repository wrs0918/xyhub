package xianyu

import (
	"bytes"
	"context"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/wrs0918/xyhub/internal/security"
)

const (
	ImageUploadURL      = "https://stream-upload.goofish.com/api/upload.api?floderId=0&appkey=fleamarket&_input_charset=utf-8"
	maxRemoteImageBytes = 20 * 1024 * 1024
	maxRemoteVideoBytes = 200 * 1024 * 1024
)

var sharedSafeMediaClient = func() *http.Client {
	c := security.NewSafeHTTPClient(90*time.Second, false)
	c.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return c
}()

var allowedImageExts = map[string]bool{
	".jpg":  true,
	".jpeg": true,
	".png":  true,
	".webp": true,
	".gif":  true,
	".bmp":  true,
}

// ResolveLocalMediaPath resolves /uploads/..., /listing_images/..., /static/..., or local file paths.
func ResolveLocalMediaPath(value, staticRoot string) string {
	norm := strings.ReplaceAll(strings.TrimSpace(value), "\\", "/")
	if strings.HasPrefix(norm, "/uploads/") || strings.HasPrefix(norm, "uploads/") {
		rel := strings.TrimPrefix(strings.TrimPrefix(norm, "/"), "uploads/")
		var candidates []string
		if staticRoot != "" {
			candidates = append(candidates,
				filepath.Join(staticRoot, "uploads", rel),
				filepath.Join(staticRoot, rel),
			)
		}
		candidates = append(candidates,
			filepath.Join("data", "uploads", rel),
			filepath.Join("uploads", rel),
		)
		for _, c := range candidates {
			if info, err := os.Stat(c); err == nil && !info.IsDir() {
				return c
			}
		}
		if len(candidates) > 0 {
			return candidates[0]
		}
	}
	if strings.HasPrefix(norm, "/listing_images/") || strings.HasPrefix(norm, "listing_images/") {
		rel := strings.TrimPrefix(strings.TrimPrefix(norm, "/"), "listing_images/")
		var candidates []string
		if staticRoot != "" {
			candidates = append(candidates, filepath.Join(staticRoot, "listing_images", rel))
		}
		candidates = append(candidates,
			filepath.Join("data", "listing_images", rel),
			filepath.Join("listing_images", rel),
		)
		for _, c := range candidates {
			if info, err := os.Stat(c); err == nil && !info.IsDir() {
				return c
			}
		}
		if len(candidates) > 0 {
			return candidates[0]
		}
	}
	if strings.HasPrefix(norm, "/static/") || strings.HasPrefix(norm, "static/") {
		rel := strings.TrimPrefix(strings.TrimPrefix(norm, "/"), "static/")
		if staticRoot != "" {
			return filepath.Join(staticRoot, rel)
		}
		return filepath.Join("static", rel)
	}
	if info, err := os.Stat(norm); err == nil && !info.IsDir() {
		return norm
	}
	if !filepath.IsAbs(norm) && staticRoot != "" {
		cand := filepath.Join(staticRoot, norm)
		if info, err := os.Stat(cand); err == nil && !info.IsDir() {
			return cand
		}
	}
	return norm
}

// UploadPublishImage reads a local or remote image and uploads it to Goofish stream-upload.
func UploadPublishImage(ctx context.Context, value, cookie, staticRoot string, opts *MTOPOptions) (map[string]any, error) {
	content, name, contentType, err := readImageBytes(ctx, value, staticRoot, opts)
	if err != nil {
		return nil, err
	}
	return UploadPublishImageContent(ctx, content, name, cookie, contentType, opts)
}

// UploadPublishImageContent uploads in-memory image bytes to Goofish stream-upload and returns
// an imageInfoDOList entry suitable for idleitem.publish / idleitem.edit.
func UploadPublishImageContent(ctx context.Context, content []byte, name, cookie, contentType string, opts *MTOPOptions) (map[string]any, error) {
	if len(content) == 0 {
		return nil, fmt.Errorf("图片文件为空")
	}
	if contentType == "" {
		contentType = imageContentTypeFor(name)
	}
	width, height := decodeImageDimensions(content)
	ext := strings.ToLower(filepath.Ext(name))
	if !allowedImageExts[ext] {
		ext = ".jpg"
	}
	filename := "publish_api_" + strings.ReplaceAll(uuid.New().String(), "-", "") + ext

	var bodyBuf bytes.Buffer
	mw := multipart.NewWriter(&bodyBuf)
	h := make(textproto.MIMEHeader)
	h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="file"; filename="%s"`, filename))
	h.Set("Content-Type", contentType)
	part, err := mw.CreatePart(h)
	if err != nil {
		return nil, fmt.Errorf("构造图片上传表单失败：%w", err)
	}
	if _, err := part.Write(content); err != nil {
		return nil, fmt.Errorf("写入图片上传表单失败：%w", err)
	}
	if err := mw.Close(); err != nil {
		return nil, fmt.Errorf("关闭图片上传表单失败：%w", err)
	}

	uploadURL := ImageUploadURL
	var client *http.Client
	if opts != nil && opts.HTTPClient != nil {
		client = opts.HTTPClient
	} else {
		client = newPooledHTTPClient(90 * time.Second)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, uploadURL, &bodyBuf)
	if err != nil {
		return nil, fmt.Errorf("闲鱼图片上传请求失败：%w", err)
	}
	req.Header.Set("Accept", "*/*")
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Cookie", cookie)
	req.Header.Set("Origin", SellerOrigin)
	req.Header.Set("Referer", SellerReferer)
	req.Header.Set("User-Agent", DefaultUserAgent)
	req.Header.Set("X-Requested-With", "XMLHttpRequest")

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("闲鱼图片上传请求失败：%w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("读取图片上传响应失败：%w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("闲鱼图片上传失败：HTTP %d", resp.StatusCode)
	}

	var res map[string]any
	if err := UnmarshalJSONPreserveInts(raw, &res); err != nil {
		return nil, fmt.Errorf("闲鱼图片上传返回不是有效JSON")
	}
	uploaded := asMap(res["object"])
	uploadedURL := strings.TrimSpace(mapStr(uploaded, "url"))
	if uploaded == nil || uploadedURL == "" || res["success"] != true {
		return nil, fmt.Errorf("闲鱼图片上传失败：接口未返回有效图片地址")
	}

	pixW, pixH := width, height
	if pix := strings.ToLower(strings.TrimSpace(asString(uploaded["pix"]))); strings.Contains(pix, "x") {
		parts := strings.SplitN(pix, "x", 2)
		if w, err1 := strconv.Atoi(strings.TrimSpace(parts[0])); err1 == nil && w > 0 {
			if ht, err2 := strconv.Atoi(strings.TrimSpace(parts[1])); err2 == nil && ht > 0 {
				pixW, pixH = w, ht
			}
		}
	}
	if pixW <= 0 {
		pixW = 800
	}
	if pixH <= 0 {
		pixH = 800
	}

	return map[string]any{
		"extraInfo":  map[string]any{"isH": "false", "isT": "false", "raw": "false"},
		"isQrCode":   false,
		"url":        uploadedURL,
		"heightSize": pixH,
		"widthSize":  pixW,
		"major":      false,
		"type":       0,
		"status":     "done",
	}, nil
}

func readImageBytes(ctx context.Context, value, staticRoot string, opts *MTOPOptions) ([]byte, string, string, error) {
	norm := strings.TrimSpace(value)
	low := strings.ToLower(norm)
	if strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://") {
		var client *http.Client
		if opts != nil && opts.HTTPClient != nil {
			cp := *opts.HTTPClient
			cp.CheckRedirect = func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			}
			client = &cp
		} else {
			if _, err := security.ValidateURL(ctx, norm, security.SSRFOptions{AllowPrivate: false, ResolveDNS: true}); err != nil {
				return nil, "", "", fmt.Errorf("远程图片地址不安全：%w", err)
			}
			client = sharedSafeMediaClient
		}
		var lastStatus int
		delays := []time.Duration{time.Second, 3 * time.Second}
		for attempt := 0; attempt <= len(delays); attempt++ {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, norm, nil)
			if err != nil {
				return nil, "", "", fmt.Errorf("远程图片下载失败：%w", err)
			}
			req.Header.Set("Accept", "image/jpeg,image/png,image/*;q=0.8,*/*;q=0.5")
			req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9")
			req.Header.Set("Referer", "https://www.goofish.com/")
			req.Header.Set("User-Agent", DefaultUserAgent)

			resp, err := client.Do(req)
			if err != nil {
				return nil, "", "", fmt.Errorf("远程图片下载失败：%w", err)
			}
			data, readErr := io.ReadAll(io.LimitReader(resp.Body, maxRemoteImageBytes+1))
			_ = resp.Body.Close()
			if readErr != nil {
				return nil, "", "", fmt.Errorf("远程图片读取失败：%w", readErr)
			}
			if len(data) > maxRemoteImageBytes {
				return nil, "", "", fmt.Errorf("远程图片过大（超过 %dMB 上限）", maxRemoteImageBytes/(1024*1024))
			}
			lastStatus = resp.StatusCode
			if resp.StatusCode == http.StatusOK && len(data) > 0 {
				ct := strings.TrimSpace(strings.SplitN(resp.Header.Get("Content-Type"), ";", 2)[0])
				u, _ := url.Parse(norm)
				name := filepath.Base(u.Path)
				if name == "" || name == "." || name == "/" {
					name = "publish-image.jpg"
				}
				if ct == "" {
					ct = imageContentTypeFor(name)
				}
				return data, name, ct, nil
			}
			if !isRetryableDownloadStatus(lastStatus) || attempt >= len(delays) {
				break
			}
			sleepWithCtx(ctx, delays[attempt])
		}
		return nil, "", "", fmt.Errorf("远程图片下载失败：HTTP %d", lastStatus)
	}

	p := ResolveLocalMediaPath(norm, staticRoot)
	data, err := os.ReadFile(p)
	if err != nil {
		return nil, "", "", fmt.Errorf("读取图片失败：%s，%w", p, err)
	}
	if len(data) == 0 {
		return nil, "", "", fmt.Errorf("图片文件为空：%s", p)
	}
	return data, filepath.Base(p), imageContentTypeFor(p), nil
}

func isRetryableDownloadStatus(code int) bool {
	switch code {
	case 420, 429, 500, 502, 503, 504:
		return true
	default:
		return false
	}
}

func imageContentTypeFor(name string) string {
	ct := mime.TypeByExtension(strings.ToLower(filepath.Ext(name)))
	if strings.HasPrefix(ct, "image/") {
		return ct
	}
	return "image/jpeg"
}

func decodeImageDimensions(content []byte) (int, int) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(content))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return 800, 800
	}
	return cfg.Width, cfg.Height
}
