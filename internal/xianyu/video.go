package xianyu

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wrs0918/xyhub/internal/security"
)

const (
	VideoBizCode     = "s_upload_xy_shequ"
	VideoUserSite    = 77
	VideoSDKVersion  = "0.6.3"
	VideoConfigURL   = "https://upload.media.aliyun.com/api/gateway/bizConfig"
	DefaultSliceSize = 2 * 1024 * 1024
	MaxPartRetries   = 3
)

var (
	videoMTOPParams = map[string]string{"preventFallback": "true", "dataType": "jsonp"}
	sliceSizeRe     = regexp.MustCompile(`[0-9]+(?:\.[0-9]+)?`)
)

// ParseMP4Dimensions reads video width and height from an MP4/MOV `tkhd` box (16.16 fixed-point).
// Pure Go implementation with zero CGO/OpenCV dependencies.
func ParseMP4Dimensions(content []byte) (int, int) {
	marker := []byte("tkhd")
	start := 0
	for {
		idx := bytes.Index(content[start:], marker)
		if idx < 0 {
			return 0, 0
		}
		abs := start + idx
		if abs >= 4 && abs+84 <= len(content) {
			version := content[abs+4]
			widthOffset := abs + 80
			if version != 0 {
				widthOffset = abs + 92
			}
			if widthOffset+8 <= len(content) {
				w := int(binary.BigEndian.Uint32(content[widthOffset:widthOffset+4]) >> 16)
				h := int(binary.BigEndian.Uint32(content[widthOffset+4:widthOffset+8]) >> 16)
				if w > 0 && h > 0 {
					return w, h
				}
			}
		}
		start = abs + len(marker)
	}
}

// ParseMP4Duration reads video duration in seconds from an MP4/MOV `mvhd` box.
func ParseMP4Duration(content []byte) float64 {
	marker := []byte("mvhd")
	idx := bytes.Index(content, marker)
	if idx < 4 || idx+28 > len(content) {
		return 0
	}
	version := content[idx+4]
	if version == 0 {
		if idx+24 > len(content) {
			return 0
		}
		timescale := binary.BigEndian.Uint32(content[idx+16 : idx+20])
		duration := binary.BigEndian.Uint32(content[idx+20 : idx+24])
		if timescale == 0 {
			return 0
		}
		return float64(duration) / float64(timescale)
	}
	if idx+36 > len(content) {
		return 0
	}
	timescale := binary.BigEndian.Uint32(content[idx+24 : idx+28])
	duration := binary.BigEndian.Uint64(content[idx+28 : idx+36])
	if timescale == 0 {
		return 0
	}
	return float64(duration) / float64(timescale)
}

// ParseRSAPublicKey parses PEM, raw base64 DER, or escaped-newline RSA public keys.
func ParseRSAPublicKey(rawKey string) (*rsa.PublicKey, error) {
	cleaned := strings.TrimSpace(strings.ReplaceAll(rawKey, `\n`, "\n"))
	if cleaned == "" {
		return nil, fmt.Errorf("闲鱼视频上传授权返回的 RSA 公钥无效")
	}

	var der []byte
	if block, _ := pem.Decode([]byte(cleaned)); block != nil {
		der = block.Bytes
	} else {
		compact := strings.NewReplacer("\n", "", "\r", "", " ", "").Replace(cleaned)
		var err error
		der, err = base64.StdEncoding.DecodeString(compact)
		if err != nil {
			return nil, fmt.Errorf("闲鱼视频上传授权返回的 RSA 公钥无效: %w", err)
		}
	}

	if pubAny, err := x509.ParsePKIXPublicKey(der); err == nil {
		if rsaPub, ok := pubAny.(*rsa.PublicKey); ok {
			return rsaPub, nil
		}
	}
	if rsaPub, err := x509.ParsePKCS1PublicKey(der); err == nil {
		return rsaPub, nil
	}
	return nil, fmt.Errorf("闲鱼视频上传授权返回的 RSA 公钥无效")
}

// EncryptSecondUpload encrypts `{"md5":"<UPPER_HEX>","fileSize":N}` using RSA PKCS#1 v1.5
// and returns base64-encoded ciphertext.
func EncryptSecondUpload(publicKey string, content []byte, fileSize int) (string, error) {
	pub, err := ParseRSAPublicKey(publicKey)
	if err != nil {
		return "", err
	}
	sum := md5.Sum(content)
	plain := fmt.Sprintf(`{"md5":"%s","fileSize":%d}`, strings.ToUpper(hex.EncodeToString(sum[:])), fileSize)
	encrypted, err := rsa.EncryptPKCS1v15(rand.Reader, pub, []byte(plain))
	if err != nil {
		return "", fmt.Errorf("RSA 加密秒传参数失败: %w", err)
	}
	return base64.StdEncoding.EncodeToString(encrypted), nil
}

