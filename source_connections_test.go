package hookbase

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Connected sources: /api/sources/:id/connection and its sub-paths. The fixtures follow
// formatConnection and the connection handlers in api/src/routes/sources.ts.

func connectionFixture() map[string]interface{} {
	return map[string]interface{}{
		"id": "6f1c2a9e-0000-4000-8000-000000000001", "provider": "github", "environment": "live",
		"status": "active", "credentialHint": "github_pat_…a1b2", "credentialExpiresAt": "2027-01-01T00:00:00Z",
		"accountLabel": "acme/shop", "remoteId": "4815162342", "events": []string{"push", "pull_request"},
		"priorSourceSettings": map[string]interface{}{
			"provider": nil, "hadSigningSecret": true, "rejectInvalidSignatures": false,
			"dedupEnabled": nil, "dedupStrategy": nil, "dedupWindowHours": 24, "dedupCustomHeader": nil,
		},
		"githubTarget":     map[string]interface{}{"kind": "repo", "owner": "acme", "repo": "shop"},
		"reconcileEnabled": true, "running": false,
		"nextRunAt": "2026-11-27T12:15:00Z", "lastRunAt": "2026-11-27T12:00:00Z",
		"lastRun": map[string]interface{}{
			"startedAt": "2026-11-27T12:00:00Z", "finishedAt": "2026-11-27T12:00:04Z",
			"found": 3, "alreadyReceived": 1, "recovered": 1, "requested": 2, "gaveUp": 0,
			"behind": false, "stoppedReason": "caught_up",
		},
		"lastError": nil, "consecutiveFailures": 0, "recoveredTotal": 7,
		"createdAt": "2026-11-20T09:00:00Z", "updatedAt": "2026-11-27T12:00:04Z",
	}
}

func TestGetConnectionDecodes(t *testing.T) {
	srv := newRecordingServer(t, cannedResponse{body: obj("connection", connectionFixture())})
	conn, err := New("k", WithBaseURL(srv.URL)).Sources.GetConnection(context.Background(), "shop/main")
	if err != nil {
		t.Fatal(err)
	}
	if r := srv.only(t); r.Method != "GET" || r.Path != "/api/sources/shop/main/connection" {
		t.Errorf("sent %s %s", r.Method, r.Path)
	}
	if conn.Provider != SourceProviderGitHub || conn.Status != ConnectionStatusActive || conn.Environment != "live" ||
		conn.CredentialHint != "github_pat_…a1b2" || !conn.ReconcileEnabled || conn.Running || conn.RecoveredTotal != 7 {
		t.Errorf("connection = %+v", conn)
	}
	if conn.AccountLabel == nil || *conn.AccountLabel != "acme/shop" || conn.RemoteID == nil || conn.CredentialExpiresAt == nil {
		t.Errorf("nullable fields did not decode: %+v", conn)
	}
	if !equalStrings(conn.Events, []string{"push", "pull_request"}) {
		t.Errorf("Events = %v", conn.Events)
	}
	if g := conn.GitHubTarget; g == nil || g.Kind != "repo" || g.Owner != "acme" || g.Repo != "shop" {
		t.Errorf("GitHubTarget = %+v", g)
	}
	if p := conn.PriorSourceSettings; p == nil || !p.HadSigningSecret || p.Provider != nil ||
		p.RejectInvalidSignatures == nil || *p.RejectInvalidSignatures || p.DedupWindowHours == nil || *p.DedupWindowHours != 24 {
		t.Errorf("PriorSourceSettings = %+v", p)
	}
	if run := conn.LastRun; run == nil || run.Found != 3 || run.AlreadyReceived != 1 || run.Requested != 2 ||
		run.StoppedReason != "caught_up" || run.DroppedBefore != nil {
		t.Errorf("LastRun = %+v", run)
	}
	if conn.LastError != nil {
		t.Errorf("LastError = %v, want nil", conn.LastError)
	}
}

