package providers

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/disillusioners/llm-supervisor-proxy/pkg/bufferstore"
)

// =============================================================================
// Error translation (T1.13 / D5 / D-9).
//
// Two carriers, one type: an HTTP-level failure is returned from the entry
// point as a *ProviderError (the executor type-asserts it directly to seed
// the stored status), and a failure inside the stream arrives as an error
// StreamEvent whose Error IS the *ProviderError (errors.As / direct
// assertion both recover it).
//
// In-stream fixtures use only error codes and types OpenAI publishes. The
// status pairing is the published one (see responsesErrorStatusByCode); a
// code with no published pairing keeps the 502 event-implied default.
// =============================================================================

// modelNotInPlanMessage is the OpenCode Go entitlement vocabulary the v209
// incident made load-bearing (cred_failover_class.go notInPlanMarkers).
const modelNotInPlanMessage = "Model hy4-flash-free isn't included in OpenCode Go"

// httpErrorExpectation is one row of the HTTP error table.
type httpErrorExpectation struct {
	name       string
	status     int
	retryAfter string
	body       string
	wantMsg    string
	wantType   string
	wantCode   string
	wantRetry  bool
	wantAfter  time.Duration
}

// newTestBufferStore builds a throwaway debug buffer store.
func newTestBufferStore(t *testing.T) *bufferstore.BufferStore {
	t.Helper()
	store, err := bufferstore.New(t.TempDir(), 0)
	if err != nil {
		t.Fatalf("bufferstore.New: %v", err)
	}
	return store
}

func TestResponsesError_HTTPStatusTable(t *testing.T) {
	cases := []httpErrorExpectation{
		{
			name:      "400 request error",
			status:    http.StatusBadRequest,
			body:      `{"error":{"message":"Invalid value for 'input'.","type":"invalid_request_error","param":"input","code":null}}`,
			wantMsg:   "Invalid value for 'input'.",
			wantType:  "invalid_request_error",
			wantRetry: false,
		},
		{
			name:      "413 is client-attributable and not retryable",
			status:    http.StatusRequestEntityTooLarge,
			body:      `{"error":{"message":"Request body too large"}}`,
			wantMsg:   "Request body too large",
			wantRetry: false,
		},
		{
			// Published pair (rate-limits guide): 429 rate_limit_error slow_down.
			name:       "429 with Retry-After",
			status:     http.StatusTooManyRequests,
			retryAfter: "7",
			body:       `{"error":{"message":"Rate limit reached for requests","type":"rate_limit_error","param":null,"code":"slow_down"}}`,
			wantMsg:    "Rate limit reached for requests",
			wantType:   "rate_limit_error",
			wantCode:   "slow_down",
			wantRetry:  true,
			wantAfter:  7 * time.Second,
		},
		{
			name:      "500 server error",
			status:    http.StatusInternalServerError,
			body:      `{"error":{"message":"The server had an error while processing your request."}}`,
			wantMsg:   "The server had an error while processing your request.",
			wantRetry: true,
		},
		{
			// Published pair (error-codes guide): 503 service_unavailable_error
			// server_is_overloaded.
			name:      "503 overloaded",
			status:    http.StatusServiceUnavailable,
			body:      `{"error":{"message":"The model is temporarily overloaded. Please retry your request after a brief delay.","type":"service_unavailable_error","param":null,"code":"server_is_overloaded"}}`,
			wantMsg:   "The model is temporarily overloaded. Please retry your request after a brief delay.",
			wantType:  "service_unavailable_error",
			wantCode:  "server_is_overloaded",
			wantRetry: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if tc.retryAfter != "" {
					w.Header().Set("Retry-After", tc.retryAfter)
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			t.Cleanup(srv.Close)
			rp := responsesProviderAt(t, srv)
			req := &ChatCompletionRequest{Model: "gpt-test", Messages: []ChatMessage{{Role: "user", Content: "hi"}}}

			// Non-stream: the entry point returns the *ProviderError itself
			// (handleInternalNonStream type-asserts it directly).
			_, err := rp.ChatCompletion(context.Background(), req)
			assertProviderError(t, rp, err, tc)

			// Stream: an HTTP-level failure is likewise returned before any
			// event exists — never as an in-band event.
			events, err := rp.StreamChatCompletion(context.Background(), req)
			if err == nil {
				for range events {
				}
				t.Fatal("StreamChatCompletion returned a channel for an HTTP-level failure")
			}
			assertProviderError(t, rp, err, tc)
		})
	}
}

