//go:build ignore

// Show whether a Range request is actually sent, and what comes back.
//
//	go run s3_range_probe.go
//
// Distinguishes two very different failures:
//   - the SDK not sending Range at all
//   - the server ignoring Range and returning the whole object from byte 0
package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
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

type trace struct {
	inner http.RoundTripper
	ua    string
}

func (t *trace) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.ua != "" {
		req = req.Clone(req.Context())
		req.Header.Set("User-Agent", t.ua)
	}
	if r := req.Header.Get("Range"); r != "" {
		fmt.Printf("    [REQ] Range: %s\n", r)
	} else if req.Method == http.MethodGet {
		fmt.Printf("    [REQ] (no Range header)\n")
	}
	resp, err := t.inner.RoundTrip(req)
	if err != nil {
		return resp, err
	}
	fmt.Printf("    [RES] %d content-range=%q len=%d\n",
		resp.StatusCode, resp.Header.Get("Content-Range"), resp.ContentLength)
	return resp, nil
}

func main() {
	endpoint := os.Getenv("S3_ENDPOINT")
	bucket := os.Getenv("S3_BUCKET")
	ak := os.Getenv("S3_ACCESS_KEY")
	sk := os.Getenv("S3_SECRET_KEY")
	ua := os.Getenv("S3_USER_AGENT")

	c, err := minio.New(endpoint, &minio.Options{
		Creds:        credentials.NewStaticV4(ak, sk, ""),
		Region:       env("S3_REGION", "us-east-1"),
		Secure:       env("S3_SECURE", "true") == "true",
		BucketLookup: minio.BucketLookupPath,
		Transport:    &trace{inner: http.DefaultTransport, ua: ua},
	})
	if err != nil {
		fmt.Println("client:", err)
		os.Exit(1)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	key := "readest-range/probe.txt"
	body := []byte("0123456789abcdef")
	if _, err := c.PutObject(ctx, bucket, key, bytes.NewReader(body), int64(len(body)), minio.PutObjectOptions{}); err != nil {
		fmt.Println("put:", err)
		os.Exit(1)
	}
	defer c.RemoveObject(context.Background(), bucket, key, minio.RemoveObjectOptions{})
	fmt.Println("uploaded 16 bytes")

	fmt.Println("--- GetRange(6,3) expects \"678\" ---")
	opts := minio.GetObjectOptions{}
	if err := opts.SetRange(6, 8); err != nil {
		fmt.Println("setrange:", err)
		os.Exit(1)
	}
	obj, err := c.GetObject(ctx, bucket, key, opts)
	if err != nil {
		fmt.Println("getobject:", err)
		os.Exit(1)
	}
	got, _ := io.ReadAll(io.LimitReader(obj, 3))
	obj.Close()
	fmt.Printf("    got=%q\n", got)
	if string(got) != "678" {
		fmt.Println("    >>> SERVER IGNORED RANGE (or SDK did not send it)")
	} else {
		fmt.Println("    >>> range works")
	}
}
