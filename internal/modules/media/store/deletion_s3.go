//go:build s3

package store

import (
	"context"
	"strings"

	"github.com/minio/minio-go/v7"
)

func (s *S3) KeyFromReference(value string, explicit bool) string {
	base := s.publicBase + "/media"
	if s.publicRead {
		base = s.publicBase
		if s.prefix != "" {
			base += "/" + s.prefix
		}
	}
	return referenceKey(value, base, explicit)
}

func (s *S3) List(ctx context.Context, prefix string) ([]string, error) {
	var keys []string
	for obj := range s.client.ListObjects(ctx, s.bucket, minio.ListObjectsOptions{Prefix: s.objectKey(strings.TrimSuffix(prefix, "/")) + "/", Recursive: true}) {
		if obj.Err != nil {
			return nil, obj.Err
		}
		key := obj.Key
		if s.prefix != "" {
			key = strings.TrimPrefix(key, s.prefix+"/")
		}
		if strings.HasPrefix(key, prefix) {
			keys = append(keys, key)
		}
	}
	return keys, ctx.Err()
}
