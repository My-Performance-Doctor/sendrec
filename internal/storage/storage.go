package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
)

type Storage struct {
	client    *s3.Client
	presigner *s3.PresignClient
	bucket    string
	maxBytes  int64
}

type Config struct {
	Endpoint       string
	PublicEndpoint string // Used for presigned URLs; falls back to Endpoint if empty
	Bucket         string
	AccessKey      string
	SecretKey      string
	Region         string
	MaxUploadBytes int64
}

func New(ctx context.Context, cfg Config) (*Storage, error) {
	if (cfg.AccessKey == "") != (cfg.SecretKey == "") {
		return nil, fmt.Errorf("S3_ACCESS_KEY and S3_SECRET_KEY must be supplied together")
	}
	if cfg.Region == "" {
		cfg.Region = "eu-central-1"
	}

	// Static keys when the operator supplies them; otherwise the SDK's default
	// chain, so a container on AWS can use its task or instance role instead
	// of long-lived keys.
	loadOpts := []func(*config.LoadOptions) error{config.WithRegion(cfg.Region)}
	if cfg.AccessKey != "" || cfg.SecretKey != "" {
		loadOpts = append(loadOpts, config.WithCredentialsProvider(
			credentials.NewStaticCredentialsProvider(cfg.AccessKey, cfg.SecretKey, ""),
		))
	}
	awsCfg, err := config.LoadDefaultConfig(ctx, loadOpts...)
	if err != nil {
		return nil, fmt.Errorf("load aws config: %w", err)
	}

	client := s3.NewFromConfig(awsCfg, func(o *s3.Options) {
		o.BaseEndpoint = aws.String(cfg.Endpoint)
		o.UsePathStyle = true
	})

	presignEndpoint := cfg.Endpoint
	if cfg.PublicEndpoint != "" {
		presignEndpoint = cfg.PublicEndpoint
	}
	presignClient := s3.NewFromConfig(awsCfg, func(o *s3.Options) {
		o.BaseEndpoint = aws.String(presignEndpoint)
		o.UsePathStyle = true
	})
	presigner := s3.NewPresignClient(presignClient)

	return &Storage{
		client:    client,
		presigner: presigner,
		bucket:    cfg.Bucket,
		maxBytes:  cfg.MaxUploadBytes,
	}, nil
}

// ErrObjectNotFound distinguishes an absent key from denied or unavailable storage.
var ErrObjectNotFound = errors.New("object not found")

func (s *Storage) GenerateUploadURL(ctx context.Context, key string, contentType string, contentLength int64, expiry time.Duration) (string, error) {
	return s.generateUploadURL(ctx, key, contentType, contentLength, expiry, false)
}

// GenerateImmutableUploadURL binds a write-once condition into the signature.
// The caller must send both If-None-Match and Cache-Control as signed.
func (s *Storage) GenerateImmutableUploadURL(ctx context.Context, key string, contentType string, contentLength int64, expiry time.Duration) (string, error) {
	return s.generateUploadURL(ctx, key, contentType, contentLength, expiry, true)
}

func (s *Storage) generateUploadURL(ctx context.Context, key string, contentType string, contentLength int64, expiry time.Duration, immutable bool) (string, error) {
	if s == nil {
		return "", fmt.Errorf("storage not initialized")
	}
	input := &s3.PutObjectInput{
		Bucket:      aws.String(s.bucket),
		Key:         aws.String(key),
		ContentType: aws.String(contentType),
	}
	if immutable {
		input.IfNoneMatch = aws.String("*")
		input.CacheControl = aws.String(PrivateCache)
	}
	if s.uploadLimit() > 0 && contentLength > s.uploadLimit() {
		return "", fmt.Errorf("file too large: %d > %d", contentLength, s.uploadLimit())
	}
	if contentLength > 0 {
		input.ContentLength = aws.Int64(contentLength)
	}
	req, err := s.presigner.PresignPutObject(ctx, input, s3.WithPresignExpires(expiry))
	if err != nil {
		return "", fmt.Errorf("presign upload: %w", err)
	}

	if immutable && (req.SignedHeader.Get("If-None-Match") != "*" || req.SignedHeader.Get("Cache-Control") != PrivateCache) {
		return "", errors.New("required upload headers were not signed")
	}
	return req.URL, nil
}

func (s *Storage) GenerateDownloadURL(ctx context.Context, key string, expiry time.Duration) (string, error) {
	return s.generateDownloadURL(ctx, key, expiry, nil)
}

