package xianyu

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"log/slog"
	"math/big"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/wrs0918/xyhub/internal/compliance"
	"github.com/wrs0918/xyhub/internal/db"
)

// ZombieRelistPreviewReq requests a washed title/description preview for a zombie item.
type ZombieRelistPreviewReq struct {
	ItemID      string  `json:"item_id"`
	CustomTitle string  `json:"custom_title,omitempty"`
	CustomDesc  string  `json:"custom_description,omitempty"`
	NewPriceCNY float64 `json:"new_price_cny,omitempty"`
}

// ZombieRelistPreview contains the before/after copy, compliance verdict, and image inventory.
type ZombieRelistPreview struct {
	ItemID             string   `json:"item_id"`
	AccountID          int64    `json:"account_id"`
	ProductID          *int64   `json:"product_id,omitempty"`
	OldTitle           string   `json:"old_title"`
	NewTitle           string   `json:"new_title"`
	OldDescription     string   `json:"old_description"`
	NewDescription     string   `json:"new_description"`
	OldPriceCNY        float64  `json:"old_price_cny"`
	NewPriceCNY        float64  `json:"new_price_cny"`
	ImageCount         int      `json:"image_count"`
	ImageURLs          []string `json:"image_urls"`
	UsedAI             bool     `json:"used_ai"`
	RewriteSource      string   `json:"rewrite_source"` // "ai" | "seo_template"
	ComplianceVerdict  string   `json:"compliance_verdict"`
	ComplianceWarnings []string `json:"compliance_warnings"`
}

// ZombieRelistExecuteReq executes a zombie-item relist immediately or schedules it for peak hours.
type ZombieRelistExecuteReq struct {
	ItemID         string                     `json:"item_id"`
	Title          string                     `json:"title"`
	Description    string                     `json:"description"`
	PriceCNY       float64                    `json:"price_cny"`
	RefreshImage   bool                       `json:"refresh_image"`
	Mode           string                     `json:"mode"`          // "now" | "schedule_peak"
	PeakHourCST    int                        `json:"peak_hour_cst"` // default 20
	StaticRoot     string                     `json:"-"`
	AIConfig       AIConfig                   `json:"-"`
	ImageOCRConfig *compliance.ImageOCRConfig `json:"-"`
	nowFn          func() time.Time
}

// ZombieRelistExecuteResult summarizes the outcome of ExecuteZombieRelist.
type ZombieRelistExecuteResult struct {
	Success         bool     `json:"success"`
	Mode            string   `json:"mode"`
	OldItemID       string   `json:"old_item_id"`
	NewItemID       string   `json:"new_item_id,omitempty"`
	NewItemURL      string   `json:"new_item_url,omitempty"`
	ListingID       int64    `json:"listing_id,omitempty"`
	ScheduledAt     string   `json:"scheduled_at,omitempty"`
	OldUnshelved    bool     `json:"old_unshelved"`
	RelistRound     int      `json:"relist_round,omitempty"`
	ImagesRefreshed int      `json:"images_refreshed"`
	OriginalHashes  []string `json:"original_hashes,omitempty"`
	RefreshedHashes []string `json:"refreshed_hashes,omitempty"`
	Message         string   `json:"message"`
}

var (
	relistHighCTRPrefixes = []string{"【自动秒发】", "【24h秒发】", "【独享直发】"}
	leadingBracketTagRe   = regexp.MustCompile(`^【[^】]{1,12}】\s*`)
)

