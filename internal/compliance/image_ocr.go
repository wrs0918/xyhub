package compliance

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/security"
	"github.com/wrs0918/xyhub/internal/types"
)

const (
	maxOCRImageBytes = 8 * 1024 * 1024
	ocrHTTPTimeout   = 20 * time.Second
)

var (
	ocrURLRe = regexp.MustCompile(`(?i)(?:https?://\S+|www\.[a-z0-9.-]+\.[a-z]{2,}\S*|\b(?:drive\.google\.com|docs\.google\.com|pan\.baidu\.com|yun\.baidu\.com|pan\.quark\.cn|aliyundrive\.com|alipan\.com|123pan\.com|lanzou[a-z]*\.com|mega\.nz|dropbox\.com|t\.me)/\S*)`)
	ocrEmailRe = regexp.MustCompile(`(?i)[a-z0-9._%+\-]+@[a-z0-9.\-]+\.[a-z]{2,}`)
	ocrPhoneRe = regexp.MustCompile(`(?:^|[^0-9])(1[3-9]\d{9})(?:$|[^0-9])`)
	ocrHandleRe = regexp.MustCompile(`(?:^|[^A-Za-z0-9_])@[A-Za-z0-9_]{3,}`)
	ocrContactRe = regexp.MustCompile(`(?i)(?:微\s*信|V\s*信|VX|WeChat|QQ|扣扣|电报|Telegram|\bTG\b|加\s*V|扫码|扫一扫)`)
)

// ImageOCRFallbackAI carries fallback OpenAI-compatible credentials (e.g. from xianyu.AIConfig).
type ImageOCRFallbackAI struct {
	BaseURL    string
	APIKey     string
	Model      string
	ProxyURL   string
	HTTPClient *http.Client
}

// ImageOCRConfig configures Vision/AI HTTP OCR main-image compliance scanning.
type ImageOCRConfig struct {
	Enabled             bool
	BaseURL             string
	APIKey              string
	Model               string
	ProxyURL            string
	HTTPClient          *http.Client
	loadedFromStore     bool
	explicitBaseOrModel bool
}

// IsConfigured reports whether BaseURL, APIKey, and Model are all non-empty.
func (c ImageOCRConfig) IsConfigured() bool {
	return strings.TrimSpace(c.BaseURL) != "" &&
		strings.TrimSpace(c.APIKey) != "" &&
		strings.TrimSpace(c.Model) != ""
}

// HasExplicitConfig reports whether image_ocr_model or image_ocr_base_url was explicitly
// configured (distinct from merely inheriting a possibly text-only ai_model).
func (c ImageOCRConfig) HasExplicitConfig() bool {
	if c.loadedFromStore {
		return c.explicitBaseOrModel
	}
	return strings.TrimSpace(c.Model) != "" || strings.TrimSpace(c.BaseURL) != ""
}

// ImageOCRResult represents the outcome of scanning a main image via Vision/AI OCR.
type ImageOCRResult struct {
	Passed         bool                  `json:"passed"`
	Skipped        bool                  `json:"skipped,omitempty"`
	ConfigMissing  bool                  `json:"config_missing,omitempty"`
	Verdict        string                `json:"verdict"` // pass | block
	Reason         string                `json:"reason,omitempty"`
	ExtractedText  string                `json:"extracted_text,omitempty"`
	HasQRCode      bool                  `json:"has_qr_code"`
	HasContactInfo bool                  `json:"has_contact_info"`
	HasExternalURL bool                  `json:"has_external_url"`
	HasWatermark   bool                  `json:"has_watermark"`
	RiskNotes      string                `json:"risk_notes,omitempty"`
	ComplianceHits []types.ComplianceHit `json:"compliance_hits,omitempty"`
	Warnings       []string              `json:"warnings,omitempty"`
}

