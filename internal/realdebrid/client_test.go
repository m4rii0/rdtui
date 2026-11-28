package realdebrid

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m4rii0/rdtui/internal/version"
	"github.com/m4rii0/rdtui/pkg/models"
)

func TestClientUserSuccess(t *testing.T) {
	setTestVersion(t, "1.2.3")

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer token-123" {
			t.Fatalf("unexpected auth header: %q", got)
		}
		if got := r.Header.Get("User-Agent"); got != "rdtui/1.2.3" {
			t.Fatalf("unexpected user-agent header: %q", got)
		}
		if r.URL.Path != "/user" {
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
		_, _ = io.WriteString(w, `{"id":42,"username":"alice","email":"a@example.com","points":5,"locale":"en","avatar":"","type":"premium","premium":10,"expiration":"2030-01-01T00:00:00Z"}`)
	}))
	defer server.Close()

	client := NewClient("token-123", server.URL, server.URL)
	user, err := client.User(t.Context())
	if err != nil {
		t.Fatalf("User() error = %v", err)
	}
	if user.Username != "alice" {
		t.Fatalf("username = %q, want alice", user.Username)
	}
}

func TestProviderTimeUsesLocalWallClockPrefix(t *testing.T) {
	loc := time.FixedZone("TEST", 2*60*60)
	original := time.Local
	time.Local = loc
	t.Cleanup(func() { time.Local = original })

	for _, tc := range []struct {
		input string
		valid bool
	}{
		{"2026-05-05T21:23:00", true}, {"2026-05-05T21:23:00Z", true},
		{"2026-05-05T21:23:00-07:00", true}, {"2026-05-05 21:23:00.123+03:00", true},
		{"2026-05-05T21:23:00invalid-suffix", true},
		{"", false}, {"2026-05-05", false}, {"2026-02-30T21:23:00Z", false},
	} {
		client := NewClient("token", "", "", WithHTTPClient(&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			body := `[{"id":"torrent","added":` + strconv.Quote(tc.input) + `}]`
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
		})}))
		list, err := client.ListTorrents(t.Context(), 1)
		if err != nil || len(list) != 1 {
			t.Fatalf("list for timestamp %q: %+v, %v", tc.input, list, err)
		}
		var want time.Time
		if tc.valid {
			want = time.Date(2026, 5, 5, 21, 23, 0, 0, loc)
		}
		if got := list[0].Added; got != want {
			t.Errorf("timestamp %q displayed as %v, want %v", tc.input, got, want)
		}
	}
}

func TestClientListTorrentsParsesIntegerProgressResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/torrents" {
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
		_, _ = io.WriteString(w, `[{"id":"abc","filename":"Example","hash":"h","bytes":123,"host":"rd","split":50,"progress":100,"status":"downloaded","added":"2030-01-01T00:00:00Z","links":["https://example/link"]}]`)
	}))
	defer server.Close()

	client := NewClient("token-123", server.URL, server.URL)
	torrents, err := client.ListTorrents(t.Context(), 10)
	if err != nil {
		t.Fatalf("ListTorrents() error = %v", err)
	}
	if len(torrents) != 1 {
		t.Fatalf("len(torrents) = %d, want 1", len(torrents))
	}
	if torrents[0].Filename != "Example" || torrents[0].Progress != 100 {
		t.Fatalf("unexpected torrent: %+v", torrents[0])
	}
}

func TestClientListTorrentsParsesFloatProgressResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/torrents" {
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
		_, _ = io.WriteString(w, `[{"id":"abc","filename":"Example","hash":"h","bytes":123,"host":"rd","split":50,"progress":99.67,"status":"downloading","added":"2030-01-01T00:00:00Z","links":[]}]`)
	}))
	defer server.Close()

	client := NewClient("token-123", server.URL, server.URL)
	torrents, err := client.ListTorrents(t.Context(), 10)
	if err != nil {
		t.Fatalf("ListTorrents() error = %v", err)
	}
	if len(torrents) != 1 {
		t.Fatalf("len(torrents) = %d, want 1", len(torrents))
	}
	if math.Abs(torrents[0].Progress-99.67) > 0.0001 {
		t.Fatalf("progress = %v, want 99.67", torrents[0].Progress)
	}
}

