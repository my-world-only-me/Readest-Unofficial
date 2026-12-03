//go:build ignore

// Find where a just-uploaded object actually landed.
//
//	go run find_s3_object.go <key>
//
// The PUT returned 200 but the listing did not show the prefix, so the object is
// either under an unexpected name or the listing is not seeing it. This looks for
// the key directly and also lists everything with a full path.
package main

import (
	"context"
	"fmt"
	"io"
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

type wrapUA struct{ ua string }

func (w *wrapUA) RoundTrip(req *http.Request) (*http.Response, error) {
	if w.ua != "" {
		req = req.Clone(req.Context())
		req.Header.Set("User-Agent", w.ua)
	}
	return http.DefaultTransport.RoundTrip(req)
}

func main() {
	if len(os.Args) < 2 {
		fmt.Println("usage: find_s3_object <logical-key>")
		os.Exit(2)
	}
	logical := os.Args[1]
	prefix := strings.Trim(strings.TrimSpace(os.Getenv("S3_PREFIX")), "/")
	if prefix != "" {
		prefix += "/"
	}

	c, err := minio.New(os.Getenv("S3_ENDPOINT"), &minio.Options{
		Creds:        credentials.NewStaticV4(os.Getenv("S3_ACCESS_KEY"), os.Getenv("S3_SECRET_KEY"), ""),
		Region:       env("S3_REGION", "us-east-1"),
		Secure:       env("S3_SECURE", "true") == "true",
		BucketLookup: minio.BucketLookupPath,
		Transport:    &wrapUA{ua: os.Getenv("S3_USER_AGENT")},
	})
	if err != nil {
		fmt.Println("client:", err)
		os.Exit(1)
	}
	bucket := os.Getenv("S3_BUCKET")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	for _, candidate := range []string{prefix + logical, logical} {
		st, err := c.StatObject(ctx, bucket, candidate, minio.StatObjectOptions{})
		if err == nil {
			fmt.Printf("FOUND %q  size=%d\n", candidate, st.Size)
			// Read it back through GetObject (no range) to prove the bytes are there.
			obj, err := c.GetObject(ctx, bucket, candidate, minio.GetObjectOptions{})
			if err == nil {
				b, _ := io.ReadAll(io.LimitReader(obj, 64))
				obj.Close()
				fmt.Printf("  content=%q\n", b)
			}
		} else {
			fmt.Printf("MISS  %q -> %v\n", candidate, err)
		}
	}

	fmt.Println("--- every object in the bucket ---")
	n := 0
	for obj := range c.ListObjects(ctx, bucket, minio.ListObjectsOptions{Recursive: true}) {
		if obj.Err != nil {
			fmt.Println("list error:", obj.Err)
			break
		}
		fmt.Printf("  %q (%d bytes)\n", obj.Key, obj.Size)
		n++
		if n > 40 {
			fmt.Println("  ...")
			break
		}
	}
	if n == 0 {
		fmt.Println("  (listing returned nothing)")
	}
}