// ExtractOrGenerateVideoCover tries ffmpeg in PATH to extract the first frame as JPEG;
// if ffmpeg is unavailable or fails, generates a clean solid JPEG cover via stdlib image/jpeg.
func ExtractOrGenerateVideoCover(ctx context.Context, content []byte, name string, width, height int) ([]byte, int, int, error) {
	if ffmpegPath, err := exec.LookPath("ffmpeg"); err == nil && len(content) > 0 {
		ext := filepath.Ext(name)
		if ext == "" {
			ext = ".mp4"
		}
		tmpIn, err1 := os.CreateTemp("", "xyvid_*"+ext)
		if err1 == nil {
			inPath := tmpIn.Name()
			_, _ = tmpIn.Write(content)
			_ = tmpIn.Close()
			defer os.Remove(inPath)

			outPath := inPath + "_cover.jpg"
			defer os.Remove(outPath)

			cmdCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			cmd := exec.CommandContext(cmdCtx, ffmpegPath, "-y", "-i", inPath, "-vframes", "1", "-q:v", "2", outPath)
			if err := cmd.Run(); err == nil {
				if jpegBytes, err := os.ReadFile(outPath); err == nil && len(jpegBytes) > 0 {
					w, h := decodeImageDimensions(jpegBytes)
					return jpegBytes, w, h, nil
				}
			}
		}
	}

	// Fallback: pure-Go stdlib JPEG cover (ZERO OpenCV/CGO)
	if width <= 0 {
		width = 720
	}
	if height <= 0 {
		height = 1280
	}
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	bg := color.RGBA{R: 24, G: 28, B: 36, A: 255}
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.SetRGBA(x, y, bg)
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		return nil, 0, 0, fmt.Errorf("生成视频封面失败: %w", err)
	}
	return buf.Bytes(), width, height, nil
}

// VideoUploadInput describes a video to upload for publishing.
type VideoUploadInput struct {
	Path         string
	URL          string
	ThumbnailURL string
	CoverURL     string
	Width        int
	Height       int
}