func TestClientTorrentInfoParsesFloatProgressResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/torrents/info/abc" {
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
		_, _ = io.WriteString(w, `{"id":"abc","filename":"Example","original_filename":"Original","hash":"h","bytes":123,"original_bytes":456,"host":"rd","split":50,"progress":99.97,"status":"downloading","added":"2030-01-01T00:00:00Z","ended":"2030-01-02T00:00:00Z","seeders":3,"speed":1024,"files":[{"id":1,"path":"movie.mkv","bytes":123,"selected":1}],"links":["https://example.com/link"]}`)
	}))
	defer server.Close()

	client := NewClient("token-123", server.URL, server.URL)
	info, err := client.TorrentInfo(t.Context(), "abc")
	if err != nil {
		t.Fatalf("TorrentInfo() error = %v", err)
	}
	if math.Abs(info.Progress-99.97) > 0.0001 {
		t.Fatalf("progress = %v, want 99.97", info.Progress)
	}
	want := models.TorrentInfo{
		ID:               "abc",
		Filename:         "Example",
		Hash:             "h",
		Bytes:            123,
		Host:             "rd",
		Split:            50,
		Progress:         99.97,
		Status:           "downloading",
		Added:            time.Date(2030, 1, 1, 0, 0, 0, 0, time.Local),
		Ended:            time.Date(2030, 1, 2, 0, 0, 0, 0, time.Local),
		Links:            []string{"https://example.com/link"},
		OriginalFilename: "Original",
		OriginalBytes:    456,
		Seeders:          3,
		Speed:            1024,
		Files:            []models.TorrentFile{{ID: 1, Path: "movie.mkv", Bytes: 123, Selected: true}},
	}
	if !reflect.DeepEqual(info, want) {
		t.Errorf("TorrentInfo() = %+v, want %+v", info, want)
	}
}

func TestClientAddMagnetAcceptsCreatedResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/torrents/addMagnet" {
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
		if r.Method != http.MethodPost {
			t.Fatalf("method = %s, want POST", r.Method)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer token-123" {
			t.Fatalf("unexpected auth header: %q", got)
		}
		if got := r.Header.Get("Content-Type"); !strings.Contains(got, "application/x-www-form-urlencoded") {
			t.Fatalf("content-type = %q", got)
		}
		body, _ := io.ReadAll(r.Body)
		if got := string(body); got != "magnet=magnet%3A%3Fxt%3Durn%3Abtih%3Aabc%26tr%3Dudp%3A%2F%2Ftracker.example%2Fannounce" {
			t.Fatalf("body = %q", got)
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"id":"D6YQSTIYHWEJC","uri":"https://api.real-debrid.com/rest/1.0/torrents/info/D6YQSTIYHWEJC"}`)
	}))
	defer server.Close()

	client := NewClient("token-123", server.URL, server.URL)
	result, err := client.AddMagnet(t.Context(), "magnet:?xt=urn:btih:abc&tr=udp://tracker.example/announce")
	if err != nil {
		t.Fatalf("AddMagnet() error = %v", err)
	}
	if result.ID != "D6YQSTIYHWEJC" {
		t.Fatalf("id = %q, want D6YQSTIYHWEJC", result.ID)
	}
}

func TestClientAddTorrentFileSetsUserAgent(t *testing.T) {
	setTestVersion(t, "1.2.3")

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/torrents/addTorrent" {
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
		if r.Method != http.MethodPut {
			t.Fatalf("method = %s, want PUT", r.Method)
		}
		if got := r.Header.Get("User-Agent"); got != "rdtui/1.2.3" {
			t.Fatalf("unexpected user-agent header: %q", got)
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"id":"D6YQSTIYHWEJC","uri":"https://api.real-debrid.com/rest/1.0/torrents/info/D6YQSTIYHWEJC"}`)
	}))
	defer server.Close()

	client := NewClient("token-123", server.URL, server.URL)
	result, err := client.AddTorrentFile(t.Context(), "example.torrent", []byte("torrent data"))
	if err != nil {
		t.Fatalf("AddTorrentFile() error = %v", err)
	}
	if result.ID != "D6YQSTIYHWEJC" {
		t.Fatalf("id = %q, want D6YQSTIYHWEJC", result.ID)
	}
}