func TestGetConnectionNotConnectedIsNil(t *testing.T) {
	srv := newRecordingServer(t, cannedResponse{body: `{"connection":null}`})
	conn, err := New("k", WithBaseURL(srv.URL)).Sources.GetConnection(context.Background(), "src_1")
	if err != nil || conn != nil {
		t.Errorf("GetConnection = %+v, %v; want nil, nil", conn, err)
	}
}

// Values this SDK doesn't know yet decode as they are rather than failing.
func TestSourceConnectionToleratesUnknownValues(t *testing.T) {
	fixture := connectionFixture()
	fixture["provider"], fixture["status"], fixture["environment"] = "shopify", "paused", "staging"
	fixture["lastRun"].(map[string]interface{})["stoppedReason"] = "new_reason"
	fixture["githubTarget"] = nil
	fixture["priorSourceSettings"] = nil
	srv := newRecordingServer(t, cannedResponse{body: obj("connection", fixture)},
		cannedResponse{body: obj("items", []interface{}{obj("providerEventId", "x", "method", "resend", "status", "parked", "attempts", 1)})})
	c := New("k", WithBaseURL(srv.URL))
	conn, err := c.Sources.GetConnection(context.Background(), "src_1")
	if err != nil {
		t.Fatal(err)
	}
	if conn.Provider != "shopify" || conn.Status != "paused" || conn.LastRun.StoppedReason != "new_reason" ||
		conn.GitHubTarget != nil || conn.PriorSourceSettings != nil {
		t.Errorf("connection = %+v", conn)
	}
	items, err := c.Sources.ListRecoveryItems(context.Background(), "src_1", nil)
	if err != nil || len(items) != 1 || items[0].Method != "resend" || items[0].Status != "parked" {
		t.Errorf("items = %+v, %v", items, err)
	}
}

func TestConnectSendsBodyAndReturnsWarnings(t *testing.T) {
	srv := newRecordingServer(t, cannedResponse{status: 201, body: obj(
		"connection", connectionFixture(),
		"warnings", []string{"Another webhook already delivers to this source."},
	)})
	res, err := New("k", WithBaseURL(srv.URL)).Sources.Connect(context.Background(), "shop", &ConnectSourceParams{
		Provider: SourceProviderGitHub, Credential: "github_pat_abc", Events: []string{"push"},
		GitHubRepository: Ptr("acme/shop"),
	})
	if err != nil {
		t.Fatal(err)
	}
	r := srv.only(t)
	if r.Method != "PUT" || r.Path != "/api/sources/shop/connection" {
		t.Errorf("sent %s %s", r.Method, r.Path)
	}
	if got := string(r.Body); got != `{"provider":"github","credential":"github_pat_abc","events":["push"],"githubRepository":"acme/shop"}` {
		t.Errorf("body = %s", got)
	}
	if res.Connection.ID == "" || res.Connection.Status != ConnectionStatusActive {
		t.Errorf("Connection = %+v", res.Connection)
	}
	if len(res.Warnings) != 1 {
		t.Errorf("Warnings = %v", res.Warnings)
	}
}

func TestConnectionParamsRequireParams(t *testing.T) {
	srv := newRecordingServer(t, cannedResponse{body: obj()})
	c := New("k", WithBaseURL(srv.URL))
	if _, err := c.Sources.Connect(context.Background(), "s", nil); err == nil {
		t.Error("Connect(nil) returned no error")
	}
	if _, err := c.Sources.UpdateConnection(context.Background(), "s", nil); err == nil {
		t.Error("UpdateConnection(nil) returned no error")
	}
	if n := len(srv.all()); n != 0 {
		t.Errorf("nil params sent %d requests", n)
	}
}

