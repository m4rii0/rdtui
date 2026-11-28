package realdebrid

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/m4rii0/rdtui/internal/version"
	"github.com/m4rii0/rdtui/pkg/models"
)

const (
	DefaultAPIBaseURL   = "https://api.real-debrid.com/rest/1.0"
	DefaultOAuthBaseURL = "https://api.real-debrid.com/oauth/v2"
	OpenSourceClientID  = "X245A4XAIBGVM"
	deviceGrantType     = "http://oauth.net/grant_type/device/1.0"
	maxTorrentBytes     = 16 << 20
	maxErrorBytes       = 8 << 10
	maxOAuthBytes       = 64 << 10
)

var ErrAuthorizationPending = errors.New("authorization pending")
var ErrInvalidOAuthResponse = errors.New("invalid Real-Debrid OAuth response")

type Client struct {
	baseURL          string
	oauthBaseURL     string
	token            string
	httpClient       *http.Client
	sourceClient     *http.Client
	now              func() time.Time
	tokenSource      TokenSource
	authErrorHandler func(token string, err *APIError) error
}

type ErrorResponse struct {
	Error     string `json:"error"`
	ErrorCode int    `json:"error_code,omitzero"`
}

// APIError describes an unsuccessful API response, including its HTTP status.
type APIError struct {
	StatusCode int
	Message    string
	Code       int
}

func (e *APIError) Error() string {
	if e.Code != 0 {
		return fmt.Sprintf("real-debrid error %d (%d): %s", e.StatusCode, e.Code, e.Message)
	}
	return fmt.Sprintf("real-debrid error %d: %s", e.StatusCode, e.Message)
}

func NewClient(token, baseURL, oauthBaseURL string, opts ...ClientOption) *Client {
	if baseURL == "" {
		baseURL = DefaultAPIBaseURL
	}
	if oauthBaseURL == "" {
		oauthBaseURL = DefaultOAuthBaseURL
	}
	client := &Client{
		baseURL:      strings.TrimRight(baseURL, "/"),
		oauthBaseURL: strings.TrimRight(oauthBaseURL, "/"),
		token:        token,
		now:          time.Now,
		httpClient: &http.Client{
			Timeout: 30 * time.Second,
		},
	}
	for _, opt := range opts {
		opt(client)
	}
	// Provider requests stop at the first response. Following even a same-host
	// redirect can replay a mutation or attribute another endpoint's 401 to
	// this token. Source GETs may follow redirects without a bearer or cookie jar.
	injected := client.httpClient
	client.httpClient = &http.Client{
		Timeout: injected.Timeout, Transport: injected.Transport, Jar: injected.Jar,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	client.sourceClient = &http.Client{
		Timeout: injected.Timeout, Transport: injected.Transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 || req.URL.User != nil || (req.URL.Scheme != "http" && req.URL.Scheme != "https") {
				return http.ErrUseLastResponse
			}
			req.Header.Del("Referer")
			if injected.CheckRedirect != nil {
				return injected.CheckRedirect(req, via)
			}
			return nil
		},
	}
	return client
}

func (c *Client) User(ctx context.Context) (models.User, error) {
	var out models.User
	err := c.doJSON(ctx, http.MethodGet, c.baseURL+"/user", nil, "", &out, true)
	return out, err
}

func (c *Client) ListTorrents(ctx context.Context, limit int) ([]models.Torrent, error) {
	if limit <= 0 {
		limit = 100
	}
	endpoint := fmt.Sprintf("%s/torrents?limit=%d", c.baseURL, limit)
	var raw []struct {
		ID       string   `json:"id"`
		Filename string   `json:"filename"`
		Hash     string   `json:"hash"`
		Bytes    int64    `json:"bytes"`
		Host     string   `json:"host"`
		Split    int      `json:"split"`
		Progress float64  `json:"progress"`
		Status   string   `json:"status"`
		Added    string   `json:"added"`
		Ended    string   `json:"ended"`
		Links    []string `json:"links"`
	}
	if err := c.doJSON(ctx, http.MethodGet, endpoint, nil, "", &raw, true); err != nil {
		return nil, err
	}
	out := make([]models.Torrent, 0, len(raw))
	for _, item := range raw {
		out = append(out, models.Torrent{
			ID:       item.ID,
			Filename: item.Filename,
			Hash:     item.Hash,
			Bytes:    item.Bytes,
			Host:     item.Host,
			Split:    item.Split,
			Progress: item.Progress,
			Status:   item.Status,
			Added:    parseTime(item.Added),
			Ended:    parseTime(item.Ended),
			Links:    item.Links,
		})
	}
	return out, nil
}

