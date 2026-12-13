package api

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"
	"github.com/wrs0918/xyhub/internal/xianyu"
)

var presetXianyuCategories = []map[string]string{
	{"id": "50023914", "name": "生活服务 / 卡券充值 / 兑换码", "group": "虚拟数码与卡券"},
	{"id": "50025468", "name": "软件服务 / 程序开发 / 技术咨询", "group": "虚拟数码与卡券"},
	{"id": "50023904", "name": "影视会员 / 音乐阅读 / 办公会员", "group": "虚拟数码与卡券"},
	{"id": "50017708", "name": "网络游戏点卡 / 激活码 / 道具", "group": "游戏与数字娱乐"},
	{"id": "50025111", "name": "Steam / 主机数字版 / 游戏周边", "group": "游戏与数字娱乐"},
	{"id": "50019780", "name": "平板电脑 / 数码配件", "group": "3C数码"},
	{"id": "50018908", "name": "电脑硬件 / 键鼠外设 / 路由器", "group": "3C数码"},
	{"id": "50011972", "name": "图书教材 / 电子资料 / 学习课程", "group": "图书与办公"},
	{"id": "50025004", "name": "家居日用 / 闲置百货", "group": "居家生活"},
}

func (s *Server) handleMediaUpload(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseMultipartForm(64 << 20); err != nil {
		writeError(w, http.StatusBadRequest, "解析上传文件失败")
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		writeError(w, http.StatusBadRequest, "缺少 file 字段")
		return
	}
	defer file.Close()

	ext := strings.ToLower(filepath.Ext(header.Filename))
	mediaType := "image"
	switch ext {
	case ".jpg", ".jpeg", ".png", ".webp", ".gif":
		mediaType = "image"
	case ".mp4", ".mov", ".m4v":
		mediaType = "video"
	default:
		writeError(w, http.StatusBadRequest, "仅支持 jpg/png/webp/gif 图片或 mp4/mov 视频")
		return
	}

	head := make([]byte, 512)
	n, readErr := io.ReadFull(file, head)
	if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
		writeError(w, http.StatusBadRequest, "读取上传文件失败")
		return
	}
	if n == 0 || !matchesUploadMagic(ext, head[:n]) {
		writeError(w, http.StatusBadRequest, "文件内容与扩展名不匹配，请上传真实的图片或视频文件")
		return
	}

	uploadsDir := s.Cfg.UploadsDir
	if strings.TrimSpace(uploadsDir) == "" {
		uploadsDir = filepath.Join(s.Cfg.DataDir, "uploads")
	}
	_ = os.MkdirAll(uploadsDir, 0o755)

	filename := strings.ReplaceAll(uuid.NewString(), "-", "") + ext
	dstPath := filepath.Join(uploadsDir, filename)
	dst, err := os.Create(dstPath)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "保存文件失败")
		return
	}
	defer dst.Close()

	written, err := io.Copy(dst, io.LimitReader(io.MultiReader(bytes.NewReader(head[:n]), file), 64<<20))
	if err != nil {
		_ = os.Remove(dstPath)
		writeError(w, http.StatusInternalServerError, "写入文件失败")
		return
	}

	relURL := "/uploads/" + filename
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"path":       relURL,
		"url":        relURL,
		"media_type": mediaType,
		"filename":   filename,
		"size":       written,
	})
}