// GenerateDownloadURLNoStore signs a Cache-Control override for the response.
func (s *Storage) GenerateDownloadURLNoStore(ctx context.Context, key string, expiry time.Duration) (string, error) {
	return s.generateDownloadURL(ctx, key, expiry, aws.String("private, no-store"))
}

func (s *Storage) generateDownloadURL(ctx context.Context, key string, expiry time.Duration, cacheControl *string) (string, error) {
	req, err := s.presigner.PresignGetObject(ctx, &s3.GetObjectInput{
		Bucket:               aws.String(s.bucket),
		Key:                  aws.String(key),
		ResponseCacheControl: cacheControl,
	}, s3.WithPresignExpires(expiry))
	if err != nil {
		return "", fmt.Errorf("presign download: %w", err)
	}

	return req.URL, nil
}

func sanitizeFilename(name string) string {
	var b strings.Builder
	for _, r := range name {
		if r == '"' || r == '\\' || r < 0x20 {
			b.WriteRune('_')
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func (s *Storage) GenerateDownloadURLWithDisposition(ctx context.Context, key string, filename string, expiry time.Duration) (string, error) {
	return s.generateDownloadURLWithDisposition(ctx, key, filename, expiry, nil)
}

// GenerateDownloadURLWithDispositionNoStore signs both attachment disposition
// and a Cache-Control override in one signature.
func (s *Storage) GenerateDownloadURLWithDispositionNoStore(ctx context.Context, key string, filename string, expiry time.Duration) (string, error) {
	return s.generateDownloadURLWithDisposition(ctx, key, filename, expiry, aws.String("private, no-store"))
}

func (s *Storage) generateDownloadURLWithDisposition(ctx context.Context, key string, filename string, expiry time.Duration, cacheControl *string) (string, error) {
	disposition := fmt.Sprintf(`attachment; filename="%s"`, sanitizeFilename(filename))
	req, err := s.presigner.PresignGetObject(ctx, &s3.GetObjectInput{
		Bucket:                     aws.String(s.bucket),
		Key:                        aws.String(key),
		ResponseContentDisposition: aws.String(disposition),
		ResponseCacheControl:       cacheControl,
	}, s3.WithPresignExpires(expiry))
	if err != nil {
		return "", fmt.Errorf("presign download: %w", err)
	}

	return req.URL, nil
}

func (s *Storage) DeleteObject(ctx context.Context, key string) error {
	_, err := s.client.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(key),
	})
	if err != nil {
		return fmt.Errorf("delete object: %w", err)
	}

	return nil
}

// DeleteObjectVersions removes every version and delete marker of exactly
// this key. In a versioned bucket a plain delete only adds a marker and keeps
// the data as a noncurrent version; in an unversioned one the single "null"
// version is listed and deleted the same way.
func (s *Storage) DeleteObjectVersions(ctx context.Context, key string) error {
	var keyMarker, versionMarker *string
	for {
		out, err := s.client.ListObjectVersions(ctx, &s3.ListObjectVersionsInput{
			Bucket:          aws.String(s.bucket),
			Prefix:          aws.String(key),
			KeyMarker:       keyMarker,
			VersionIdMarker: versionMarker,
		})
		if err != nil {
			return fmt.Errorf("list object versions: %w", err)
		}
		var ids []*string
		for _, v := range out.Versions {
			if aws.ToString(v.Key) == key {
				ids = append(ids, v.VersionId)
			}
		}
		for _, m := range out.DeleteMarkers {
			if aws.ToString(m.Key) == key {
				ids = append(ids, m.VersionId)
			}
		}
		for _, id := range ids {
			if _, err := s.client.DeleteObject(ctx, &s3.DeleteObjectInput{
				Bucket: aws.String(s.bucket), Key: aws.String(key), VersionId: id,
			}); err != nil {
				return fmt.Errorf("delete object version: %w", err)
			}
		}
		if !aws.ToBool(out.IsTruncated) {
			return nil
		}
		keyMarker, versionMarker = out.NextKeyMarker, out.NextVersionIdMarker
	}
}

func (s *Storage) uploadLimit() int64 {
	return s.maxBytes
}

func (s *Storage) HeadObject(ctx context.Context, key string) (int64, string, error) {
	out, err := s.client.HeadObject(ctx, &s3.HeadObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(key),
	})
	if err != nil {
		var apiError smithy.APIError
		if errors.As(err, &apiError) && (apiError.ErrorCode() == "NotFound" || apiError.ErrorCode() == "NoSuchKey") {
			return 0, "", fmt.Errorf("head object: %w", ErrObjectNotFound)
		}
		return 0, "", fmt.Errorf("head object: %w", err)
	}
	size := int64(0)
	if out.ContentLength != nil {
		size = *out.ContentLength
	}
	ct := ""
	if out.ContentType != nil {
		ct = *out.ContentType
	}
	return size, ct, nil
}

