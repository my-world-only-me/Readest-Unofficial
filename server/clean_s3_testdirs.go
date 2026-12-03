//go:build ignore

// List and clean up test artifacts in the bucket.
//
//	go run clean_s3_testdirs.go [--delete]
//
// Without --delete it only lists, so the contents can be reviewed before
// anything is removed.
package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strings"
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

// wrapUA replaces the User-Agent, which CSTCloud requires to match the key's
// bound application type.
type wrapUA struct{ ua string }

func (w *wrapUA) RoundTrip(req *http.Request) (*http.Response, error) {
	if w.ua != "" {
		req = req.Clone(req.Context())
		req.Header.Set("User-Agent", w.ua)
	}
	return http.DefaultTransport.RoundTrip(req)
}

func main() {
	endpoint := os.Getenv("S3_ENDPOINT")
	bucket := os.Getenv("S3_BUCKET")
	ak := os.Getenv("S3_ACCESS_KEY")
	sk := os.Getenv("S3_SECRET_KEY")
	ua := os.Getenv("S3_USER_AGENT")
	doDelete := len(os.Args) > 1 && os.Args[1] == "--delete"

	c, err := minio.New(endpoint, &minio.Options{
		Creds:        credentials.NewStaticV4(ak, sk, ""),
		Region:       env("S3_REGION", "us-east-1"),
		Secure:       env("S3_SECURE", "true") == "true",
		BucketLookup: minio.BucketLookupPath,
		Transport:    &wrapUA{ua: ua},
	})
	if err != nil {
		fmt.Println("client:", err)
		os.Exit(1)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	// Every prefix at the bucket root, so test artifacts are visible next to the
	// real "readest/" tree.
	byPrefix := map[string][]minio.ObjectInfo{}
	for obj := range c.ListObjects(ctx, bucket, minio.ListObjectsOptions{Recursive: true}) {
		if obj.Err != nil {
			fmt.Println("list error:", obj.Err)
			os.Exit(1)
		}
		if strings.HasSuffix(obj.Key, "/") {
			continue // directory placeholder
		}
		root := obj.Key
		if i := strings.IndexByte(obj.Key, '/'); i > 0 {
			root = obj.Key[:i] + "/"
		}
		byPrefix[root] = append(byPrefix[root], obj)
	}

	fmt.Println("=== bucket contents by top-level prefix ===")
	for prefix, objs := range byPrefix {
		var total int64
		for _, o := range objs {
			total += o.Size
		}
		fmt.Printf("%-24s %d objects, %d bytes\n", prefix, len(objs), total)
		for _, o := range objs {
			fmt.Printf("    %s (%d bytes)\n", o.Key, o.Size)
		}
	}

	if !doDelete {
		fmt.Println("\n(dry run; pass --delete to remove the test prefixes)")
		return
	}

	// Only the two directories created by the diagnostics. "readest/" is the real
	// tree and must never be touched here.
	targets := []string{"readest-e2e/", "readest-range/"}
	for _, prefix := range targets {
		for obj := range c.ListObjects(ctx, bucket, minio.ListObjectsOptions{Prefix: prefix, Recursive: true}) {
			if obj.Err != nil {
				fmt.Println("list error:", obj.Err)
				continue
			}
			if err := c.RemoveObject(ctx, bucket, obj.Key, minio.RemoveObjectOptions{}); err != nil {
				fmt.Printf("FAIL remove %s: %v\n", obj.Key, err)
				continue
			}
			fmt.Printf("removed %s\n", obj.Key)
		}
	}
	fmt.Println("done")
}