// LoadImageOCRConfig reads image_ocr_* settings from store (decrypting encrypted values via OpenSecret),
// falling back to effective AI settings while ensuring ai_api_key is never leaked to a foreign base URL.
func LoadImageOCRConfig(ctx context.Context, store *db.Store, fallbackAI ImageOCRFallbackAI) ImageOCRConfig {
	cfg := ImageOCRConfig{
		BaseURL:         strings.TrimSpace(fallbackAI.BaseURL),
		APIKey:          strings.TrimSpace(fallbackAI.APIKey),
		Model:           strings.TrimSpace(fallbackAI.Model),
		ProxyURL:        strings.TrimSpace(fallbackAI.ProxyURL),
		HTTPClient:      fallbackAI.HTTPClient,
		loadedFromStore: store != nil,
	}
	if store == nil {
		return cfg
	}

	effAI := fallbackAI
	if v, ok, err := store.GetSetting(ctx, "ai_base_url", ""); err == nil && ok && strings.TrimSpace(v) != "" {
		effAI.BaseURL = strings.TrimSpace(v)
	}
	if v, ok, err := store.GetSetting(ctx, "ai_api_key", ""); err == nil && ok && strings.TrimSpace(v) != "" {
		if opened, oErr := store.OpenSecret(strings.TrimSpace(v)); oErr == nil {
			effAI.APIKey = strings.TrimSpace(opened)
		}
	}
	if v, ok, err := store.GetSetting(ctx, "ai_model", ""); err == nil && ok && strings.TrimSpace(v) != "" {
		effAI.Model = strings.TrimSpace(v)
	}
	if v, ok, err := store.GetSetting(ctx, "ai_proxy_url", ""); err == nil && ok && strings.TrimSpace(v) != "" {
		if opened, oErr := store.OpenSecret(strings.TrimSpace(v)); oErr == nil {
			effAI.ProxyURL = strings.TrimSpace(opened)
		}
	}

	if v, ok, err := store.GetSetting(ctx, "image_ocr_enabled", ""); err == nil && ok {
		cfg.Enabled = parseOCRBool(v)
	}

	var rawBase, rawKey, rawModel, rawProxy string
	if v, ok, err := store.GetSetting(ctx, "image_ocr_base_url", ""); err == nil && ok {
		rawBase = strings.TrimSpace(v)
	}
	if v, ok, err := store.GetSetting(ctx, "image_ocr_api_key", ""); err == nil && ok {
		rawKey = strings.TrimSpace(v)
		if opened, oErr := store.OpenSecret(rawKey); oErr == nil {
			rawKey = strings.TrimSpace(opened)
		}
	}
	if v, ok, err := store.GetSetting(ctx, "image_ocr_model", ""); err == nil && ok {
		rawModel = strings.TrimSpace(v)
	}
	if v, ok, err := store.GetSetting(ctx, "image_ocr_proxy_url", ""); err == nil && ok {
		rawProxy = strings.TrimSpace(v)
		if opened, oErr := store.OpenSecret(rawProxy); oErr == nil {
			rawProxy = strings.TrimSpace(opened)
		}
	}

	cfg.explicitBaseOrModel = rawBase != "" || rawModel != ""

	if rawBase != "" {
		cfg.BaseURL = rawBase
	} else {
		cfg.BaseURL = strings.TrimSpace(effAI.BaseURL)
	}
	if rawModel != "" {
		cfg.Model = rawModel
	} else {
		cfg.Model = strings.TrimSpace(effAI.Model)
	}
	if rawProxy != "" {
		cfg.ProxyURL = rawProxy
	} else {
		cfg.ProxyURL = strings.TrimSpace(effAI.ProxyURL)
	}

	if rawKey != "" {
		cfg.APIKey = rawKey
	} else {
		normOCRBase := normalizeOCRBaseURL(rawBase)
		normEffBase := normalizeOCRBaseURL(effAI.BaseURL)
		if rawBase == "" || (normEffBase != "" && strings.EqualFold(normOCRBase, normEffBase)) {
			cfg.APIKey = strings.TrimSpace(effAI.APIKey)
		} else {
			cfg.APIKey = ""
		}
	}

	return cfg
}

