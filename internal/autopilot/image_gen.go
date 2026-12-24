package autopilot

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/wrs0918/xyhub/internal/compliance"
	"github.com/wrs0918/xyhub/internal/db"
	"github.com/wrs0918/xyhub/internal/security"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

const maxGeneratedImageBytes = 10 * 1024 * 1024

// ImageGenConfig configures an optional OpenAI-compatible external AI image generation provider.
type ImageGenConfig struct {
	BaseURL    string
	APIKey     string
	Model      string
	ProxyURL   string
	HTTPClient *http.Client
}

// IsConfigured reports whether BaseURL, APIKey, and Model are all non-empty.
func (c ImageGenConfig) IsConfigured() bool {
	return strings.TrimSpace(c.BaseURL) != "" &&
		strings.TrimSpace(c.APIKey) != "" &&
		strings.TrimSpace(c.Model) != ""
}

// LoadImageGenConfig loads external AI image generation settings from `settings`.
// `image_gen_api_key` falls back to `fallback.APIKey` ONLY when `image_gen_model` is explicitly
// configured and `image_gen_base_url` is unset (inheriting `fallback.BaseURL`) or matches `fallback.BaseURL`.
func LoadImageGenConfig(ctx context.Context, store *db.Store, fallback xianyu.AIConfig) ImageGenConfig {
	cfg := ImageGenConfig{}
	if store == nil {
		return cfg
	}
	if raw, found, err := store.GetSetting(ctx, "image_gen_base_url", ""); err == nil && found {
		cfg.BaseURL = strings.TrimSpace(raw)
	}
	if raw, found, err := store.GetSetting(ctx, "image_gen_api_key", ""); err == nil && found {
		cfg.APIKey = strings.TrimSpace(raw)
	}
	if raw, found, err := store.GetSetting(ctx, "image_gen_model", ""); err == nil && found {
		cfg.Model = strings.TrimSpace(raw)
	}
	if raw, found, err := store.GetSetting(ctx, "image_gen_proxy_url", ""); err == nil && found {
		cfg.ProxyURL = strings.TrimSpace(raw)
	}
	if cfg.ProxyURL == "" {
		cfg.ProxyURL = strings.TrimSpace(fallback.ProxyURL)
	}

	if cfg.Model != "" {
		normFallbackBase := xianyu.NormalizeAIBaseURL(fallback.BaseURL)
		if cfg.BaseURL == "" && normFallbackBase != "" {
			cfg.BaseURL = strings.TrimSpace(fallback.BaseURL)
			if cfg.APIKey == "" {
				cfg.APIKey = strings.TrimSpace(fallback.APIKey)
			}
		} else if cfg.BaseURL != "" && cfg.APIKey == "" && normFallbackBase != "" &&
			strings.EqualFold(xianyu.NormalizeAIBaseURL(cfg.BaseURL), normFallbackBase) {
			cfg.APIKey = strings.TrimSpace(fallback.APIKey)
		}
	}
	return cfg
}

func scrubSecret(msg, secret string) string {
	k := strings.TrimSpace(secret)
	if k == "" || msg == "" {
		return msg
	}
	return strings.ReplaceAll(msg, k, "[REDACTED]")
}

func scrubConfigSecrets(msg string, cfg ImageGenConfig) string {
	if msg == "" {
		return msg
	}
	out := scrubSecret(msg, cfg.APIKey)
	if rawProxy := strings.TrimSpace(cfg.ProxyURL); rawProxy != "" {
		if u, err := url.Parse(rawProxy); err == nil && u.User != nil {
			if pw, ok := u.User.Password(); ok && pw != "" {
				out = strings.ReplaceAll(out, pw, "[REDACTED]")
			}
			if userInfo := u.User.String(); userInfo != "" {
				out = strings.ReplaceAll(out, userInfo+"@", "[REDACTED]@")
			}
		}
		out = strings.ReplaceAll(out, rawProxy, "[REDACTED_PROXY]")
	}
	return out
}

