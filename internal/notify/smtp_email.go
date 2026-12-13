package notify

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"fmt"
	"html"
	"mime"
	"net"
	"net/netip"
	"net/smtp"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/wrs0918/xyhub/internal/security"
)

const defaultSMTPTimeout = 12 * time.Second

// EmailSMTPConfig holds connection and recipient parameters for SMTP email push.
type EmailSMTPConfig struct {
	SMTPHost     string
	SMTPPort     int
	Username     string
	Password     string
	ToEmail      string
	AllowPrivate bool
}

var blockedMetadataHosts = map[string]struct{}{
	"metadata.google.internal": {},
	"metadata":                 {},
	"instance-data":            {},
}

// resolveAndValidateHostIPs resolves host (or parses an IP literal) and validates
// every resulting IP against security.CheckIP, blocking cloud metadata and private/loopback
// addresses unless allowPrivate is true.
func resolveAndValidateHostIPs(ctx context.Context, host string, allowPrivate bool) ([]netip.Addr, error) {
	normHost := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if normHost == "" {
		return nil, fmt.Errorf("%w: 地址缺少主机名", security.ErrConfigInvalid)
	}
	if _, blocked := blockedMetadataHosts[normHost]; blocked {
		return nil, fmt.Errorf("%w: 禁止访问云元数据地址 %s", security.ErrSSRFBlocked, host)
	}
	if normHost == "localhost" || strings.HasSuffix(normHost, ".localhost") {
		if !allowPrivate {
			return nil, fmt.Errorf("%w: 禁止访问本机地址 %s", security.ErrSSRFBlocked, host)
		}
	}
	if ip, err := netip.ParseAddr(normHost); err == nil {
		if err := security.CheckIP(ip, allowPrivate, host); err != nil {
			return nil, err
		}
		return []netip.Addr{ip.Unmap()}, nil
	}

	dnsCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	addrs, err := net.DefaultResolver.LookupNetIP(dnsCtx, "ip", normHost)
	if err != nil {
		return nil, err
	}
	if len(addrs) == 0 {
		return nil, fmt.Errorf("无法解析主机 %s", host)
	}
	validated := make([]netip.Addr, 0, len(addrs))
	for _, addr := range addrs {
		if err := security.CheckIP(addr, allowPrivate, host); err != nil {
			return nil, err
		}
		validated = append(validated, addr.Unmap())
	}
	return validated, nil
}

// newSafeDialContext returns a net.Dialer DialContext that resolves and validates
// every IP via security.CheckIP and dials only validated IPs with no fallback.
func newSafeDialContext(timeout time.Duration, allowPrivate bool) func(ctx context.Context, network, addr string) (net.Conn, error) {
	dialTimeout := timeout
	if dialTimeout <= 0 || dialTimeout > 10*time.Second {
		dialTimeout = 10 * time.Second
	}
	dialer := &net.Dialer{
		Timeout:   dialTimeout,
		KeepAlive: 30 * time.Second,
	}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		ips, err := resolveAndValidateHostIPs(ctx, host, allowPrivate)
		if err != nil {
			return nil, err
		}
		var lastErr error
		for _, ip := range ips {
			conn, dialErr := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
			if dialErr == nil {
				return conn, nil
			}
			lastErr = dialErr
		}
		if lastErr != nil {
			return nil, lastErr
		}
		return nil, fmt.Errorf("无法连接 %s", addr)
	}
}

var (
	mdLinkRegex = regexp.MustCompile(`\[([^\]]+)\]\((https?://[^\s)]+)\)`)
	mdBoldRegex = regexp.MustCompile(`\*\*([^*]+)\*\*`)
)

