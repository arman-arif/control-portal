package protocol

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// S3Storage is an S3-compatible bucket that holds backups. A backup with no
// storage is kept on the server itself.
type S3Storage struct {
	// DestinationID is the panel's record of this storage, from which it
	// adds SecretKey when it sends a job. The secret is never kept with jobs.
	DestinationID int64  `json:"destination_id"`
	Endpoint      string `json:"endpoint"` // host or host:port
	Secure        bool   `json:"secure"`   // HTTPS
	Region        string `json:"region,omitempty"`
	Bucket        string `json:"bucket"`
	Prefix        string `json:"prefix,omitempty"`
	PathStyle     bool   `json:"path_style,omitempty"`
	AccessKey     string `json:"access_key"`
	SecretKey     string `json:"secret_key,omitempty"`
}

var (
	s3Endpoint  = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?(:[0-9]{1,5})?$`)
	s3Bucket    = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
	s3Region    = regexp.MustCompile(`^[a-z0-9-]{0,32}$`)
	s3Segment   = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,63}$`)
	s3AccessKey = regexp.MustCompile(`^[A-Za-z0-9+/=._-]{1,128}$`)
)

// Validate checks the storage. needSecret is true when it is about to be used.
func (s S3Storage) Validate(needSecret bool) error {
	if !s3Endpoint.MatchString(s.Endpoint) {
		return errors.New("the endpoint must be a host name, optionally with a port, such as s3.eu-central-1.amazonaws.com")
	}
	if !s3Bucket.MatchString(s.Bucket) || strings.Contains(s.Bucket, "..") {
		return errors.New("the bucket name must be 3 to 63 lower-case letters, digits, dots and hyphens")
	}
	if !s3Region.MatchString(s.Region) {
		return errors.New("the region must be lower-case letters, digits and hyphens, such as eu-central-1")
	}
	if s.Prefix != "" {
		if len(s.Prefix) > 200 {
			return errors.New("the folder is too long")
		}
		for _, seg := range strings.Split(s.Prefix, "/") {
			if !s3Segment.MatchString(seg) {
				return fmt.Errorf("the folder %q must be names of letters, digits, dots, hyphens and underscores, separated by /", s.Prefix)
			}
		}
	}
	if !s3AccessKey.MatchString(s.AccessKey) {
		return errors.New("the access key is not valid")
	}
	if needSecret && (s.SecretKey == "" || len(s.SecretKey) > 256 || strings.ContainsAny(s.SecretKey, "\r\n")) {
		return errors.New("the secret key is missing or not valid")
	}
	return nil
}

// Key is the object key of a backup file.
func (s S3Storage) Key(location, name string) string {
	if s.Prefix == "" {
		return location + "/" + name
	}
	return s.Prefix + "/" + location + "/" + name
}