func (s *Storage) EnsureBucket(ctx context.Context) error {
	_, err := s.client.HeadBucket(ctx, &s3.HeadBucketInput{
		Bucket: aws.String(s.bucket),
	})
	if err == nil {
		return nil
	}

	_, err = s.client.CreateBucket(ctx, &s3.CreateBucketInput{
		Bucket: aws.String(s.bucket),
	})
	if err != nil {
		return fmt.Errorf("create bucket: %w", err)
	}

	return nil
}

// EnsureCORS lets browsers on origin upload to and read from the bucket, which
// they do directly through presigned URLs. It only adds rules to a bucket that
// has none: an operator's own CORS configuration is left as it is. Garage
// ignores the admin-API CORS setting that garage-init used to rely on, so a
// fresh install had no rules and every browser upload failed.
func (s *Storage) EnsureCORS(ctx context.Context, origin string) error {
	_, err := s.client.GetBucketCors(ctx, &s3.GetBucketCorsInput{Bucket: aws.String(s.bucket)})
	if err == nil {
		return nil
	}
	// "No rules yet" is NoSuchCORSConfiguration on S3 and a bare 404 NotFound
	// on Garage.
	var apiErr smithy.APIError
	if !errors.As(err, &apiErr) || (apiErr.ErrorCode() != "NoSuchCORSConfiguration" && apiErr.ErrorCode() != "NotFound") {
		return fmt.Errorf("get bucket cors: %w", err)
	}

	_, err = s.client.PutBucketCors(ctx, &s3.PutBucketCorsInput{
		Bucket: aws.String(s.bucket),
		CORSConfiguration: &types.CORSConfiguration{
			CORSRules: []types.CORSRule{{
				AllowedOrigins: []string{origin},
				AllowedMethods: []string{"GET", "PUT", "HEAD"},
				AllowedHeaders: []string{"*"},
				ExposeHeaders:  []string{"ETag"},
				MaxAgeSeconds:  aws.Int32(3600),
			}},
		},
	})
	if err != nil {
		return fmt.Errorf("put bucket cors: %w", err)
	}
	return nil
}

func (s *Storage) DownloadToFile(ctx context.Context, key string, destPath string) error {
	out, err := s.client.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(s.bucket),
		Key:    aws.String(key),
	})
	if err != nil {
		return fmt.Errorf("get object %s: %w", key, err)
	}
	defer func() { _ = out.Body.Close() }()

	f, err := os.Create(destPath)
	if err != nil {
		return fmt.Errorf("create file %s: %w", destPath, err)
	}

	if _, err := io.Copy(f, out.Body); err != nil {
		_ = f.Close()
		return fmt.Errorf("write file %s: %w", destPath, err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("sync file %s: %w", destPath, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close file %s: %w", destPath, err)
	}
	return nil
}

const PrivateCache = "private, no-store"

type privateCacheKey struct{}

// WithPrivateCache marks a worker output whose recording has a private delivery policy.
func WithPrivateCache(ctx context.Context) context.Context {
	return context.WithValue(ctx, privateCacheKey{}, true)
}

func (s *Storage) UploadFile(ctx context.Context, key string, filePath string, contentType string) error {
	f, err := os.Open(filePath)
	if err != nil {
		return fmt.Errorf("open file %s: %w", filePath, err)
	}
	defer func() { _ = f.Close() }()

	var cacheControl *string
	if ctx.Value(privateCacheKey{}) == true {
		cacheControl = aws.String(PrivateCache)
	}
	_, err = s.client.PutObject(ctx, &s3.PutObjectInput{
		CacheControl: cacheControl,
		Bucket:       aws.String(s.bucket),
		Key:          aws.String(key),
		Body:         f,
		ContentType:  aws.String(contentType),
	})
	if err != nil {
		return fmt.Errorf("upload file %s: %w", key, err)
	}
	return nil
}

// Check never creates buckets or changes CORS during readiness probes.
func (s *Storage) Check(ctx context.Context) error {
	_, err := s.client.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String(s.bucket)})
	return err
}
