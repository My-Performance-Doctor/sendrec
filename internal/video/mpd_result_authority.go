package video

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const resultDecisionPath = "/api/video-reports/sendrec/result-authorization"

// ResultAuthority checks one issuer-side grant. The endpoint and credential never come from a client.
type ResultAuthority struct {
	endpoint, bearer string
	client           *http.Client
}

// NewResultAuthority keeps deployments with no callback disabled. Reject partial or shared credentials.
func NewResultAuthority(cfg MPDServiceConfig, origin, bearer string) (*ResultAuthority, error) {
	if origin == "" && bearer == "" {
		return nil, nil
	}
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery ||
		u.Fragment != "" || (u.Path != "" && u.Path != "/") || strings.ContainsAny(origin, "#%") ||
		len(bearer) < 32 || strings.ContainsAny(bearer, " \t\r\n") || matchesToken(bearer, cfg.TokenHashes) ||
		matchesToken(bearer, cfg.LegacyPublicationTokenHashes) {
		return nil, errors.New("invalid result authority configuration")
	}
	client := &http.Client{Timeout: 2500 * time.Millisecond, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return &ResultAuthority{endpoint: "https://" + u.Host + resultDecisionPath, bearer: bearer, client: client}, nil
}

// resultDecision contains only opaque references. The issuing service must verify the complete tuple.
type resultDecision struct {
	GrantID      string `json:"grantId"`
	ApprovalID   string `json:"approvalId"`
	VideoID      string `json:"videoId"`
	MediaVersion int    `json:"mediaVersion"`
	AssetID      string `json:"assetId"`
}

// check accepts one explicit positive answer. Other responses never fall through to local-only playback.
func (a *ResultAuthority) check(ctx context.Context, decision resultDecision) int {
	if a == nil {
		return http.StatusServiceUnavailable
	}
	body, err := json.Marshal(decision)
	if err != nil {
		return http.StatusServiceUnavailable
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.endpoint, bytes.NewReader(body))
	if err != nil {
		return http.StatusServiceUnavailable
	}
	req.Header.Set("Authorization", "Bearer "+a.bearer)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Cache-Control", "no-store")
	resp, err := a.client.Do(req)
	if err != nil {
		return http.StatusServiceUnavailable
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusNoContent:
		return 0
	case http.StatusForbidden, http.StatusNotFound:
		return http.StatusNotFound
	default:
		return http.StatusServiceUnavailable
	}
}