// SendEmailSMTP sends a UTF-8 multipart (plain + HTML) notification email over
// implicit TLS (port 465) or STARTTLS (e.g. port 587) with a 12-second timeout.
func SendEmailSMTP(ctx context.Context, cfg EmailSMTPConfig, title, markdown string) (bool, string) {
	host := strings.TrimSpace(cfg.SMTPHost)
	username := strings.TrimSpace(cfg.Username)
	password := strings.TrimSpace(cfg.Password)
	port := cfg.SMTPPort
	if port <= 0 {
		port = 465
	}
	if port > 65535 {
		return false, "SMTP 端口无效"
	}
	toRaw := strings.TrimSpace(cfg.ToEmail)
	if toRaw == "" {
		toRaw = username
	}

	if host == "" {
		return false, "SMTP 服务器地址未配置"
	}
	if username == "" {
		return false, "发件邮箱账号未配置"
	}
	if password == "" {
		return false, "SMTP 授权码/密码未配置"
	}
	recipients := parseEmailList(toRaw)
	if len(recipients) == 0 {
		return false, "收件邮箱地址无效"
	}

	subject := strings.TrimSpace(title)
	if subject == "" {
		subject = "闲鱼个人经营台通知"
	}
	plain := markdownToPlain(markdown)
	htmlBody := markdownToEmailHTML(subject, markdown)
	rawMsg := BuildMIMEMessage(username, recipients, subject, plain, htmlBody)

	sendCtx, cancel := context.WithTimeout(ctx, defaultSMTPTimeout)
	defer cancel()

	addr := net.JoinHostPort(host, strconv.Itoa(port))
	validatedIPs, err := resolveAndValidateHostIPs(sendCtx, host, cfg.AllowPrivate)
	if err != nil {
		return false, security.Redact(fmt.Sprintf("SMTP 地址被拒绝 (%s): %v", host, err), password)
	}

	deadline, hasDeadline := sendCtx.Deadline()
	if !hasDeadline {
		deadline = time.Now().Add(defaultSMTPTimeout)
	}

	var (
		conn    net.Conn
		lastErr error
	)
	tlsCfg := &tls.Config{
		ServerName: host,
		MinVersion: tls.VersionTLS12,
	}

	portStr := strconv.Itoa(port)
	for _, ip := range validatedIPs {
		targetAddr := net.JoinHostPort(ip.String(), portStr)
		if port == 465 {
			d := &tls.Dialer{
				NetDialer: &net.Dialer{Timeout: defaultSMTPTimeout},
				Config:    tlsCfg,
			}
			conn, lastErr = d.DialContext(sendCtx, "tcp", targetAddr)
		} else {
			d := &net.Dialer{Timeout: defaultSMTPTimeout}
			conn, lastErr = d.DialContext(sendCtx, "tcp", targetAddr)
		}
		if lastErr == nil {
			break
		}
	}
	if conn == nil {
		return false, security.Redact(fmt.Sprintf("SMTP 连接失败 (%s): %v", addr, lastErr), password)
	}
	defer conn.Close()
	_ = conn.SetDeadline(deadline)

	client, err := smtp.NewClient(conn, host)
	if err != nil {
		return false, security.Redact(fmt.Sprintf("SMTP 握手失败: %v", err), password)
	}
	defer func() {
		_ = client.Close()
	}()

	if port != 465 {
		if ok, _ := client.Extension("STARTTLS"); ok {
			if err := client.StartTLS(tlsCfg); err != nil {
				return false, security.Redact(fmt.Sprintf("SMTP STARTTLS 升级失败: %v", err), password)
			}
		}
	}

	auth := smtp.PlainAuth("", username, password, host)
	if err := client.Auth(auth); err != nil {
		return false, security.Redact(fmt.Sprintf("SMTP 认证失败（请检查邮箱授权码）: %v", err), password)
	}
	if err := client.Mail(sanitizeHeaderValue(username)); err != nil {
		return false, security.Redact(fmt.Sprintf("SMTP 发件人被拒绝: %v", err), password)
	}
	for _, rcpt := range recipients {
		if err := client.Rcpt(sanitizeHeaderValue(rcpt)); err != nil {
			return false, security.Redact(fmt.Sprintf("SMTP 收件人 %s 被拒绝: %v", rcpt, err), password)
		}
	}
	w, err := client.Data()
	if err != nil {
		return false, security.Redact(fmt.Sprintf("SMTP DATA 命令失败: %v", err), password)
	}
	if _, err := w.Write(rawMsg); err != nil {
		_ = w.Close()
		return false, security.Redact(fmt.Sprintf("SMTP 邮件正文写入失败: %v", err), password)
	}
	if err := w.Close(); err != nil {
		return false, security.Redact(fmt.Sprintf("SMTP 邮件提交失败: %v", err), password)
	}
	_ = client.Quit()
	return true, fmt.Sprintf("邮件已发送至 %s", strings.Join(recipients, ", "))
}

