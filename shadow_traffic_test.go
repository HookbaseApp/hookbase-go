package hookbase

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// Shadow traffic: a destination's purpose, a route's mode and sampleRate, and
// GET /api/routes/:id/shadow-deliveries. The fixtures follow api/src/routes/destinations.ts,
// api/src/routes/routes.ts (routeModeFields, the shadow-deliveries handler) and
// api/src/utils/shadowApi.ts.

func TestDestinationPurposeDecodes(t *testing.T) {
	srv := newRecordingServer(t,
		cannedResponse{status: 201, body: obj("destination", obj("id", "dst_1", "type", "http", "purpose", "shadow", "signingSecret", "whsec_x"))},
		cannedResponse{body: obj("destination", obj("id", "dst_1", "purpose", "live"))},
		cannedResponse{body: obj("destinations", []interface{}{
			obj("id", "a", "purpose", "shadow"),
			obj("id", "b", "purpose", "canary"), // a purpose this SDK doesn't know yet
			obj("id", "c"),                      // an API from before shadow traffic
		}, "pagination", obj("total", 3, "page", 1, "pageSize", 20))},
	)
	c := New("k", WithBaseURL(srv.URL))
	ctx := context.Background()

	created, err := c.Destinations.Create(ctx, &CreateDestinationParams{
		Name: "Laptop", URL: "https://shadow.example/hook", Purpose: Ptr(DestinationPurposeShadow),
	})
	if err != nil {
		t.Fatal(err)
	}
	if created.Purpose != DestinationPurposeShadow {
		t.Errorf("Create: Purpose = %q, want shadow", created.Purpose)
	}
	if body := decodeBody(t, srv.all()[0]); body["purpose"] != "shadow" {
		t.Errorf("Create sent purpose %v, want shadow (body %s)", body["purpose"], srv.all()[0].Body)
	}

	got, err := c.Destinations.Get(ctx, "dst_1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Purpose != DestinationPurposeLive {
		t.Errorf("Get: Purpose = %q, want live", got.Purpose)
	}

	page, err := c.Destinations.List(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []DestinationPurpose{DestinationPurposeShadow, "canary", ""}
	for i, d := range page.Data {
		if d.Purpose != want[i] {
			t.Errorf("List[%d].Purpose = %q, want %q", i, d.Purpose, want[i])
		}
	}
	// An unknown purpose round-trips.
	if b := mustMarshal(t, page.Data[1]); !strings.Contains(string(b), `"purpose":"canary"`) {
		t.Errorf("re-marshalled destination lost its purpose: %s", b)
	}
}

// purpose is optional on create (omitted = live), and on update it is sent only when the caller set
// it: the API accepts it there only when it equals the stored value (409 PURPOSE_IMMUTABLE).
func TestDestinationPurposeSentOnlyWhenSet(t *testing.T) {
	for _, tc := range []struct {
		name   string
		params any
		want   string // "" means purpose must be absent
	}{
		{"create without", &CreateDestinationParams{Name: "n", URL: "https://x.example"}, ""},
		{"create live", &CreateDestinationParams{Name: "n", URL: "https://x.example", Purpose: Ptr(DestinationPurposeLive)}, `"purpose":"live"`},
		{"create shadow", &CreateDestinationParams{Name: "n", URL: "https://x.example", Purpose: Ptr(DestinationPurposeShadow)}, `"purpose":"shadow"`},
		{"update without", &UpdateDestinationParams{Name: Ptr("n"), URL: Ptr("https://y.example")}, ""},
		{"update with a Clear", &UpdateDestinationParams{Clear: []DestinationField{DestinationHeaders}}, ""},
		{"update empty", &UpdateDestinationParams{}, ""},
		{"update asserting", &UpdateDestinationParams{Purpose: Ptr(DestinationPurposeShadow)}, `"purpose":"shadow"`},
	} {
		b := string(mustMarshal(t, tc.params))
		switch {
		case tc.want == "" && strings.Contains(b, `"purpose"`):
			t.Errorf("%s: an unset Purpose was sent: %s", tc.name, b)
		case tc.want != "" && !strings.Contains(b, tc.want):
			t.Errorf("%s: body %s does not contain %s", tc.name, b, tc.want)
		}
	}
}

func TestDestinationPurposeErrorsKeepCode(t *testing.T) {
	srv := newRecordingServer(t,
		cannedResponse{status: 409, body: obj("error", `A destination's purpose can't change (this one is "live").`, "code", "PURPOSE_IMMUTABLE")},
		cannedResponse{status: 400, body: obj("error", `A shadow destination must be an HTTP destination (type "http")`, "code", "SHADOW_DESTINATION_HTTP_ONLY")},
		cannedResponse{status: 403, body: obj("error", "Shadow traffic needs a Pro or Business plan", "code", "FEATURE_DISABLED")},
	)
	c := New("k", WithBaseURL(srv.URL), WithMaxRetries(0))
	ctx := context.Background()

	err := c.Destinations.Update(ctx, "dst_1", &UpdateDestinationParams{Purpose: Ptr(DestinationPurposeShadow)})
	var conflict *ConflictError
	if !errors.As(err, &conflict) || conflict.Code != "PURPOSE_IMMUTABLE" {
		t.Errorf("Update: err = %v, want a *ConflictError with Code PURPOSE_IMMUTABLE", err)
	}

	_, err = c.Destinations.Create(ctx, &CreateDestinationParams{Name: "q", Type: Ptr(DestinationSQS), Purpose: Ptr(DestinationPurposeShadow)})
	var invalid *ValidationError
	if !errors.As(err, &invalid) || invalid.Code != "SHADOW_DESTINATION_HTTP_ONLY" {
		t.Errorf("Create sqs: err = %v, want a *ValidationError with Code SHADOW_DESTINATION_HTTP_ONLY", err)
	}

	_, err = c.Destinations.Create(ctx, &CreateDestinationParams{Name: "s", URL: "https://x.example", Purpose: Ptr(DestinationPurposeShadow)})
	var forbidden *ForbiddenError
	if !errors.As(err, &forbidden) || forbidden.Code != "FEATURE_DISABLED" {
		t.Errorf("Create on a plan without shadow traffic: err = %v, want a *ForbiddenError with Code FEATURE_DISABLED", err)
	}
}

func TestRouteModeAndSampleRateDecode(t *testing.T) {
	srv := newRecordingServer(t,
		cannedResponse{body: obj("routes", []interface{}{
			obj("id", "shadow", "mode", "shadow", "sampleRate", 0.25),
			obj("id", "live", "mode", "live", "sampleRate", nil),
			obj("id", "future", "mode", "mirror", "sampleRate", 0.5), // a mode this SDK doesn't know yet
			obj("id", "old"), // an API from before shadow traffic
		}, "pagination", obj("total", 4, "page", 1, "pageSize", 20))},
		cannedResponse{body: obj("route", obj("id", "rt_1", "mode", "shadow", "sampleRate", 1,
			"expectedResponse", obj("statusCodes", []int{200})))},
		cannedResponse{status: 201, body: obj("route", obj("id", "rt_2", "mode", "shadow", "sampleRate", 0.0001))},
	)
	c := New("k", WithBaseURL(srv.URL))
	ctx := context.Background()

	page, err := c.Routes.List(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	r := page.Data
	if r[0].Mode != DestinationPurposeShadow || r[0].SampleRate == nil || *r[0].SampleRate != 0.25 {
		t.Errorf("shadow route: Mode = %q, SampleRate = %v", r[0].Mode, r[0].SampleRate)
	}
	if r[1].Mode != DestinationPurposeLive || r[1].SampleRate != nil {
		t.Errorf("live route: Mode = %q, SampleRate = %v, want live and nil", r[1].Mode, r[1].SampleRate)
	}
	if r[2].Mode != "mirror" || r[2].SampleRate == nil || *r[2].SampleRate != 0.5 {
		t.Errorf("unknown mode: Mode = %q, SampleRate = %v", r[2].Mode, r[2].SampleRate)
	}
	if r[3].Mode != "" || r[3].SampleRate != nil {
		t.Errorf("pre-shadow route: Mode = %q, SampleRate = %v, want empty and nil", r[3].Mode, r[3].SampleRate)
	}
	// Round trip: an unknown mode survives, and a live route's null sampleRate stays null.
	if b := string(mustMarshal(t, r[2])); !strings.Contains(b, `"mode":"mirror"`) || !strings.Contains(b, `"sampleRate":0.5`) {
		t.Errorf("re-marshalled route lost mode or sampleRate: %s", b)
	}
	if b := string(mustMarshal(t, r[1])); !strings.Contains(b, `"sampleRate":null`) {
		t.Errorf("re-marshalled live route: %s, want sampleRate null", b)
	}

	got, err := c.Routes.Get(ctx, "rt_1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Mode != DestinationPurposeShadow || got.SampleRate == nil || *got.SampleRate != 1 {
		t.Errorf("Get: Mode = %q, SampleRate = %v, want shadow and 1", got.Mode, got.SampleRate)
	}
	if got.ExpectedResponse == nil || *got.ExpectedResponse != `{"statusCodes":[200]}` {
		t.Errorf("Get: ExpectedResponse = %v; the custom UnmarshalJSON must still apply", got.ExpectedResponse)
	}

	created, err := c.Routes.Create(ctx, &CreateRouteParams{Name: "r", SourceID: "s", DestinationID: "d", SampleRate: Ptr(0.0001)})
	if err != nil {
		t.Fatal(err)
	}
	if created.Mode != DestinationPurposeShadow || created.SampleRate == nil || *created.SampleRate != 0.0001 {
		t.Errorf("Create: Mode = %q, SampleRate = %v", created.Mode, created.SampleRate)
	}
	if body := decodeBody(t, srv.all()[2]); body["sampleRate"] != 0.0001 {
		t.Errorf("Create sent sampleRate %v, want 0.0001 (body %s)", body["sampleRate"], srv.all()[2].Body)
	}
}

// sampleRate is sent only when set: absent means "not given" (on update: unchanged), and the SDK
// never sends null, which the API also reads as "not given" and which Clear can't name.
func TestRouteSampleRateSentOnlyWhenSet(t *testing.T) {
	for _, tc := range []struct {
		name   string
		params any
		want   string // "" means sampleRate must be absent
	}{
		{"create without", CreateRouteParams{Name: "n", SourceID: "s", DestinationID: "d"}, ""},
		{"create 0.25", CreateRouteParams{Name: "n", SourceID: "s", DestinationID: "d", SampleRate: Ptr(0.25)}, `"sampleRate":0.25`},
		{"create 1", CreateRouteParams{Name: "n", SourceID: "s", DestinationID: "d", SampleRate: Ptr(1.0)}, `"sampleRate":1`},
		{"update without", UpdateRouteParams{Name: Ptr("n")}, ""},
		{"update with a Clear", UpdateRouteParams{Clear: []RouteField{RouteTransformID}}, ""},
		{"update 0.05", UpdateRouteParams{SampleRate: Ptr(0.05)}, `"sampleRate":0.05`},
		{"update 0.05 with a Clear", UpdateRouteParams{SampleRate: Ptr(0.05), Clear: []RouteField{RouteFilterID}}, `"sampleRate":0.05`},
	} {
		b := string(mustMarshal(t, tc.params))
		switch {
		case tc.want == "" && strings.Contains(b, "sampleRate"):
			t.Errorf("%s: an unset SampleRate was sent: %s", tc.name, b)
		case tc.want != "" && !strings.Contains(b, tc.want):
			t.Errorf("%s: body %s does not contain %s", tc.name, b, tc.want)
		}
	}

	// There is no clearing a sample rate: the API reads null as "unchanged".
	if _, err := json.Marshal(UpdateRouteParams{Clear: []RouteField{"sampleRate"}}); err == nil {
		t.Error("Clear accepted sampleRate; the API has no null for it")
	}
}

func TestRouteShadowErrorsKeepCode(t *testing.T) {
	srv := newRecordingServer(t,
		cannedResponse{status: 400, body: obj("error", "sampleRate applies only to a route to a shadow destination", "code", "SAMPLE_RATE_NOT_ALLOWED")},
		cannedResponse{status: 409, body: obj("error", "A route can't move between a live and a shadow destination", "code", "ROUTE_PURPOSE_CONFLICT")},
	)
	c := New("k", WithBaseURL(srv.URL), WithMaxRetries(0))
	ctx := context.Background()

	_, err := c.Routes.Create(ctx, &CreateRouteParams{Name: "n", SourceID: "s", DestinationID: "live", SampleRate: Ptr(0.5)})
	var invalid *ValidationError
	if !errors.As(err, &invalid) || invalid.Code != "SAMPLE_RATE_NOT_ALLOWED" {
		t.Errorf("Create: err = %v, want a *ValidationError with Code SAMPLE_RATE_NOT_ALLOWED", err)
	}
	err = c.Routes.Update(ctx, "rt_1", &UpdateRouteParams{DestinationID: Ptr("shadow")})
	var conflict *ConflictError
	if !errors.As(err, &conflict) || conflict.Code != "ROUTE_PURPOSE_CONFLICT" {
		t.Errorf("Update: err = %v, want a *ConflictError with Code ROUTE_PURPOSE_CONFLICT", err)
	}
}

func shadowDeliveryFixture() map[string]interface{} {
	return obj(
		"id", "9b2f0c1e-0000-4000-8000-000000000001", "eventId", "evt_1", "routeId", "rt_1",
		"destinationId", "dst_1", "status", "delivered", "reason", nil, "statusCode", 200,
		"latencyMs", 87, "error", nil, "responseExcerpt", `{"ok":true}`, "scrubbedValues", 4,
		"createdAt", "2026-12-04T10:00:00.123456Z", "completedAt", "2026-12-04T10:00:00.210Z",
	)
}

func TestListShadowDeliveries(t *testing.T) {
	skippedCopy := obj(
		"id", "9b2f0c1e-0000-4000-8000-000000000002", "eventId", "evt_2", "routeId", "rt_1",
		"destinationId", "dst_1", "status", "skipped", "reason", "expired", "statusCode", nil,
		"latencyMs", nil, "error", nil, "responseExcerpt", nil, "scrubbedValues", nil,
		"createdAt", "2026-12-04T09:59:00Z", "completedAt", "2026-12-04T10:15:00Z",
	)
	srv := newRecordingServer(t, cannedResponse{body: obj(
		"shadowDeliveries", []interface{}{shadowDeliveryFixture(), skippedCopy},
		"nextCursor", "eyJ0cyI6IjIwMjYifQ",
	)})
	page, err := New("k", WithBaseURL(srv.URL)).Routes.ListShadowDeliveries(context.Background(), "rt_1",
		&ListShadowDeliveriesParams{Limit: Ptr(2), Cursor: Ptr("prev-cursor")})
	if err != nil {
		t.Fatal(err)
	}
	r := srv.only(t)
	if r.Method != "GET" || r.Path != "/api/routes/rt_1/shadow-deliveries" {
		t.Errorf("sent %s %s", r.Method, r.Path)
	}
	if r.Query.Get("limit") != "2" || r.Query.Get("cursor") != "prev-cursor" || len(r.Query) != 2 {
		t.Errorf("query = %s, want cursor=prev-cursor&limit=2", r.Query.Encode())
	}
	if !page.HasMore || page.NextCursor == nil || *page.NextCursor != "eyJ0cyI6IjIwMjYifQ" {
		t.Errorf("HasMore = %v, NextCursor = %v", page.HasMore, page.NextCursor)
	}
	if len(page.Data) != 2 {
		t.Fatalf("decoded %d items, want 2", len(page.Data))
	}

	d := page.Data[0]
	if d.ID != "9b2f0c1e-0000-4000-8000-000000000001" || d.EventID != "evt_1" || d.RouteID != "rt_1" ||
		d.DestinationID != "dst_1" || d.Status != ShadowDeliveryDelivered || d.Reason != nil ||
		d.CreatedAt != "2026-12-04T10:00:00.123456Z" {
		t.Errorf("delivered copy = %+v", d)
	}
	if d.StatusCode == nil || *d.StatusCode != 200 || d.LatencyMs == nil || *d.LatencyMs != 87 ||
		d.ResponseExcerpt == nil || *d.ResponseExcerpt != `{"ok":true}` || d.ScrubbedValues == nil ||
		*d.ScrubbedValues != 4 || d.Error != nil || d.CompletedAt == nil {
		t.Errorf("delivered copy's nullable fields = %+v", d)
	}

	s := page.Data[1]
	if s.Status != ShadowDeliverySkipped || s.Reason == nil || *s.Reason != "expired" ||
		s.StatusCode != nil || s.LatencyMs != nil || s.ResponseExcerpt != nil || s.ScrubbedValues != nil {
		t.Errorf("skipped copy = %+v", s)
	}
}

// status and reason are open sets: a value the API adds later decodes as is and round-trips.
func TestShadowDeliveryToleratesUnknownValues(t *testing.T) {
	fixture := shadowDeliveryFixture()
	fixture["status"], fixture["reason"] = "quarantined", "new_reason"
	unknown := shadowDeliveryFixture()
	unknown["status"], unknown["completedAt"] = "unknown", nil
	srv := newRecordingServer(t, cannedResponse{body: obj("shadowDeliveries", []interface{}{fixture, unknown}, "nextCursor", nil)})
	page, err := New("k", WithBaseURL(srv.URL)).Routes.ListShadowDeliveries(context.Background(), "rt_1", nil)
	if err != nil {
		t.Fatal(err)
	}
	d := page.Data[0]
	if d.Status != "quarantined" || d.Reason == nil || *d.Reason != "new_reason" {
		t.Errorf("Status = %q, Reason = %v", d.Status, d.Reason)
	}
	if b := string(mustMarshal(t, d)); !strings.Contains(b, `"status":"quarantined"`) || !strings.Contains(b, `"reason":"new_reason"`) {
		t.Errorf("re-marshalled copy lost status or reason: %s", b)
	}
	if u := page.Data[1]; u.Status != ShadowDeliveryUnknown || u.CompletedAt != nil {
		t.Errorf("unknown copy: Status = %q, CompletedAt = %v", u.Status, u.CompletedAt)
	}
}

func TestListShadowDeliveriesEmptyPage(t *testing.T) {
	for _, body := range []interface{}{
		obj("shadowDeliveries", []interface{}{}, "nextCursor", nil),
		obj("shadowDeliveries", nil, "nextCursor", ""),
		obj(),
	} {
		srv := newRecordingServer(t, cannedResponse{body: body})
		page, err := New("k", WithBaseURL(srv.URL)).Routes.ListShadowDeliveries(context.Background(), "rt_1", nil)
		if err != nil {
			t.Fatal(err)
		}
		if r := srv.only(t); len(r.Query) != 0 {
			t.Errorf("nil params sent a query: %s", r.Query.Encode())
		}
		if page.Data == nil || len(page.Data) != 0 || page.HasMore || page.NextCursor != nil {
			t.Errorf("empty page %v decoded as Data = %#v, HasMore = %v, NextCursor = %v", body, page.Data, page.HasMore, page.NextCursor)
		}
		if b := string(mustMarshal(t, page.Data)); b != "[]" {
			t.Errorf("an empty page's Data marshals as %s, want []", b)
		}
	}
}

// An empty cursor is the first page, not "cursor=": the API would read both the same way, but the
// SDK leaves it out.
func TestListShadowDeliveriesOmitsEmptyCursor(t *testing.T) {
	srv := newRecordingServer(t, cannedResponse{body: obj("shadowDeliveries", []interface{}{}, "nextCursor", nil)})
	_, err := New("k", WithBaseURL(srv.URL)).Routes.ListShadowDeliveries(context.Background(), "rt_1",
		&ListShadowDeliveriesParams{Cursor: Ptr("")})
	if err != nil {
		t.Fatal(err)
	}
	if q := srv.only(t).Query; len(q) != 0 {
		t.Errorf("query = %s, want none", q.Encode())
	}
}

// Following NextCursor walks the log page by page until it is nil.
func TestListShadowDeliveriesPagesByCursor(t *testing.T) {
	first, second := shadowDeliveryFixture(), shadowDeliveryFixture()
	second["id"] = "9b2f0c1e-0000-4000-8000-000000000009"
	srv := newRecordingServer(t,
		cannedResponse{body: obj("shadowDeliveries", []interface{}{first}, "nextCursor", "c1")},
		cannedResponse{body: obj("shadowDeliveries", []interface{}{second}, "nextCursor", nil)},
	)
	c := New("k", WithBaseURL(srv.URL))
	params := &ListShadowDeliveriesParams{Limit: Ptr(1)}
	var ids []string
	for {
		page, err := c.Routes.ListShadowDeliveries(context.Background(), "rt_1", params)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range page.Data {
			ids = append(ids, d.ID)
		}
		if !page.HasMore {
			break
		}
		params.Cursor = page.NextCursor
	}
	reqs := srv.all()
	if len(reqs) != 2 || len(ids) != 2 || ids[1] != "9b2f0c1e-0000-4000-8000-000000000009" {
		t.Fatalf("requests = %d, ids = %v", len(reqs), ids)
	}
	if reqs[0].Query.Get("cursor") != "" || reqs[1].Query.Get("cursor") != "c1" || reqs[1].Query.Get("limit") != "1" {
		t.Errorf("queries = %s then %s", reqs[0].Query.Encode(), reqs[1].Query.Encode())
	}
}

func TestListShadowDeliveriesErrors(t *testing.T) {
	srv := newRecordingServer(t,
		cannedResponse{status: 400, body: obj("error", "Invalid cursor", "code", "INVALID_CURSOR")},
		cannedResponse{status: 404, body: obj("error", "Route not found")},
	)
	c := New("k", WithBaseURL(srv.URL), WithMaxRetries(0))
	_, err := c.Routes.ListShadowDeliveries(context.Background(), "rt_1", &ListShadowDeliveriesParams{Cursor: Ptr("forged")})
	var invalid *ValidationError
	if !errors.As(err, &invalid) || invalid.Code != "INVALID_CURSOR" {
		t.Errorf("err = %v, want a *ValidationError with Code INVALID_CURSOR", err)
	}
	_, err = c.Routes.ListShadowDeliveries(context.Background(), "missing", nil)
	var notFound *NotFoundError
	if !errors.As(err, &notFound) {
		t.Errorf("err = %v, want a *NotFoundError", err)
	}
}