func matchesUploadMagic(ext string, head []byte) bool {
	if len(head) == 0 {
		return false
	}
	detected := strings.ToLower(strings.TrimSpace(http.DetectContentType(head)))
	switch ext {
	case ".jpg", ".jpeg":
		return detected == "image/jpeg" || (len(head) >= 3 && head[0] == 0xFF && head[1] == 0xD8 && head[2] == 0xFF)
	case ".png":
		return detected == "image/png" || bytes.HasPrefix(head, []byte("\x89PNG\r\n\x1a\n"))
	case ".gif":
		return detected == "image/gif" || bytes.HasPrefix(head, []byte("GIF87a")) || bytes.HasPrefix(head, []byte("GIF89a"))
	case ".webp":
		return detected == "image/webp" || (len(head) >= 12 && bytes.Equal(head[0:4], []byte("RIFF")) && bytes.Equal(head[8:12], []byte("WEBP")))
	case ".mp4", ".mov", ".m4v":
		if len(head) >= 8 {
			box := string(head[4:8])
			switch box {
			case "ftyp", "moov", "mdat", "wide", "free", "pnot":
				return true
			}
		}
		return strings.HasPrefix(detected, "video/")
	default:
		return false
	}
}

func (s *Server) handleXianyuCategories(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, presetXianyuCategories)
}

func (s *Server) handleXianyuAddresses(w http.ResponseWriter, r *http.Request) {
	keywords := strings.TrimSpace(r.URL.Query().Get("keywords"))
	if keywords == "" {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	eff, _ := s.loadEffectiveSettings(r.Context())
	amapKey := ""
	if eff != nil {
		amapKey = eff.AmapKey
	}
	svc := xianyu.NewAmapInputTipsService(amapKey)
	res, err := svc.Search(r.Context(), keywords, "")
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res.Tips)
}

func (s *Server) handleAIGenerate(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Keyword  string   `json:"keyword"`
		Notes    string   `json:"notes"`
		PriceCNY *float64 `json:"price_cny"`
	}
	if err := decodeJSON(r, &body); err != nil || strings.TrimSpace(body.Keyword) == "" {
		writeError(w, http.StatusBadRequest, "keyword 不能为空")
		return
	}
	eff, err := s.loadEffectiveSettings(r.Context())
	if err != nil {
		writeInternalError(w, r, "api", err)
		return
	}
	gen, err := xianyu.GenerateListing(r.Context(), xianyu.AIConfig{
		BaseURL:  eff.AIBaseURL,
		APIKey:   eff.AIAPIKey,
		Model:    eff.AIModel,
		ProxyURL: eff.AIProxyURL,
	}, body.Keyword, body.Notes, body.PriceCNY)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, gen)
}

func (s *Server) handleMarketSearch(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Keyword   string `json:"keyword"`
		AccountID *int64 `json:"account_id"`
	}
	if err := decodeJSON(r, &body); err != nil || strings.TrimSpace(body.Keyword) == "" {
		writeError(w, http.StatusBadRequest, "keyword 不能为空")
		return
	}
	accID := body.AccountID
	if accID == nil {
		accID = parseQueryInt64Ptr(r, "account_id")
	}
	ctx := r.Context()
	var cookie string
	if accID != nil && *accID > 0 {
		cookie, _ = s.getAccountCookie(ctx, *accID)
	} else {
		_ = s.Store.DB.QueryRowContext(ctx, `SELECT cookie FROM accounts WHERE enabled = 1 AND seller_type != 'channel' AND TRIM(cookie) != '' ORDER BY id ASC LIMIT 1`).Scan(&cookie)
		if opened, decErr := s.Store.OpenCookie(cookie); decErr == nil {
			cookie = opened
		} else {
			cookie = ""
		}
	}
	if strings.TrimSpace(cookie) == "" {
		writeError(w, http.StatusBadRequest, "请先配置至少一个可用的闲鱼账号 Cookie")
		return
	}

	items, ref, err := xianyu.SearchMarketItems(ctx, cookie, body.Keyword, 1, 20, nil)
	if err != nil {
		writeError(w, http.StatusBadGateway, fmt.Sprintf("行情检索失败: %v", err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"keyword":             body.Keyword,
		"count":               len(items),
		"median_price_cny":    ref.MedianPriceCNY,
		"suggested_price_cny": ref.SuggestedPriceCNY,
		"median":              ref.Median,
		"suggested":           ref.Suggested,
		"items":               items,
	})
}