func (c *Client) TorrentInfo(ctx context.Context, id string) (models.TorrentInfo, error) {
	var raw struct {
		ID               string  `json:"id"`
		Filename         string  `json:"filename"`
		OriginalFilename string  `json:"original_filename"`
		Hash             string  `json:"hash"`
		Bytes            int64   `json:"bytes"`
		OriginalBytes    int64   `json:"original_bytes"`
		Host             string  `json:"host"`
		Split            int     `json:"split"`
		Progress         float64 `json:"progress"`
		Status           string  `json:"status"`
		Added            string  `json:"added"`
		Ended            string  `json:"ended"`
		Speed            int64   `json:"speed"`
		Seeders          int     `json:"seeders"`
		Links            []string
		Files            []struct {
			ID       int    `json:"id"`
			Path     string `json:"path"`
			Bytes    int64  `json:"bytes"`
			Selected int    `json:"selected"`
		} `json:"files"`
	}
	endpoint := fmt.Sprintf("%s/torrents/info/%s", c.baseURL, url.PathEscape(id))
	if err := c.doJSON(ctx, http.MethodGet, endpoint, nil, "", &raw, true); err != nil {
		return models.TorrentInfo{}, err
	}
	out := models.TorrentInfo{
		ID:               raw.ID,
		Filename:         raw.Filename,
		Hash:             raw.Hash,
		Bytes:            raw.Bytes,
		Host:             raw.Host,
		Split:            raw.Split,
		Progress:         raw.Progress,
		Status:           raw.Status,
		Added:            parseTime(raw.Added),
		Ended:            parseTime(raw.Ended),
		Links:            raw.Links,
		OriginalFilename: raw.OriginalFilename,
		OriginalBytes:    raw.OriginalBytes,
		Seeders:          raw.Seeders,
		Speed:            raw.Speed,
	}
	for _, file := range raw.Files {
		out.Files = append(out.Files, models.TorrentFile{
			ID:       file.ID,
			Path:     file.Path,
			Bytes:    file.Bytes,
			Selected: file.Selected == 1,
		})
	}
	return out, nil
}

func (c *Client) AddMagnet(ctx context.Context, magnet string) (models.AddTorrentResult, error) {
	values := url.Values{}
	values.Set("magnet", magnet)
	var out models.AddTorrentResult
	resp, err := c.do(ctx, http.MethodPost, c.baseURL+"/torrents/addMagnet", strings.NewReader(values.Encode()), "application/x-www-form-urlencoded", true)
	if err != nil {
		return out, err
	}
	defer func() { _ = resp.Body.Close() }()
	if err := c.decodeResponse(resp, &out, http.StatusCreated); err != nil {
		return out, err
	}
	return out, nil
}

func (c *Client) AddTorrentFile(ctx context.Context, filename string, data []byte) (models.AddTorrentResult, error) {
	var out models.AddTorrentResult
	if len(data) > maxTorrentBytes {
		return out, fmt.Errorf("torrent exceeds %d bytes", maxTorrentBytes)
	}
	req, err := c.newRequest(ctx, http.MethodPut, c.baseURL+"/torrents/addTorrent", bytes.NewReader(data), true)
	if err != nil {
		return out, err
	}
	contentType := "application/x-bittorrent"
	if extType := mime.TypeByExtension(filepath.Ext(filename)); extType != "" {
		contentType = extType
	}
	req.Header.Set("Content-Type", contentType)
	resp, err := c.sendAuthenticated(req)
	if err != nil {
		return out, err
	}
	defer func() { _ = resp.Body.Close() }()
	if err := c.decodeResponse(resp, &out, http.StatusCreated); err != nil {
		return out, err
	}
	return out, nil
}

func (c *Client) AddTorrentPath(ctx context.Context, path string) (models.AddTorrentResult, error) {
	if c.tokenSource != nil {
		if _, err := c.tokenSource(ctx); err != nil {
			return models.AddTorrentResult{}, err
		}
	}
	file, err := os.Open(path)
	if err != nil {
		return models.AddTorrentResult{}, fmt.Errorf("open torrent %s: %w", path, err)
	}
	data, err := readTorrent(file)
	_ = file.Close()
	if err != nil {
		return models.AddTorrentResult{}, fmt.Errorf("read torrent %s: %w", path, err)
	}
	return c.AddTorrentFile(ctx, filepath.Base(path), data)
}