func TestUpdateConnectionSendsOnlySetFields(t *testing.T) {
	srv := newRecordingServer(t, cannedResponse{body: obj("connection", connectionFixture())})
	conn, err := New("k", WithBaseURL(srv.URL)).Sources.UpdateConnection(context.Background(), "src_1",
		&UpdateSourceConnectionParams{ReconcileEnabled: Ptr(false)})
	if err != nil {
		t.Fatal(err)
	}
	r := srv.only(t)
	if r.Method != "PATCH" || r.Path != "/api/sources/src_1/connection" || string(r.Body) != `{"reconcileEnabled":false}` {
		t.Errorf("sent %s %s %s", r.Method, r.Path, r.Body)
	}
	if conn.ID == "" {
		t.Errorf("connection = %+v", conn)
	}
}

func TestDisconnectResult(t *testing.T) {
	srv := newRecordingServer(t, cannedResponse{body: obj("success", true, "remoteRemoved", false, "retrying", true,
		"message", "Delete the webhook at the provider.")})
	res, err := New("k", WithBaseURL(srv.URL)).Sources.Disconnect(context.Background(), "src_1")
	if err != nil {
		t.Fatal(err)
	}
	if r := srv.only(t); r.Method != "DELETE" || r.Path != "/api/sources/src_1/connection" {
		t.Errorf("sent %s %s", r.Method, r.Path)
	}
	if !res.Success || res.RemoteRemoved || !res.Retrying || res.Message == nil {
		t.Errorf("result = %+v", res)
	}
}