// ScanImageBytesWithOCR scans raw image bytes using the configured Vision/AI HTTP API
// and applies compliance + contact/URL checks to any extracted text.
// Fails closed whenever Enabled=true and configuration, image decoding, SSRF, or API fails.
func ScanImageBytesWithOCR(ctx context.Context, store *db.Store, cfg ImageOCRConfig, imgBytes []byte) (ImageOCRResult, error) {
	if !cfg.Enabled {
		return ImageOCRResult{
			Passed:  true,
			Skipped: true,
			Verdict: VerdictPass,
		}, nil
	}
	if !cfg.IsConfigured() {
		reason := "已开启主图 OCR 合规扫描，但未配置有效的 Vision/AI 模型接口"
		return ImageOCRResult{
			Passed:        false,
			ConfigMissing: true,
			Verdict:       VerdictBlock,
			Reason:        reason,
		}, errors.New(reason)
	}

	mimeType, vErr := validateOCRImageBytes(imgBytes)
	if vErr != nil {
		return ImageOCRResult{
			Passed:  false,
			Verdict: VerdictBlock,
			Reason:  vErr.Error(),
		}, vErr
	}

	baseURL := strings.TrimRight(normalizeOCRBaseURL(cfg.BaseURL), "/")
	endpoint := baseURL + "/chat/completions"
	allowPrivate := cfg.HTTPClient != nil
	validatedEndpoint, ssrfErr := security.ValidateURL(ctx, endpoint, security.SSRFOptions{
		AllowPrivate: allowPrivate,
		ResolveDNS:   !allowPrivate,
		DNSTimeout:   5 * time.Second,
	})
	if ssrfErr != nil {
		reason := fmt.Sprintf("OCR 模型接口地址未通过安全校验: %s", scrubOCRSecrets(ssrfErr.Error(), cfg))
		return ImageOCRResult{
			Passed:  false,
			Verdict: VerdictBlock,
			Reason:  reason,
		}, errors.New(reason)
	}

	client := cfg.HTTPClient
	if client == nil {
		var cliErr error
		client, cliErr = buildOCRHTTPClient(cfg.ProxyURL, ocrHTTPTimeout)
		if cliErr != nil {
			reason := scrubOCRSecrets(cliErr.Error(), cfg)
			return ImageOCRResult{
				Passed:  false,
				Verdict: VerdictBlock,
				Reason:  reason,
			}, errors.New(reason)
		}
	}

	dataURI := "data:" + mimeType + ";base64," + base64.StdEncoding.EncodeToString(imgBytes)
	prompt := `请对这张电商商品主图进行 OCR 文字识别与合规风险审核。
严格返回 JSON 对象（不要附加任何 Markdown 代码块或解释），字段如下：
{
  "extracted_text": "图片中识别出的全部文字（无文字则返回空字符串）",
  "has_qr_code": false,
  "has_contact_info": false,
  "has_external_url": false,
  "has_watermark": false,
  "risk_notes": ""
}
判定规则：
- 若图片中出现任何二维码/小程序码/扫码引导，has_qr_code 设为 true。
- 若出现微信号/VX/QQ/手机号/邮箱/Telegram/@账号等站外联系方式，has_contact_info 设为 true。
- 若出现网址/域名/网盘链接，has_external_url 设为 true。
- 若出现明显第三方店铺水印/平台标识/盗图角标，has_watermark 设为 true。`

	model := strings.TrimSpace(cfg.Model)
	payload := map[string]any{
		"model": model,
		"messages": []map[string]any{
			{
				"role": "user",
				"content": []map[string]any{
					{"type": "text", "text": prompt},
					{"type": "image_url", "image_url": map[string]string{"url": dataURI}},
				},
			},
		},
		"response_format": map[string]string{"type": "json_object"},
	}
	maxTok := 500
	if isOCRThinkingHeavyModel(model) && maxTok < 1024 {
		maxTok = 1024
	}
	if isOCRReasoningModel(model) {
		payload["max_completion_tokens"] = maxTok
	} else {
		payload["temperature"] = 0.1
		payload["max_tokens"] = maxTok
	}

	reqBody, err := json.Marshal(payload)
	if err != nil {
		return ImageOCRResult{Passed: false, Verdict: VerdictBlock, Reason: "构造 OCR 请求失败"}, err
	}

	reqCtx, cancel := context.WithTimeout(ctx, ocrHTTPTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, validatedEndpoint, bytes.NewReader(reqBody))
	if err != nil {
		reason := fmt.Sprintf("构造 OCR 请求失败: %s", scrubOCRSecrets(err.Error(), cfg))
		return ImageOCRResult{Passed: false, Verdict: VerdictBlock, Reason: reason}, errors.New(reason)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(cfg.APIKey))

	resp, err := client.Do(req)
	if err != nil {
		reason := fmt.Sprintf("OCR 模型请求失败: %s", scrubOCRSecrets(err.Error(), cfg))
		return ImageOCRResult{Passed: false, Verdict: VerdictBlock, Reason: reason}, errors.New(reason)
	}
	defer resp.Body.Close()

	rawResp, err := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	if err != nil {
		reason := fmt.Sprintf("读取 OCR 模型响应失败: %s", scrubOCRSecrets(err.Error(), cfg))
		return ImageOCRResult{Passed: false, Verdict: VerdictBlock, Reason: reason}, errors.New(reason)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		reason := fmt.Sprintf("OCR 模型调用失败（HTTP %d）: %s", resp.StatusCode, truncateOCRRunes(scrubOCRSecrets(strings.TrimSpace(string(rawResp)), cfg), 240))
		return ImageOCRResult{Passed: false, Verdict: VerdictBlock, Reason: reason}, errors.New(reason)
	}

	var envelope struct {
		Choices []struct {
			Message struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(rawResp, &envelope); err != nil || len(envelope.Choices) == 0 {
		reason := "OCR 模型未返回有效响应"
		return ImageOCRResult{Passed: false, Verdict: VerdictBlock, Reason: reason}, errors.New(reason)
	}

	contentText := extractOCRMessageText(envelope.Choices[0].Message.Content)
	contentText = stripOCRMarkdownFences(contentText)
	if contentText == "" {
		reason := "OCR 模型返回内容为空"
		return ImageOCRResult{Passed: false, Verdict: VerdictBlock, Reason: reason}, errors.New(reason)
	}

	var parsed struct {
		ExtractedText  string `json:"extracted_text"`
		HasQRCode      bool   `json:"has_qr_code"`
		HasContactInfo bool   `json:"has_contact_info"`
		HasExternalURL bool   `json:"has_external_url"`
		HasWatermark   bool   `json:"has_watermark"`
		RiskNotes      string `json:"risk_notes"`
	}
	if err := json.Unmarshal([]byte(contentText), &parsed); err != nil {
		reason := fmt.Sprintf("OCR 模型返回非有效 JSON: %v", err)
		return ImageOCRResult{Passed: false, Verdict: VerdictBlock, Reason: reason}, errors.New(reason)
	}

	extracted := strings.TrimSpace(parsed.ExtractedText)
	var scanRes ScanResult
	if store != nil {
		var sErr error
		scanRes, sErr = ScanContentWithStore(ctx, store, extracted, "")
		if sErr != nil {
			scanRes = ScanContent(extracted, "")
		}
	} else {
		scanRes = ScanContent(extracted, "")
	}

	var blockReasons []string
	if parsed.HasQRCode {
		blockReasons = append(blockReasons, "主图包含二维码")
	}
	if parsed.HasContactInfo {
		blockReasons = append(blockReasons, "主图包含站外联系方式")
	}
	if parsed.HasExternalURL {
		blockReasons = append(blockReasons, "主图包含站外链接/域名")
	}
	if parsed.HasWatermark {
		blockReasons = append(blockReasons, "主图包含第三方水印")
	}

	hitBlockedRule := !scanRes.Passed || scanRes.Verdict == VerdictBlock
	var hitTerms []string
	for _, h := range scanRes.Hits {
		if h.Category == BucketTrafficDiversion || h.Category == BucketRedline || h.Category == BucketAISearchBlocked || h.Severity == "high" {
			hitBlockedRule = true
			if strings.TrimSpace(h.Term) != "" {
				hitTerms = append(hitTerms, strings.TrimSpace(h.Term))
			}
		}
	}
	if hitBlockedRule {
		if len(hitTerms) > 0 {
			blockReasons = append(blockReasons, fmt.Sprintf("主图文字命中合规拦截词「%s」", strings.Join(dedupStrings(hitTerms), "、")))
		} else {
			blockReasons = append(blockReasons, "主图文字命中平台红线或引流规则")
		}
	}

	if hasOCRContactOrURL(extracted) {
		blockReasons = append(blockReasons, "主图文字包含联系方式或外部网址")
	}

	res := ImageOCRResult{
		Passed:         len(blockReasons) == 0,
		Verdict:        VerdictPass,
		ExtractedText:  extracted,
		HasQRCode:      parsed.HasQRCode,
		HasContactInfo: parsed.HasContactInfo,
		HasExternalURL: parsed.HasExternalURL,
		HasWatermark:   parsed.HasWatermark,
		RiskNotes:      strings.TrimSpace(parsed.RiskNotes),
		ComplianceHits: scanRes.Hits,
		Warnings:       scanRes.Warnings,
	}
	if !res.Passed {
		res.Verdict = VerdictBlock
		res.Reason = strings.Join(dedupStrings(blockReasons), "；")
		if res.RiskNotes != "" && !strings.Contains(res.Reason, res.RiskNotes) {
			res.Reason += "（" + res.RiskNotes + "）"
		}
	}
	return res, nil
}

// ScanImageFileOrURLWithOCR safely loads an image from a local asset path (confined to
// {staticRoot}/uploads/... or {staticRoot}/listing_images/...) or an SSRF-validated HTTP(S) URL
// (20s timeout, 8MB cap) and scans it via ScanImageBytesWithOCR.
func ScanImageFileOrURLWithOCR(ctx context.Context, store *db.Store, cfg ImageOCRConfig, staticRoot, pathOrURL string) (ImageOCRResult, error) {
	if !cfg.Enabled {
		return ImageOCRResult{
			Passed:  true,
			Skipped: true,
			Verdict: VerdictPass,
		}, nil
	}
	if !cfg.IsConfigured() {
		reason := "已开启主图 OCR 合规扫描，但未配置有效的 Vision/AI 模型接口"
		return ImageOCRResult{
			Passed:        false,
			ConfigMissing: true,
			Verdict:       VerdictBlock,
			Reason:        reason,
		}, errors.New(reason)
	}

	trimmed := strings.TrimSpace(pathOrURL)
	if trimmed == "" {
		reason := "主图路径或链接为空"
		return ImageOCRResult{Passed: false, Verdict: VerdictBlock, Reason: reason}, errors.New(reason)
	}

	var imgBytes []byte
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		allowPrivate := cfg.HTTPClient != nil
		validatedURL, ssrfErr := security.ValidateURL(ctx, trimmed, security.SSRFOptions{
			AllowPrivate: allowPrivate,
			ResolveDNS:   !allowPrivate,
			DNSTimeout:   5 * time.Second,
		})
		if ssrfErr != nil {
			reason := fmt.Sprintf("主图链接未通过安全校验: %s", ssrfErr.Error())
			return ImageOCRResult{Passed: false, Verdict: VerdictBlock, Reason: reason}, errors.New(reason)
		}

		var dlClient *http.Client
		if cfg.HTTPClient != nil {
			cp := *cfg.HTTPClient
			cp.Timeout = ocrHTTPTimeout
			cp.CheckRedirect = func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			}
			dlClient = &cp
		} else {
			dlClient = security.NewSafeHTTPClient(ocrHTTPTimeout, false)
		}

		reqCtx, cancel := context.WithTimeout(ctx, ocrHTTPTimeout)
		defer cancel()
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, validatedURL, nil)
		if err != nil {
			reason := fmt.Sprintf("构造主图下载请求失败: %v", err)
			return ImageOCRResult{Passed: false, Verdict: VerdictBlock, Reason: reason}, errors.New(reason)
		}
		resp, err := dlClient.Do(req)
		if err != nil {
			reason := fmt.Sprintf("下载主图失败: %v", err)
			return ImageOCRResult{Passed: false, Verdict: VerdictBlock, Reason: reason}, errors.New(reason)
		}
		defer resp.Body.Close()

		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			reason := fmt.Sprintf("下载主图失败（HTTP %d）", resp.StatusCode)
			return ImageOCRResult{Passed: false, Verdict: VerdictBlock, Reason: reason}, errors.New(reason)
		}
		data, rErr := io.ReadAll(io.LimitReader(resp.Body, maxOCRImageBytes+1))
		if rErr != nil {
			reason := fmt.Sprintf("读取主图数据失败: %v", rErr)
			return ImageOCRResult{Passed: false, Verdict: VerdictBlock, Reason: reason}, errors.New(reason)
		}
		if len(data) > maxOCRImageBytes {
			reason := "主图体积超过 8MB 限制"
			return ImageOCRResult{Passed: false, Verdict: VerdictBlock, Reason: reason}, errors.New(reason)
		}
		imgBytes = data
	} else {
		fullPath, ok := resolveSafeLocalAsset(staticRoot, trimmed)
		if !ok {
			reason := fmt.Sprintf("不允许读取受限路径外的主图: %s", trimmed)
			return ImageOCRResult{Passed: false, Verdict: VerdictBlock, Reason: reason}, errors.New(reason)
		}
		info, sErr := os.Stat(fullPath)
		if sErr != nil {
			reason := fmt.Sprintf("主图文件不存在: %v", sErr)
			return ImageOCRResult{Passed: false, Verdict: VerdictBlock, Reason: reason}, errors.New(reason)
		}
		if info.IsDir() {
			reason := "主图路径不能是目录"
			return ImageOCRResult{Passed: false, Verdict: VerdictBlock, Reason: reason}, errors.New(reason)
		}
		if info.Size() > maxOCRImageBytes {
			reason := "主图体积超过 8MB 限制"
			return ImageOCRResult{Passed: false, Verdict: VerdictBlock, Reason: reason}, errors.New(reason)
		}
		data, rErr := os.ReadFile(fullPath)
		if rErr != nil {
			reason := fmt.Sprintf("读取本地主图失败: %v", rErr)
			return ImageOCRResult{Passed: false, Verdict: VerdictBlock, Reason: reason}, errors.New(reason)
		}
		imgBytes = data
	}

	return ScanImageBytesWithOCR(ctx, store, cfg, imgBytes)
}