func TestClientUnrestrictLinkUsesFormData(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/unrestrict/link" {
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
		if got := r.Header.Get("Content-Type"); !strings.Contains(got, "application/x-www-form-urlencoded") {
			t.Fatalf("content-type = %q", got)
		}
		body, _ := io.ReadAll(r.Body)
		if got := string(body); got != "link=https%3A%2F%2Fexample.com%2Ffile" {
			t.Fatalf("body = %q", got)
		}
		_, _ = io.WriteString(w, `{"id":"1","filename":"video.mkv","link":"https://example.com/file","download":"https://cdn.example.com/video.mkv"}`)
	}))
	defer server.Close()

	client := NewClient("token-123", server.URL, server.URL)
	link, err := client.UnrestrictLink(t.Context(), "https://example.com/file")
	if err != nil {
		t.Fatalf("UnrestrictLink() error = %v", err)
	}
	if link.Download != "https://cdn.example.com/video.mkv" {
		t.Fatalf("download url = %q", link.Download)
	}
}

func TestClientReturnsAPIErrorOnUnauthorized(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":"Bad token"}`)
	}))
	defer server.Close()

	client := NewClient("bad-token", server.URL, server.URL)
	_, err := client.User(t.Context())
	if err == nil {
		t.Fatal("User() error = nil, want error")
	}
	if !strings.Contains(err.Error(), "Bad token") {
		t.Fatalf("error = %v, want API message", err)
	}
}