// BuildMIMEMessage constructs a UTF-8 multipart/alternative MIME message with
// base64-encoded plain text and HTML parts.
func BuildMIMEMessage(from string, recipients []string, subject, plain, htmlBody string) []byte {
	boundary := fmt.Sprintf("xyhub-alt-%d", time.Now().UnixNano())
	encodedSubject := mime.BEncoding.Encode("utf-8", sanitizeHeaderValue(subject))
	cleanFrom := sanitizeHeaderValue(from)
	cleanTo := make([]string, 0, len(recipients))
	for _, r := range recipients {
		if v := sanitizeHeaderValue(r); v != "" {
			cleanTo = append(cleanTo, v)
		}
	}

	var buf bytes.Buffer
	fmt.Fprintf(&buf, "From: %s\r\n", cleanFrom)
	fmt.Fprintf(&buf, "To: %s\r\n", strings.Join(cleanTo, ", "))
	fmt.Fprintf(&buf, "Subject: %s\r\n", encodedSubject)
	fmt.Fprintf(&buf, "Date: %s\r\n", time.Now().Format(time.RFC1123Z))
	buf.WriteString("MIME-Version: 1.0\r\n")
	fmt.Fprintf(&buf, "Content-Type: multipart/alternative; boundary=%q\r\n", boundary)
	buf.WriteString("\r\n")

	// Plain text part
	fmt.Fprintf(&buf, "--%s\r\n", boundary)
	buf.WriteString("Content-Type: text/plain; charset=UTF-8\r\n")
	buf.WriteString("Content-Transfer-Encoding: base64\r\n\r\n")
	buf.WriteString(wrapBase64(base64.StdEncoding.EncodeToString([]byte(plain))))
	buf.WriteString("\r\n")

	// HTML part
	fmt.Fprintf(&buf, "--%s\r\n", boundary)
	buf.WriteString("Content-Type: text/html; charset=UTF-8\r\n")
	buf.WriteString("Content-Transfer-Encoding: base64\r\n\r\n")
	buf.WriteString(wrapBase64(base64.StdEncoding.EncodeToString([]byte(htmlBody))))
	buf.WriteString("\r\n")

	fmt.Fprintf(&buf, "--%s--\r\n", boundary)
	return buf.Bytes()
}

func sanitizeHeaderValue(s string) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	return strings.TrimSpace(s)
}

func parseEmailList(raw string) []string {
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ';' || r == '\n' || r == ' '
	})
	var out []string
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" && strings.Contains(p, "@") {
			out = append(out, p)
		}
	}
	return out
}

func wrapBase64(encoded string) string {
	const lineLen = 76
	if len(encoded) <= lineLen {
		return encoded + "\r\n"
	}
	var b strings.Builder
	for i := 0; i < len(encoded); i += lineLen {
		end := i + lineLen
		if end > len(encoded) {
			end = len(encoded)
		}
		b.WriteString(encoded[i:end])
		b.WriteString("\r\n")
	}
	return b.String()
}

func markdownToPlain(markdown string) string {
	s := strings.ReplaceAll(markdown, "**", "")
	s = strings.ReplaceAll(s, "> ", "")
	return strings.TrimSpace(s)
}

func markdownToEmailHTML(title, markdown string) string {
	escaped := html.EscapeString(markdown)
	escaped = mdLinkRegex.ReplaceAllString(escaped, `<a href="$2" style="color:#2563eb;text-decoration:underline;">$1</a>`)
	escaped = mdBoldRegex.ReplaceAllString(escaped, `<strong>$1</strong>`)
	lines := strings.Split(escaped, "\n")
	var bodyParts []string
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "&gt; ") {
			bodyParts = append(bodyParts, fmt.Sprintf(`<div style="border-left:3px solid #cbd5e1;padding-left:10px;margin:4px 0;color:#334155;">%s</div>`, strings.TrimPrefix(trimmed, "&gt; ")))
		} else if trimmed == "" {
			bodyParts = append(bodyParts, `<div style="height:8px;"></div>`)
		} else {
			bodyParts = append(bodyParts, fmt.Sprintf(`<div style="margin:4px 0;">%s</div>`, trimmed))
		}
	}
	return fmt.Sprintf(`<!DOCTYPE html>
<html><body style="font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',Roboto,sans-serif;background:#f8fafc;padding:16px;color:#0f172a;">
<div style="max-width:560px;margin:0 auto;background:#ffffff;border:1px solid #e2e8f0;border-radius:10px;padding:18px 20px;">
<h2 style="margin:0 0 12px 0;font-size:16px;color:#0f172a;">%s</h2>
<div style="font-size:14px;line-height:1.6;">%s</div>
<div style="margin-top:16px;padding-top:10px;border-top:1px solid #f1f5f9;font-size:12px;color:#64748b;">闲鱼个人经营台 · 自动运营通知</div>
</div></body></html>`, html.EscapeString(title), strings.Join(bodyParts, "\n"))
}