func buildImageGenHTTPClient(proxyURL string, timeout time.Duration) (*http.Client, error) {
	rawProxy := strings.TrimSpace(proxyURL)
	if rawProxy == "" {
		return security.NewSafeHTTPClient(timeout, false), nil
	}
	u, err := url.Parse(rawProxy)
	if err != nil || strings.TrimSpace(u.Host) == "" {
		return nil, fmt.Errorf("生图代理地址格式无效")
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https", "socks5", "socks5h":
	default:
		return nil, fmt.Errorf("生图代理协议不支持 %q", u.Scheme)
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

func buildSanitizedImagePrompt(title, category, styleHint string) string {
	cleanTitle := truncateRunes(SanitizeListingText(title), 40)
	cleanCat := truncateRunes(SanitizeListingText(category), 24)
	cleanHint := truncateRunes(SanitizeListingText(styleHint), 60)

	scan := compliance.ScanContent(cleanTitle+" "+cleanCat, cleanHint)
	if scan.Verdict == compliance.VerdictWarn || scan.Verdict == compliance.VerdictBlock {
		cleanTitle = SanitizeListingText(scan.SanitizedTitle)
		cleanHint = SanitizeListingText(scan.SanitizedDescription)
	}
	if strings.TrimSpace(cleanTitle) == "" {
		cleanTitle = "精品数字软件权益服务"
	}

	var b strings.Builder
	b.WriteString("Clean high-contrast minimalist e-commerce product cover illustration for: ")
	b.WriteString(cleanTitle)
	if cleanCat != "" {
		b.WriteString(", category: ")
		b.WriteString(cleanCat)
	}
	if cleanHint != "" {
		b.WriteString(", style: ")
		b.WriteString(cleanHint)
	}
	b.WriteString(". Crisp studio lighting, modern soft gradient background, centered 3D icon badge, NO text watermarks, NO URLs, NO QR codes, NO phone numbers, NO social media handles.")
	return b.String()
}

// GenerateListingImage invokes an OpenAI-compatible /images/generations endpoint,
// validates the returned image bytes, and stages a local file under `{staticRoot}/uploads/growth/`.
func GenerateListingImage(ctx context.Context, cfg ImageGenConfig, title, category, styleHint, staticRoot string) (string, []byte, error) {
	if !cfg.IsConfigured() {
		return "", nil, errors.New("外部 AI 生图接口未配置")
	}

	baseURL := strings.TrimRight(xianyu.NormalizeAIBaseURL(cfg.BaseURL), "/")
	endpoint := baseURL + "/images/generations"
	allowPrivate := cfg.HTTPClient != nil
	validatedEndpoint, vErr := security.ValidateURL(ctx, endpoint, security.SSRFOptions{
		AllowPrivate: allowPrivate,
		ResolveDNS:   !allowPrivate,
		DNSTimeout:   5 * time.Second,
	})
	if vErr != nil {
		return "", nil, fmt.Errorf("校验生图接口地址失败: %w", vErr)
	}

	client := cfg.HTTPClient
	if client == nil {
		var cliErr error
		client, cliErr = buildImageGenHTTPClient(cfg.ProxyURL, 60*time.Second)
		if cliErr != nil {
			return "", nil, errors.New(scrubConfigSecrets(cliErr.Error(), cfg))
		}
	}

	reqPayload := map[string]any{
		"model":           strings.TrimSpace(cfg.Model),
		"prompt":          buildSanitizedImagePrompt(title, category, styleHint),
		"n":               1,
		"size":            "1024x1024",
		"response_format": "b64_json",
	}
	bodyBytes, err := json.Marshal(reqPayload)
	if err != nil {
		return "", nil, fmt.Errorf("编码生图请求失败: %w", err)
	}

	reqCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, validatedEndpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return "", nil, fmt.Errorf("构造生图请求失败: %s", scrubConfigSecrets(err.Error(), cfg))
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(cfg.APIKey))

	resp, err := client.Do(req)
	if err != nil {
		return "", nil, fmt.Errorf("生图接口请求失败: %s", scrubConfigSecrets(err.Error(), cfg))
	}
	defer resp.Body.Close()

	rawResp, err := io.ReadAll(io.LimitReader(resp.Body, 24*1024*1024))
	if err != nil {
		return "", nil, fmt.Errorf("读取生图响应失败: %s", scrubConfigSecrets(err.Error(), cfg))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", nil, fmt.Errorf("生图接口返回 HTTP %d: %s", resp.StatusCode, truncateRunes(scrubConfigSecrets(string(rawResp), cfg), 240))
	}

	var parsed struct {
		Data []struct {
			B64JSON string `json:"b64_json"`
			URL     string `json:"url"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rawResp, &parsed); err != nil || len(parsed.Data) == 0 {
		return "", nil, errors.New("生图接口未返回有效图片数据")
	}

	var imgBytes []byte
	item := parsed.Data[0]
	if b64 := strings.TrimSpace(item.B64JSON); b64 != "" {
		if idx := strings.Index(b64, ","); idx >= 0 && strings.HasPrefix(strings.ToLower(b64[:idx]), "data:") {
			b64 = b64[idx+1:]
		}
		decoded, decErr := base64.StdEncoding.DecodeString(b64)
		if decErr != nil {
			return "", nil, fmt.Errorf("解码生成图片 base64 失败: %w", decErr)
		}
		imgBytes = decoded
	} else if imgURL := strings.TrimSpace(item.URL); imgURL != "" {
		validatedDL, dlErr := security.ValidateURL(ctx, imgURL, security.SSRFOptions{
			AllowPrivate: allowPrivate,
			ResolveDNS:   !allowPrivate,
			DNSTimeout:   5 * time.Second,
		})
		if dlErr != nil {
			return "", nil, fmt.Errorf("生图结果 URL 未通过安全校验: %w", dlErr)
		}
		dlReq, reqErr := http.NewRequestWithContext(reqCtx, http.MethodGet, validatedDL, nil)
		if reqErr != nil {
			return "", nil, fmt.Errorf("构建生图结果下载请求失败: %s", scrubConfigSecrets(reqErr.Error(), cfg))
		}
		dlResp, doErr := client.Do(dlReq)
		if doErr != nil {
			return "", nil, fmt.Errorf("下载生成图片失败: %s", scrubConfigSecrets(doErr.Error(), cfg))
		}
		defer dlResp.Body.Close()
		if dlResp.StatusCode < 200 || dlResp.StatusCode >= 300 {
			return "", nil, fmt.Errorf("下载生成图片 HTTP %d", dlResp.StatusCode)
		}
		imgBytes, err = io.ReadAll(io.LimitReader(dlResp.Body, maxGeneratedImageBytes+1))
		if err != nil {
			return "", nil, fmt.Errorf("读取生成图片字节失败: %s", scrubConfigSecrets(err.Error(), cfg))
		}
		if len(imgBytes) > maxGeneratedImageBytes {
			return "", nil, errors.New("生成图片体积超过 10MB 限制")
		}
	} else {
		return "", nil, errors.New("生图响应既无 b64_json 也无 url")
	}

	if len(imgBytes) == 0 || len(imgBytes) > maxGeneratedImageBytes {
		return "", nil, errors.New("生成图片数据为空或超出大小限制")
	}

	_, format, decErr := image.Decode(bytes.NewReader(imgBytes))
	if decErr != nil {
		return "", nil, fmt.Errorf("生成图片校验解码失败: %w", decErr)
	}
	ext := ".jpg"
	switch strings.ToLower(format) {
	case "png":
		ext = ".png"
	case "gif":
		ext = ".gif"
	}

	relPath, stageErr := stageGrowthImage(staticRoot, "gen", imgBytes, ext)
	if stageErr != nil {
		return "", nil, stageErr
	}
	return relPath, imgBytes, nil
}

// BackupItemImagesLocally snapshots up to 9 original listing images into `{staticRoot}/uploads/growth/backup_<expID>_<idx><ext>`
// so future rollbacks never depend on volatile external CDNs or deleted relist/autolist files.
func BackupItemImagesLocally(
	ctx context.Context,
	expID int64,
	sourceURLs []string,
	staticRoot string,
	imgLoader ImageLoaderFunc,
) ([]string, error) {
	if len(sourceURLs) == 0 {
		return nil, nil
	}
	if imgLoader == nil {
		imgLoader = defaultLoadImageBytes
	}
	baseDir := strings.TrimSpace(staticRoot)
	if baseDir == "" {
		baseDir = "data"
	}
	dir := filepath.Join(baseDir, "uploads", "growth")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create growth backup dir: %w", err)
	}

	limit := len(sourceURLs)
	if limit > maxXianyuImages {
		limit = maxXianyuImages
	}

	var backupPaths []string
	var createdFiles []string
	cleanupCreated := func() {
		for _, f := range createdFiles {
			_ = os.Remove(f)
		}
	}

	nonEmptyCount := 0
	for idx, raw := range sourceURLs[:limit] {
		src := strings.TrimSpace(raw)
		if src == "" {
			continue
		}
		nonEmptyCount++

		var data []byte
		var ext string
		if full, ok := resolveSafeLocalAsset(baseDir, src); ok {
			b, rErr := os.ReadFile(full)
			if rErr != nil || len(b) == 0 {
				cleanupCreated()
				if rErr == nil {
					rErr = errors.New("empty local file")
				}
				return nil, fmt.Errorf("read local asset %s: %w", src, rErr)
			}
			data = b
			ext = strings.ToLower(filepath.Ext(full))
		} else {
			b, e, lErr := imgLoader(ctx, src)
			if lErr != nil || len(b) == 0 {
				cleanupCreated()
				if lErr == nil {
					lErr = errors.New("empty image bytes")
				}
				return nil, fmt.Errorf("load image %s: %w", src, lErr)
			}
			data = b
			ext = strings.ToLower(strings.TrimSpace(e))
		}

		ext = normalizeGrowthImageExt(ext, data)
		fileName := fmt.Sprintf("backup_%d_%d%s", expID, idx, ext)
		fullDst := filepath.Join(dir, fileName)
		if wErr := os.WriteFile(fullDst, data, 0o644); wErr != nil {
			cleanupCreated()
			return nil, fmt.Errorf("write backup image %s: %w", fileName, wErr)
		}
		createdFiles = append(createdFiles, fullDst)
		backupPaths = append(backupPaths, "/uploads/growth/"+fileName)
	}

	if nonEmptyCount > 0 && len(backupPaths) == 0 {
		return nil, errors.New("no valid image could be backed up")
	}
	return backupPaths, nil
}

// SelectCandidateImagesForItem selects an improved cover image from (1) local preset templates,
// (2) supplier/feed images in `opportunity_pool`, or (3) optional external AI image generation,
// and merges the new cover ahead of existing `liveGalleryURLs` (deduplicated, capped at 9 images).
// Returns (nil, "", nil) if no candidate image source is available.
func SelectCandidateImagesForItem(
	ctx context.Context,
	store *db.Store,
	productID *int64,
	itemID string,
	liveGalleryURLs []string,
	title string,
	staticRoot string,
	imgGenCfg ImageGenConfig,
	imgLoader ImageLoaderFunc,
	genFn ImageGenerateFunc,
) ([]string, string, error) {
	return selectCandidateImagesForItemWithOCR(ctx, store, productID, itemID, liveGalleryURLs, title, staticRoot, imgGenCfg, imgLoader, genFn, nil)
}

func selectCandidateImagesForItemWithOCR(
	ctx context.Context,
	store *db.Store,
	productID *int64,
	itemID string,
	liveGalleryURLs []string,
	title string,
	staticRoot string,
	imgGenCfg ImageGenConfig,
	imgLoader ImageLoaderFunc,
	genFn ImageGenerateFunc,
	overrideOCR *compliance.ImageOCRConfig,
) ([]string, string, error) {
	if imgLoader == nil {
		imgLoader = defaultLoadImageBytes
	}
	baseDir := strings.TrimSpace(staticRoot)
	if baseDir == "" {
		baseDir = "data"
	}

	// Best-effort dHash of current live cover image so we avoid picking an identical image.
	var coverHash uint64
	hasCoverHash := false
	if len(liveGalleryURLs) > 0 {
		first := strings.TrimSpace(liveGalleryURLs[0])
		if first != "" {
			var coverBytes []byte
			if full, ok := resolveSafeLocalAsset(baseDir, first); ok {
				coverBytes, _ = os.ReadFile(full)
			} else {
				coverBytes, _, _ = imgLoader(ctx, first)
			}
			if len(coverBytes) > 0 {
				if h, hErr := ComputeDHashBytes(coverBytes); hErr == nil {
					coverHash = h
					hasCoverHash = true
				}
			}
		}
	}

	isDistinctImage := func(data []byte) bool {
		if !hasCoverHash {
			return true
		}
		h, err := ComputeDHashBytes(data)
		if err != nil {
			return true
		}
		return HammingDistance64(h, coverHash) >= 4
	}

	var newCoverRel string
	var newCoverBytes []byte
	var sourceTag string

	// Source 1: Local preset templates (`listings.is_preset = 1`).
	if store != nil && productID != nil && *productID > 0 {
		if presetAssets := loadLocalPresetAssetsForProduct(ctx, store, *productID, baseDir); presetAssets != nil && len(presetAssets.LocalImages) > 0 {
			var chosen *LocalImageAsset
			// Prefer rotating a secondary/unused preset image if available.
			for i := len(presetAssets.LocalImages) - 1; i >= 0; i-- {
				cand := presetAssets.LocalImages[i]
				if len(liveGalleryURLs) > 0 && strings.TrimSpace(liveGalleryURLs[0]) == cand.RelPath {
					continue
				}
				if i > 0 || isDistinctImage(cand.Bytes) {
					c := cand
					chosen = &c
					break
				}
			}
			if chosen == nil && len(presetAssets.LocalImages) > 0 && isDistinctImage(presetAssets.LocalImages[0].Bytes) {
				c := presetAssets.LocalImages[0]
				chosen = &c
			}
			if chosen != nil {
				refBytes, refExt, _, _, refErr := xianyu.RefreshImageBytesForRelist(chosen.Bytes, chosen.Ext)
				if refErr != nil {
					refBytes = chosen.Bytes
					refExt = chosen.Ext
				}
				refExt = normalizeGrowthImageExt(refExt, refBytes)
				if rel, sErr := stageGrowthImage(baseDir, "preset_"+sanitizeFileToken(itemID), refBytes, refExt); sErr == nil {
					newCoverRel = rel
					newCoverBytes = refBytes
					sourceTag = "preset_rotate"
				} else {
					slog.Warn("stage growth preset image failed", "item_id", itemID, "error", sErr)
				}
			}
		}
	}

	// Source 2: Supplier / feed images from `opportunity_pool.image_url`.
	if newCoverRel == "" && store != nil && store.Reader() != nil && productID != nil && *productID > 0 {
		var feedURL sql.NullString
		_ = store.Reader().QueryRowContext(ctx, `
			SELECT image_url FROM opportunity_pool
			WHERE product_id = ? AND TRIM(COALESCE(image_url, '')) != ''
			ORDER BY updated_at DESC, id DESC
			LIMIT 1
		`, *productID).Scan(&feedURL)
		if rawFeed := strings.TrimSpace(feedURL.String); rawFeed != "" {
			if data, ext, lErr := imgLoader(ctx, rawFeed); lErr == nil && len(data) > 0 && isDistinctImage(data) {
				refBytes, refExt, _, _, refErr := xianyu.RefreshImageBytesForRelist(data, ext)
				if refErr != nil {
					refBytes = data
					refExt = ext
				}
				refExt = normalizeGrowthImageExt(refExt, refBytes)
				if rel, sErr := stageGrowthImage(baseDir, "feed_"+sanitizeFileToken(itemID), refBytes, refExt); sErr == nil {
					newCoverRel = rel
					newCoverBytes = refBytes
					sourceTag = "supplier_feed"
				}
			}
		}
	}

	// Source 3: Optional external AI image generation.
	if newCoverRel == "" && (genFn != nil || imgGenCfg.IsConfigured()) {
		fn := genFn
		if fn == nil {
			fn = GenerateListingImage
		}
		rel, genBytes, genErr := fn(ctx, imgGenCfg, title, "", "high-contrast clean cover", baseDir)
		if genErr != nil {
			slog.Warn("growth AI image generation failed (falling back)", "item_id", itemID, "error", genErr)
		} else if strings.TrimSpace(rel) != "" {
			newCoverRel = strings.TrimSpace(rel)
			newCoverBytes = genBytes
			sourceTag = "ai_image_gen"
		}
	}

	if newCoverRel == "" {
		return nil, "", nil
	}

	// Enforce Rule A (image_ocr_enabled=true) and Rule B (explicit OCR config on AI image-gen)
	// before accepting the selected/generated cover image.
	var ocrCfg compliance.ImageOCRConfig
	if overrideOCR != nil {
		ocrCfg = *overrideOCR
	} else {
		ocrCfg = compliance.LoadImageOCRConfig(ctx, store, compliance.ImageOCRFallbackAI{
			ProxyURL:   imgGenCfg.ProxyURL,
			HTTPClient: imgGenCfg.HTTPClient,
		})
	}
	if err := enforceCoverImageOCRAndCompliance(ctx, store, ocrCfg, baseDir, newCoverRel, newCoverBytes, sourceTag == "ai_image_gen", title); err != nil {
		cleanupStagedImages(baseDir, []string{newCoverRel})
		slog.Warn("growth cover image blocked by OCR/compliance gate", "item_id", itemID, "source", sourceTag, "error", err)
		_ = store.RecordAutomationRun(ctx, db.AutomationRun{
			TaskType: "image_ocr_gate",
			TargetID: itemID,
			Status:   "failed",
			Message:  "主图合规拦截：" + err.Error(),
		})
		return nil, "", err
	}

	// Gallery Merge Invariant: prepend newCoverRel ahead of existing liveGalleryURLs,
	// deduplicated and capped at 9 total images so existing gallery photos are preserved.
	merged := make([]string, 0, min(maxXianyuImages, 1+len(liveGalleryURLs)))
	seen := make(map[string]struct{}, 1+len(liveGalleryURLs))
	addUnique := func(u string) {
		trimmed := strings.TrimSpace(u)
		if trimmed == "" || len(merged) >= maxXianyuImages {
			return
		}
		if _, dup := seen[trimmed]; dup {
			return
		}
		seen[trimmed] = struct{}{}
		merged = append(merged, trimmed)
	}
	addUnique(newCoverRel)
	for _, existing := range liveGalleryURLs {
		addUnique(existing)
	}

	// Full-Gallery Detail Image OCR Gate: scan every existing detail/gallery image (merged[1:])
	// with a 24h URL cache when OCR is enabled and configured, dropping violating detail images.
	if ocrCfg.Enabled && ocrCfg.IsConfigured() && len(merged) > 1 {
		kept := []string{merged[0]}
		var blockedMsgs []string
		for idx := 1; idx < len(merged); idx++ {
			imgURL := merged[idx]
			ok, reason := checkGalleryImageOCRWithCache(ctx, store, ocrCfg, baseDir, imgURL)
			if !ok {
				blockedMsgs = append(blockedMsgs, fmt.Sprintf("第%d张(%s)", idx+1, reason))
				continue
			}
			kept = append(kept, imgURL)
		}
		if len(blockedMsgs) > 0 {
			msg := fmt.Sprintf("已拦截 %d 张违规详情图：%s", len(blockedMsgs), strings.Join(blockedMsgs, "；"))
			slog.Warn("growth detail image blocked by OCR/compliance gate", "item_id", itemID, "detail", msg)
			_ = store.RecordAutomationRun(ctx, db.AutomationRun{
				TaskType: "image_ocr_gate",
				TargetID: itemID,
				Status:   "failed",
				Message:  msg,
			})
		}
		merged = kept
	}
	return merged, sourceTag, nil
}

type galleryOCRCacheEntry struct {
	passed    bool
	reason    string
	expiresAt time.Time
}

var galleryOCRCache sync.Map // map[string]galleryOCRCacheEntry

const galleryOCRCacheTTL = 24 * time.Hour

func checkGalleryImageOCRWithCache(
	ctx context.Context,
	store *db.Store,
	ocrCfg compliance.ImageOCRConfig,
	staticRoot string,
	imgPathOrURL string,
) (bool, string) {
	keyHash := sha256.Sum256([]byte(strings.TrimSpace(imgPathOrURL) + "|" + ocrCfg.Model))
	cacheKey := hex.EncodeToString(keyHash[:16])
	now := time.Now()
	if cached, ok := galleryOCRCache.Load(cacheKey); ok {
		entry := cached.(galleryOCRCacheEntry)
		if now.Before(entry.expiresAt) {
			return entry.passed, entry.reason
		}
		galleryOCRCache.Delete(cacheKey)
	}
	scanCfg := ocrCfg
	scanCfg.Enabled = true
	res, err := compliance.ScanImageFileOrURLWithOCR(ctx, store, scanCfg, staticRoot, imgPathOrURL)
	passed := err == nil && res.Passed && res.Verdict != compliance.VerdictBlock
	reason := ""
	if !passed {
		reason = ocrBlockReason(res, err)
	}
	galleryOCRCache.Store(cacheKey, galleryOCRCacheEntry{
		passed:    passed,
		reason:    reason,
		expiresAt: now.Add(galleryOCRCacheTTL),
	})
	return passed, reason
}

func toComplianceFallbackAI(cfg xianyu.AIConfig) compliance.ImageOCRFallbackAI {
	return compliance.ImageOCRFallbackAI{
		BaseURL:    cfg.BaseURL,
		APIKey:     cfg.APIKey,
		Model:      cfg.Model,
		ProxyURL:   cfg.ProxyURL,
		HTTPClient: cfg.HTTPClient,
	}
}

func ocrBlockReason(res compliance.ImageOCRResult, err error) string {
	if strings.TrimSpace(res.Reason) != "" {
		return strings.TrimSpace(res.Reason)
	}
	if err != nil {
		return err.Error()
	}
	return "主图未通过 OCR 合规扫描"
}

func cleanupStagedImages(staticRoot string, relPaths []string) {
	for _, p := range relPaths {
		if full, ok := resolveSafeLocalAsset(staticRoot, p); ok {
			if err := os.Remove(full); err != nil && !errors.Is(err, os.ErrNotExist) {
				slog.Warn("cleanup staged image failed", "path", full, "error", err)
			}
		}
	}
}

func validateGeneratedImageBytes(imgBytes []byte) error {
	if len(imgBytes) == 0 || len(imgBytes) > maxGeneratedImageBytes {
		return errors.New("生成图片数据为空或超出 10MB 限制")
	}
	if _, _, err := image.Decode(bytes.NewReader(imgBytes)); err != nil {
		return fmt.Errorf("生成图片解码校验失败: %w", err)
	}
	return nil
}

func enforceCoverImageOCRAndCompliance(
	ctx context.Context,
	store *db.Store,
	ocrCfg compliance.ImageOCRConfig,
	staticRoot string,
	relPath string,
	imgBytes []byte,
	isAIGen bool,
	title string,
) error {
	if isAIGen {
		// Validate generated bytes (read from staged file if test mock returned only relPath).
		data := imgBytes
		if len(data) == 0 {
			if full, ok := resolveSafeLocalAsset(staticRoot, relPath); ok {
				if b, err := os.ReadFile(full); err == nil {
					data = b
				}
			}
		}
		if len(data) > 0 {
			if err := validateGeneratedImageBytes(data); err != nil {
				return err
			}
			imgBytes = data
		}
		// Prompt/metadata compliance check.
		prompt := buildSanitizedImagePrompt(title, "", "")
		scanRes, sErr := compliance.ScanContentWithStore(ctx, store, title, prompt)
		if sErr != nil {
			scanRes = compliance.ScanContent(title, prompt)
		}
		if !scanRes.Passed || scanRes.Verdict == compliance.VerdictBlock {
			return errors.New("AI 生图提示词未通过合规校验")
		}
	}

	// Rule A: image_ocr_enabled == true -> mandatory OCR scan (fail closed).
	// Rule B: image_ocr_enabled == false + AI image-gen -> scan only if explicit OCR config is set and valid.
	shouldScan := ocrCfg.Enabled || (isAIGen && ocrCfg.HasExplicitConfig() && ocrCfg.IsConfigured())
	if !shouldScan {
		return nil
	}

	scanCfg := ocrCfg
	scanCfg.Enabled = true

	var (
		res compliance.ImageOCRResult
		err error
	)
	if len(imgBytes) > 0 {
		res, err = compliance.ScanImageBytesWithOCR(ctx, store, scanCfg, imgBytes)
	} else {
		res, err = compliance.ScanImageFileOrURLWithOCR(ctx, store, scanCfg, staticRoot, relPath)
	}
	if err != nil || !res.Passed || res.Verdict == compliance.VerdictBlock {
		return errors.New(ocrBlockReason(res, err))
	}
	return nil
}

func stageGrowthImage(staticRoot, prefix string, imgBytes []byte, ext string) (string, error) {
	baseDir := strings.TrimSpace(staticRoot)
	if baseDir == "" {
		baseDir = "data"
	}
	dir := filepath.Join(baseDir, "uploads", "growth")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("create growth image dir: %w", err)
	}
	normExt := normalizeGrowthImageExt(ext, imgBytes)
	shortUID := strings.ReplaceAll(uuid.NewString(), "-", "")[:10]
	fileName := fmt.Sprintf("%s_%s%s", sanitizeFileToken(prefix), shortUID, normExt)
	fullPath := filepath.Join(dir, fileName)
	if err := os.WriteFile(fullPath, imgBytes, 0o644); err != nil {
		return "", fmt.Errorf("write growth image: %w", err)
	}
	return "/uploads/growth/" + fileName, nil
}

func normalizeGrowthImageExt(ext string, data []byte) string {
	e := strings.ToLower(strings.TrimSpace(ext))
	switch e {
	case ".png", ".jpg", ".jpeg", ".gif":
		return e
	}
	if len(data) > 0 {
		if _, format, err := image.DecodeConfig(bytes.NewReader(data)); err == nil {
			switch strings.ToLower(format) {
			case "png":
				return ".png"
			case "gif":
				return ".gif"
			}
		}
	}
	return ".jpg"
}

func sanitizeFileToken(s string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(s) {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "img"
	}
	if b.Len() > 32 {
		return b.String()[:32]
	}
	return b.String()
}