func TestRunRecoveryRefusalCarriesReason(t *testing.T) {
	srv := newRecordingServer(t,
		cannedResponse{status: 202, body: obj("queued", true)},
		cannedResponse{status: 409, body: obj("error", "Recovery ran for this source in the last 5 minutes.",
			"code", "RECONCILE_REFUSED", "reason", "too_soon")},
	)
	c := New("k", WithBaseURL(srv.URL))
	if err := c.Sources.RunRecovery(context.Background(), "src_1"); err != nil {
		t.Fatal(err)
	}
	if r := srv.all()[0]; r.Method != "POST" || r.Path != "/api/sources/src_1/connection/reconcile" || len(r.Body) != 0 {
		t.Errorf("sent %s %s %q", r.Method, r.Path, r.Body)
	}
	err := c.Sources.RunRecovery(context.Background(), "src_1")
	var conflict *ConflictError
	if !errors.As(err, &conflict) || conflict.Code != "RECONCILE_REFUSED" || conflict.Reason != "too_soon" {
		t.Fatalf("err = %T %+v", err, err)
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Reason != "too_soon" {
		t.Errorf("Reason did not reach *APIError: %+v", apiErr)
	}
}

func TestListRecoveryItems(t *testing.T) {
	srv := newRecordingServer(t,
		cannedResponse{body: obj("items", []interface{}{obj(
			"providerEventId", "evt_1", "method", "self_ingest", "status", "recovered", "attempts", 1,
			"providerRef", nil, "eventId", "6f1c2a9e-0000-4000-8000-000000000002",
			"firstSeenAt", "2026-11-27T12:00:00Z", "lastAttemptAt", "2026-11-27T12:00:01Z",
			"recoveredAt", "2026-11-27T12:00:02Z",
		)})},
		cannedResponse{body: obj("items", []interface{}{})},
	)
	c := New("k", WithBaseURL(srv.URL))
	items, err := c.Sources.ListRecoveryItems(context.Background(), "src_1",
		&ListRecoveryItemsParams{Status: Ptr(RecoveryItemRecovered), Limit: Ptr(10)})
	if err != nil {
		t.Fatal(err)
	}
	r := srv.all()[0]
	if r.Path != "/api/sources/src_1/connection/items" || r.Query.Get("status") != "recovered" || r.Query.Get("limit") != "10" {
		t.Errorf("sent %s ?%s", r.Path, r.Query.Encode())
	}
	if len(items) != 1 || items[0].Method != RecoverySelfIngest || items[0].Status != RecoveryItemRecovered ||
		items[0].ProviderRef != nil || items[0].EventID == nil || items[0].RecoveredAt == nil {
		t.Errorf("items = %+v", items)
	}

	items, err = c.Sources.ListRecoveryItems(context.Background(), "src_1", nil)
	if err != nil || items == nil || len(items) != 0 {
		t.Errorf("empty list = %#v, %v; want a non-nil empty slice", items, err)
	}
	if q := srv.all()[1].Query; len(q) != 0 {
		t.Errorf("nil params sent a query: %s", q.Encode())
	}
}

// The Kubernetes operator reads Source.Connection to tell a connected source from one it manages.
func TestSourceConnectionSummary(t *testing.T) {
	srv := newRecordingServer(t,
		cannedResponse{body: obj("source", obj("id", "src_1", "connection",
			obj("provider", "stripe", "status", "credential_invalid", "environment", "test", "reconcileEnabled", true)))},
		cannedResponse{body: obj("sources", []interface{}{obj("id", "src_1", "connection", nil), obj("id", "src_2")},
			"pagination", obj("total", 2, "page", 1, "pageSize", 50))},
	)
	c := New("k", WithBaseURL(srv.URL))
	src, err := c.Sources.Get(context.Background(), "src_1")
	if err != nil {
		t.Fatal(err)
	}
	if s := src.Connection; s == nil || s.Provider != SourceProviderStripe || s.Status != ConnectionStatusCredentialInvalid ||
		s.Environment != "test" || !s.ReconcileEnabled {
		t.Errorf("Connection = %+v", s)
	}
	page, err := c.Sources.List(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range page.Data {
		if s.Connection != nil {
			t.Errorf("source %s: Connection = %+v, want nil", s.ID, s.Connection)
		}
	}
}

func TestEventRecovery(t *testing.T) {
	recovery := obj("method", "redelivery", "recoveredAt", "2026-11-27T12:00:02Z")
	srv := newRecordingServer(t,
		cannedResponse{body: obj("event", obj("id", "evt_1", "recovery", recovery), "payload", nil, "deliveries", []interface{}{})},
		cannedResponse{body: obj("event", obj("id", "evt_1", "recovery", recovery), "request", obj("headers", obj()))},
		cannedResponse{body: obj("event", obj("id", "evt_2", "recovery", nil), "payload", nil, "deliveries", []interface{}{})},
	)
	c := New("k", WithBaseURL(srv.URL))
	ev, err := c.Events.Get(context.Background(), "evt_1")
	if err != nil {
		t.Fatal(err)
	}
	if ev.Recovery == nil || ev.Recovery.Method != RecoveryRedelivery || ev.Recovery.RecoveredAt == "" {
		t.Errorf("EventDetail.Recovery = %+v", ev.Recovery)
	}
	info, err := c.Events.Debug(context.Background(), "evt_1")
	if err != nil {
		t.Fatal(err)
	}
	if info.Event.Recovery == nil || info.Event.Recovery.Method != RecoveryRedelivery {
		t.Errorf("EventDebugInfo.Event.Recovery = %+v", info.Event.Recovery)
	}
	if ev, err := c.Events.Get(context.Background(), "evt_2"); err != nil || ev.Recovery != nil {
		t.Errorf("Recovery = %+v, %v; want nil", ev.Recovery, err)
	}
}

func TestConnectErrorCodes(t *testing.T) {
	srv := newRecordingServer(t,
		cannedResponse{status: 422, body: obj("error", "The key lacks Webhook Endpoints: Write.", "code", "PROVIDER_PERMISSION_DENIED")},
		cannedResponse{status: 429, headers: map[string]string{"Retry-After": "1800"},
			body: obj("error", "Too many connect attempts", "code", "RATE_LIMITED", "retryAfter", 1800)},
		// A 429 whose Retry-After header a proxy dropped: the body's retryAfter is used.
		cannedResponse{status: 429, body: obj("error", "Stripe rate-limited Hookbase", "code", "PROVIDER_RATE_LIMITED", "retryAfter", 900)},
	)
	c := New("k", WithBaseURL(srv.URL))
	params := &ConnectSourceParams{Provider: SourceProviderStripe, Credential: "rk_test_x"}

	_, err := c.Sources.Connect(context.Background(), "src_1", params)
	var verr *ValidationError
	if !errors.As(err, &verr) || verr.Status != 422 || verr.Code != "PROVIDER_PERMISSION_DENIED" {
		t.Errorf("422: %T %v", err, err)
	}
	_, err = c.Sources.Connect(context.Background(), "src_1", params)
	var rle *RateLimitError
	if !errors.As(err, &rle) || rle.Code != "RATE_LIMITED" || rle.RetryAfter != 1800 {
		t.Errorf("429: %T %v", err, err)
	}
	_, err = c.Sources.Connect(context.Background(), "src_1", params)
	if !errors.As(err, &rle) || rle.Code != "PROVIDER_RATE_LIMITED" || rle.RetryAfter != 900 {
		t.Errorf("429 without Retry-After: %T %+v", err, err)
	}
	if n := len(srv.all()); n != 3 {
		t.Errorf("made %d requests, want 3 (a wait over 60s is not slept through)", n)
	}
}

// --- No retry after an ambiguous failure -------------------------------------------------------
//
// A connect registers a webhook at the provider. Resending one after a 5xx, a dropped connection
// or a timeout could register a second webhook, and spends the 10-an-hour connect limit. A 429 is
// returned before any work, so it is still retried.

// failingServer answers each request with status (and a Retry-After of 0 on a 429) until
// failures have been sent, then with ok.
func failingServer(t *testing.T, attempts *int32, failures int32, status int, code string, ok interface{}) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(attempts, 1) <= failures {
			if status == 429 {
				w.Header().Set("Retry-After", "0")
			}
			w.WriteHeader(status)
			fmt.Fprintf(w, `{"error":"failed","code":%q}`, code)
			return
		}
		writeJSON(w, ok)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func writeJSON(w http.ResponseWriter, body interface{}) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(body)
}

func TestConnectNotRetriedOn503(t *testing.T) {
	var attempts int32
	srv := failingServer(t, &attempts, 99, 503, "CONNECT_OUTCOME_UNKNOWN", nil)
	// A caller's own retry count does not turn the retries back on.
	_, err := New("k", WithBaseURL(srv.URL), WithMaxRetries(3)).Sources.Connect(context.Background(), "src_1",
		&ConnectSourceParams{Provider: SourceProviderStripe, Credential: "rk_test_x"}, WithRequestRetries(3))
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != 503 || apiErr.Code != "CONNECT_OUTCOME_UNKNOWN" {
		t.Fatalf("err = %T %v", err, err)
	}
	if n := atomic.LoadInt32(&attempts); n != 1 {
		t.Errorf("Connect was attempted %d times after a 503, want 1", n)
	}
}

func TestConnectNotRetriedAfterTimeout(t *testing.T) {
	var attempts int32
	srv := hangingServer(&attempts)
	defer srv.Close()
	_, err := New("k", WithBaseURL(srv.URL), WithMaxRetries(3)).Sources.Connect(context.Background(), "src_1",
		&ConnectSourceParams{Provider: SourceProviderStripe, Credential: "rk_test_x"}, WithRequestTimeout(100*time.Millisecond))
	var timeoutErr *TimeoutError
	if !errors.As(err, &timeoutErr) {
		t.Fatalf("err = %T %v, want *TimeoutError", err, err)
	}
	if n := atomic.LoadInt32(&attempts); n != 1 {
		t.Errorf("Connect was attempted %d times after a timeout, want 1", n)
	}
}

func TestConnectNotRetriedOnNetworkError(t *testing.T) {
	var attempts int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&attempts, 1)
		if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
			conn.Close()
		}
	}))
	defer srv.Close()
	_, err := New("k", WithBaseURL(srv.URL), WithMaxRetries(3)).Sources.Connect(context.Background(), "src_1",
		&ConnectSourceParams{Provider: SourceProviderStripe, Credential: "rk_test_x"})
	var netErr *NetworkError
	if !errors.As(err, &netErr) {
		t.Fatalf("err = %T %v, want *NetworkError", err, err)
	}
	if n := atomic.LoadInt32(&attempts); n != 1 {
		t.Errorf("Connect was attempted %d times after a network error, want 1", n)
	}
}

