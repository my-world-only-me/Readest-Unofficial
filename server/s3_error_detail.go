//go:build ignore

// Dump the full error an S3 endpoint returns, including the response body.
//
//	go run s3_error_detail.go
//
// The endpoint answers a bare "401" with no XML, so minio-go reports only "401".
// The raw body usually carries the real reason (SignatureDoesNotMatch, InvalidAccessKeyId,
// RequestTimeTooSkewed, …); this prints it.
package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

func main() {
	endpoint := os.Getenv("S3_ENDPOINT")
	bucket := os.Getenv("S3_BUCKET")
	ak := os.Getenv("S3_ACCESS_KEY")
	sk := os.Getenv("S3_SECRET_KEY")
	scheme := "https"
	if os.Getenv("S3_SECURE") == "false" {
		scheme = "http"
	}
	url := fmt.Sprintf("%s://%s/%s/", scheme, endpoint, bucket)

	// A HeadBucket-shaped request with a deliberately incomplete signature: enough
	// to make the server say WHY it refused, which is what we need.
	req, err := http.NewRequestWithContext(context.Background(), http.MethodHead, url, nil)
	if err != nil {
		fmt.Println("request:", err)
		os.Exit(1)
	}
	now := time.Now().UTC()
	req.Header.Set("x-amz-date", now.Format("20060102T150405Z"))
	req.Header.Set("x-amz-content-sha256", "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855")
	req.Header.Set("Authorization", fmt.Sprintf(
		"AWS4-HMAC-SHA256 Credential=%s/%s/us-east-1/s3/aws4_request, SignedHeaders=host;x-amz-content-sha256;x-amz-date, Signature=deadbeef",
		ak, now.Format("20060102")))

	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		fmt.Println("do:", err)
		os.Exit(1)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	fmt.Printf("status=%d\n", resp.StatusCode)
	for k, v := range resp.Header {
		if strings.Contains(strings.ToLower(k), "amz") || k == "Content-Type" {
			fmt.Printf("  %s: %s\n", k, strings.Join(v, ","))
		}
	}
	fmt.Printf("body=%s\n", body)
	fmt.Printf("bundle: ak_len=%d sk_len=%d\n", len(ak), len(sk))
}
