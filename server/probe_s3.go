//go:build ignore

// S3 credential probe.
//
//	go run probe_s3.go
//
// Tries the credential against several region settings and reports which (if any)
// the endpoint accepts. The server returns a bare 401 with no XML body, which
// makes "wrong region" and "wrong secret" indistinguishable from one attempt.
package main

import (
	"context"
	"fmt"
	"os"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

func main() {
	endpoint := os.Getenv("S3_ENDPOINT")
	bucket := os.Getenv("S3_BUCKET")
	ak := os.Getenv("S3_ACCESS_KEY")
	sk := os.Getenv("S3_SECRET_KEY")
	secure := os.Getenv("S3_SECURE") != "false"
	pathStyle := os.Getenv("S3_USE_PATH_STYLE") != "false"

	regions := []string{"", "us-east-1", "cn-east-1", "cn-north-1", "beijing", "auto"}
	buckets := []string{bucket, "readest-probe"}

	for _, region := range regions {
		for _, b := range buckets {
			opts := &minio.Options{
				Creds:  credentials.NewStaticV4(ak, sk, ""),
				Region: region,
				Secure: secure,
			}
			if pathStyle {
				opts.BucketLookup = minio.BucketLookupPath
			}
			c, err := minio.New(endpoint, opts)
			if err != nil {
				fmt.Printf("region=%-10q bucket=%-34q client error: %v\n", region, b, err)
				continue
			}
			ctx, cancel := context.WithTimeout(context.Background(), 8e9)
			ok, err := c.BucketExists(ctx, b)
			cancel()
			status := "ERROR"
			if err == nil {
				if ok {
					status = "EXISTS"
				} else {
					status = "NOT-FOUND"
				}
			}
			fmt.Printf("region=%-10q bucket=%-34q -> %s %v\n", region, b, status, err)
			if status == "EXISTS" || status == "NOT-FOUND" {
				// A successful auth (regardless of whether the bucket is there)
				// proves the credential works.
				fmt.Println(">>> credential accepted with region", region)
				return
			}
		}
	}
	fmt.Println(">>> no combination accepted the credential")
}