func resolveSafeLocalAsset(staticRoot, relURL string) (string, bool) {
	if strings.ContainsRune(relURL, 0) {
		return "", false
	}
	trimmed := strings.TrimSpace(strings.ReplaceAll(relURL, "\\", "/"))
	if strings.HasPrefix(trimmed, "uploads/") || strings.HasPrefix(trimmed, "listing_images/") {
		trimmed = "/" + trimmed
	}
	if !strings.HasPrefix(trimmed, "/uploads/") && !strings.HasPrefix(trimmed, "/listing_images/") {
		return "", false
	}
	norm := strings.TrimPrefix(trimmed, "/")
	var subdir, rel string
	switch {
	case strings.HasPrefix(norm, "uploads/"):
		subdir = "uploads"
		rel = strings.TrimPrefix(norm, "uploads/")
	case strings.HasPrefix(norm, "listing_images/"):
		subdir = "listing_images"
		rel = strings.TrimPrefix(norm, "listing_images/")
	default:
		return "", false
	}
	if rel == "" || strings.HasSuffix(rel, "/") {
		return "", false
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", false
		}
	}

	base := strings.TrimSpace(staticRoot)
	if base == "" {
		base = "data"
	}
	absBase, err := filepath.Abs(base)
	if err != nil {
		return "", false
	}
	absSubdir := filepath.Join(absBase, subdir)
	absTarget := filepath.Join(absSubdir, filepath.FromSlash(rel))
	relToSub, err := filepath.Rel(absSubdir, absTarget)
	if err != nil || relToSub == "." || relToSub == ".." || strings.HasPrefix(relToSub, ".."+string(filepath.Separator)) {
		return "", false
	}

	evalBase, err := filepath.EvalSymlinks(absBase)
	if err != nil {
		return "", false
	}
	evalSubdir, err := filepath.EvalSymlinks(absSubdir)
	if err != nil {
		return "", false
	}
	subToBase, err := filepath.Rel(evalBase, evalSubdir)
	if err != nil || subToBase == "." || subToBase == ".." || strings.HasPrefix(subToBase, ".."+string(filepath.Separator)) {
		return "", false
	}
	evalTarget, err := filepath.EvalSymlinks(absTarget)
	if err != nil {
		return "", false
	}
	relEval, err := filepath.Rel(evalSubdir, evalTarget)
	if err != nil || relEval == "." || relEval == ".." || strings.HasPrefix(relEval, ".."+string(filepath.Separator)) {
		return "", false
	}
	info, err := os.Stat(evalTarget)
	if err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	return evalTarget, true
}

