package apkshare

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Credentials and date of the examples in AWS's S3 SigV4 documentation.
var (
	awsExample = Config{Bucket: "examplebucket", Region: "us-east-1",
		AccessKey: "AKIAIOSFODNN7EXAMPLE", SecretKey: "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"}
	awsDate = time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC)
)

// "Authenticating Requests: Using Query Parameters", GET examplebucket/test.txt for 86400 s.
func TestPresignMatchesAWSExample(t *testing.T) {
	q := presignQuery(awsExample, "examplebucket.s3.amazonaws.com", "/test.txt", awsDate, 24*time.Hour)
	want := "X-Amz-Algorithm=AWS4-HMAC-SHA256" +
		"&X-Amz-Credential=AKIAIOSFODNN7EXAMPLE%2F20130524%2Fus-east-1%2Fs3%2Faws4_request" +
		"&X-Amz-Date=20130524T000000Z&X-Amz-Expires=86400&X-Amz-SignedHeaders=host" +
		"&X-Amz-Signature=aeeed9bbccd4d02ee5c0109b86d86835f995330da4c265957d157751f604d404"
	if q != want {
		t.Fatalf("query\n got %s\nwant %s", q, want)
	}
}

// "Authenticating Requests: Using the Authorization Header", GET Object example.
func TestSignHeadersMatchesAWSExample(t *testing.T) {
	emptyHash := "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	got := signHeaders(awsExample, "GET", "/test.txt", map[string]string{
		"host":                 "examplebucket.s3.amazonaws.com",
		"range":                "bytes=0-9",
		"x-amz-content-sha256": emptyHash,
		"x-amz-date":           "20130524T000000Z",
	}, emptyHash, awsDate)
	want := "AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20130524/us-east-1/s3/aws4_request, " +
		"SignedHeaders=host;range;x-amz-content-sha256;x-amz-date, " +
		"Signature=f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41"
	if got != want {
		t.Fatalf("auth\n got %s\nwant %s", got, want)
	}
}

func TestKeyAndEscaping(t *testing.T) {
	k := Key(2, "abc123", "/tmp/x/topmaster-1.7.8+72-arm64.apk")
	if k != "test-apk/T2/abc123/topmaster-1.7.8+72-arm64.apk" {
		t.Fatal(k)
	}
	if got := escapePath(k); got != "test-apk/T2/abc123/topmaster-1.7.8%2B72-arm64.apk" {
		t.Fatal(got)
	}
}

func TestLocation(t *testing.T) {
	s := New(Config{Bucket: "apks", Region: "eu-central-1"})
	if h, p := s.location("a/b c.apk"); h != "apks.s3.eu-central-1.amazonaws.com" || p != "/a/b%20c.apk" {
		t.Fatalf("aws %s %s", h, p)
	}
	s = New(Config{Bucket: "apks", Region: "us-east-1", Endpoint: "https://storage.example.com"})
	if h, p := s.location("a.apk"); h != "storage.example.com" || p != "/apks/a.apk" {
		t.Fatalf("endpoint %s %s", h, p)
	}
}

func TestTTLCapped(t *testing.T) {
	if got := New(Config{TTL: 30 * 24 * time.Hour}).TTL(); got != MaxTTL {
		t.Fatal(got)
	}
	if got := New(Config{TTL: 48 * time.Hour}).TTL(); got != 48*time.Hour {
		t.Fatal(got)
	}
	if got := New(Config{}).TTL(); got != MaxTTL {
		t.Fatal(got)
	}
}

func TestEnabled(t *testing.T) {
	full := Config{Bucket: "b", Region: "r", AccessKey: "a", SecretKey: "s"}
	if !full.Enabled() {
		t.Fatal("full config disabled")
	}
	for _, c := range []Config{{}, {Region: "r", AccessKey: "a", SecretKey: "s"}, {Bucket: "b", Region: "r", AccessKey: "a"}} {
		if c.Enabled() {
			t.Fatalf("enabled: %+v", c)
		}
	}
}

func writeAPK(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "topmaster-1.7.8+72-arm64.apk")
	if err := os.WriteFile(p, []byte("APK-BYTES"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestUpload(t *testing.T) {
	var gotPath, gotType, gotAuth, gotBody string
	var gotLen int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			t.Errorf("method %s", r.Method)
		}
		gotPath = r.URL.EscapedPath()
		gotType = r.Header.Get("Content-Type")
		gotAuth = r.Header.Get("Authorization")
		gotLen = r.ContentLength
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
	}))
	defer srv.Close()

	s := New(Config{Bucket: "apks", Region: "us-east-1", Endpoint: srv.URL, AccessKey: "AK", SecretKey: "SK", TTL: 168 * time.Hour})
	s.newID = func() string { return "rnd" }
	s.now = func() time.Time { return awsDate }

	link, err := s.Upload(context.Background(), 2, writeAPK(t))
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/apks/test-apk/T2/rnd/topmaster-1.7.8%2B72-arm64.apk" || gotType != ContentType ||
		gotBody != "APK-BYTES" || gotLen != int64(len("APK-BYTES")) {
		t.Fatalf("path %s type %s body %q len %d", gotPath, gotType, gotBody, gotLen)
	}
	if !strings.HasPrefix(gotAuth, "AWS4-HMAC-SHA256 Credential=AK/20130524/us-east-1/s3/aws4_request, SignedHeaders=content-type;host;x-amz-content-sha256;x-amz-date, Signature=") {
		t.Fatalf("auth %s", gotAuth)
	}
	wantPrefix := srv.URL + "/apks/test-apk/T2/rnd/topmaster-1.7.8%2B72-arm64.apk?X-Amz-Algorithm=AWS4-HMAC-SHA256"
	if !strings.HasPrefix(link, wantPrefix) || !strings.Contains(link, "X-Amz-Expires=604800") || !strings.Contains(link, "X-Amz-Signature=") {
		t.Fatalf("link %s", link)
	}
}

func TestUploadError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "<Error><Code>AccessDenied</Code></Error>", http.StatusForbidden)
	}))
	defer srv.Close()
	s := New(Config{Bucket: "apks", Region: "us-east-1", Endpoint: srv.URL, AccessKey: "AK", SecretKey: "SK"})
	_, err := s.Upload(context.Background(), 2, writeAPK(t))
	if err == nil || !strings.Contains(err.Error(), "403") || !strings.Contains(err.Error(), "AccessDenied") {
		t.Fatalf("err %v", err)
	}
}

func TestUploadMissingFile(t *testing.T) {
	s := New(Config{Bucket: "apks", Region: "us-east-1", AccessKey: "AK", SecretKey: "SK"})
	if _, err := s.Upload(context.Background(), 2, filepath.Join(t.TempDir(), "none.apk")); err == nil {
		t.Fatal("no error for a missing file")
	}
}