func (c *Client) AddTorrentURL(ctx context.Context, torrentURL string) (models.AddTorrentResult, error) {
	if c.tokenSource != nil {
		if _, err := c.tokenSource(ctx); err != nil {
			return models.AddTorrentResult{}, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, torrentURL, nil)
	if err != nil {
		return models.AddTorrentResult{}, err
	}
	if req.URL.User != nil || (req.URL.Scheme != "http" && req.URL.Scheme != "https") {
		return models.AddTorrentResult{}, errors.New("torrent source requires an anonymous HTTP(S) URL")
	}
	resp, err := c.sourceClient.Do(req)
	if err != nil {
		return models.AddTorrentResult{}, fmt.Errorf("fetch torrent url: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return models.AddTorrentResult{}, fmt.Errorf("fetch torrent url: source returned HTTP %d", resp.StatusCode)
	}
	data, err := readTorrent(resp.Body)
	if err != nil {
		return models.AddTorrentResult{}, fmt.Errorf("read torrent url: %w", err)
	}
	return c.AddTorrentFile(ctx, torrentURL, data)
}

func readTorrent(r io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxTorrentBytes+1))
	if len(data) > maxTorrentBytes {
		return nil, fmt.Errorf("torrent exceeds %d bytes", maxTorrentBytes)
	}
	return data, err
}

func (c *Client) SelectFiles(ctx context.Context, torrentID string, fileIDs []int) error {
	values := url.Values{}
	if len(fileIDs) == 0 {
		values.Set("files", "all")
	} else {
		parts := make([]string, 0, len(fileIDs))
		for _, id := range fileIDs {
			parts = append(parts, strconv.Itoa(id))
		}
		values.Set("files", strings.Join(parts, ","))
	}
	endpoint := fmt.Sprintf("%s/torrents/selectFiles/%s", c.baseURL, url.PathEscape(torrentID))
	resp, err := c.do(ctx, http.MethodPost, endpoint, strings.NewReader(values.Encode()), "application/x-www-form-urlencoded", true)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	return c.expectStatus(resp, http.StatusNoContent, http.StatusAccepted)
}

func (c *Client) DeleteTorrent(ctx context.Context, torrentID string) error {
	endpoint := fmt.Sprintf("%s/torrents/delete/%s", c.baseURL, url.PathEscape(torrentID))
	resp, err := c.do(ctx, http.MethodDelete, endpoint, nil, "", true)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	return c.expectStatus(resp, http.StatusNoContent)
}

func (c *Client) UnrestrictLink(ctx context.Context, link string) (models.UnrestrictedLink, error) {
	values := url.Values{}
	values.Set("link", link)
	var out models.UnrestrictedLink
	err := c.doJSON(ctx, http.MethodPost, c.baseURL+"/unrestrict/link", strings.NewReader(values.Encode()), "application/x-www-form-urlencoded", &out, true)
	return out, err
}

func (c *Client) StartDeviceAuth(ctx context.Context, clientID string) (models.DeviceCode, error) {
	if clientID == "" {
		clientID = OpenSourceClientID
	}
	endpoint := fmt.Sprintf("%s/device/code?client_id=%s&new_credentials=yes", c.oauthBaseURL, url.QueryEscape(clientID))
	var out models.DeviceCode
	if err := c.doJSON(ctx, http.MethodGet, endpoint, nil, "", &out, false); err != nil {
		return models.DeviceCode{}, err
	}
	// The device grant may omit interval; RFC 8628 §3.2 defaults it to five seconds.
	out.Interval = cmp.Or(out.Interval, 5)
	if strings.TrimSpace(out.DeviceCode) == "" || strings.TrimSpace(out.UserCode) == "" ||
		strings.TrimSpace(out.VerificationURL) == "" || !validSeconds(out.ExpiresIn) || !validSeconds(out.Interval) {
		return models.DeviceCode{}, fmt.Errorf("%w: incomplete device authorization", ErrInvalidOAuthResponse)
	}
	out.RequestedAt = c.now()
	return out, nil
}

func (c *Client) PollDeviceCredentials(ctx context.Context, clientID, deviceCode string) (string, string, error) {
	endpoint := fmt.Sprintf("%s/device/credentials?client_id=%s&code=%s", c.oauthBaseURL, url.QueryEscape(clientID), url.QueryEscape(deviceCode))
	resp, err := c.do(ctx, http.MethodGet, endpoint, nil, "", false)
	if err != nil {
		return "", "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		apiErr, body := readProviderError(resp)
		if deviceAuthorizationPending(apiErr, body) {
			return "", "", ErrAuthorizationPending
		}
		return "", "", apiErr
	}
	var raw struct {
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret"`
	}
	if err := decodeOAuthJSON(resp.Body, &raw); err != nil {
		return "", "", err
	}
	if strings.TrimSpace(raw.ClientID) == "" || strings.TrimSpace(raw.ClientSecret) == "" {
		return "", "", fmt.Errorf("%w: missing user-bound client credentials", ErrInvalidOAuthResponse)
	}
	return raw.ClientID, raw.ClientSecret, nil
}