// assertProviderError checks a non-stream error against the table row: it
// must be the typed error (direct assertion AND errors.As) with the status,
// the decoded message / type / code, the retryability and Retry-After.
func assertProviderError(t *testing.T, rp *ResponsesProvider, err error, want httpErrorExpectation) {
	t.Helper()
	providerErr, ok := err.(*ProviderError)
	if !ok || providerErr == nil {
		t.Fatalf("err = %v (%T), want a direct *ProviderError", err, err)
	}
	var viaAs *ProviderError
	if !errors.As(error(providerErr), &viaAs) || viaAs != providerErr {
		t.Fatalf("errors.As must recover the same *ProviderError")
	}
	if providerErr.StatusCode != want.status {
		t.Errorf("StatusCode = %d, want %d", providerErr.StatusCode, want.status)
	}
	if providerErr.Message != want.wantMsg {
		t.Errorf("Message = %q, want %q", providerErr.Message, want.wantMsg)
	}
	if providerErr.ErrorType != want.wantType || providerErr.ErrorCode != want.wantCode {
		t.Errorf("ErrorType/ErrorCode = %q/%q, want %q/%q", providerErr.ErrorType, providerErr.ErrorCode, want.wantType, want.wantCode)
	}
	if providerErr.Retryable != want.wantRetry {
		t.Errorf("Retryable = %v, want %v", providerErr.Retryable, want.wantRetry)
	}
	if providerErr.RetryAfter != want.wantAfter {
		t.Errorf("RetryAfter = %v, want %v", providerErr.RetryAfter, want.wantAfter)
	}
	if providerErr.Provider != "openai" {
		t.Errorf("Provider = %q, want the real provider type", providerErr.Provider)
	}
	if rp.IsRetryable(err) != want.wantRetry {
		t.Errorf("IsRetryable = %v, want %v (it must agree with Retryable)", rp.IsRetryable(err), want.wantRetry)
	}
}

// TestResponsesError_NonJSONBodyFallsBackToRaw: a body that is not the
// error envelope still reaches the classifiers as the raw text.
func TestResponsesError_NonJSONBodyFallsBackToRaw(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte("<html>502 Bad Gateway</html>"))
	}))
	t.Cleanup(srv.Close)
	_, err := responsesProviderAt(t, srv).ChatCompletion(context.Background(), &ChatCompletionRequest{Model: "m"})
	providerErr, ok := err.(*ProviderError)
	if !ok {
		t.Fatalf("err = %v (%T), want *ProviderError", err, err)
	}
	if providerErr.Message != "<html>502 Bad Gateway</html>" || providerErr.StatusCode != 502 || !providerErr.Retryable {
		t.Errorf("providerErr = %+v, want raw body / 502 / retryable", providerErr)
	}
}

// TestResponsesError_NetworkError: a transport failure is a retryable typed
// error from both entry points (no HTTP status exists).
func TestResponsesError_NetworkError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	rp := responsesProviderAt(t, srv)
	srv.Close() // nothing listens any more
	req := &ChatCompletionRequest{Model: "m"}

	_, err := rp.ChatCompletion(context.Background(), req)
	providerErr, ok := err.(*ProviderError)
	if !ok || !providerErr.Retryable || providerErr.StatusCode != 0 {
		t.Fatalf("ChatCompletion network err = %v (%T), want a retryable *ProviderError with no HTTP status", err, err)
	}
	_, err = rp.StreamChatCompletion(context.Background(), req)
	providerErr, ok = err.(*ProviderError)
	if !ok || !providerErr.Retryable {
		t.Fatalf("StreamChatCompletion network err = %v (%T), want a retryable *ProviderError", err, err)
	}
}

