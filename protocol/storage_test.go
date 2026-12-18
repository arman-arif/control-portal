package protocol

import "testing"

func TestS3StorageValidate(t *testing.T) {
	good := S3Storage{Endpoint: "s3.eu-central-1.amazonaws.com", Secure: true, Region: "eu-central-1", Bucket: "my-backups", Prefix: "keel/prod", AccessKey: "AKIAIOSFODNN7EXAMPLE", SecretKey: "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"}
	if err := good.Validate(true); err != nil {
		t.Fatal(err)
	}
	minio := S3Storage{Endpoint: "10.0.3.5:9000", Bucket: "keel", PathStyle: true, AccessKey: "minio"}
	if err := minio.Validate(false); err != nil {
		t.Fatal(err)
	}
	if err := minio.Validate(true); err == nil {
		t.Fatal("accepted a missing secret when one is needed")
	}
	bad := map[string]func(*S3Storage){
		"url as endpoint":   func(s *S3Storage) { s.Endpoint = "https://s3.example.com" },
		"path in endpoint":  func(s *S3Storage) { s.Endpoint = "s3.example.com/x" },
		"upper-case bucket": func(s *S3Storage) { s.Bucket = "MyBackups" },
		"short bucket":      func(s *S3Storage) { s.Bucket = "ab" },
		"prefix with ..":    func(s *S3Storage) { s.Prefix = "keel/../other" },
		"prefix with /":     func(s *S3Storage) { s.Prefix = "/keel" },
		"empty segment":     func(s *S3Storage) { s.Prefix = "keel//prod" },
		"bad region":        func(s *S3Storage) { s.Region = "EU Central" },
		"no access key":     func(s *S3Storage) { s.AccessKey = "" },
		"newline in secret": func(s *S3Storage) { s.SecretKey = "a\nb" },
	}
	for name, change := range bad {
		s := good
		change(&s)
		if err := s.Validate(true); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if k := good.Key("1/sites/example.com/20261218T030507Z-0a1b2c3d", "files.tar.gz"); k != "keel/prod/1/sites/example.com/20261218T030507Z-0a1b2c3d/files.tar.gz" {
		t.Fatal(k)
	}
	if k := minio.Key("1/x", "manifest.json"); k != "1/x/manifest.json" {
		t.Fatal(k)
	}
}