func TestConnectRetriedOn429(t *testing.T) {
	var attempts int32
	srv := failingServer(t, &attempts, 1, 429, "RATE_LIMIT_UNAVAILABLE", obj("connection", connectionFixture(), "warnings", []string{}))
	res, err := New("k", WithBaseURL(srv.URL), WithMaxRetries(3)).Sources.Connect(context.Background(), "src_1",
		&ConnectSourceParams{Provider: SourceProviderStripe, Credential: "rk_test_x"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Connection.ID == "" {
		t.Errorf("result = %+v", res)
	}
	if n := atomic.LoadInt32(&attempts); n != 2 {
		t.Errorf("Connect was attempted %d times, want 2 (one retry after the 429)", n)
	}
}

func TestUpdateConnectionWithCredentialNotRetriedOn5xx(t *testing.T) {
	var attempts int32
	srv := failingServer(t, &attempts, 99, 502, "PROVIDER_UNAVAILABLE", nil)
	_, err := New("k", WithBaseURL(srv.URL), WithMaxRetries(3)).Sources.UpdateConnection(context.Background(), "src_1",
		&UpdateSourceConnectionParams{Credential: Ptr("rk_test_new"), ReconcileEnabled: Ptr(true)})
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != 502 || apiErr.Code != "PROVIDER_UNAVAILABLE" {
		t.Fatalf("err = %T %v", err, err)
	}
	if n := atomic.LoadInt32(&attempts); n != 1 {
		t.Errorf("UpdateConnection with a credential was attempted %d times after a 502, want 1", n)
	}
}

func TestUpdateConnectionWithCredentialRetriedOn429(t *testing.T) {
	var attempts int32
	srv := failingServer(t, &attempts, 1, 429, "RATE_LIMITED", obj("connection", connectionFixture()))
	if _, err := New("k", WithBaseURL(srv.URL), WithMaxRetries(3)).Sources.UpdateConnection(context.Background(), "src_1",
		&UpdateSourceConnectionParams{Credential: Ptr("rk_test_new")}); err != nil {
		t.Fatal(err)
	}
	if n := atomic.LoadInt32(&attempts); n != 2 {
		t.Errorf("attempted %d times, want 2", n)
	}
}

// Turning recovery on or off changes nothing at the provider, so it keeps the normal retries, and
// so do the reads.
func TestConnectionCallsWithoutCredentialRetriedOn503(t *testing.T) {
	calls := map[string]func(c *Client) error{
		"GetConnection": func(c *Client) error {
			_, err := c.Sources.GetConnection(context.Background(), "src_1")
			return err
		},
		"UpdateConnection reconcileEnabled": func(c *Client) error {
			_, err := c.Sources.UpdateConnection(context.Background(), "src_1", &UpdateSourceConnectionParams{ReconcileEnabled: Ptr(false)})
			return err
		},
	}
	for name, call := range calls {
		var attempts int32
		srv := failingServer(t, &attempts, 1, 503, "", obj("connection", connectionFixture()))
		if err := call(New("k", WithBaseURL(srv.URL), WithMaxRetries(2))); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if n := atomic.LoadInt32(&attempts); n != 2 {
			t.Errorf("%s was attempted %d times, want 2 (one retry after the 503)", name, n)
		}
	}
}

// --- The provider key is never printed --------------------------------------------------------

func TestDebugLoggingRedactsConnectCredential(t *testing.T) {
	const (
		connectKey = "rk_live_connectKEYdoNotLog"
		updateKey  = "rk_live_updateKEYdoNotLog"
	)
	srv := newRecordingServer(t,
		cannedResponse{status: 201, body: obj("connection", connectionFixture(), "warnings", []string{})},
		cannedResponse{body: obj("connection", connectionFixture())},
		cannedResponse{status: 422, body: obj("error", "Stripe refused the key.", "code", "PROVIDER_CREDENTIAL_INVALID")},
	)
	logged := captureLog(t)
	c := New("k", WithBaseURL(srv.URL), WithDebug(true))

	if _, err := c.Sources.Connect(context.Background(), "src_1", &ConnectSourceParams{Provider: SourceProviderStripe, Credential: connectKey}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Sources.UpdateConnection(context.Background(), "src_1", &UpdateSourceConnectionParams{Credential: Ptr(updateKey)}); err != nil {
		t.Fatal(err)
	}
	_, err := c.Sources.Connect(context.Background(), "src_1", &ConnectSourceParams{Provider: SourceProviderStripe, Credential: connectKey})
	if err == nil {
		t.Fatal("expected the 422")
	}
	out := logged.String()
	for _, key := range []string{connectKey, updateKey} {
		if strings.Contains(out, key) {
			t.Errorf("debug log contains the provider key %q:\n%s", key, out)
		}
		if strings.Contains(err.Error(), key) {
			t.Errorf("error message contains the provider key: %v", err)
		}
	}
	if strings.Count(out, `"credential":"[REDACTED]"`) != 3 {
		t.Errorf("debug log should show each credential as [REDACTED]:\n%s", out)
	}
	// The hint is not the key; it stays readable.
	if !strings.Contains(out, `"credentialHint":"github_pat_…a1b2"`) {
		t.Errorf("debug log lost credentialHint:\n%s", out)
	}
	// Only the log is redacted: the request carries the key.
	if r := srv.all()[0]; !strings.Contains(string(r.Body), connectKey) {
		t.Errorf("the request must carry the key, sent %s", r.Body)
	}
}

func TestConnectionParamsPrintRedacted(t *testing.T) {
	const key = "pdl_live_apikey_doNotPrint"
	connect := ConnectSourceParams{Provider: SourceProviderPaddle, Credential: key, Events: []string{"transaction.completed"}}
	update := UpdateSourceConnectionParams{Credential: Ptr(key), ReconcileEnabled: Ptr(true)}

	var printed []string
	for _, v := range []interface{}{connect, &connect, update, &update} {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%d", "%x"} {
			printed = append(printed, fmt.Sprintf(verb, v))
		}
		printed = append(printed, fmt.Sprint(v), fmt.Sprintln(v))
	}
	var logBuf bytes.Buffer
	l := log.New(&logBuf, "", 0)
	l.Printf("connect %+v update %+v", &connect, update)
	printed = append(printed, logBuf.String())
	for _, h := range []func(*bytes.Buffer) slog.Handler{
		func(b *bytes.Buffer) slog.Handler { return slog.NewJSONHandler(b, nil) },
		func(b *bytes.Buffer) slog.Handler { return slog.NewTextHandler(b, nil) },
	} {
		var b bytes.Buffer
		slog.New(h(&b)).Info("connecting", "params", &connect, "update", update)
		printed = append(printed, b.String())
	}

	for _, s := range printed {
		if strings.Contains(s, key) || strings.Contains(s, fmt.Sprintf("%x", key)) {
			t.Errorf("printed the provider key: %s", s)
		}
	}
	if s := fmt.Sprintf("%+v", connect); !strings.Contains(s, "Credential:[REDACTED]") || !strings.Contains(s, "Provider:paddle") {
		t.Errorf("%%+v = %s", s)
	}
	if s := printed[len(printed)-2]; !strings.Contains(s, `"credential":"[REDACTED]"`) {
		t.Errorf("slog JSON = %s", s)
	}

	// The params themselves are unchanged, and the body sent still carries the key.
	if connect.Credential != key || *update.Credential != key {
		t.Error("printing changed the params")
	}
	b, err := json.Marshal(connect)
	if err != nil || !strings.Contains(string(b), key) {
		t.Errorf("JSON body lost the key: %s, %v", b, err)
	}
}