// RefreshImageBytesForRelist performs a pure-Go (CGO_ENABLED=0 safe) imperceptible
// image refresh so both SHA-256 and perceptual hashes change cleanly:
//   - 1-2% asymmetric edge inset crop (when width >= 64 and height >= 64)
//   - subtle ±2 RGB channel shift (clamped to [0, 255])
//   - re-encode as PNG (when ext is .png or decoded format is png) or JPEG (quality 92-95)
func RefreshImageBytesForRelist(content []byte, ext string) (refreshed []byte, newExt string, oldSHA256 string, newSHA256 string, err error) {
	if len(content) == 0 {
		return nil, "", "", "", errors.New("图片内容为空")
	}
	oldSum := sha256.Sum256(content)
	oldSHA256 = hex.EncodeToString(oldSum[:])

	src, format, decErr := image.Decode(bytes.NewReader(content))
	if decErr != nil {
		return nil, "", oldSHA256, "", fmt.Errorf("解码图片失败: %w", decErr)
	}

	bounds := src.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	if w <= 0 || h <= 0 {
		return nil, "", oldSHA256, "", errors.New("图片尺寸无效")
	}

	cropRect := bounds
	if w >= 64 && h >= 64 {
		left := insetPixels(w, true)
		right := insetPixels(w, false)
		top := insetPixels(h, false)
		bottom := insetPixels(h, true)
		if left == right && w >= 100 {
			right++
		}
		if top == bottom && h >= 100 {
			bottom++
		}
		if w-left-right >= 32 && h-top-bottom >= 32 {
			cropRect = image.Rect(
				bounds.Min.X+left,
				bounds.Min.Y+top,
				bounds.Max.X-right,
				bounds.Max.Y-bottom,
			)
		}
	}

	dstW, dstH := cropRect.Dx(), cropRect.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	draw.Draw(dst, dst.Bounds(), src, cropRect.Min, draw.Src)

	dR := randomNonZeroShift()
	dG := randomNonZeroShift()
	dB := randomNonZeroShift()
	for y := 0; y < dstH; y++ {
		for x := 0; x < dstW; x++ {
			c := dst.RGBAAt(x, y)
			dst.SetRGBA(x, y, color.RGBA{
				R: clampByte(int(c.R) + dR),
				G: clampByte(int(c.G) + dG),
				B: clampByte(int(c.B) + dB),
				A: c.A,
			})
		}
	}

	normExt := strings.ToLower(strings.TrimSpace(ext))
	if normExt == "" && strings.EqualFold(format, "png") {
		normExt = ".png"
	}

	var outBuf bytes.Buffer
	if normExt == ".png" {
		if err := png.Encode(&outBuf, dst); err != nil {
			return nil, "", oldSHA256, "", fmt.Errorf("编码 PNG 失败: %w", err)
		}
		newExt = ".png"
	} else {
		quality := 92 + cryptoRandInt(4) // 92..95
		if err := jpeg.Encode(&outBuf, dst, &jpeg.Options{Quality: quality}); err != nil {
			return nil, "", oldSHA256, "", fmt.Errorf("编码 JPEG 失败: %w", err)
		}
		newExt = ".jpg"
	}

	refreshed = outBuf.Bytes()
	newSum := sha256.Sum256(refreshed)
	newSHA256 = hex.EncodeToString(newSum[:])
	return refreshed, newExt, oldSHA256, newSHA256, nil
}

func insetPixels(dim int, biasHigh bool) int {
	minPx := maxInt(1, dim/100)      // ~1%
	maxPx := maxInt(minPx, dim*2/100) // ~2%
	if maxPx <= minPx {
		return minPx
	}
	span := maxPx - minPx + 1
	val := minPx + cryptoRandInt(span)
	if biasHigh && val == minPx && maxPx > minPx {
		val = minPx + 1
	}
	return val
}

func randomNonZeroShift() int {
	choices := []int{-2, -1, 1, 2}
	return choices[cryptoRandInt(len(choices))]
}

func cryptoRandInt(n int) int {
	if n <= 1 {
		return 0
	}
	v, err := rand.Int(rand.Reader, big.NewInt(int64(n)))
	if err != nil {
		return 0
	}
	return int(v.Int64())
}

func clampByte(v int) uint8 {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return uint8(v)
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

type relistItemRow struct {
	AccountDBID int64
	ProductID   *int64
	ItemID      string
	Title       string
	Description string
	PriceCNY    float64
	CategoryID  string
	ImageURLs   []string
	RelistRound int
	Cookie      string
	SellerType  string
}

func loadRelistItemRow(ctx context.Context, store *db.Store, itemID string) (*relistItemRow, error) {
	if store == nil || store.DB == nil {
		return nil, errors.New("database store is nil")
	}
	_ = db.EnsureAutopilotMigrations(ctx, store.DB)
	cleanID := strings.TrimSpace(itemID)
	if cleanID == "" {
		return nil, errors.New("item_id 不能为空")
	}

	var (
		row        relistItemRow
		prodID     sql.NullInt64
		imgRawJSON string
	)
	err := store.Reader().QueryRowContext(ctx, `
		SELECT pi.account_id, pi.product_id, pi.item_id, COALESCE(pi.title, ''), COALESCE(pi.description, ''),
		       COALESCE(pi.price_cny, 0), COALESCE(pi.category_id, ''), COALESCE(pi.image_urls_json, '[]'),
		       COALESCE(pi.relist_round, 0), COALESCE(a.cookie, ''), COALESCE(a.seller_type, '')
		FROM platform_items pi
		JOIN accounts a ON a.id = pi.account_id
		WHERE pi.item_id = ?
		ORDER BY pi.updated_at DESC, pi.id DESC
		LIMIT 1
	`, cleanID).Scan(
		&row.AccountDBID, &prodID, &row.ItemID, &row.Title, &row.Description,
		&row.PriceCNY, &row.CategoryID, &imgRawJSON,
		&row.RelistRound, &row.Cookie, &row.SellerType,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("未找到商品 %s", cleanID)
		}
		return nil, fmt.Errorf("查询商品失败: %w", err)
	}
	if row.Cookie, err = store.OpenCookie(row.Cookie); err != nil {
		return nil, fmt.Errorf("解密账号 Cookie 失败: %w", err)
	}
	if prodID.Valid && prodID.Int64 > 0 {
		v := prodID.Int64
		row.ProductID = &v
	}
	row.ImageURLs = parseImageURLList(imgRawJSON)
	return &row, nil
}