func TestClientReturnsAPIErrorOnRateLimit(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"error":"Too many requests"}`)
	}))
	defer server.Close()

	client := NewClient("token-123", server.URL, server.URL)
	_, err := client.UnrestrictLink(t.Context(), "https://example.com/file")
	if err == nil {
		t.Fatal("UnrestrictLink() error = nil, want error")
	}
	if !strings.Contains(err.Error(), "Too many requests") {
		t.Fatalf("error = %v, want API message", err)
	}
}

func TestErrorResponseJSONOmitsZeroCode(t *testing.T) {
	for _, tt := range []struct {
		code int
		want string
	}{
		{0, `{"error":"failure"}`},
		{42, `{"error":"failure","error_code":42}`},
	} {
		response := ErrorResponse{Error: "failure", ErrorCode: tt.code}
		data, err := json.Marshal(response)
		if err != nil {
			t.Fatalf("Marshal() error = %v", err)
		}
		if string(data) != tt.want {
			t.Errorf("Marshal(%+v) = %s, want %s", response, data, tt.want)
		}
	}
}

func TestTokenSourceUsedForEveryAuthenticatedRequest(t *testing.T) {
	authorizations := make(chan string, 3)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case authorizations <- r.Header.Get("Authorization"):
		default:
			t.Error("unexpected extra request")
		}
		if r.Method == http.MethodPut {
			w.WriteHeader(http.StatusCreated)
		}
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(server.Close)
	sourceCalls := 0
	client := NewClient("stale-token", server.URL, server.URL,
		WithHTTPClient(server.Client()),
		WithTokenSource(func(ctx context.Context) (string, error) {
			if ctx != t.Context() {
				t.Error("token source did not receive request context")
			}
			sourceCalls++
			return "refreshed-token-" + strconv.Itoa(sourceCalls), nil
		}))
	for range 2 {
		if _, err := client.User(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := client.AddTorrentFile(t.Context(), "example.torrent", []byte("torrent data")); err != nil {
		t.Fatal(err)
	}
	if len(authorizations) != 3 {
		t.Fatalf("requests = %d, want 3", len(authorizations))
	}
	for _, want := range []string{"Bearer refreshed-token-1", "Bearer refreshed-token-2", "Bearer refreshed-token-3"} {
		if got := <-authorizations; got != want {
			t.Errorf("Authorization = %q, want %q", got, want)
		}
	}
	if sourceCalls != 3 {
		t.Fatalf("token source calls = %d, want 3", sourceCalls)
	}
}

func TestTokenSourceCancellationStopsRequest(t *testing.T) {
	for _, sourceErr := range []error{context.Canceled, errors.New("credentials unavailable")} {
		t.Run(sourceErr.Error(), func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			t.Cleanup(cancel)
			requests := 0
			client := NewClient("fallback-must-not-be-used", "", "",
				WithHTTPClient(&http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					requests++
					return nil, errors.New("unexpected request")
				})}),
				WithTokenSource(func(sourceCtx context.Context) (string, error) {
					if sourceCtx != ctx {
						t.Error("token source did not receive request context")
					}
					if errors.Is(sourceErr, context.Canceled) {
						cancel()
						<-sourceCtx.Done()
						return "", sourceCtx.Err()
					}
					return "", sourceErr
				}))
			_, err := client.User(ctx)
			if !errors.Is(err, sourceErr) || requests != 0 {
				t.Fatalf("User() error = %v, requests = %d", err, requests)
			}
		})
	}
}

func TestOAuthClientDoesNotInvokeTokenSource(t *testing.T) {
	sourceCalls, handlerCalls, requests := 0, 0, 0
	client := NewClient("must-not-leak", "", "",
		WithTokenSource(func(context.Context) (string, error) {
			sourceCalls++
			return "", errors.New("recursive token lookup")
		}),
		WithAuthErrorHandler(func(string, *APIError) error { handlerCalls++; return nil }),
		WithHTTPClient(&http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			requests++
			if got := r.Header.Get("Authorization"); got != "" {
				t.Errorf("OAuth Authorization = %q", got)
			}
			return &http.Response{StatusCode: http.StatusUnauthorized, Body: io.NopCloser(strings.NewReader(`{"error":"Bad token","error_code":8}`))}, nil
		})}))
	_, _ = client.StartDeviceAuth(t.Context(), "")
	_, _, _ = client.PollDeviceCredentials(t.Context(), "client", "device")
	_, _ = client.ExchangeDeviceToken(t.Context(), "client", "secret", "device")
	_, _ = client.RefreshToken(t.Context(), "client", "secret", "refresh")
	if sourceCalls != 0 || handlerCalls != 0 || requests != 4 {
		t.Fatalf("source calls = %d, handler calls = %d, requests = %d", sourceCalls, handlerCalls, requests)
	}
}

func TestAPIErrorPreservesStatusAndCode(t *testing.T) {
	for _, tt := range []struct {
		name, body, message, wantError string
		status, code                   int
	}{
		{"unauthorized", `{"error":"Bad token","error_code":8}`, "Bad token", "real-debrid error 401 (8): Bad token", 401, 8},
		{"code only", `{"error_code":9}`, `{"error_code":9}`, `real-debrid error 403 (9): {"error_code":9}`, 403, 9},
		{"rate limit", `{"error":"Too many requests","error_code":5}`, "Too many requests", "real-debrid error 429 (5): Too many requests", 429, 5},
		{"rate limit with OAuth-only field", `{"error":"Too many requests","error_code":5,"error_description":{"retry":true}}`, "Too many requests", "real-debrid error 429 (5): Too many requests", 429, 5},
		{"plain text", " upstream failure\n", "upstream failure", "real-debrid error 502: upstream failure", 502, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client := NewClient("token", "", "", WithHTTPClient(&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: tt.status, Body: io.NopCloser(strings.NewReader(tt.body))}, nil
			})}))
			_, err := client.User(t.Context())
			apiErr, ok := errors.AsType[*APIError](err)
			if !ok || apiErr.StatusCode != tt.status || apiErr.Code != tt.code || apiErr.Message != tt.message || err.Error() != tt.wantError {
				t.Fatalf("User() error = %#v, want %s", err, tt.wantError)
			}
		})
	}
}

func TestAuthErrorHandlerReceivesSentToken(t *testing.T) {
	for _, handlerErr := range []error{nil, errors.New("authentication required")} {
		t.Run(strconv.FormatBool(handlerErr != nil), func(t *testing.T) {
			token := "sent-token"
			var gotToken string
			var gotAPIError *APIError
			handlerCalls := 0
			client := NewClient("static-token", "", "",
				WithTokenSource(func(context.Context) (string, error) { return token, nil }),
				WithHTTPClient(&http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					if got := r.Header.Get("Authorization"); got != "Bearer sent-token" {
						t.Errorf("Authorization = %q", got)
					}
					token = "newer-token"
					return &http.Response{StatusCode: http.StatusUnauthorized, Body: io.NopCloser(strings.NewReader(`{"error":"Bad token","error_code":8}`))}, nil
				})}),
				WithAuthErrorHandler(func(sent string, apiErr *APIError) error {
					handlerCalls++
					gotToken, gotAPIError = sent, apiErr
					return handlerErr
				}))
			_, err := client.User(t.Context())
			apiErr, ok := errors.AsType[*APIError](err)
			if !ok || apiErr != gotAPIError || apiErr.StatusCode != 401 || apiErr.Code != 8 || gotToken != "sent-token" || handlerCalls != 1 {
				t.Fatalf("error = %v, handler token = %q, calls = %d", err, gotToken, handlerCalls)
			}
			if handlerErr != nil && !errors.Is(err, handlerErr) {
				t.Fatalf("handler error not preserved: %v", err)
			}
		})
	}
}

func TestMutationNotAutomaticallyReplayed(t *testing.T) {
	transportErr := errors.New("connection lost after sending mutation")
	for _, tt := range []struct {
		name             string
		status           int
		transportErr     error
		wantHandlerCalls int
	}{
		{"rejection", 401, nil, 1},
		{"rate limit", 429, nil, 0},
		{"permission denied", 403, nil, 0},
		{"transport failure", 0, transportErr, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			mutationCalls, handlerCalls := 0, 0
			client := NewClient("sent-token", "", "",
				WithHTTPClient(&http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					mutationCalls++
					if r.Method != http.MethodPost || r.URL.Path != "/rest/1.0/torrents/addMagnet" {
						t.Errorf("unexpected mutation: %s %s", r.Method, r.URL.Path)
					}
					if tt.transportErr != nil {
						return nil, tt.transportErr
					}
					return &http.Response{StatusCode: tt.status, Body: io.NopCloser(strings.NewReader(`{"error":"rejected"}`))}, nil
				})}),
				WithAuthErrorHandler(func(string, *APIError) error { handlerCalls++; return nil }))
			_, err := client.AddMagnet(t.Context(), "magnet:?xt=urn:btih:abc")
			if err == nil || mutationCalls != 1 || handlerCalls != tt.wantHandlerCalls {
				t.Fatalf("error = %v, mutation calls = %d, handler calls = %d", err, mutationCalls, handlerCalls)
			}
			if tt.transportErr != nil && !errors.Is(err, tt.transportErr) {
				t.Fatalf("transport error not preserved: %v", err)
			}
		})
	}
}

func TestDevicePollResponses(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
		pending    bool
		code       int
	}{
		{"pending", `{"error":"authorization_pending"}`, 400, true, 0},
		{"legacy denied", `{"error":"access_denied"}`, 403, true, 0},
		{"denied but explicitly pending", `{"error":"access_denied","error_description":"Authorization is still pending"}`, 403, true, 0},
		{"pending description with formatting and a generic code", `{"error":"access_denied","error_description":" Authorization Pending. ","error_code":9}`, 403, true, 9},
		{"not yet available", `{"error":"not_found"}`, 404, true, 0},
		{"legacy JSON 404", `{}`, 404, true, 0},
		{"user refusal", `{"error":"access_denied","error_description":"The user denied access."}`, 403, false, 0},
		{"refusal mentioning pending", `{"error":"access_denied","error_description":"The user refused the pending authorization."}`, 403, false, 0},
		{"invalid description keeps API code", `{"error":"access_denied","error_code":9,"error_description":{}}`, 403, false, 9},
		{"permission denied", `{"error":"permission_denied","error_code":9}`, 403, false, 9},
		{"expired", `{"error":"expired_token","error_description":"Authorization is still pending"}`, 404, false, 0},
		{"slow down", `{"error":"slow down","error_description":"Authorization is still pending"}`, 404, false, 0},
		{"rate limited", `{"error":"slow_down","error_code":5}`, 429, false, 5},
		{"rate limit status wins", `{"error":"access_denied","error_description":"Authorization is still pending","error_code":5}`, 429, false, 5},
		{"gateway", `authorization_pending`, 404, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()
			_, _, err := NewClient("", "", server.URL).PollDeviceCredentials(t.Context(), "client", "device")
			if errors.Is(err, ErrAuthorizationPending) != tc.pending {
				t.Fatalf("poll: %v", err)
			}
			if !tc.pending {
				if detail, ok := errors.AsType[*APIError](err); !ok || detail.StatusCode != tc.status || detail.Code != tc.code {
					t.Fatalf("lost status or code: %v", err)
				}
			}
		})
	}
}

func TestInvalidOAuthResponses(t *testing.T) {
	for _, tc := range []struct{ endpoint, body string }{
		{"/device/code", `{}`},
		{"/device/credentials", `{"client_id":"id"}`},
		{"/device/credentials", `{"client_secret":"secret"}`},
		{"/token", `{"refresh_token":"refresh","expires_in":3600}`},
		{"/token", `{"access_token":"access","expires_in":3600}`},
		{"/token", `{"access_token":"access\ninvalid","refresh_token":"refresh","expires_in":3600}`},
		{"/token", `{"access_token":"abc,def","refresh_token":"refresh","expires_in":3600}`},
		{"/token", `{"access_token":"abc=def","refresh_token":"refresh","expires_in":3600}`},
		{"/token", `{"access_token":"===","refresh_token":"refresh","expires_in":3600}`},
		{"/token", `{"access_token":"access","refresh_token":"refresh","expires_in":0}`},
		{"/token", `{"access_token":"access","refresh_token":"refresh","expires_in":-1}`},
		{"/token", `{"access_token":"access","refresh_token":"refresh","expires_in":3600,"token_type":"unknown"}`},
		{"/token", `{"access_token":"access","refresh_token":"refresh","expires_in":3600} garbage`},
	} {
		t.Run(tc.endpoint+"/"+tc.body, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != tc.endpoint {
					t.Errorf("unexpected path %s", r.URL.Path)
				}
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()
			client := NewClient("", "", server.URL)
			var err error
			switch tc.endpoint {
			case "/token":
				_, err = client.RefreshToken(t.Context(), "client", "secret", "refresh")
			case "/device/credentials":
				_, _, err = client.PollDeviceCredentials(t.Context(), "client", "device")
			case "/device/code":
				_, err = client.StartDeviceAuth(t.Context(), "client")
			}
			if !errors.Is(err, ErrInvalidOAuthResponse) {
				t.Fatalf("invalid success: %v", err)
			}
		})
	}
}

func TestOAuthTokenAcceptsBearerAlphabetAndTrailingPadding(t *testing.T) {
	const token = "A0z-._~+/=="
	client := NewClient("", "", "", WithHTTPClient(&http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodPost || r.URL.Path != "/oauth/v2/token" {
			t.Errorf("unexpected token request: %s %s", r.Method, r.URL.Path)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(
			`{"access_token":"` + token + `","refresh_token":"refresh","expires_in":3600,"token_type":"bearer"}`))}, nil
	})}))
	creds, err := client.ExchangeDeviceToken(t.Context(), "client", "secret", "code")
	if err != nil || creds.AccessToken != token {
		t.Fatalf("valid bearer response not accepted: %v", err)
	}
}

func TestProviderRedirectsNeverReplayOrRejectSession(t *testing.T) {
	var forwarded atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		forwarded.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer other.Close()
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	}))
	defer provider.Close()
	client := NewClient("token", provider.URL, provider.URL, WithHTTPClient(provider.Client()),
		WithAuthErrorHandler(func(string, *APIError) error { t.Error("misattributed rejection"); return nil }))
	_, userErr := client.User(t.Context())
	_, mutationErr := client.AddMagnet(t.Context(), "magnet:test")
	_, oauthErr := client.ExchangeDeviceToken(t.Context(), "client", "secret", "code")
	for _, err := range []error{userErr, mutationErr, oauthErr} {
		if detail, ok := errors.AsType[*APIError](err); !ok || detail.StatusCode != http.StatusTemporaryRedirect {
			t.Errorf("redirect result: %v", err)
		}
	}
	if count := forwarded.Load(); count != 0 {
		t.Fatalf("redirect target received %d requests", count)
	}
}

func TestAnonymousTorrentRedirectThenAuthenticatedUpload(t *testing.T) {
	var sourceReads, uploads atomic.Int32
	var refused atomic.Bool
	anonymous := func(r *http.Request) {
		if r.Method != "GET" || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Errorf("unexpected source request: %s %+v", r.Method, r.Header)
		}
		sourceReads.Add(1)
	}
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		anonymous(r)
		if refused.Load() {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, "torrent metadata")
	}))
	defer other.Close()
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/source" {
			anonymous(r)
			http.Redirect(w, r, other.URL, http.StatusFound)
			return
		}
		uploads.Add(1)
		body, _ := io.ReadAll(r.Body)
		if r.URL.Path != "/torrents/addTorrent" || string(body) != "torrent metadata" || r.Header.Get("Authorization") != "Bearer current" {
			t.Errorf("unexpected upload: %s %s %+v", r.URL.Path, body, r.Header)
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"id":"added"}`)
	}))
	defer provider.Close()
	available := false
	client := NewClient("", provider.URL, "", WithTokenSource(func(context.Context) (string, error) {
		if !available {
			return "", errors.New("no active session")
		}
		if sourceReads.Load() == 0 {
			return "previous", nil
		}
		return "current", nil
	}), WithAuthErrorHandler(func(string, *APIError) error { t.Error("source rejected session"); return nil }))
	if _, err := client.AddTorrentURL(t.Context(), provider.URL+"/source"); err == nil || sourceReads.Load() != 0 {
		t.Fatalf("source fetched before authentication: %v", err)
	}
	available = true
	added, err := client.AddTorrentURL(t.Context(), provider.URL+"/source")
	if err != nil || added.ID != "added" || uploads.Load() != 1 || sourceReads.Load() != 2 {
		t.Fatalf("redirected upload: %+v, %v", added, err)
	}
	refused.Store(true)
	_, err = client.AddTorrentURL(t.Context(), provider.URL+"/source")
	if _, ok := errors.AsType[*APIError](err); ok || err == nil || !strings.Contains(err.Error(), "source returned HTTP 401") || uploads.Load() != 1 {
		t.Fatalf("source failure: %v", err)
	}
}

