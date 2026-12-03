package store

import (
	"strings"
	"testing"
)

// TestS3ValidationNamesEveryMissingSetting: an operator fixing a compose file
// should not have to restart once per missing variable to discover them.
func TestS3ValidationNamesEveryMissingSetting(t *testing.T) {
	err := validateS3Backends(Backends{StorageKind: "s3"})
	if err == nil {
		t.Fatal("an empty S3 config validated")
	}
	msg := err.Error()
	for _, want := range []string{"S3_ENDPOINT", "S3_BUCKET", "S3_ACCESS_KEY", "S3_SECRET_KEY"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("the error does not name %s: %s", want, msg)
		}
	}
}

// TestS3ValidationAcceptsCompleteConfig
func TestS3ValidationAcceptsCompleteConfig(t *testing.T) {
	err := validateS3Backends(Backends{
		StorageKind: "s3", S3Endpoint: "127.0.0.1:9000", S3Bucket: "b",
		S3AccessKey: "k", S3SecretKey: "s",
	})
	if err != nil {
		t.Fatalf("a complete config was rejected: %v", err)
	}
}

// TestS3ValidationRejectsScheme: minio-go wants host:port; a scheme makes it fail
// with a DNS error on a host literally named "http", which reads as a network
// problem rather than a config one.
func TestS3ValidationRejectsScheme(t *testing.T) {
	err := validateS3Backends(Backends{
		StorageKind: "s3", S3Endpoint: "http://127.0.0.1:9000", S3Bucket: "b",
		S3AccessKey: "k", S3SecretKey: "s",
	})
	if err == nil {
		t.Fatal("an endpoint with a scheme validated")
	}
	if !strings.Contains(err.Error(), "without a scheme") {
		t.Fatalf("the error does not explain the fix: %v", err)
	}
}

// TestS3PathStyleIsAllowedOnAHostname: providers like cstcloud require path-style
// on a real hostname ("s3.cstcloud.cn/<bucket>/<key>"). The previous version
// refused that combination outright, so such an endpoint could never be used.
func TestS3PathStyleIsAllowedOnAHostname(t *testing.T) {
	// Only validation is checked here; connecting would need a live server.
	b := Backends{
		StorageKind: "s3", S3Endpoint: "s3.cstcloud.cn", S3Bucket: "b",
		S3AccessKey: "k", S3SecretKey: "s", S3UsePathStyle: true, S3Secure: true,
	}
	if err := validateS3Backends(b); err != nil {
		t.Fatalf("a hosted, path-style, TLS endpoint was rejected: %v", err)
	}
}

// TestUnknownStorageKindNamesTheOptions
func TestUnknownStorageKindNamesTheOptions(t *testing.T) {
	_, err := NewFileStore(Backends{StorageKind: "gcs"})
	if err == nil {
		t.Fatal("an unknown backend was accepted")
	}
	if !strings.Contains(err.Error(), "local") || !strings.Contains(err.Error(), "s3") {
		t.Fatalf("the error does not list the valid options: %v", err)
	}
}