func parseImageURLList(rawJSON string) []string {
	var parsed []string
	if err := json.Unmarshal([]byte(strings.TrimSpace(rawJSON)), &parsed); err != nil {
		return nil
	}
	out := make([]string, 0, len(parsed))
	for _, s := range parsed {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func enrichItemFromDetailIfNeeded(ctx context.Context, row *relistItemRow, opts *MTOPOptions) {
	if row == nil || strings.TrimSpace(row.Cookie) == "" {
		return
	}
	if strings.TrimSpace(row.Description) != "" && len(row.ImageURLs) > 0 {
		return
	}
	det := GetItemDetail(ctx, row.Cookie, row.ItemID, opts)
	if det == nil || !det.Success || det.Item == nil {
		return
	}
	if strings.TrimSpace(row.Title) == "" && strings.TrimSpace(det.Item.Title) != "" {
		row.Title = strings.TrimSpace(det.Item.Title)
	}
	if strings.TrimSpace(row.Description) == "" && strings.TrimSpace(det.Item.Description) != "" {
		row.Description = strings.TrimSpace(det.Item.Description)
	}
	if row.PriceCNY <= 0 && det.Item.PriceCNY > 0 {
		row.PriceCNY = det.Item.PriceCNY
	}
	if strings.TrimSpace(row.CategoryID) == "" && strings.TrimSpace(det.Item.CategoryID) != "" {
		row.CategoryID = strings.TrimSpace(det.Item.CategoryID)
	}
	if len(row.ImageURLs) == 0 && len(det.Item.ImageURLs) > 0 {
		row.ImageURLs = append([]string(nil), det.Item.ImageURLs...)
	}
}

// PreviewZombieRelist generates a refreshed title & description for a zombie item using
// configured AI (2026 Xianyu 30-char SEO formula) with an automatic deterministic SEO
// template fallback, and scans the resulting copy with internal/compliance.
func PreviewZombieRelist(ctx context.Context, store *db.Store, aiCfg AIConfig, req ZombieRelistPreviewReq, opts *MTOPOptions) (*ZombieRelistPreview, error) {
	row, err := loadRelistItemRow(ctx, store, req.ItemID)
	if err != nil {
		return nil, err
	}
	enrichItemFromDetailIfNeeded(ctx, row, opts)

	oldTitle := strings.TrimSpace(row.Title)
	oldDesc := strings.TrimSpace(row.Description)
	newPrice := req.NewPriceCNY
	if newPrice <= 0 {
		newPrice = row.PriceCNY
	}

	var (
		newTitle      string
		newDesc       string
		usedAI        bool
		rewriteSource = "seo_template"
	)

	customTitle := strings.TrimSpace(req.CustomTitle)
	customDesc := strings.TrimSpace(req.CustomDesc)

	if customTitle != "" && customDesc != "" {
		newTitle = truncateRunes(customTitle, 30)
		newDesc = customDesc
	} else {
		if aiCfg.IsConfigured() {
			aiTitle, aiDesc, aiErr := rewriteZombieCopyWithAI(ctx, aiCfg, oldTitle, oldDesc, newPrice)
			if aiErr == nil && strings.TrimSpace(aiTitle) != "" && strings.TrimSpace(aiDesc) != "" {
				newTitle = truncateRunes(strings.TrimSpace(aiTitle), 30)
				newDesc = strings.TrimSpace(aiDesc)
				usedAI = true
				rewriteSource = "ai"
			}
		}
		if newTitle == "" || newDesc == "" {
			tplTitle, tplDesc := rewriteZombieCopyDeterministic(row.ItemID, oldTitle, oldDesc)
			if newTitle == "" {
				newTitle = tplTitle
			}
			if newDesc == "" {
				newDesc = tplDesc
			}
			usedAI = false
			rewriteSource = "seo_template"
		}
		if customTitle != "" {
			newTitle = truncateRunes(customTitle, 30)
		}
		if customDesc != "" {
			newDesc = customDesc
		}
	}

	scanRes := scanRelistCompliance(ctx, store, newTitle, newDesc)
	warnings := collectComplianceWarnings(scanRes)

	imgList := row.ImageURLs
	if imgList == nil {
		imgList = []string{}
	}

	return &ZombieRelistPreview{
		ItemID:             row.ItemID,
		AccountID:          row.AccountDBID,
		ProductID:          row.ProductID,
		OldTitle:           oldTitle,
		NewTitle:           newTitle,
		OldDescription:     oldDesc,
		NewDescription:     newDesc,
		OldPriceCNY:        row.PriceCNY,
		NewPriceCNY:        newPrice,
		ImageCount:         len(imgList),
		ImageURLs:          imgList,
		UsedAI:             usedAI,
		RewriteSource:      rewriteSource,
		ComplianceVerdict:  scanRes.Verdict,
		ComplianceWarnings: warnings,
	}, nil
}

func rewriteZombieCopyWithAI(ctx context.Context, aiCfg AIConfig, oldTitle, oldDesc string, priceCNY float64) (string, string, error) {
	sysPrompt := `你是2026年闲鱼虚拟数字商品SEO优化专家。请帮卖家将曝光停滞的旧商品“洗白重发”，严格遵守：
1. 新标题不超过30个汉字/字符，核心搜索词前置，突出高转化卖点，避免与原标题完全雷同。
2. 新描述采用清晰的项目符号结构（3-5条），写明商品权益、站内交付方式、使用说明与售后保障。
3. 严禁出现任何站外引流词（如微信/VX/V信/QQ/加V/扫码/站外/链接发你）或平台违禁红线词（VPN/翻墙/破解/盗版/外挂/黑卡）。
4. 仅输出合法 JSON：{"title":"新标题","description":"新描述"}，不要附加解释或代码块。`

	userPrompt := fmt.Sprintf("原标题：%s\n原描述：%s\n售价：%.2f 元\n请生成新的高点击率标题和清爽描述。",
		firstNonEmpty(oldTitle, "数字权益服务"),
		firstNonEmpty(oldDesc, oldTitle, "正规数字权益服务，拍下站内交付。"),
		priceCNY,
	)

	raw, err := CallChatCompletion(ctx, aiCfg, []LLMChatMessage{
		{Role: "system", Content: sysPrompt},
		{Role: "user", Content: userPrompt},
	}, 0.7, 600, true)
	if err != nil {
		return "", "", err
	}

	cleaned := stripMarkdownCodeFences(raw)
	var parsed struct {
		Title       string `json:"title"`
		Description string `json:"description"`
	}
	if err := json.Unmarshal([]byte(cleaned), &parsed); err != nil {
		return "", "", fmt.Errorf("解析AI返回JSON失败: %w", err)
	}
	title := strings.TrimSpace(parsed.Title)
	desc := strings.TrimSpace(parsed.Description)
	if title == "" || desc == "" {
		return "", "", errors.New("AI 返回标题或描述为空")
	}
	return truncateRunes(title, 30), desc, nil
}

func rewriteZombieCopyDeterministic(itemID, oldTitle, oldDesc string) (string, string) {
	baseTitle := strings.TrimSpace(oldTitle)
	var existingPrefix string
	if m := leadingBracketTagRe.FindString(baseTitle); m != "" {
		existingPrefix = strings.TrimSpace(m)
		baseTitle = strings.TrimSpace(baseTitle[len(m):])
	}
	if baseTitle == "" {
		baseTitle = "数字权益服务"
	}

	h := fnv.New32a()
	_, _ = h.Write([]byte(itemID + "|" + oldTitle))
	idx := int(h.Sum32()) % len(relistHighCTRPrefixes)
	prefix := relistHighCTRPrefixes[idx]
	if prefix == existingPrefix {
		prefix = relistHighCTRPrefixes[(idx+1)%len(relistHighCTRPrefixes)]
	}

	maxCoreRunes := 30 - len([]rune(prefix))
	if maxCoreRunes < 1 {
		maxCoreRunes = 1
	}
	newTitle := prefix + truncateRunes(baseTitle, maxCoreRunes)

	coreDesc := strings.TrimSpace(oldDesc)
	if coreDesc == "" {
		coreDesc = baseTitle
	}
	// Strip any duplicated bullet headers if previously washed.
	coreDesc = truncateRunes(coreDesc, 400)

	lines := []string{
		"【商品亮点】" + baseTitle,
		"• 商品说明：" + coreDesc,
		"• 交付方式：拍下后站内快速交付，全程平台担保交易",
		"• 服务保障：有任何使用疑问欢迎站内私信咨询，及时响应",
	}
	return newTitle, strings.Join(lines, "\n")
}

func scanRelistCompliance(ctx context.Context, store *db.Store, title, desc string) compliance.ScanResult {
	if store != nil {
		if res, err := compliance.ScanContentWithStore(ctx, store, title, desc); err == nil {
			return res
		}
	}
	return compliance.ScanContent(title, desc)
}

func collectComplianceWarnings(scanRes compliance.ScanResult) []string {
	warnings := make([]string, 0, len(scanRes.Warnings)+len(scanRes.Hits))
	seen := make(map[string]bool)
	for _, w := range scanRes.Warnings {
		w = strings.TrimSpace(w)
		if w != "" && !seen[w] {
			seen[w] = true
			warnings = append(warnings, w)
		}
	}
	for _, hit := range scanRes.Hits {
		msg := strings.TrimSpace(hit.Reason)
		if msg == "" {
			msg = fmt.Sprintf("命中敏感词「%s」", hit.Term)
		} else if hit.Term != "" && !strings.Contains(msg, hit.Term) {
			msg = fmt.Sprintf("「%s」%s", hit.Term, msg)
		}
		if !seen[msg] {
			seen[msg] = true
			warnings = append(warnings, msg)
		}
	}
	return warnings
}

// ExecuteZombieRelist performs compliance validation, optional pure-Go image hash refresh,
// and either schedules a peak-hour listing (`mode="schedule_peak"`) or atomically publishes
// a new item and only unshelves the old item after PublishItem returns a valid NewItemID (`mode="now"`).
func ExecuteZombieRelist(ctx context.Context, store *db.Store, guard *RiskGuard, req ZombieRelistExecuteReq, opts *MTOPOptions) (*ZombieRelistExecuteResult, error) {
	return executeZombieRelist(ctx, store, guard, req, opts, PublishItem, UnshelveItem)
}

func executeZombieRelist(
	ctx context.Context,
	store *db.Store,
	guard *RiskGuard,
	req ZombieRelistExecuteReq,
	opts *MTOPOptions,
	publishFn func(ctx context.Context, cookie string, input PublishInput, opts *MTOPOptions) *PublishResult,
	unshelveFn func(ctx context.Context, cookie, itemID string, opts *MTOPOptions) *ItemMutationResult,
) (*ZombieRelistExecuteResult, error) {
	if publishFn == nil {
		publishFn = PublishItem
	}
	if unshelveFn == nil {
		unshelveFn = UnshelveItem
	}
	nowFn := req.nowFn
	if nowFn == nil {
		nowFn = db.NowUTC
	}
	row, err := loadRelistItemRow(ctx, store, req.ItemID)
	if err != nil {
		return nil, err
	}
	enrichItemFromDetailIfNeeded(ctx, row, opts)

	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = strings.TrimSpace(row.Title)
	}
	title = truncateRunes(title, 30)

	desc := strings.TrimSpace(req.Description)
	if desc == "" {
		desc = strings.TrimSpace(row.Description)
	}
	if title == "" || desc == "" {
		return nil, errors.New("商品标题和描述不能为空")
	}

	price := req.PriceCNY
	if price <= 0 {
		price = row.PriceCNY
	}
	if price <= 0 {
		return nil, errors.New("商品售价必须大于 0")
	}

	// Compliance hard-block check before touching images or platform APIs.
	scanRes := scanRelistCompliance(ctx, store, title, desc)
	if scanRes.Verdict == compliance.VerdictBlock {
		warnings := collectComplianceWarnings(scanRes)
		detail := "命中平台红线或引流违禁词"
		if len(warnings) > 0 {
			detail = strings.Join(warnings, "；")
		}
		return nil, fmt.Errorf("合规拦截（已阻止重发）：%s", detail)
	}

	// Resolve source images (fallback to bound product image_paths if platform item has none).
	sourceImages := append([]string(nil), row.ImageURLs...)
	if len(sourceImages) == 0 && row.ProductID != nil {
		var prodImgJSON string
		if qErr := store.Reader().QueryRowContext(ctx, `SELECT COALESCE(image_paths, '[]') FROM products WHERE id = ?`, *row.ProductID).Scan(&prodImgJSON); qErr == nil {
			sourceImages = parseImageURLList(prodImgJSON)
		}
	}
	if len(sourceImages) == 0 {
		return nil, errors.New("商品缺少可用图片，无法执行重发")
	}
	if len(sourceImages) > 9 {
		sourceImages = sourceImages[:9]
	}

	finalImagePaths := make([]string, 0, len(sourceImages))
	var originalHashes, refreshedHashes []string
	var createdTempFiles []string
	var refreshedBytesList [][]byte
	imagesRefreshed := 0

	if req.RefreshImage {
		uploadsDir := filepath.Join("data", "uploads", "relist")
		if strings.TrimSpace(req.StaticRoot) != "" {
			uploadsDir = filepath.Join(strings.TrimSpace(req.StaticRoot), "uploads", "relist")
		}
		if mkErr := os.MkdirAll(uploadsDir, 0o755); mkErr != nil {
			return nil, fmt.Errorf("创建重发图片目录失败: %w", mkErr)
		}

		for idx, srcImg := range sourceImages {
			rawBytes, name, _, readErr := readImageBytes(ctx, srcImg, req.StaticRoot, opts)
			if readErr != nil {
				for _, f := range createdTempFiles {
					_ = os.Remove(f)
				}
				return nil, fmt.Errorf("读取第 %d 张图片失败: %w", idx+1, readErr)
			}
			refBytes, newExt, oldHash, newHash, refErr := RefreshImageBytesForRelist(rawBytes, filepath.Ext(name))
			if refErr != nil {
				for _, f := range createdTempFiles {
					_ = os.Remove(f)
				}
				return nil, fmt.Errorf("刷新第 %d 张图片哈希失败: %w", idx+1, refErr)
			}
			shortUID := strings.ReplaceAll(uuid.New().String(), "-", "")[:12]
			fileName := fmt.Sprintf("relist_%s_%d_%s%s", sanitizeFileToken(row.ItemID), idx+1, shortUID, newExt)
			fullPath := filepath.Join(uploadsDir, fileName)
			if wErr := os.WriteFile(fullPath, refBytes, 0o644); wErr != nil {
				for _, f := range createdTempFiles {
					_ = os.Remove(f)
				}
				return nil, fmt.Errorf("保存刷新图片失败: %w", wErr)
			}
			createdTempFiles = append(createdTempFiles, fullPath)
			refreshedBytesList = append(refreshedBytesList, refBytes)
			finalImagePaths = append(finalImagePaths, "/uploads/relist/"+fileName)
			originalHashes = append(originalHashes, oldHash)
			refreshedHashes = append(refreshedHashes, newHash)
			imagesRefreshed++
		}
	} else {
		finalImagePaths = append(finalImagePaths, sourceImages...)
	}

	// Pre-publish / pre-schedule main-image OCR compliance gate (fail-closed when enabled).
	var ocrCfg compliance.ImageOCRConfig
	if req.ImageOCRConfig != nil {
		ocrCfg = *req.ImageOCRConfig
	} else {
		ocrCfg = compliance.LoadImageOCRConfig(ctx, store, compliance.ImageOCRFallbackAI{
			BaseURL:    req.AIConfig.BaseURL,
			APIKey:     req.AIConfig.APIKey,
			Model:      req.AIConfig.Model,
			ProxyURL:   req.AIConfig.ProxyURL,
			HTTPClient: req.AIConfig.HTTPClient,
		})
	}
	if ocrCfg.Enabled {
		cleanupRelistTemp := func() {
			for _, f := range createdTempFiles {
				_ = os.Remove(f)
			}
		}
		if !ocrCfg.IsConfigured() {
			cleanupRelistTemp()
			return nil, errors.New("主图 OCR 合规拦截（已阻止重发）：已开启主图 OCR 合规扫描，但未配置有效的 Vision/AI 模型接口")
		}
		for idx, imgPath := range finalImagePaths {
			var (
				ocrRes compliance.ImageOCRResult
				ocrErr error
			)
			if req.RefreshImage && idx < len(refreshedBytesList) {
				ocrRes, ocrErr = compliance.ScanImageBytesWithOCR(ctx, store, ocrCfg, refreshedBytesList[idx])
			} else {
				ocrRes, ocrErr = compliance.ScanImageFileOrURLWithOCR(ctx, store, ocrCfg, req.StaticRoot, imgPath)
			}
			if ocrErr != nil || !ocrRes.Passed || ocrRes.Verdict == compliance.VerdictBlock {
				cleanupRelistTemp()
				reason := strings.TrimSpace(ocrRes.Reason)
				if reason == "" && ocrErr != nil {
					reason = ocrErr.Error()
				}
				if reason == "" {
					reason = "未通过主图 OCR 合规扫描"
				}
				return nil, fmt.Errorf("主图 OCR 合规拦截（第 %d 张图片，已阻止重发）：%s", idx+1, reason)
			}
		}
	}

	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" {
		mode = "now"
	}

	switch mode {
	case "schedule_peak":
		peakHour := req.PeakHourCST
		if peakHour < 0 || peakHour > 23 || (req.PeakHourCST == 0 && mode == "schedule_peak") {
			// Default to 20:00 CST when omitted (0).
			if req.PeakHourCST <= 0 || req.PeakHourCST > 23 {
				peakHour = 20
			}
		}
		scheduledAtUTC := nextPeakHourCST(nowFn(), peakHour)
		scheduledAtStr := db.FormatUTCTime(scheduledAtUTC)
		nowStr := db.FormatUTCTime(nowFn())

		imgJSONBytes, _ := json.Marshal(finalImagePaths)
		var prodIDArg any
		if row.ProductID != nil {
			prodIDArg = *row.ProductID
		}
		res, insErr := store.DB.ExecContext(ctx, `
			INSERT INTO listings (
				product_id, account_id, item_id, title, description, price, quantity,
				category_id, image_paths, shipping_method, status, source_item_id,
				scheduled_at, created_at, updated_at
			) VALUES (?, ?, '', ?, ?, ?, 1, ?, ?, 'none', 'scheduled', ?, ?, ?, ?)
		`, prodIDArg, row.AccountDBID, title, desc, price, row.CategoryID, string(imgJSONBytes), row.ItemID, scheduledAtStr, nowStr, nowStr)
		if insErr != nil {
			return nil, fmt.Errorf("写入定时重发任务失败: %w", insErr)
		}
		listingID, _ := res.LastInsertId()
		_ = store.LogAudit(ctx, "admin", "relist.schedule_peak", fmt.Sprintf("item=%s listing=%d scheduled_at=%s refreshed=%d", row.ItemID, listingID, scheduledAtStr, imagesRefreshed))

		return &ZombieRelistExecuteResult{
			Success:         true,
			Mode:            "schedule_peak",
			OldItemID:       row.ItemID,
			ListingID:       listingID,
			ScheduledAt:     scheduledAtStr,
			OldUnshelved:    false,
			ImagesRefreshed: imagesRefreshed,
			OriginalHashes:  originalHashes,
			RefreshedHashes: refreshedHashes,
			Message:         fmt.Sprintf("已加入高峰期定时重发队列（计划时间 %s），旧商品暂不下架", scheduledAtStr),
		}, nil

	case "now":
		if strings.TrimSpace(row.Cookie) == "" {
			return nil, errors.New("账号缺少有效 Cookie，无法立即重发")
		}
		if guard != nil {
			if rlErr := guard.EnforceAccountRateLimit(ctx, row.AccountDBID, 0); rlErr != nil {
				return nil, rlErr
			}
		}

		pubOpts := cloneMTOPOptions(opts, MakeCookieUpdater(store, row.AccountDBID))
		var fishShopPtr *bool
		if strings.EqualFold(row.SellerType, "fish_shop") {
			v := true
			fishShopPtr = &v
		} else if strings.EqualFold(row.SellerType, "personal") {
			v := false
			fishShopPtr = &v
		}

		pubRes := publishFn(ctx, row.Cookie, PublishInput{
			Title:          title,
			Description:    desc,
			PriceCNY:       price,
			Quantity:       1,
			CategoryID:     row.CategoryID,
			ShippingMethod: "none",
			ImagePaths:     finalImagePaths,
			StaticRoot:     req.StaticRoot,
			FishShop:       fishShopPtr,
		}, pubOpts)

		if pubRes == nil || !pubRes.Success || strings.TrimSpace(pubRes.ItemID) == "" {
			msg := "新商品发布失败"
			if pubRes != nil && strings.TrimSpace(pubRes.Message) != "" {
				msg = pubRes.Message
			}
			if guard != nil && pubRes != nil {
				guard.InspectPlatformResultForRisk(ctx, store, row.AccountDBID, map[string]any{
					"success":         false,
					"message":         msg,
					"account_invalid": pubRes.AccountInvalid,
				})
			}
			// Atomic safety: NEVER unshelve old item when PublishItem fails.
			return nil, fmt.Errorf("重发发布失败（旧商品已保留在架）：%s", msg)
		}

		newItemID := strings.TrimSpace(pubRes.ItemID)
		newItemURL := firstNonEmpty(strings.TrimSpace(pubRes.ItemURL), CanonicalItemURL(newItemID))
		currentCookie := firstNonEmpty(pubRes.CookiesStr, row.Cookie)

		// ONLY unshelve old item AFTER PublishItem returns a valid NewItemID.
		unshelveRes := unshelveFn(ctx, currentCookie, row.ItemID, pubOpts)
		oldUnshelved := unshelveRes != nil && unshelveRes.Success

		nowStr := db.FormatUTCTime(nowFn())
		nextRound := row.RelistRound + 1
		imgJSONBytes, _ := json.Marshal(finalImagePaths)
		var prodIDArg any
		if row.ProductID != nil {
			prodIDArg = *row.ProductID
		}

		if _, uErr := store.DB.ExecContext(ctx, `
			INSERT INTO platform_items (
				account_id, product_id, item_id, title, description, price_cny, quantity,
				status, category_id, image_urls_json, relist_round, synced_at, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, 1, 'online', ?, ?, ?, ?, ?, ?)
			ON CONFLICT(account_id, item_id) DO UPDATE SET
				product_id = COALESCE(excluded.product_id, platform_items.product_id),
				title = excluded.title,
				description = excluded.description,
				price_cny = excluded.price_cny,
				status = 'online',
				category_id = excluded.category_id,
				image_urls_json = excluded.image_urls_json,
				relist_round = MAX(platform_items.relist_round, excluded.relist_round),
				synced_at = excluded.synced_at,
				updated_at = excluded.updated_at
		`, row.AccountDBID, prodIDArg, newItemID, title, desc, price, row.CategoryID, string(imgJSONBytes), nextRound, nowStr, nowStr, nowStr); uErr != nil {
			slog.Warn("relist upsert new platform_item failed", "account_id", row.AccountDBID, "item_id", newItemID, "error", uErr)
		}

		if oldUnshelved {
			if _, uErr := store.DB.ExecContext(ctx, `
				UPDATE platform_items
				SET status = 'offline', relisted_item_id = ?, updated_at = ?
				WHERE account_id = ? AND item_id = ?
			`, newItemID, nowStr, row.AccountDBID, row.ItemID); uErr != nil {
				slog.Warn("relist mark old platform_item offline failed", "account_id", row.AccountDBID, "item_id", row.ItemID, "error", uErr)
			}
		} else {
			if _, uErr := store.DB.ExecContext(ctx, `
				UPDATE platform_items
				SET relisted_item_id = ?, updated_at = ?
				WHERE account_id = ? AND item_id = ?
			`, newItemID, nowStr, row.AccountDBID, row.ItemID); uErr != nil {
				slog.Warn("relist mark old platform_item relisted_item_id failed", "account_id", row.AccountDBID, "item_id", row.ItemID, "error", uErr)
			}
		}

		if guard != nil {
			guard.InspectPlatformResultForRisk(ctx, store, row.AccountDBID, map[string]any{"success": true})
		}

		msg := fmt.Sprintf("重发成功，新商品 %s 已上架并自动下架旧商品 %s", newItemID, row.ItemID)
		if !oldUnshelved {
			unshelveErr := "未知原因"
			if unshelveRes != nil && strings.TrimSpace(unshelveRes.Message) != "" {
				unshelveErr = unshelveRes.Message
			}
			msg = fmt.Sprintf("新商品 %s 已上架，但旧商品 %s 自动下架失败（%s），请手动下架", newItemID, row.ItemID, unshelveErr)
		}
		if aErr := store.LogAudit(ctx, "admin", "relist.now", fmt.Sprintf("old=%s new=%s round=%d unshelved=%v refreshed=%d", row.ItemID, newItemID, nextRound, oldUnshelved, imagesRefreshed)); aErr != nil {
			slog.Warn("relist log audit failed", "old_item_id", row.ItemID, "error", aErr)
		}

		return &ZombieRelistExecuteResult{
			Success:         true,
			Mode:            "now",
			OldItemID:       row.ItemID,
			NewItemID:       newItemID,
			NewItemURL:      newItemURL,
			OldUnshelved:    oldUnshelved,
			RelistRound:     nextRound,
			ImagesRefreshed: imagesRefreshed,
			OriginalHashes:  originalHashes,
			RefreshedHashes: refreshedHashes,
			Message:         msg,
		}, nil

	default:
		return nil, fmt.Errorf("不支持的重发模式: %q（仅支持 now 或 schedule_peak）", req.Mode)
	}
}