// UploadPublishVideo uploads a video via Goofish bizConfig -> init -> (second) -> OSS chunks -> complete
// and returns the imageInfoDOList video payload and potentially refreshed cookie.
func UploadPublishVideo(ctx context.Context, input VideoUploadInput, cookie, accountID, staticRoot string, opts *MTOPOptions) (map[string]any, string, error) {
	content, name, mimeType, err := readVideoBytes(ctx, input, staticRoot, opts)
	if err != nil {
		return nil, cookie, err
	}

	w, h := input.Width, input.Height
	if w <= 0 || h <= 0 {
		w, h = ParseMP4Dimensions(content)
	}
	coverBytes, coverW, coverH, err := ExtractOrGenerateVideoCover(ctx, content, name, w, h)
	if err != nil {
		return nil, cookie, err
	}
	if w <= 0 {
		w = coverW
	}
	if h <= 0 {
		h = coverH
	}

	currentCookie := cookie
	cfg, err := fetchVideoBizConfig(ctx, currentCookie, opts)
	if err != nil {
		return nil, currentCookie, err
	}
	apiInfo := asMap(cfg["apiInfo"])
	initAPI := firstNonEmpty(mapStr(apiInfo, "init"), "mtop.video.upload.init.xianyu")

	videoCallOpts := func(method string) *MTOPOptions {
		o := cloneMTOPOptions(opts, func(ctx context.Context, nc string) error {
			currentCookie = nc
			if opts != nil && opts.OnCookieUpdate != nil {
				return opts.OnCookieUpdate(ctx, nc)
			}
			return nil
		})
		o.Version = "1.0"
		o.AppKey = VideoAppKey
		o.Origin = SellerOrigin
		o.Referer = SellerReferer
		o.ExtraParams = videoMTOPParams
		o.ExtraHeaders = sellerExtraHeaders
		o.Method = method
		return o
	}

	initRes := MTOPCall(ctx, currentCookie, initAPI, map[string]any{
		"bizCode":       VideoBizCode,
		"fileSize":      len(content),
		"mimeType":      mimeType,
		"localFileName": name,
		"sdkVersion":    VideoSDKVersion,
		"userSite":      VideoUserSite,
	}, videoCallOpts(http.MethodGet))
	if initRes.Cookie != "" {
		currentCookie = initRes.Cookie
	}
	if !initRes.Success {
		return nil, currentCookie, fmt.Errorf("视频上传初始化失败：%s", firstNonEmpty(initRes.Error, "未知错误"))
	}

	strategy, err := extractVideoModel(initRes)
	if err != nil {
		return nil, currentCookie, err
	}
	uploadStrategy := cloneShallowMap(strategy)
	if nested := asMap(strategy["uploadStrategy"]); nested != nil {
		for k, v := range nested {
			uploadStrategy[k] = v
		}
	}
	uploadID := strings.TrimSpace(asString(uploadStrategy["uploadId"]))
	uploadURLs := asSlice(uploadStrategy["uploadUrlList"])
	policy := asMap(uploadStrategy["videoUploadPolicy"])
	if uploadID == "" || len(uploadURLs) == 0 {
		return nil, currentCookie, fmt.Errorf("视频上传初始化未返回 uploadId 或分片地址")
	}

	// Second-transfer (instant upload) check
	if asBool(policy["supportSecondTransfer"]) &&
		strings.TrimSpace(asString(uploadStrategy["publicKey"])) != "" &&
		strings.TrimSpace(asString(uploadStrategy["requestId"])) != "" {
		authCipher, encErr := EncryptSecondUpload(asString(uploadStrategy["publicKey"]), content, len(content))
		if encErr == nil {
			secondAPI := firstNonEmpty(mapStr(apiInfo, "second"), "mtop.video.second.upload.xianyu")
			secRes := MTOPCall(ctx, currentCookie, secondAPI, map[string]any{
				"bizCode":       VideoBizCode,
				"authorization": authCipher,
				"requestId":     strings.TrimSpace(asString(uploadStrategy["requestId"])),
				"uploadId":      uploadID,
				"sdkVersion":    VideoSDKVersion,
				"userSite":      VideoUserSite,
			}, videoCallOpts(http.MethodPost))
			if secRes.Cookie != "" {
				currentCookie = secRes.Cookie
			}
			if secRes.Success {
				if secModel, err := extractVideoModel(secRes); err == nil && asBool(secModel["secondUpload"]) {
					fid := strings.TrimSpace(asString(secModel["fileId"]))
					ossURL := strings.TrimSpace(asString(secModel["ossUrl"]))
					if fid != "" && ossURL != "" {
						coverURL, err := uploadVideoCover(ctx, coverBytes, name, currentCookie, opts)
						if err != nil {
							return nil, currentCookie, err
						}
						return buildVideoPayload(input, fid, ossURL, w, h, coverURL), currentCookie, nil
					}
				}
			}
		}
	}

	// OSS chunked PUT upload
	sliceSize := parseSliceSize(policy["sliceSize"])
	var chunks [][]byte
	for off := 0; off < len(content); off += sliceSize {
		end := off + sliceSize
		if end > len(content) {
			end = len(content)
		}
		chunks = append(chunks, content[off:end])
	}
	if len(chunks) > len(uploadURLs) {
		return nil, currentCookie, fmt.Errorf("视频分片数量超过授权上限：需要 %d 片，仅返回 %d 个地址", len(chunks), len(uploadURLs))
	}

	maxParallel := asInt(policy["concurrentSliceNum"])
	if maxParallel < 1 {
		maxParallel = 3
	}
	if maxParallel > 8 {
		maxParallel = 8
	}

	type partRes struct {
		num int
		md5 string
		err error
	}
	started := time.Now()
	sem := make(chan struct{}, maxParallel)
	resCh := make(chan partRes, len(chunks))
	var wg sync.WaitGroup
	for i, chunk := range chunks {
		partNum := i + 1
		var putURL string
		if em := asMap(uploadURLs[i]); em != nil {
			putURL = strings.TrimSpace(asString(em["url"]))
		} else {
			putURL = strings.TrimSpace(asString(uploadURLs[i]))
		}
		if putURL == "" {
			return nil, currentCookie, fmt.Errorf("第 %d 个视频分片地址为空", partNum)
		}
		wg.Add(1)
		go func(pn int, u string, data []byte) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			etag, err := putVideoPart(ctx, u, data, pn, opts)
			resCh <- partRes{num: pn, md5: etag, err: err}
		}(partNum, putURL, chunk)
	}
	wg.Wait()
	close(resCh)

	var parts []partRes
	for r := range resCh {
		if r.err != nil {
			return nil, currentCookie, r.err
		}
		parts = append(parts, r)
	}
	sort.Slice(parts, func(i, j int) bool { return parts[i].num < parts[j].num })

	partStrings := make([]string, 0, len(parts))
	for _, p := range parts {
		b, _ := marshalCompactJSON(map[string]any{"partNumber": p.num, "md5": p.md5})
		partStrings = append(partStrings, string(b))
	}
	partListBytes, _ := marshalCompactJSON(partStrings)
	elapsed := time.Since(started).Seconds()
	if elapsed < 0.001 {
		elapsed = 0.001
	}
	netSpeed := float64(len(content)) / 1024.0 / elapsed

	if keepAliveAPI := mapStr(apiInfo, "keepAlive"); keepAliveAPI != "" {
		kaRes := MTOPCall(ctx, currentCookie, keepAliveAPI, map[string]any{"userSite": VideoUserSite}, videoCallOpts(http.MethodGet))
		if kaRes.Cookie != "" {
			currentCookie = kaRes.Cookie
		}
	}

	completeAPI := firstNonEmpty(mapStr(apiInfo, "complete"), "mtop.video.upload.complete.xianyu")
	compRes := MTOPCall(ctx, currentCookie, completeAPI, map[string]any{
		"bizCode":    VideoBizCode,
		"uploadId":   uploadID,
		"partList":   string(partListBytes),
		"netSpeed":   netSpeed,
		"sdkVersion": VideoSDKVersion,
		"userSite":   VideoUserSite,
	}, videoCallOpts(http.MethodPost))
	if compRes.Cookie != "" {
		currentCookie = compRes.Cookie
	}
	if !compRes.Success {
		return nil, currentCookie, fmt.Errorf("视频上传完成接口失败：%s", firstNonEmpty(compRes.Error, "未知错误"))
	}
	model, err := extractVideoModel(compRes)
	if err != nil {
		return nil, currentCookie, err
	}
	fid := strings.TrimSpace(asString(model["fileId"]))
	ossURL := strings.TrimSpace(asString(model["ossUrl"]))
	if fid == "" || ossURL == "" {
		return nil, currentCookie, fmt.Errorf("视频上传完成接口未返回 fileId 或 ossUrl")
	}
	coverURL, err := uploadVideoCover(ctx, coverBytes, name, currentCookie, opts)
	if err != nil {
		return nil, currentCookie, err
	}
	return buildVideoPayload(input, fid, ossURL, w, h, coverURL), currentCookie, nil
}