// Real-Debrid's "Workflow for opensource apps" documents an error while
// waiting, but does not specify its body. Keep the legacy bare denied and
// not-found replies for this polling endpoint; an explicit refusal, expiry,
// rate limit, or non-JSON response does not ask the caller to keep polling.
func deviceAuthorizationPending(apiErr *APIError, body []byte) bool {
	status := apiErr.StatusCode
	if body == nil || (status != http.StatusBadRequest && status != http.StatusForbidden && status != http.StatusNotFound) {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(apiErr.Message)) {
	case "authorization_pending", "authorization pending", "pending":
		return true
	case "access_denied", "access denied", "permission_denied", "permission denied":
		// A generic denial can mean the user has not authorized this flow yet.
		// Only recognize explicit pending descriptions, not arbitrary text that
		// mentions "pending" while reporting a refusal, expiry, or throttle.
		var detail struct {
			Description string `json:"error_description"`
		}
		if json.Unmarshal(body, &detail) != nil {
			return false
		}
		switch strings.ToLower(strings.TrimRight(strings.TrimSpace(detail.Description), ".!")) {
		case "":
			return apiErr.Code == 0
		case "authorization_pending", "authorization pending", "authorization still pending",
			"authorization is pending", "authorization is still pending":
			return true
		}
		return false
	case "user_denied", "user denied", "authorization_declined", "authorization declined",
		"expired_token", "expired token", "invalid_grant", "invalid grant", "slow_down", "slow down":
		return false
	}
	return status == http.StatusNotFound
}

func (c *Client) ExchangeDeviceToken(ctx context.Context, clientID, clientSecret, code string) (models.DeviceCredentials, error) {
	return c.tokenRequest(ctx, clientID, clientSecret, code)
}

func (c *Client) RefreshToken(ctx context.Context, clientID, clientSecret, refreshToken string) (models.DeviceCredentials, error) {
	return c.tokenRequest(ctx, clientID, clientSecret, refreshToken)
}

func (c *Client) tokenRequest(ctx context.Context, clientID, clientSecret, code string) (models.DeviceCredentials, error) {
	values := url.Values{}
	values.Set("client_id", clientID)
	values.Set("client_secret", clientSecret)
	values.Set("code", code)
	values.Set("grant_type", deviceGrantType)
	var raw struct {
		AccessToken  string `json:"access_token"`
		ExpiresIn    int    `json:"expires_in"`
		TokenType    string `json:"token_type"`
		RefreshToken string `json:"refresh_token"`
	}
	if err := c.doJSON(ctx, http.MethodPost, c.oauthBaseURL+"/token", strings.NewReader(values.Encode()), "application/x-www-form-urlencoded", &raw, false); err != nil {
		return models.DeviceCredentials{}, err
	}
	// Some compatible responses omit token_type. A supplied type must be one
	// we can actually send, and a rotation must remain refreshable.
	if !validBearer(raw.AccessToken) || strings.TrimSpace(raw.RefreshToken) == "" ||
		!validSeconds(raw.ExpiresIn) || (raw.TokenType != "" && !strings.EqualFold(raw.TokenType, "Bearer")) {
		return models.DeviceCredentials{}, fmt.Errorf("%w: invalid token fields", ErrInvalidOAuthResponse)
	}
	now := c.now()
	return models.DeviceCredentials{
		ClientID:     clientID,
		ClientSecret: clientSecret,
		AccessToken:  raw.AccessToken,
		RefreshToken: raw.RefreshToken,
		TokenType:    raw.TokenType,
		ExpiresAt:    now.Add(time.Duration(raw.ExpiresIn) * time.Second),
		CreatedAt:    now,
	}, nil
}

func validSeconds(n int) bool {
	return n > 0 && int64(n) <= math.MaxInt64/int64(time.Second)
}

func validBearer(token string) bool {
	// RFC 6750 b64token: one or more alphabet characters followed by
	// optional padding. The credential is not necessarily base64 data.
	text := strings.TrimRight(token, "=")
	if text == "" {
		return false
	}
	for i := range len(text) {
		b := text[i]
		switch {
		case 'A' <= b && b <= 'Z', 'a' <= b && b <= 'z', '0' <= b && b <= '9':
		case b == '-' || b == '.' || b == '_' || b == '~' || b == '+' || b == '/':
		default:
			return false
		}
	}
	return true
}