func TestTorrentPathClosedBeforeUpload(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file.torrent")
	const contents = "torrent metadata"
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	client := NewClient("token", "", "", WithHTTPClient(&http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		defer func() { _ = r.Body.Close() }()
		// Unix permits renaming open files; on Linux check the actual
		// descriptors as well. On Windows the rename requires a closed handle.
		if runtime.GOOS == "linux" {
			const fdDir = "/proc/self/fd"
			fds, err := os.ReadDir(fdDir)
			if err != nil {
				t.Fatal(err)
			}
			for _, fd := range fds {
				if open, err := os.Stat(filepath.Join(fdDir, fd.Name())); err == nil && os.SameFile(info, open) {
					t.Error("source torrent was still open during upload")
				}
			}
		}
		if err := os.Rename(path, path+".moved"); err != nil {
			t.Errorf("rename source during upload: %v", err)
		}
		if body, err := io.ReadAll(r.Body); err != nil || string(body) != contents {
			t.Errorf("torrent upload body = %q, %v", body, err)
		}
		return &http.Response{StatusCode: http.StatusCreated, Body: io.NopCloser(strings.NewReader(`{"id":"added"}`))}, nil
	})}))
	if result, err := client.AddTorrentPath(t.Context(), path); err != nil || result.ID != "added" {
		t.Fatalf("torrent upload = %+v, %v", result, err)
	}
}