func validateOCRImageBytes(imgBytes []byte) (string, error) {
	if len(imgBytes) == 0 {
		return "", errors.New("主图内容为空")
	}
	if len(imgBytes) > maxOCRImageBytes {
		return "", errors.New("主图体积超过 8MB 限制")
	}

	headLen := min(len(imgBytes), 512)
	headLower := strings.ToLower(strings.TrimSpace(string(imgBytes[:headLen])))
	if strings.Contains(headLower, "<svg") || strings.Contains(headLower, "<html") || strings.Contains(headLower, "<!doctype html") {
		return "", errors.New("不支持 SVG 或 HTML 格式图片")
	}

	rawCT := http.DetectContentType(imgBytes)
	mediaType, _, _ := mime.ParseMediaType(rawCT)
	mediaType = strings.ToLower(strings.TrimSpace(mediaType))
	if strings.Contains(mediaType, "svg") || strings.Contains(mediaType, "html") || strings.Contains(mediaType, "xml") {
		return "", fmt.Errorf("不支持的图片类型: %s", mediaType)
	}

	switch mediaType {
	case "image/jpeg", "image/png", "image/gif":
		if _, _, err := image.DecodeConfig(bytes.NewReader(imgBytes)); err != nil {
			return "", fmt.Errorf("主图解码校验失败: %w", err)
		}
		return mediaType, nil
	case "image/webp":
		if len(imgBytes) < 12 || !bytes.Equal(imgBytes[:4], []byte("RIFF")) || !bytes.Equal(imgBytes[8:12], []byte("WEBP")) {
			return "", errors.New("主图 WEBP 文件头无效")
		}
		return mediaType, nil
	default:
		return "", fmt.Errorf("不支持的主图格式（仅支持 JPEG/PNG/GIF/WEBP，检测到 %s）", mediaType)
	}
}

