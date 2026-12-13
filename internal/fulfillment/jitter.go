package fulfillment

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/big"
	"strings"
	"time"
)

var (
	shanghaiLoc = func() *time.Location {
		loc, err := time.LoadLocation("Asia/Shanghai")
		if err != nil {
			return time.FixedZone("CST", 8*3600)
		}
		return loc
	}()

	jitterPrefixes = []string{
		"您好，您的订单已为您安排好，交付内容如下：",
		"感谢支持！以下是本次订单的交付信息，请查收：",
		"您好，已为您核验并发出，请按下方信息使用：",
		"感谢下单，相关凭证信息已备好，请妥善保存：",
		"您好，订单已处理完毕，请查看下方内容：",
		"感谢惠顾，您的商品内容已送达，请核对：",
	}

	jitterClosings = []string{
		"如有使用疑问请随时在站内留言，祝您使用愉快。",
		"请妥善保管以上信息，有任何问题欢迎站内联系。",
		"确认无误后麻烦点一下确认收货，感谢您的理解与支持。",
		"如遇异常请第一时间站内反馈，我们会尽快为您协助处理。",
		"感谢信任，祝您使用顺心！",
	}
)

func cryptoRandIndex(n int) int {
	if n <= 1 {
		return 0
	}
	v, err := rand.Int(rand.Reader, big.NewInt(int64(n)))
	if err != nil {
		return 0
	}
	return int(v.Int64())
}

// ApplyJitter wraps a buyer-facing delivery message with subtle randomized polite
// prefix/closing and a compact receipt footer `[回执 #<short_hash> · HH:MM]`
// without ever altering the credential/code body itself.
func ApplyJitter(body, orderNo string, now time.Time, enabled bool) string {
	if !enabled {
		return body
	}
	trimmed := strings.TrimSpace(body)
	if trimmed == "" {
		return body
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	cst := now.In(shanghaiLoc)

	// Generate a short unique receipt hash so identical SKUs don't look byte-identical.
	var nonce [4]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		nonce[0] = byte(now.UnixNano())
	}
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s|%d|%x", orderNo, now.UnixNano(), nonce)))
	shortHash := strings.ToUpper(hex.EncodeToString(sum[:])[:6])

	prefix := jitterPrefixes[cryptoRandIndex(len(jitterPrefixes))]
	closing := jitterClosings[cryptoRandIndex(len(jitterClosings))]
	footer := fmt.Sprintf("[回执 #%s · %s]", shortHash, cst.Format("15:04"))

	return fmt.Sprintf("%s\n%s\n%s\n%s", prefix, body, closing, footer)
}