func TestTorrentAndProviderErrorSizeLimits(t *testing.T) {
	const torrentLimit = 16 << 20 // Published limit for local and remote metadata.
	const errorLimit = 8 << 10
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/user" {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, strings.Repeat("x", errorLimit+1))
			return
		}
		if r.URL.Path != "/source" {
			t.Error("oversized torrent reached upload")
			return
		}
		chunk := make([]byte, 1<<16)
		for range torrentLimit / len(chunk) {
			_, _ = w.Write(chunk)
		}
		_, _ = w.Write([]byte{1})
	}))
	defer server.Close()
	client := NewClient("token", server.URL, server.URL)
	path := filepath.Join(t.TempDir(), "big.torrent")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, torrentLimit+1); err != nil {
		t.Fatal(err)
	}
	_, fileErr := client.AddTorrentPath(t.Context(), path)
	_, sourceErr := client.AddTorrentURL(t.Context(), server.URL+"/source")
	for _, err := range []error{fileErr, sourceErr} {
		if err == nil || !strings.Contains(err.Error(), "exceeds") {
			t.Errorf("oversized torrent: %v", err)
		}
	}
	_, err := client.User(t.Context())
	if detail, ok := errors.AsType[*APIError](err); !ok || detail.StatusCode != http.StatusBadGateway || len(detail.Message) > errorLimit {
		t.Fatalf("oversized provider error: %v", err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func setTestVersion(t *testing.T, value string) {
	t.Helper()
	previous := version.Version
	version.Version = value
	t.Cleanup(func() {
		version.Version = previous
	})
}
func TestDeviceCodeWithoutPollingInterval(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"device_code":"d","user_code":"u","verification_url":"https://example.test/device","expires_in":90}`)
	}))
	defer server.Close()
	code, err := NewClient("", server.URL, server.URL).StartDeviceAuth(t.Context(), "")
	if err != nil || code.Interval != 5 {
		t.Fatalf("device grant without interval: %+v, %v", code, err)
	}
}
