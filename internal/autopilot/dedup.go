package autopilot

import (
	"bytes"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"math/bits"
	"regexp"
	"strings"
	"unicode"
)

const (
	// DefaultMaxTitleSimilarity rejects titles whose bigram Jaccard similarity >= 0.72.
	DefaultMaxTitleSimilarity = 0.72
	// DefaultMinImageHammingDist rejects images whose 64-bit dHash Hamming distance < 6.
	DefaultMinImageHammingDist = 6
)

var (
	leadingTagRe = regexp.MustCompile(`^(?:【[^】]{1,12}】|\[[^\]]{1,12}\])\s*`)
	dedupTags    = []string{"【现货直发】", "【在线交付】", "【快速开通】", "【个人自用】", "【严选权益】"}
)

// DedupResult reports whether a candidate listing passed title & image deduplication gates.
type DedupResult struct {
	Passed             bool    `json:"passed"`
	Reason             string  `json:"reason,omitempty"`
	MaxTitleSimilarity float64 `json:"max_title_similarity"`
	MatchedTitle       string  `json:"matched_title,omitempty"`
	MinImageHamming    int     `json:"min_image_hamming"`
}

// NormalizeTitle strips decorative bracket prefixes, punctuation, and whitespace
// so similarity checks focus on meaningful content tokens.
func NormalizeTitle(raw string) string {
	s := strings.TrimSpace(raw)
	for {
		stripped := leadingTagRe.ReplaceAllString(s, "")
		if stripped == s {
			break
		}
		s = strings.TrimSpace(stripped)
	}
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.In(r, unicode.Han) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// TitleSimilarity computes character bigram Jaccard similarity in [0, 1].
// It handles Chinese, English, and mixed-language titles without external tokenizers.
func TitleSimilarity(a, b string) float64 {
	na := NormalizeTitle(a)
	nb := NormalizeTitle(b)
	if na == "" && nb == "" {
		return 0
	}
	if na == "" || nb == "" {
		return 0
	}
	if na == nb {
		return 1.0
	}
	ra := []rune(na)
	rb := []rune(nb)
	if len(ra) < 2 || len(rb) < 2 {
		// Unigram fallback for single-character normalized titles.
		sa := make(map[rune]struct{}, len(ra))
		sb := make(map[rune]struct{}, len(rb))
		for _, r := range ra {
			sa[r] = struct{}{}
		}
		for _, r := range rb {
			sb[r] = struct{}{}
		}
		inter := 0
		for r := range sa {
			if _, ok := sb[r]; ok {
				inter++
			}
		}
		union := len(sa) + len(sb) - inter
		if union == 0 {
			return 0
		}
		return round4(float64(inter) / float64(union))
	}

	ga := make(map[string]struct{}, len(ra)-1)
	gb := make(map[string]struct{}, len(rb)-1)
	for i := 0; i < len(ra)-1; i++ {
		ga[string(ra[i:i+2])] = struct{}{}
	}
	for i := 0; i < len(rb)-1; i++ {
		gb[string(rb[i:i+2])] = struct{}{}
	}
	inter := 0
	for k := range ga {
		if _, ok := gb[k]; ok {
			inter++
		}
	}
	union := len(ga) + len(gb) - inter
	if union == 0 {
		return 0
	}
	return round4(float64(inter) / float64(union))
}

// ComputeDHash computes a 64-bit perceptual difference hash (dHash) over a 9x8 grayscale grid.
func ComputeDHash(img image.Image) uint64 {
	bounds := img.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	if w <= 0 || h <= 0 {
		return 0
	}
	const cols = 9
	const rows = 8
	var grid [rows][cols]float64
	for gy := 0; gy < rows; gy++ {
		y0 := bounds.Min.Y + gy*h/rows
		y1 := bounds.Min.Y + (gy+1)*h/rows
		if y1 <= y0 {
			y1 = y0 + 1
		}
		if y1 > bounds.Max.Y {
			y1 = bounds.Max.Y
		}
		for gx := 0; gx < cols; gx++ {
			x0 := bounds.Min.X + gx*w/cols
			x1 := bounds.Min.X + (gx+1)*w/cols
			if x1 <= x0 {
				x1 = x0 + 1
			}
			if x1 > bounds.Max.X {
				x1 = bounds.Max.X
			}
			var sum float64
			var cnt int
			for y := y0; y < y1; y++ {
				for x := x0; x < x1; x++ {
					r, g, b, _ := img.At(x, y).RGBA()
					// Standard Rec. 601 luminance.
					sum += 0.299*float64(r) + 0.587*float64(g) + 0.114*float64(b)
					cnt++
				}
			}
			if cnt > 0 {
				grid[gy][gx] = sum / float64(cnt)
			}
		}
	}

	var hash uint64
	var bitIdx uint
	for gy := 0; gy < rows; gy++ {
		for gx := 0; gx < cols-1; gx++ {
			if grid[gy][gx] < grid[gy][gx+1] {
				hash |= 1 << bitIdx
			}
			bitIdx++
		}
	}
	return hash
}

// ComputeDHashBytes decodes JPEG/PNG/GIF image bytes and returns their 64-bit dHash.
func ComputeDHashBytes(data []byte) (uint64, error) {
	if len(data) == 0 {
		return 0, fmt.Errorf("image data is empty")
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return 0, fmt.Errorf("decode image for dHash: %w", err)
	}
	return ComputeDHash(img), nil
}

// HammingDistance64 returns the number of differing bits between two 64-bit perceptual hashes.
func HammingDistance64(a, b uint64) int {
	return bits.OnesCount64(a ^ b)
}

// CheckListingDedup validates that a candidate's title and image hashes are sufficiently
// distinct from existing online listings on the same account.
func CheckListingDedup(
	candidateTitle string,
	candidateHashes []uint64,
	existingTitles []string,
	existingHashes []uint64,
	maxTitleSim float64,
	minHammingDist int,
) DedupResult {
	if maxTitleSim <= 0 || maxTitleSim > 1 {
		maxTitleSim = DefaultMaxTitleSimilarity
	}
	if minHammingDist <= 0 {
		minHammingDist = DefaultMinImageHammingDist
	}

	res := DedupResult{
		Passed:          true,
		MinImageHamming: 64,
	}

	for _, existing := range existingTitles {
		sim := TitleSimilarity(candidateTitle, existing)
		if sim > res.MaxTitleSimilarity {
			res.MaxTitleSimilarity = sim
			res.MatchedTitle = existing
		}
		if sim >= maxTitleSim {
			res.Passed = false
			res.Reason = fmt.Sprintf("标题与在售商品高度相似（相似度 %.0f%%）：%s", sim*100, truncateRunes(existing, 20))
			return res
		}
	}

	for _, ch := range candidateHashes {
		for _, eh := range existingHashes {
			dist := HammingDistance64(ch, eh)
			if dist < res.MinImageHamming {
				res.MinImageHamming = dist
			}
			if dist < minHammingDist {
				res.Passed = false
				res.Reason = fmt.Sprintf("商品图片与在售商品高度相似（感知哈希距离 %d < %d）", dist, minHammingDist)
				return res
			}
		}
	}

	return res
}

// CandidateTitleVariants returns deduplicated 30-rune title alternatives with varied prefixes/suffixes.
func CandidateTitleVariants(baseTitle string) []string {
	core := strings.TrimSpace(leadingTagRe.ReplaceAllString(strings.TrimSpace(baseTitle), ""))
	if core == "" {
		core = "精选数字权益服务"
	}
	suffixes := []string{"", " 站内快速交付", " 稳定可用拍下即办"}
	out := make([]string, 0, len(dedupTags))
	seen := make(map[string]struct{})
	for i, tag := range dedupTags {
		suf := suffixes[i%len(suffixes)]
		maxCore := 30 - len([]rune(tag)) - len([]rune(suf))
		if maxCore < 4 {
			suf = ""
			maxCore = 30 - len([]rune(tag))
		}
		cand := tag + truncateRunes(core, maxCore) + suf
		if _, ok := seen[cand]; ok {
			continue
		}
		seen[cand] = struct{}{}
		out = append(out, cand)
	}
	return out
}

func truncateRunes(s string, maxLen int) string {
	if maxLen <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= maxLen {
		return s
	}
	return string(r[:maxLen])
}