func hasOCRContactOrURL(text string) bool {
	if strings.TrimSpace(text) == "" {
		return false
	}
	return ocrURLRe.MatchString(text) ||
		ocrEmailRe.MatchString(text) ||
		ocrPhoneRe.MatchString(text) ||
		ocrHandleRe.MatchString(text) ||
		ocrContactRe.MatchString(text)
}

func parseOCRBool(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func normalizeOCRBaseURL(raw string) string {
	s := strings.TrimRight(strings.TrimSpace(raw), "/")
	if s == "" {
		return ""
	}
	if strings.HasSuffix(strings.ToLower(s), "/chat/completions") {
		s = strings.TrimRight(s[:len(s)-len("/chat/completions")], "/")
	} else if strings.HasSuffix(strings.ToLower(s), "/models") {
		s = strings.TrimRight(s[:len(s)-len("/models")], "/")
	}
	parseTarget := s
	if strings.HasPrefix(strings.ToLower(parseTarget), "generativelanguage.googleapis.com") {
		parseTarget = "https://" + parseTarget
	}
	if u, err := url.Parse(parseTarget); err == nil && strings.EqualFold(u.Hostname(), "generativelanguage.googleapis.com") {
		p := strings.ToLower(strings.TrimRight(u.Path, "/"))
		if p == "" || p == "/v1beta" || p == "/v1" || p == "/v1beta/openai" {
			return "https://generativelanguage.googleapis.com/v1beta/openai"
		}
	}
	return s
}

func buildOCRHTTPClient(proxyURL string, timeout time.Duration) (*http.Client, error) {
	rawProxy := strings.TrimSpace(proxyURL)
	if rawProxy == "" {
		return security.NewSafeHTTPClient(timeout, false), nil
	}
	u, err := url.Parse(rawProxy)
	if err != nil || strings.TrimSpace(u.Host) == "" {
		return nil, errors.New("OCR 代理地址格式无效")
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https", "socks5", "socks5h":
	default:
		return nil, fmt.Errorf("OCR 代理协议不支持 %q", u.Scheme)
	}
	tr := &http.Transport{
		Proxy: http.ProxyURL(u),
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}, nil
}

func scrubOCRSecrets(msg string, cfg ImageOCRConfig) string {
	if msg == "" {
		return ""
	}
	out := security.Redact(msg, strings.TrimSpace(cfg.APIKey))
	if rawProxy := strings.TrimSpace(cfg.ProxyURL); rawProxy != "" {
		if u, err := url.Parse(rawProxy); err == nil && u.User != nil {
			if pw, ok := u.User.Password(); ok && pw != "" {
				out = strings.ReplaceAll(out, pw, security.Mask)
			}
			if ui := u.User.String(); ui != "" {
				out = strings.ReplaceAll(out, ui+"@", security.Mask+"@")
			}
		}
		out = strings.ReplaceAll(out, rawProxy, "[REDACTED_PROXY]")
	}
	return out
}

func isOCRReasoningModel(model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	if idx := strings.LastIndex(m, "/"); idx >= 0 {
		m = m[idx+1:]
	}
	return strings.HasPrefix(m, "o1") ||
		strings.HasPrefix(m, "o3") ||
		strings.HasPrefix(m, "o4") ||
		strings.HasPrefix(m, "gpt-5")
}

func isOCRThinkingHeavyModel(model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	return isOCRReasoningModel(m) ||
		strings.Contains(m, "gemini") ||
		strings.Contains(m, "reasoner") ||
		strings.Contains(m, "deepseek-r1") ||
		strings.Contains(m, "qwq") ||
		strings.Contains(m, "thinking")
}

func extractOCRMessageText(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	var str string
	if err := json.Unmarshal(trimmed, &str); err == nil {
		return strings.TrimSpace(str)
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(trimmed, &parts); err == nil && len(parts) > 0 {
		var sb strings.Builder
		for _, p := range parts {
			if t := strings.TrimSpace(p.Text); t != "" {
				if sb.Len() > 0 {
					sb.WriteByte('\n')
				}
				sb.WriteString(t)
			}
		}
		return strings.TrimSpace(sb.String())
	}
	return ""
}

func stripOCRMarkdownFences(s string) string {
	trimmed := strings.TrimSpace(s)
	if !strings.HasPrefix(trimmed, "```") {
		return trimmed
	}
	rest := trimmed[3:]
	if nl := strings.IndexByte(rest, '\n'); nl >= 0 {
		rest = rest[nl+1:]
	} else {
		rest = strings.TrimSpace(rest)
	}
	if idx := strings.LastIndex(rest, "```"); idx >= 0 {
		rest = rest[:idx]
	}
	return strings.TrimSpace(rest)
}

func truncateOCRRunes(s string, maxLen int) string {
	if maxLen <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= maxLen {
		return s
	}
	return string(runes[:maxLen]) + "..."
}

func dedupStrings(in []string) []string {
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s == "" {
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}