func readVideoBytes(ctx context.Context, input VideoUploadInput, staticRoot string, opts *MTOPOptions) ([]byte, string, string, error) {
	source := firstNonEmpty(input.Path, input.URL)
	if source == "" {
		return nil, "", "", fmt.Errorf("视频缺少本地路径或视频地址")
	}
	low := strings.ToLower(source)
	if strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://") {
		var client *http.Client
		if opts != nil && opts.HTTPClient != nil {
			cp := *opts.HTTPClient
			cp.CheckRedirect = func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			}
			client = &cp
		} else {
			if _, err := security.ValidateURL(ctx, source, security.SSRFOptions{AllowPrivate: false, ResolveDNS: true}); err != nil {
				return nil, "", "", fmt.Errorf("远程视频地址不安全：%w", err)
			}
			client = sharedSafeMediaClient
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
		if err != nil {
			return nil, "", "", fmt.Errorf("远程视频下载失败：%w", err)
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, "", "", fmt.Errorf("远程视频下载失败：%w", err)
		}
		defer resp.Body.Close()
		data, readErr := io.ReadAll(io.LimitReader(resp.Body, maxRemoteVideoBytes+1))
		if readErr != nil {
			return nil, "", "", fmt.Errorf("远程视频读取失败：%w", readErr)
		}
		if len(data) > maxRemoteVideoBytes {
			return nil, "", "", fmt.Errorf("远程视频过大（超过 %dMB 上限）", maxRemoteVideoBytes/(1024*1024))
		}
		if resp.StatusCode != http.StatusOK || len(data) == 0 {
			return nil, "", "", fmt.Errorf("远程视频下载失败：HTTP %d", resp.StatusCode)
		}
		ct := strings.TrimSpace(strings.SplitN(resp.Header.Get("Content-Type"), ";", 2)[0])
		if ct == "" {
			ct = "video/mp4"
		}
		return data, "publish-video.mp4", ct, nil
	}

	p := ResolveLocalMediaPath(source, staticRoot)
	data, err := os.ReadFile(p)
	if err != nil {
		return nil, "", "", fmt.Errorf("读取视频失败：%s，%w", p, err)
	}
	if len(data) == 0 {
		return nil, "", "", fmt.Errorf("视频文件为空：%s", p)
	}
	return data, filepath.Base(p), "video/mp4", nil
}