// TestResponsesError_InStreamFailed_IsTyped: a response.failed / error event
// after the HTTP exchange succeeded becomes an error event whose Error is the
// *ProviderError. The contract for the executor: recover it with a direct
// type assertion or errors.As — do NOT reduce it to a string.
func TestResponsesError_InStreamFailed_IsTyped(t *testing.T) {
	cases := []struct {
		name       string
		frames     []string
		wantStatus int
		wantMsg    string
		wantType   string
		wantCode   string
		wantRetry  bool
	}{
		{
			name:       "published response.failed example: server_error (no published HTTP pairing ⇒ 502)",
			frames:     []string{`data: {"type":"response.failed","response":{"id":"resp_123","object":"response","created_at":1740855869,"status":"failed","completed_at":null,"error":{"code":"server_error","message":"The model failed to generate a response."},"incomplete_details":null,"output":[]},"sequence_number":1}`},
			wantStatus: 502,
			wantMsg:    "The model failed to generate a response.",
			wantCode:   "server_error",
			wantRetry:  true,
		},
		{
			name:       "rate_limit_error / slow_down ⇒ 429",
			frames:     []string{`data: {"type":"response.failed","response":{"id":"resp_1","status":"failed","error":{"code":"slow_down","message":"Rate limit reached for requests","type":"rate_limit_error"}},"sequence_number":1}`},
			wantStatus: 429,
			wantMsg:    "Rate limit reached for requests",
			wantType:   "rate_limit_error",
			wantCode:   "slow_down",
			wantRetry:  true,
		},
		{
			name:       "service_unavailable_error / server_is_overloaded ⇒ 503",
			frames:     []string{`data: {"type":"response.failed","response":{"id":"resp_1","status":"failed","error":{"code":"server_is_overloaded","message":"The model is temporarily overloaded.","type":"service_unavailable_error"}},"sequence_number":1}`},
			wantStatus: 503,
			wantMsg:    "The model is temporarily overloaded.",
			wantType:   "service_unavailable_error",
			wantCode:   "server_is_overloaded",
			wantRetry:  true,
		},
		{
			name:       "type-only pairing: rate_limit_error ⇒ 429",
			frames:     []string{`data: {"type":"response.failed","response":{"id":"resp_1","status":"failed","error":{"code":null,"message":"slow down","type":"rate_limit_error"}},"sequence_number":1}`},
			wantStatus: 429,
			wantMsg:    "slow down",
			wantType:   "rate_limit_error",
			wantRetry:  true,
		},
		{
			name:       "credit_balance_exhausted ⇒ 429 (error-codes guide row)",
			frames:     []string{`data: {"type":"response.failed","response":{"id":"resp_1","status":"failed","error":{"code":"credit_balance_exhausted","message":"You exceeded your current quota"}},"sequence_number":1}`},
			wantStatus: 429,
			wantMsg:    "You exceeded your current quota",
			wantCode:   "credit_balance_exhausted",
			wantRetry:  true,
		},
		{
			name:       "flat error event (published example) ⇒ 502, code carried",
			frames:     []string{`data: {"type":"error","code":"ERR_SOMETHING","message":"Something went wrong","param":null,"sequence_number":1}`},
			wantStatus: 502,
			wantMsg:    "Something went wrong",
			wantCode:   "ERR_SOMETHING",
			wantRetry:  true,
		},
		{
			name:       "nested error object ⇒ 502",
			frames:     []string{`data: {"type":"error","error":{"code":"gateway_code","message":"gateway says no","type":"gateway_error"},"sequence_number":1}`},
			wantStatus: 502,
			wantMsg:    "gateway says no",
			wantType:   "gateway_error",
			wantCode:   "gateway_code",
			wantRetry:  true,
		},
		{
			name:       "numeric code is carried as a string (gateways emit numeric codes)",
			frames:     []string{`data: {"type":"error","code":429,"message":"numeric"}`},
			wantStatus: 502,
			wantMsg:    "numeric",
			wantCode:   "429",
			wantRetry:  true,
		},
		{
			name:       "no error object ⇒ the raw event JSON is the message",
			frames:     []string{`data: {"type":"response.failed","response":{"id":"resp_1","status":"failed","error":null},"sequence_number":1}`},
			wantStatus: 502,
			wantMsg:    `{"type":"response.failed","response":{"id":"resp_1","status":"failed","error":null},"sequence_number":1}`,
			wantRetry:  true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			events := collectStream(t, responsesStreamServer(t, sseBody(tc.frames...)))
			if len(events) != 1 {
				t.Fatalf("events = %s, want exactly one error event", summarizeEvents(events))
			}
			last := events[0]
			if last.Type != "error" {
				t.Fatalf("event = %q, want error", last.Type)
			}
			providerErr, ok := last.Error.(*ProviderError)
			if !ok || providerErr == nil {
				t.Fatalf("StreamEvent.Error = %v (%T), want the *ProviderError itself", last.Error, last.Error)
			}
			var viaAs *ProviderError
			if !errors.As(last.Error, &viaAs) || viaAs != providerErr {
				t.Fatalf("errors.As must recover the same *ProviderError")
			}
			if providerErr.StatusCode != tc.wantStatus {
				t.Errorf("StatusCode = %d, want %d", providerErr.StatusCode, tc.wantStatus)
			}
			if providerErr.Message != tc.wantMsg {
				t.Errorf("Message = %q, want %q", providerErr.Message, tc.wantMsg)
			}
			if providerErr.ErrorType != tc.wantType || providerErr.ErrorCode != tc.wantCode {
				t.Errorf("ErrorType/ErrorCode = %q/%q, want %q/%q", providerErr.ErrorType, providerErr.ErrorCode, tc.wantType, tc.wantCode)
			}
			if providerErr.Retryable != tc.wantRetry {
				t.Errorf("Retryable = %v, want %v", providerErr.Retryable, tc.wantRetry)
			}
			if providerErr.Provider != "openai" {
				t.Errorf("Provider = %q, want the real provider type", providerErr.Provider)
			}
		})
	}
}