func decodeOAuthJSON(r io.Reader, target any) error {
	body, err := io.ReadAll(io.LimitReader(r, maxOAuthBytes+1))
	if err != nil {
		return fmt.Errorf("read OAuth response: %w", err)
	}
	if len(body) > maxOAuthBytes {
		return fmt.Errorf("%w: exceeds %d bytes", ErrInvalidOAuthResponse, maxOAuthBytes)
	}
	if err := json.Unmarshal(body, target); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidOAuthResponse, err)
	}
	return nil
}

func (c *Client) doJSON(ctx context.Context, method, endpoint string, body io.Reader, contentType string, target any, authenticated bool) error {
	resp, err := c.do(ctx, method, endpoint, body, contentType, authenticated)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if !authenticated && resp.StatusCode == http.StatusOK {
		return decodeOAuthJSON(resp.Body, target)
	}
	return c.decodeResponse(resp, target, http.StatusOK)
}

func (c *Client) do(ctx context.Context, method, endpoint string, body io.Reader, contentType string, authenticated bool) (*http.Response, error) {
	req, err := c.newRequest(ctx, method, endpoint, body, authenticated)
	if err != nil {
		return nil, err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if authenticated {
		return c.sendAuthenticated(req)
	}
	return c.httpClient.Do(req)
}

func (c *Client) newRequest(ctx context.Context, method, endpoint string, body io.Reader, authenticated bool) (*http.Request, error) {
	var token string
	if authenticated {
		token = c.token
		if c.tokenSource != nil {
			var err error
			token, err = c.tokenSource(ctx)
			if err != nil {
				return nil, err
			}
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "rdtui/"+version.Current())
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return req, nil
}

func (c *Client) sendAuthenticated(req *http.Request) (*http.Response, error) {
	// Capture before sending: a late rejection must not invalidate a newer token.
	token := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized && c.authErrorHandler != nil {
		defer func() { _ = resp.Body.Close() }()
		apiErr := readAPIError(resp)
		return nil, errors.Join(apiErr, c.authErrorHandler(token, apiErr))
	}
	return resp, nil
}

func (c *Client) decodeResponse(resp *http.Response, target any, okStatuses ...int) error {
	if err := c.expectStatus(resp, okStatuses...); err != nil {
		return err
	}
	if target == nil || resp.StatusCode == http.StatusNoContent {
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(target); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	return nil
}

func (c *Client) expectStatus(resp *http.Response, okStatuses ...int) error {
	for _, status := range okStatuses {
		if resp.StatusCode == status {
			return nil
		}
	}
	return readAPIError(resp)
}

func readAPIError(resp *http.Response) *APIError {
	apiErr, _ := readProviderError(resp)
	return apiErr
}

// readProviderError returns the body for further inspection only when it is
// a valid provider error object. REST callers ignore OAuth-only fields.
func readProviderError(resp *http.Response) (*APIError, []byte) {
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxErrorBytes+1))
	if err != nil {
		return &APIError{StatusCode: resp.StatusCode, Message: "failed to read error body"}, nil
	}
	if len(body) > maxErrorBytes {
		return &APIError{StatusCode: resp.StatusCode, Message: "error body exceeds limit"}, nil
	}
	var apiErr *ErrorResponse
	if json.Unmarshal(body, &apiErr) == nil && apiErr != nil {
		if apiErr.Error != "" {
			return &APIError{StatusCode: resp.StatusCode, Message: apiErr.Error, Code: apiErr.ErrorCode}, body
		}
		return &APIError{StatusCode: resp.StatusCode, Message: strings.TrimSpace(string(body)), Code: apiErr.ErrorCode}, body
	}
	return &APIError{StatusCode: resp.StatusCode, Message: strings.TrimSpace(string(body))}, nil
}

// Torrent dates historically display the first 19 characters as local wall
// time, ignoring fractions, offsets (including Z), and even malformed suffixes.
// An invalid date prefix produces the zero time.
func parseTime(value string) time.Time {
	if value == "" {
		return time.Time{}
	}
	if len(value) >= len("2006-01-02T15:04:05") {
		for _, layout := range []string{"2006-01-02T15:04:05", "2006-01-02 15:04:05"} {
			t, err := time.ParseInLocation(layout, value[:len(layout)], time.Local)
			if err == nil {
				return t
			}
		}
	}
	return time.Time{}
}
