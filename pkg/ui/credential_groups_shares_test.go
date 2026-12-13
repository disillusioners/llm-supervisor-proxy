package ui

// Phase 3 leg LAPI-A2 — credential-group member_shares, GAPS ONLY.
//
// Already pinned by phase1_backend_test.go (NOT repeated here):
//   - POST populated → 201 + echo values (TestCredentialGroupSharesAPI_Phase1)
//   - GET detail / GET list PRESENCE of member_shares (same)
//   - PUT {}-clear echoes no member_shares key (same)
//   - legacy create key PRESENCE + absence of member_shares (LegacyShape)
//   - the five SINGLE-violation 400 strings (Rejections)
//
// Gaps this file closes:
//   1. PUT 40/60 → 200 AND the response body EQUALS the re-read stored
//      row (follow-up GET, full DeepEqual + exact 6-key set).
//   2. PUT key-omitted AND member_shares:null → stored shares preserved,
//      proven by a follow-up GET (not merely echo presence).
//   3. PUT {} → 200, no member_shares key, stored row is NULL (GET).
//   4. Legacy create → EXACTLY the 5-key set (count, not just presence).
//   5. Multi-violation rejection ORDER (per-member < unknown < missing <
//      sum-zero) with 400 and never 500.

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

const apiaGroupPath = "/fe/api/credential-groups"

func apiaCreatePool(t *testing.T, env *groupTestEnv, id string, shares map[string]int) {
	t.Helper()
	payload := map[string]any{
		"id": id, "name": "Pool", "provider": "openai",
		"members": []string{"cred-A", "cred-B"},
	}
	if shares != nil {
		payload["member_shares"] = phase1SharesBody(shares)
	}
	status, _, body := env.doJSON(t, http.MethodPost, apiaGroupPath, payload)
	if status != http.StatusCreated {
		t.Fatalf("POST %s status = %d, want 201 (body=%s)", id, status, string(body))
	}
}

func apiaPut(t *testing.T, env *groupTestEnv, id string, payload map[string]any) (int, []byte) {
	t.Helper()
	status, _, body := env.doJSON(t, http.MethodPut, apiaGroupPath+"/"+id, payload)
	return status, body
}

func apiaGet(t *testing.T, env *groupTestEnv, id string) map[string]any {
	t.Helper()
	status, _, body := env.doJSON(t, http.MethodGet, apiaGroupPath+"/"+id, nil)
	if status != http.StatusOK {
		t.Fatalf("GET %s status = %d, want 200 (body=%s)", id, status, string(body))
	}
	return phase1DecodeGroup(t, body)
}

func apiaWantKeys(t *testing.T, label string, got map[string]any, want ...string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s key count = %d, want %d (body=%v)", label, len(got), len(want), got)
	}
	for _, k := range want {
		if _, ok := got[k]; !ok {
			t.Fatalf("%s missing key %q (body=%v)", label, k, got)
		}
	}
}

// (1) PUT replace: the response is the RE-READ stored row — byte-for-byte
// equal (as decoded JSON) to a follow-up GET, with the exact 6-key set.
func TestAPIA_PUTReplaceEchoEqualsRereadRow(t *testing.T) {
	env := newGroupTestEnv(t)
	env.seedCredential(t, "cred-A", "openai", "http://a")
	env.seedCredential(t, "cred-B", "openai", "http://b")
	apiaCreatePool(t, env, "apia-replace", map[string]int{"cred-A": 60, "cred-B": 40})

	status, putBody := apiaPut(t, env, "apia-replace", map[string]any{
		"name": "Pool", "provider": "openai", "members": []string{"cred-A", "cred-B"},
		"member_shares": phase1SharesBody(map[string]int{"cred-A": 40, "cred-B": 60}),
	})
	if status != http.StatusOK {
		t.Fatalf("PUT status = %d, want 200 (body=%s)", status, string(putBody))
	}
	echo := phase1DecodeGroup(t, putBody)
	stored := apiaGet(t, env, "apia-replace")
	apiaWantKeys(t, "PUT echo", echo, "id", "name", "provider", "members", "member_shares", "used_by")
	apiaWantKeys(t, "GET stored", stored, "id", "name", "provider", "members", "member_shares", "used_by")
	if !reflect.DeepEqual(echo, stored) {
		t.Fatalf("PUT echo != re-read stored row\n echo=%v\n get =%v", echo, stored)
	}
	shares, _ := stored["member_shares"].(map[string]any)
	if shares["cred-A"] != float64(40) || shares["cred-B"] != float64(60) {
		t.Fatalf("stored shares = %v, want {cred-A:40 cred-B:60}", stored["member_shares"])
	}
}

// (2) Old-client writes (key omitted / explicit null) must PRESERVE the
// stored shares — proven by a follow-up GET, and the echo is the re-read row.
func TestAPIA_PUTPreserveOmittedAndNull(t *testing.T) {
	env := newGroupTestEnv(t)
	env.seedCredential(t, "cred-A", "openai", "http://a")
	env.seedCredential(t, "cred-B", "openai", "http://b")
	apiaCreatePool(t, env, "apia-preserve", map[string]int{"cred-A": 60, "cred-B": 40})

	cases := []struct {
		name    string
		payload map[string]any
	}{
		{"omitted", map[string]any{
			"name": "Renamed", "provider": "openai", "members": []string{"cred-A", "cred-B"},
		}},
		{"explicit-null", map[string]any{
			"name": "Renamed2", "provider": "openai", "members": []string{"cred-A", "cred-B"},
			"member_shares": nil,
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, putBody := apiaPut(t, env, "apia-preserve", tc.payload)
			if status != http.StatusOK {
				t.Fatalf("%s PUT status = %d, want 200 (body=%s)", tc.name, status, string(putBody))
			}
			echo := phase1DecodeGroup(t, putBody)
			stored := apiaGet(t, env, "apia-preserve")
			if !reflect.DeepEqual(echo, stored) {
				t.Fatalf("%s: echo != re-read stored row\n echo=%v\n get =%v", tc.name, echo, stored)
			}
			shares, ok := stored["member_shares"].(map[string]any)
			if !ok || shares["cred-A"] != float64(60) || shares["cred-B"] != float64(40) {
				t.Fatalf("%s: stored shares = %v, want preserved {cred-A:60 cred-B:40}", tc.name, stored["member_shares"])
			}
		})
	}
}