func fetchVideoBizConfig(ctx context.Context, cookie string, opts *MTOPOptions) (map[string]any, error) {
	client := newPooledHTTPClient(90 * time.Second)
	if opts != nil && opts.HTTPClient != nil {
		client = opts.HTTPClient
	}
	endpoint := fmt.Sprintf("%s?bizCode=%s&userSite=%d", VideoConfigURL, VideoBizCode, VideoUserSite)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("获取视频上传配置失败：%w", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Cookie", cookie)
	req.Header.Set("Origin", SellerOrigin)
	req.Header.Set("Referer", SellerReferer)
	req.Header.Set("User-Agent", DefaultUserAgent)

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("获取视频上传配置失败：%w", err)
	}
	defer resp.Body.Close()
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if readErr != nil {
		return nil, fmt.Errorf("读取视频上传配置失败：%w", readErr)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("获取视频上传配置失败：HTTP %d", resp.StatusCode)
	}
	var body map[string]any
	if err := UnmarshalJSONPreserveInts(raw, &body); err != nil {
		return nil, fmt.Errorf("获取视频上传配置失败：%w", err)
	}
	cfg := asMap(body["data"])
	if cfg == nil || asMap(cfg["apiInfo"]) == nil {
		return nil, fmt.Errorf("视频上传配置缺少 API 映射")
	}
	return cfg, nil
}

func putVideoPart(ctx context.Context, putURL string, content []byte, partNumber int, opts *MTOPOptions) (string, error) {
	sum := md5.Sum(content)
	localMD5 := strings.ToUpper(hex.EncodeToString(sum[:]))
	client := newPooledHTTPClient(90 * time.Second)
	if opts != nil && opts.HTTPClient != nil {
		client = opts.HTTPClient
	}

	var lastErr string
	for attempt := 1; attempt <= MaxPartRetries; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, putURL, bytes.NewReader(content))
		if err != nil {
			lastErr = err.Error()
			continue
		}
		req.Header.Set("Accept", "*/*")
		req.Header.Set("Origin", SellerOrigin)
		req.Header.Set("Referer", SellerReferer)
		req.Header.Set("User-Agent", DefaultUserAgent)

		resp, err := client.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				etag := strings.Trim(strings.TrimSpace(resp.Header.Get("ETag")), `"`)
				if etag != "" {
					return etag, nil
				}
				return localMD5, nil
			}
			lastErr = fmt.Sprintf("HTTP %d", resp.StatusCode)
		} else {
			lastErr = err.Error()
		}
		if attempt < MaxPartRetries {
			sleepWithCtx(ctx, time.Duration(attempt)*500*time.Millisecond)
		}
	}
	return "", fmt.Errorf("第 %d 个视频分片上传失败：%s", partNumber, lastErr)
}

func uploadVideoCover(ctx context.Context, coverBytes []byte, name, cookie string, opts *MTOPOptions) (string, error) {
	stem := strings.TrimSuffix(filepath.Base(name), filepath.Ext(name))
	if stem == "" {
		stem = "video"
	}
	item, err := UploadPublishImageContent(ctx, coverBytes, stem+"_cover.jpg", cookie, "image/jpeg", opts)
	if err != nil {
		return "", fmt.Errorf("视频封面上传失败：%w", err)
	}
	return strings.TrimSpace(asString(item["url"])), nil
}

func extractVideoModel(res *MTOPResult) (map[string]any, error) {
	dnode := res.InnerData()
	model := asMap(dnode["model"])
	if model == nil {
		return nil, fmt.Errorf("闲鱼视频接口返回缺少 model：%s", res.Error)
	}
	return model, nil
}

func parseSliceSize(v any) int {
	if v == nil {
		return DefaultSliceSize
	}
	m := sliceSizeRe.FindString(asString(v))
	if m == "" {
		return DefaultSliceSize
	}
	mb, err := strconv.ParseFloat(m, 64)
	if err != nil || mb <= 0 {
		return DefaultSliceSize
	}
	size := int(mb * 1024 * 1024)
	if size < 256*1024 {
		return 256 * 1024
	}
	return size
}

func buildVideoPayload(input VideoUploadInput, fileID, ossURL string, width, height int, uploadedCoverURL string) map[string]any {
	poster := firstNonEmpty(input.ThumbnailURL, input.CoverURL, uploadedCoverURL)
	low := strings.ToLower(poster)
	if !strings.HasPrefix(low, "http://") && !strings.HasPrefix(low, "https://") {
		poster = ossURL
	}
	return map[string]any{
		"heightSize":       height,
		"widthSize":        width,
		"major":            true,
		"mediaCloudFileId": fileID,
		"type":             10000,
		"url":              poster,
		"videoMD5":         "0000",
		"videoObject":      "",
		"videoUrl":         ossURL,
	}
}