// TestResponsesError_InStream_UnpublishedCodesKeep502 pins the boundary of
// the code → status table: Responses-specific codes OpenAI publishes WITHOUT
// an HTTP pairing are not mapped (inventing a pairing would advance-block or
// misclassify). rate_limit_exceeded still classifies as a rate limit through
// the code vocabulary, independent of the status.
func TestResponsesError_InStream_UnpublishedCodesKeep502(t *testing.T) {
	for _, code := range []string{"rate_limit_exceeded", "invalid_prompt", "invalid_image", "vector_store_timeout"} {
		events := collectStream(t, responsesStreamServer(t, sseBody(
			`data: {"type":"response.failed","response":{"id":"resp_1","status":"failed","error":{"code":"`+code+`","message":"m"}},"sequence_number":1}`,
		)))
		providerErr, ok := events[len(events)-1].Error.(*ProviderError)
		if !ok {
			t.Fatalf("%s: error = %v (%T)", code, events[len(events)-1].Error, events[len(events)-1].Error)
		}
		if providerErr.StatusCode != 502 || providerErr.ErrorCode != code {
			t.Errorf("%s: providerErr = %+v, want the unmapped 502 default with the code carried", code, providerErr)
		}
		switch providerErr.StatusCode {
		case 400, 413, 415, 422:
			t.Errorf("%s: must not be advance-blocked on an invented pairing", code)
		}
		if code == "rate_limit_exceeded" && !IsRateLimitError(error(providerErr)) {
			t.Errorf("rate_limit_exceeded must still classify as a rate limit through the code vocabulary")
		}
	}
}

