//go:build ignore

// Test whether CSTCloud's 401 depends on the User-Agent.
//
//	go run s3_ua_probe.go
//
// The provider binds each AccessKey to an application type (S3Drive, Rclone,
// S3Browser, …) and is reported to check the User-Agent, so the same signed
// request is replayed with several agents.
//
// minio-go overwrites User-Agent on every request (api.go:setUserAgent), and
// SetAppInfo only APPENDS to "MinIO (…) minio-go/vX". A transport wrapper is
// therefore used to replace the header outright — the same trick the server will
// need if this is confirmed.
package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// uaTransport replaces User-Agent after the SDK has set it.
type uaTransport struct {
	inner http.RoundTripper
	ua    string
}

func (t *uaTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.ua != "" {
		req = req.Clone(req.Context())
		req.Header.Set("User-Agent", t.ua)
	}
	return t.inner.RoundTrip(req)
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func try(label, ua, endpoint, bucket, ak, sk string) {
	tr := &uaTransport{inner: http.DefaultTransport, ua: ua}
	c, err := minio.New(endpoint, &minio.Options{
		Creds:        credentials.NewStaticV4(ak, sk, ""),
		Region:       env("S3_REGION", "us-east-1"),
		Secure:       env("S3_SECURE", "true") == "true",
		BucketLookup: minio.BucketLookupPath,
		Transport:    tr,
	})
	if err != nil {
		fmt.Printf("%-28s client error: %v\n", label, err)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	exists, err := c.BucketExists(ctx, bucket)
	if err != nil {
		fmt.Printf("%-28s -> ERR %v\n", label, err)
		return
	}
	fmt.Printf("%-28s -> OK exists=%v\n", label, exists)
}

func main() {
	endpoint := os.Getenv("S3_ENDPOINT")
	bucket := os.Getenv("S3_BUCKET")
	ak := os.Getenv("S3_ACCESS_KEY")
	sk := os.Getenv("S3_SECRET_KEY")

	cases := []struct{ label, ua string }{
		{"default (minio-go)", ""},
		{"rclone/v1.68.0", "rclone/v1.68.0"},
		{"S3Drive/1.0", "S3Drive/1.0"},
		{"S3Browser/10.9.7", "S3Browser/10.9.7"},
		{"aws-cli/2.15.0", "aws-cli/2.15.0"},
		{"obsidian/1.5", "obsidian/1.5"},
	}
	for _, c := range cases {
		try(c.label, c.ua, endpoint, bucket, ak, sk)
	}
}
