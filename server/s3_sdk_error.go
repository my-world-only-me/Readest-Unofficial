//go:build ignore

// Print the full minio-go error structure for a failing call.
//
//	go run s3_sdk_error.go
//
// minio-go's ErrorResponse carries Code, Message, Region, RequestID and the HTTP
// status separately; printing them all distinguishes "wrong key" from "wrong
// signature" from "blocked before S3".
package main

import (
	"context"
	"errors"
	"fmt"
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

func report(label string, err error) {
	if err == nil {
		fmt.Printf("%s: ok\n", label)
		return
	}
	fmt.Printf("%s: %v\n", label, err)
	var er minio.ErrorResponse
	if errors.As(err, &er) {
		fmt.Printf("   code=%s message=%q region=%q requestid=%q status=%d bucket=%q\n",
			er.Code, er.Message, er.Region, er.RequestID, er.StatusCode, er.BucketName)
	} else {
		fmt.Println("   (not a minio ErrorResponse)")
	}
}

func main() {
	endpoint := os.Getenv("S3_ENDPOINT")
	bucket := os.Getenv("S3_BUCKET")
	ak := os.Getenv("S3_ACCESS_KEY")
	sk := os.Getenv("S3_SECRET_KEY")
	region := env("S3_REGION", "us-east-1")

	c, err := minio.New(endpoint, &minio.Options{
		Creds:        credentials.NewStaticV4(ak, sk, ""),
		Region:       region,
		Secure:       env("S3_SECURE", "true") == "true",
		BucketLookup: minio.BucketLookupPath,
	})
	if err != nil {
		fmt.Println("client:", err)
		os.Exit(1)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	exists, err := c.BucketExists(ctx, bucket)
	fmt.Printf("BucketExists -> %v\n", exists)
	report("BucketExists", err)

	_, err = c.StatObject(ctx, bucket, "nonexistent-probe.txt", minio.StatObjectOptions{})
	report("StatObject(missing)", err)

	for obj := range c.ListObjects(ctx, bucket, minio.ListObjectsOptions{Prefix: "", MaxKeys: 1}) {
		report("ListObjects", obj.Err)
		break
	}
}