// TestResponsesError_ModelNotInPlanMessageReachable: the message-carried
// classification (isModelNotInPlanBody → isModelNotInPlanRejection) reads
// ProviderError.Message, so the upstream's own text must reach it on both
// the HTTP path (status 400, where the carve-out is keyed) and the in-stream
// path.
func TestResponsesError_ModelNotInPlanMessageReachable(t *testing.T) {
	const body = `{"error":{"message":"` + modelNotInPlanMessage + `","type":"invalid_request_error","param":null,"code":null}}`
	_, err := responsesProviderAt(t, responsesServer(t, http.StatusBadRequest, body)).ChatCompletion(context.Background(), &ChatCompletionRequest{Model: "m"})
	providerErr, ok := err.(*ProviderError)
	if !ok {
		t.Fatalf("err = %v (%T), want *ProviderError", err, err)
	}
	if providerErr.StatusCode != 400 || providerErr.Message != modelNotInPlanMessage {
		t.Errorf("providerErr = status %d / message %q, want 400 / the upstream message", providerErr.StatusCode, providerErr.Message)
	}

	events := collectStream(t, responsesStreamServer(t, sseBody(
		`data: {"type":"response.failed","response":{"id":"resp_1","status":"failed","error":{"code":"invalid_prompt","message":"`+modelNotInPlanMessage+`"}},"sequence_number":1}`,
	)))
	streamErr, ok := events[len(events)-1].Error.(*ProviderError)
	if !ok {
		t.Fatalf("in-stream error = %v (%T)", events[len(events)-1].Error, events[len(events)-1].Error)
	}
	if !strings.Contains(streamErr.Message, "isn't included in") {
		t.Errorf("in-stream Message = %q, must carry the upstream vocabulary", streamErr.Message)
	}
}

// TestResponsesError_ProviderNameIsRealType: errors built by the responses
// provider carry the real provider identity, not the base's "openai".
func TestResponsesError_ProviderNameIsRealType(t *testing.T) {
	srv := responsesServer(t, http.StatusBadRequest, `{"error":{"message":"nope"}}`)
	provider, err := NewProviderWithAPIType("opencode-go", "k", srv.URL, APITypeResponses)
	if err != nil {
		t.Fatalf("NewProviderWithAPIType: %v", err)
	}
	_, err = provider.ChatCompletion(context.Background(), &ChatCompletionRequest{Model: "m"})
	providerErr, ok := err.(*ProviderError)
	if !ok {
		t.Fatalf("err = %v (%T)", err, err)
	}
	if providerErr.Provider != "opencode-go" || providerErr.Error() != "opencode-go: nope" {
		t.Errorf("providerErr = %+v / %q, want Provider opencode-go", providerErr, providerErr.Error())
	}
}

// TestResponsesError_HTTPErrorSavesWireBody: when a debug context is
// attached, the saved artifact is the outbound RESPONSES wire body (what the
// provider actually sent), under the base's <requestID>_provider_request id.
func TestResponsesError_HTTPErrorSavesWireBody(t *testing.T) {
	store := newTestBufferStore(t)
	rp := responsesProviderAt(t, responsesServer(t, http.StatusBadRequest, `{"error":{"message":"nope"}}`))
	rp.SetDebugContext(store, "req-42")
	_, err := rp.ChatCompletion(context.Background(), &ChatCompletionRequest{Model: "m", Messages: []ChatMessage{{Role: "user", Content: "hi"}}})
	providerErr, ok := err.(*ProviderError)
	if !ok {
		t.Fatalf("err = %v (%T)", err, err)
	}
	if providerErr.BufferID != "req-42_provider_request" {
		t.Fatalf("BufferID = %q, want req-42_provider_request", providerErr.BufferID)
	}
	saved, err := store.Get(providerErr.BufferID)
	if err != nil {
		t.Fatalf("saved buffer: %v", err)
	}
	for _, want := range []string{`"store": false`, `"include": [`, `"reasoning.encrypted_content"`, `"input": [`} {
		if !strings.Contains(string(saved), want) {
			t.Errorf("saved artifact lacks %s: %s", want, saved)
		}
	}
	if strings.Contains(string(saved), "chat/completions") {
		t.Errorf("saved artifact must be the responses wire body: %s", saved)
	}
}
