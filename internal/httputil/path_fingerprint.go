package httputil

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
)

type pathFingerprintKey struct{}

// CapturePathFingerprint lets the request logger read the fingerprint after the
// serving handler returns. Only the serving goroutine writes it.
func CapturePathFingerprint(ctx context.Context) (context.Context, *string) {
	value := new(string)
	return context.WithValue(ctx, pathFingerprintKey{}, value), value
}

// RecordLegacyRenewal is called after admitting a legacy renewal. The grant's
// token encodes a UUID v4 with 122 random bits, and the raw token is never stored.
func RecordLegacyRenewal(ctx context.Context, token string) {
	if value, ok := ctx.Value(pathFingerprintKey{}).(*string); ok {
		sum := sha256.Sum256([]byte(token))
		*value = hex.EncodeToString(sum[:16])
	}
}
