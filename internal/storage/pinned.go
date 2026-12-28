package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/middleware"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

// ObjectIdentity is private to the reader. Neither object paths nor validators go to a viewer.
type ObjectIdentity struct {
	Key, ETag, Version, ContentType string
	Size                            int64
}

// IdentifyObject requires a strong validator so a replacement cannot win the race to the GET.
func (s *Storage) IdentifyObject(ctx context.Context, key string) (ObjectIdentity, error) {
	out, err := s.client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &s.bucket, Key: &key})
	if err != nil {
		return ObjectIdentity{}, readFailure(err)
	}
	ref := ObjectIdentity{key, aws.ToString(out.ETag), aws.ToString(out.VersionId), aws.ToString(out.ContentType), aws.ToInt64(out.ContentLength)}
	if ref.Size <= 0 || ref.ContentType == "" || len(ref.ETag) < 3 || !strings.HasPrefix(ref.ETag, `"`) ||
		!strings.HasSuffix(ref.ETag, `"`) || aws.ToString(out.ContentEncoding) != "" {
		return ObjectIdentity{}, errors.New("missing or unsuitable object metadata")
	}
	return ref, nil
}

// OpenPinned checks the actual response before handing the caller a body. The range is inclusive.
func (s *Storage) OpenPinned(ctx context.Context, ref ObjectIdentity, start, end int64, partial bool) (io.ReadCloser, error) {
	if start < 0 || end < start || end >= ref.Size || ref.ETag == "" || (!partial && (start != 0 || end != ref.Size-1)) {
		return nil, errors.New("invalid object selection")
	}
	input := &s3.GetObjectInput{Bucket: &s.bucket, Key: &ref.Key, IfMatch: &ref.ETag}
	status, contentRange := http.StatusOK, ""
	if partial {
		input.Range = aws.String(fmt.Sprintf("bytes=%d-%d", start, end))
		status, contentRange = http.StatusPartialContent, fmt.Sprintf("bytes %d-%d/%d", start, end, ref.Size)
	}
	out, err := s.client.GetObject(ctx, input)
	if err != nil {
		return nil, readFailure(err)
	}
	response, ok := middleware.GetRawResponse(out.ResultMetadata).(*smithyhttp.Response)
	if !ok || response.StatusCode != status || aws.ToString(out.ContentRange) != contentRange ||
		aws.ToInt64(out.ContentLength) != end-start+1 || aws.ToString(out.ETag) != ref.ETag ||
		aws.ToString(out.VersionId) != ref.Version || aws.ToString(out.ContentType) != ref.ContentType ||
		aws.ToString(out.ContentEncoding) != "" {
		_ = out.Body.Close()
		return nil, errors.New("unexpected object response")
	}
	return out.Body, nil
}

// readFailure keeps upstream request paths, credentials and object names out of errors.
func readFailure(err error) error {
	var api smithy.APIError
	if errors.As(err, &api) {
		switch api.ErrorCode() {
		case "NoSuchKey", "NotFound", "PreconditionFailed":
			return ErrObjectNotFound
		}
	}
	return errors.New("object read failed")
}