// (3) PUT {} — explicit clear: 200, no member_shares key anywhere, and the
// STORED row is legacy (5 keys) as read back by GET.
func TestAPIA_PUTClearStoresNull(t *testing.T) {
	env := newGroupTestEnv(t)
	env.seedCredential(t, "cred-A", "openai", "http://a")
	env.seedCredential(t, "cred-B", "openai", "http://b")
	apiaCreatePool(t, env, "apia-clear", map[string]int{"cred-A": 60, "cred-B": 40})

	status, putBody := apiaPut(t, env, "apia-clear", map[string]any{
		"name": "Pool", "provider": "openai", "members": []string{"cred-A", "cred-B"},
		"member_shares": phase1SharesBody(map[string]int{}),
	})
	if status != http.StatusOK {
		t.Fatalf("PUT clear status = %d, want 200 (body=%s)", status, string(putBody))
	}
	echo := phase1DecodeGroup(t, putBody)
	apiaWantKeys(t, "PUT clear echo", echo, "id", "name", "provider", "members", "used_by")
	stored := apiaGet(t, env, "apia-clear")
	apiaWantKeys(t, "GET after clear", stored, "id", "name", "provider", "members", "used_by")
	if !reflect.DeepEqual(echo, stored) {
		t.Fatalf("PUT clear echo != re-read stored row\n echo=%v\n get =%v", echo, stored)
	}
}

// (4) Legacy create — EXACTLY the day-1 five-key set (no extra key slipped in).
func TestAPIA_LegacyCreateExactKeySet(t *testing.T) {
	env := newGroupTestEnv(t)
	env.seedCredential(t, "cred-A", "openai", "http://a")
	env.seedCredential(t, "cred-B", "openai", "http://b")

	status, _, body := env.doJSON(t, http.MethodPost, apiaGroupPath, map[string]any{
		"id": "apia-legacy", "name": "Legacy", "provider": "openai",
		"members": []string{"cred-A", "cred-B"},
	})
	if status != http.StatusCreated {
		t.Fatalf("POST status = %d, want 201 (body=%s)", status, string(body))
	}
	created := phase1DecodeGroup(t, body)
	apiaWantKeys(t, "legacy create", created, "id", "name", "provider", "members", "used_by")
}

// (5) Deterministic multi-violation ORDER: per-member (neg, ceiling) <
// unknown < missing < sum-zero. Always 400 — never 500.
func TestAPIA_RejectionOrderDeterministic(t *testing.T) {
	env := newGroupTestEnv(t)
	env.seedCredential(t, "cred-A", "openai", "http://a")
	env.seedCredential(t, "cred-B", "openai", "http://b")

	post := func(id string, shares map[string]int) (int, string) {
		status, _, body := env.doJSON(t, http.MethodPost, apiaGroupPath, map[string]any{
			"id": id, "name": id, "provider": "openai",
			"members":       []string{"cred-A", "cred-B"},
			"member_shares": phase1SharesBody(shares),
		})
		var envelope struct {
			Error string `json:"error"`
		}
		if err := json.Unmarshal(body, &envelope); err != nil {
			t.Fatalf("decode error envelope for %s: %v (body=%s)", id, err, string(body))
		}
		return status, envelope.Error
	}

	cases := []struct {
		name   string
		shares map[string]int
		want   string
	}{
		// negative on a member beats unknown("ghost") and missing(cred-B).
		{"per-member-negative-first", map[string]int{"cred-A": -1, "ghost": 5},
			`credential group share for member "cred-A" must be >= 0, got -1`},
		// ceiling on a member beats unknown("ghost") and missing(cred-B).
		{"per-member-ceiling-first", map[string]int{"cred-A": 1000000001, "ghost": 5},
			`credential group share for member "cred-A" must be <= 1000000000, got 1000000001`},
		// unknown beats missing.
		{"unknown-before-missing", map[string]int{"cred-A": 60, "ghost": 5},
			`credential group shares reference unknown member "ghost"`},
		// missing beats sum-zero (cred-A:0 is a legal parked share).
		{"missing-before-sum-zero", map[string]int{"cred-A": 0},
			`credential group member "cred-B" is missing a share (shares must cover exactly the current members)`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			id := "apia-order-" + tc.name
			status, msg := post(id, tc.shares)
			if status == http.StatusInternalServerError {
				t.Fatalf("status = 500 — this violation must be a 400 (msg=%s)", msg)
			}
			if status != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400 (msg=%s)", status, msg)
			}
			if !strings.Contains(msg, tc.want) {
				t.Fatalf("error = %q, want substring %q", msg, tc.want)
			}
			if env.mgr.GetCredentialGroup(id) != nil {
				t.Fatalf("rejected group %s was persisted", id)
			}
		})
	}
}
