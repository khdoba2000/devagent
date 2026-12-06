// Package apkshare uploads test APKs that are too big for Telegram to an S3 bucket and returns
// a time-limited download link. Requests are signed with AWS Signature Version 4 using only the
// standard library, so no SDK is needed.
package apkshare

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ContentType makes Android offer to install the downloaded file.
const ContentType = "application/vnd.android.package-archive"

// MaxTTL is the longest SigV4 presigned URL S3 accepts.
const MaxTTL = 7 * 24 * time.Hour

const (
	algorithm       = "AWS4-HMAC-SHA256"
	unsignedPayload = "UNSIGNED-PAYLOAD"
	service         = "s3"
)

// Config says where APKs go. An empty Bucket turns sharing off.
type Config struct {
	Bucket    string
	Region    string
	Endpoint  string // optional, for S3-compatible storage; requests then use path-style URLs
	AccessKey string
	SecretKey string
	TTL       time.Duration // how long a link works; capped at MaxTTL
}

// Enabled reports whether sharing is configured.
func (c Config) Enabled() bool {
	return c.Bucket != "" && c.Region != "" && c.AccessKey != "" && c.SecretKey != ""
}

// Sharer uploads files and returns presigned download links.
type Sharer struct {
	cfg   Config
	http  *http.Client
	now   func() time.Time
	newID func() string
}

// New returns a Sharer.
func New(cfg Config) *Sharer {
	if cfg.TTL <= 0 || cfg.TTL > MaxTTL {
		cfg.TTL = MaxTTL
	}
	return &Sharer{cfg: cfg, http: &http.Client{Timeout: 30 * time.Minute}, now: time.Now, newID: newID}
}

// TTL is how long links returned by Upload work.
func (s *Sharer) TTL() time.Duration { return s.cfg.TTL }

// Key is the object key for a task's APK: test-apk/T<id>/<random>/<file name>.
// The random part makes links unguessable without the signature too.
func Key(taskID int64, id, path string) string {
	return fmt.Sprintf("test-apk/T%d/%s/%s", taskID, id, filepath.Base(path))
}

// Upload puts the file at path into the bucket and returns a link that downloads it until TTL passes.
func (s *Sharer) Upload(ctx context.Context, taskID int64, path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return "", err
	}

	key := Key(taskID, s.newID(), path)
	host, objPath := s.location(key)
	now := s.now().UTC()

	req, err := http.NewRequestWithContext(ctx, http.MethodPut, s.scheme()+"://"+host+objPath, f)
	if err != nil {
		return "", err
	}
	req.ContentLength = fi.Size()
	headers := map[string]string{
		"content-type":         ContentType,
		"host":                 host,
		"x-amz-content-sha256": unsignedPayload,
		"x-amz-date":           now.Format("20060102T150405Z"),
	}
	auth := signHeaders(s.cfg, http.MethodPut, objPath, headers, unsignedPayload, now)
	for k, v := range headers {
		if k != "host" {
			req.Header.Set(k, v)
		}
	}
	req.Header.Set("Authorization", auth)

	resp, err := s.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("upload: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return "", fmt.Errorf("upload: %s: %s", resp.Status, strings.TrimSpace(string(body)))
	}
	return s.scheme() + "://" + host + objPath + "?" + presignQuery(s.cfg, host, objPath, now, s.cfg.TTL), nil
}

func (s *Sharer) scheme() string {
	if u, err := url.Parse(s.cfg.Endpoint); err == nil && u.Scheme == "http" {
		return "http"
	}
	return "https"
}

// location returns the host and escaped path of key: virtual-hosted on AWS, path-style on a
// custom endpoint.
func (s *Sharer) location(key string) (host, path string) {
	if s.cfg.Endpoint == "" {
		return s.cfg.Bucket + ".s3." + s.cfg.Region + ".amazonaws.com", "/" + escapePath(key)
	}
	u, err := url.Parse(s.cfg.Endpoint)
	host = s.cfg.Endpoint
	if err == nil && u.Host != "" {
		host = u.Host
	}
	return host, "/" + escapePath(s.cfg.Bucket) + "/" + escapePath(key)
}

// signHeaders returns the Authorization header for a request with the given lower-case headers.
func signHeaders(cfg Config, method, path string, headers map[string]string, payloadHash string, t time.Time) string {
	names := make([]string, 0, len(headers))
	for k := range headers {
		names = append(names, k)
	}
	sort.Strings(names)
	var canonHeaders strings.Builder
	for _, k := range names {
		canonHeaders.WriteString(k + ":" + strings.TrimSpace(headers[k]) + "\n")
	}
	signed := strings.Join(names, ";")
	canon := strings.Join([]string{method, path, "", canonHeaders.String(), signed, payloadHash}, "\n")
	scope := scopeOf(cfg, t)
	sig := signature(cfg, t, canon)
	return fmt.Sprintf("%s Credential=%s/%s, SignedHeaders=%s, Signature=%s", algorithm, cfg.AccessKey, scope, signed, sig)
}

// presignQuery returns the query string of a presigned GET URL for path on host.
func presignQuery(cfg Config, host, path string, t time.Time, ttl time.Duration) string {
	q := map[string]string{
		"X-Amz-Algorithm":     algorithm,
		"X-Amz-Credential":    cfg.AccessKey + "/" + scopeOf(cfg, t),
		"X-Amz-Date":          t.UTC().Format("20060102T150405Z"),
		"X-Amz-Expires":       strconv.Itoa(int(ttl / time.Second)),
		"X-Amz-SignedHeaders": "host",
	}
	query := canonicalQuery(q)
	canon := strings.Join([]string{http.MethodGet, path, query, "host:" + host + "\n", "host", unsignedPayload}, "\n")
	return query + "&X-Amz-Signature=" + signature(cfg, t, canon)
}

func scopeOf(cfg Config, t time.Time) string {
	return t.UTC().Format("20060102") + "/" + cfg.Region + "/" + service + "/aws4_request"
}

func signature(cfg Config, t time.Time, canonicalRequest string) string {
	sum := sha256.Sum256([]byte(canonicalRequest))
	toSign := strings.Join([]string{algorithm, t.UTC().Format("20060102T150405Z"), scopeOf(cfg, t), hex.EncodeToString(sum[:])}, "\n")
	k := hmacSHA256([]byte("AWS4"+cfg.SecretKey), t.UTC().Format("20060102"))
	k = hmacSHA256(k, cfg.Region)
	k = hmacSHA256(k, service)
	k = hmacSHA256(k, "aws4_request")
	return hex.EncodeToString(hmacSHA256(k, toSign))
}

func hmacSHA256(key []byte, data string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(data))
	return m.Sum(nil)
}

func canonicalQuery(q map[string]string) string {
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, escape(k)+"="+escape(q[k]))
	}
	return strings.Join(parts, "&")
}

// escape is SigV4's URI encoding: everything but A-Z a-z 0-9 - . _ ~ is percent-encoded.
func escape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if ('A' <= c && c <= 'Z') || ('a' <= c && c <= 'z') || ('0' <= c && c <= '9') || c == '-' || c == '.' || c == '_' || c == '~' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// escapePath escapes each segment of an object key, keeping the slashes.
func escapePath(key string) string {
	segs := strings.Split(key, "/")
	for i, s := range segs {
		segs[i] = escape(s)
	}
	return strings.Join(segs, "/")
}

func newID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