// AutoArchiveZombieItem unshelves an online zombie item (if still online), marks its local status
// as 'archived', and writes an audit_logs entry ('relist.auto_archive').
func AutoArchiveZombieItem(ctx context.Context, store *db.Store, guard *RiskGuard, accountID int64, itemID, reason string, opts *MTOPOptions) error {
	return autoArchiveZombieItemWithFn(ctx, store, guard, accountID, itemID, reason, opts, db.NowUTC, UnshelveItem)
}

func autoArchiveZombieItemWithFn(
	ctx context.Context,
	store *db.Store,
	guard *RiskGuard,
	accountID int64,
	itemID, reason string,
	opts *MTOPOptions,
	nowFn func() time.Time,
	unshelveFn func(ctx context.Context, cookie, itemID string, opts *MTOPOptions) *ItemMutationResult,
) error {
	if store == nil || store.DB == nil {
		return errors.New("database store is nil")
	}
	_ = db.EnsureAutopilotMigrations(ctx, store.DB)
	cleanID := strings.TrimSpace(itemID)
	if accountID <= 0 || cleanID == "" {
		return errors.New("account_id 和 item_id 不能为空")
	}
	if nowFn == nil {
		nowFn = db.NowUTC
	}
	if unshelveFn == nil {
		unshelveFn = UnshelveItem
	}

	var curStatus, rawCookie string
	err := store.Reader().QueryRowContext(ctx, `
		SELECT COALESCE(pi.status, ''), COALESCE(a.cookie, '')
		FROM platform_items pi
		JOIN accounts a ON a.id = pi.account_id
		WHERE pi.account_id = ? AND pi.item_id = ?
		LIMIT 1
	`, accountID, cleanID).Scan(&curStatus, &rawCookie)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("未找到商品 %s", cleanID)
		}
		return fmt.Errorf("查询商品失败: %w", err)
	}

	if strings.EqualFold(strings.TrimSpace(curStatus), "online") {
		cookie, decErr := store.OpenCookie(rawCookie)
		if decErr != nil {
			return fmt.Errorf("解密账号 Cookie 失败: %w", decErr)
		}
		if strings.TrimSpace(cookie) == "" {
			return errors.New("账号缺少有效 Cookie，无法自动下架归档")
		}
		if guard != nil {
			if rlErr := guard.EnforceAccountRateLimit(ctx, accountID, 0); rlErr != nil {
				return rlErr
			}
		}
		callOpts := cloneMTOPOptions(opts, MakeCookieUpdater(store, accountID))
		uRes := unshelveFn(ctx, cookie, cleanID, callOpts)
		if guard != nil && uRes != nil {
			guard.InspectPlatformResultForRisk(ctx, store, accountID, map[string]any{
				"success": uRes.Success,
				"message": uRes.Message,
				"raw":     uRes.Raw,
			})
		}
		if uRes == nil || !uRes.Success {
			msg := "未知原因"
			if uRes != nil && strings.TrimSpace(uRes.Message) != "" {
				msg = uRes.Message
			}
			return fmt.Errorf("自动下架归档失败（%s）：%s", cleanID, msg)
		}
	}

	nowStr := db.FormatUTCTime(nowFn())
	if _, uErr := store.DB.ExecContext(ctx, `
		UPDATE platform_items
		SET status = 'archived', updated_at = ?
		WHERE account_id = ? AND item_id = ?
	`, nowStr, accountID, cleanID); uErr != nil {
		return fmt.Errorf("更新商品归档状态失败: %w", uErr)
	}

	cleanReason := strings.TrimSpace(reason)
	if cleanReason == "" {
		cleanReason = "连续多轮重发无曝光，自动下架归档"
	}
	if aErr := store.LogAudit(ctx, "autopilot", "relist.auto_archive", fmt.Sprintf("account=%d item=%s reason=%s", accountID, cleanID, cleanReason)); aErr != nil {
		slog.Warn("relist auto_archive log audit failed", "account_id", accountID, "item_id", cleanID, "error", aErr)
	}
	return nil
}

func nextPeakHourCST(nowUTC time.Time, peakHour int) time.Time {
	if peakHour < 0 || peakHour > 23 {
		peakHour = 20
	}
	cst := time.FixedZone("CST", 8*3600)
	nowCST := nowUTC.In(cst)
	target := time.Date(nowCST.Year(), nowCST.Month(), nowCST.Day(), peakHour, 0, 0, 0, cst)
	if !target.After(nowCST) {
		target = target.AddDate(0, 0, 1)
	}
	return target.UTC()
}

func sanitizeFileToken(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r == '_' || r == '-' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "item"
	}
	return b.String()
}
