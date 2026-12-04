package hookbase

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// Header auth (api migration 0154): a source's verificationMethod and verificationHeader, as
// createSourceSchema, updateSourceSchema and formatSourceRow in api/src/routes/sources.ts read and
// write them.

func TestSourceVerificationFieldsDecode(t *testing.T) {
	srv := newRecordingServer(t,
		cannedResponse{status: 201, body: obj("source", obj("id", "src_1", "verificationMethod", "header",
			"verificationHeader", "x-webhook-token", "signingSecret", "tok_generated_0123456789abcdef", "rejectInvalidSignatures", true))},
		cannedResponse{body: obj("source", obj("id", "src_1", "verificationMethod", "bearer", "verificationHeader", nil))},
		cannedResponse{body: obj("sources", []interface{}{
			obj("id", "a", "verificationMethod", "signature", "verificationHeader", nil),
			obj("id", "b", "verificationMethod", "basic", "verificationHeader", nil),
			obj("id", "c", "verificationMethod", "mtls", "verificationHeader", nil), // a method this SDK doesn't know yet
			obj("id", "d"), // an API from before header auth
		}, "pagination", obj("total", 4, "page", 1, "pageSize", 20))},
	)
	c := New("k", WithBaseURL(srv.URL))
	ctx := context.Background()

	created, err := c.Sources.Create(ctx, &CreateSourceParams{
		Name: "Zapier", Slug: "zapier",
		VerificationMethod: Ptr(VerificationMethodHeader), VerificationHeader: Ptr("X-Webhook-Token"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if created.VerificationMethod != VerificationMethodHeader || created.VerificationHeader == nil ||
		*created.VerificationHeader != "x-webhook-token" || !created.RejectInvalidSignatures.Bool() {
		t.Errorf("Create: VerificationMethod = %q, VerificationHeader = %v, RejectInvalidSignatures = %v",
			created.VerificationMethod, created.VerificationHeader, created.RejectInvalidSignatures)
	}
	if got := string(srv.all()[0].Body); got != `{"name":"Zapier","slug":"zapier","verificationMethod":"header","verificationHeader":"X-Webhook-Token"}` {
		t.Errorf("Create body = %s", got)
	}

	got, err := c.Sources.Get(ctx, "src_1")
	if err != nil {
		t.Fatal(err)
	}
	if got.VerificationMethod != VerificationMethodBearer || got.VerificationHeader != nil {
		t.Errorf("Get: VerificationMethod = %q, VerificationHeader = %v, want bearer and nil", got.VerificationMethod, got.VerificationHeader)
	}

	page, err := c.Sources.List(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []SourceVerificationMethod{VerificationMethodSignature, VerificationMethodBasic, "mtls", ""}
	for i, s := range page.Data {
		if s.VerificationMethod != want[i] || s.VerificationHeader != nil {
			t.Errorf("List[%d]: VerificationMethod = %q, VerificationHeader = %v, want %q and nil", i, s.VerificationMethod, s.VerificationHeader, want[i])
		}
	}
	if b := string(mustMarshal(t, page.Data[2])); !strings.Contains(b, `"verificationMethod":"mtls"`) {
		t.Errorf("re-marshalled source lost its verificationMethod: %s", b)
	}
}

// Both fields are sent only when set, on create and update; a null header goes out only through
// Clear, which is how this SDK sends every explicit null.
func TestSourceVerificationFieldsSentOnlyWhenSet(t *testing.T) {
	for _, tc := range []struct {
		name   string
		params any
		want   string // the exact body
	}{
		{"create without", &CreateSourceParams{Name: "n", Slug: "s"}, `{"name":"n","slug":"s"}`},
		{"create bearer", &CreateSourceParams{Name: "n", Slug: "s", VerificationMethod: Ptr(VerificationMethodBearer)},
			`{"name":"n","slug":"s","verificationMethod":"bearer"}`},
		{"create basic with a credential", &CreateSourceParams{Name: "n", Slug: "s", VerificationMethod: Ptr(VerificationMethodBasic), SigningSecret: Ptr("svc:pa55-w0rd-Long-Enough")},
			`{"name":"n","slug":"s","signingSecret":"svc:pa55-w0rd-Long-Enough","verificationMethod":"basic"}`},
		{"update without", &UpdateSourceParams{Name: Ptr("n")}, `{"name":"n"}`},
		{"update to bearer", &UpdateSourceParams{VerificationMethod: Ptr(VerificationMethodBearer)}, `{"verificationMethod":"bearer"}`},
		{"update the header", &UpdateSourceParams{VerificationHeader: Ptr("X-Token")}, `{"verificationHeader":"X-Token"}`},
		{"update to signature, clearing the header", &UpdateSourceParams{
			VerificationMethod: Ptr(VerificationMethodSignature), SigningSecret: Ptr("whsec_x"),
			Clear: []SourceField{SourceVerificationHeader},
		}, `{"signingSecret":"whsec_x","verificationHeader":null,"verificationMethod":"signature"}`},
		{"an unknown method goes out as is", &UpdateSourceParams{VerificationMethod: Ptr(SourceVerificationMethod("mtls"))}, `{"verificationMethod":"mtls"}`},
	} {
		if got := string(mustMarshal(t, tc.params)); got != tc.want {
			t.Errorf("%s:\n got %s\nwant %s", tc.name, got, tc.want)
		}
	}

	// Clearing a header that is also set is refused before anything is sent.
	if _, err := json.Marshal(UpdateSourceParams{VerificationHeader: Ptr("X-Token"), Clear: []SourceField{SourceVerificationHeader}}); err == nil {
		t.Error("Clear and VerificationHeader together marshalled without an error")
	}
	// verificationMethod has no null in the API's schema.
	if _, err := json.Marshal(UpdateSourceParams{Clear: []SourceField{"verificationMethod"}}); err == nil {
		t.Error("Clear accepted verificationMethod, which the API does not take a null for")
	}
}

// The API answers header-auth refusals with a 400 and a message (no code); both survive.
func TestSourceVerificationErrorsKeepMessage(t *testing.T) {
	msg := `verificationMethod "header" needs verificationHeader: the header the sender puts the token in, e.g. X-Webhook-Token.`
	srv := newRecordingServer(t, cannedResponse{status: 400, body: obj("error", msg)})
	err := New("k", WithBaseURL(srv.URL), WithMaxRetries(0)).Sources.Update(context.Background(), "src_1",
		&UpdateSourceParams{VerificationMethod: Ptr(VerificationMethodHeader)})
	var invalid *ValidationError
	if !errors.As(err, &invalid) || invalid.Message != msg || invalid.Status != 400 {
		t.Errorf("err = %v, want a *ValidationError carrying the API's message", err)
	}
}

// The credential is the signing secret, which WithDebug already redacts; the header name is not a
// secret and stays readable.
func TestSourceVerificationDebugRedaction(t *testing.T) {
	got := redactSecrets([]byte(`{"verificationMethod":"header","verificationHeader":"x-webhook-token","signingSecret":"tok_0123456789abcdef"}`))
	want := `{"verificationMethod":"header","verificationHeader":"x-webhook-token","signingSecret":"[REDACTED]"}`
	if got != want {
		t.Errorf("redactSecrets:\n got %s\nwant %s", got, want)
	}
}
