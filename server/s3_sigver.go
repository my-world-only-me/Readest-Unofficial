//go:build ignore

// Show the signature version the SDK actually sends.
//
//	go run s3_sigver.go
//
// The provider documents "签名版本 v4", and the code asks for StaticV4 — but
// minio-go picks the signer itself, and that choice is worth seeing rather than
// assuming. This wraps the transport and prints the Authorization header.
package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httputil"
	"os"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// traceTransport prints the request line and auth header, then delegates.
type traceTransport struct{ inner http.RoundTripper }

func (t *traceTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	fmt.Printf("--> %s %s\n", req.Method, req.URL.String())
	for _, h := range []string{"Authorization", "Host", "X-Amz-Date", "X-Amz-Content-Sha256", "Content-Type"} {
		if v := req.Header.Get(h); v != "" {
			if h == "Authorization" && len(v) > 90 {
				v = v[:90] + "..."
			}
			fmt.Printf("    %s: %s\n", h, v)
		}
	}
	if req.Host != "" {
		fmt.Printf("    (host header) %s\n", req.Host)
	}
	resp, err := t.inner.RoundTrip(req)
	if err != nil {
		fmt.Printf("<-- error: %v\n", err)
		return resp, err
	}
	fmt.Printf("<-- %d %s\n", resp.StatusCode, resp.Status)
	return resp, nil
}

func main() {
	endpoint := os.Getenv("S3_ENDPOINT")
	bucket := os.Getenv("S3_BUCKET")
	ak := os.Getenv("S3_ACCESS_KEY")
	sk := os.Getenv("S3_SECRET_KEY")

	c, err := minio.New(endpoint, &minio.Options{
		Creds:        credentials.NewStaticV4(ak, sk, ""),
		Region:       env("S3_REGION", "us-east-1"),
		Secure:       env("S3_SECURE", "true") == "true",
		BucketLookup: minio.BucketLookupPath,
		Transport:    &traceTransport{inner: http.DefaultTransport},
	})
	if err != nil {
		fmt.Println("client:", err)
		os.Exit(1)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	fmt.Println("=== BucketExists ===")
	exists, err := c.BucketExists(ctx, bucket)
	fmt.Printf("result=%v err=%v\n\n", exists, err)

	fmt.Println("=== ListObjectsV2 (explicit v2 API) ===")
	for obj := range c.ListObjects(ctx, bucket, minio.ListObjectsOptions{Prefix: "", MaxKeys: 1}) {
		if obj.Err != nil {
			fmt.Printf("err=%v\n", obj.Err)
		}
		break
	}
	_ = httputil.DumpRequest
}
