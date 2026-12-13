package ui

// Phase 1 (backend) focused correctness tests — credential-group
// internal shares, ADMIN API surface: the three-case payload contract
// (nil=preserve / {}=clear / populated=replace), the exact 400
// strings, and the legacy five-key echo shape. The tester owns the
// full AC-06 matrix and the browser recipe.

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func phase1SharesBody(m map[string]int) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func phase1DecodeGroup(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var g map[string]any
	if err := json.Unmarshal(body, &g); err != nil {
		t.Fatalf("decode body: %v (body=%s)", err, string(body))
	}
	return g
}

// TestCredentialGroupSharesAPI_Phase1 pins the API contract end to end
// on the real DB-backed store.
func TestCredentialGroupSharesAPI_Phase1(t *testing.T) {
	env := newGroupTestEnv(t)
	env.seedCredential(t, "cred-A", "openai", "http://a")
	env.seedCredential(t, "cred-B", "openai", "http://b")

	// (1) POST populated → 201, response echoes the shares (re-read row).
	status, _, body := env.doJSON(t, http.MethodPost, "/fe/api/credential-groups", map[string]any{
		"id": "pool-1", "name": "Pool", "provider": "openai",
		"members": []string{"cred-A", "cred-B"},
		"member_shares": phase1SharesBody(map[string]int{
			"cred-B": 40, "cred-A": 60,
		}),
	})
	if status != http.StatusCreated {
		t.Fatalf("POST status = %d, want 201 (body=%s)", status, string(body))
	}
	created := phase1DecodeGroup(t, body)
	shares, ok := created["member_shares"].(map[string]any)
	if !ok || shares["cred-A"] != float64(60) || shares["cred-B"] != float64(40) {
		t.Fatalf("POST echo member_shares = %v, want {cred-A:60 cred-B:40} (re-read stored row)", created["member_shares"])
	}

	// GET detail + GET list both carry the shares.
	status, _, body = env.doJSON(t, http.MethodGet, "/fe/api/credential-groups/pool-1", nil)
	if status != http.StatusOK {
		t.Fatalf("GET detail status = %d (body=%s)", status, string(body))
	}
	detail := phase1DecodeGroup(t, body)
	if _, ok := detail["member_shares"]; !ok {
		t.Fatalf("GET detail missing member_shares: %s", string(body))
	}
	status, _, body = env.doJSON(t, http.MethodGet, "/fe/api/credential-groups", nil)
	if status != http.StatusOK {
		t.Fatalf("GET list status = %d", status)
	}
	var list []map[string]any
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatalf("GET list decode: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("GET list = %+v, want one group", list)
	}
	if _, ok := list[0]["member_shares"]; !ok {
		t.Fatalf("GET list element missing member_shares: %s", string(body))
	}

	// (2) PUT with an OMITTED key (old client) — stored shares are
	// PRESERVED and the response echoes the re-read row, not the request.
	status, _, body = env.doJSON(t, http.MethodPut, "/fe/api/credential-groups/pool-1", map[string]any{
		"name": "Renamed", "provider": "openai", "members": []string{"cred-A", "cred-B"},
	})
	if status != http.StatusOK {
		t.Fatalf("PUT omit status = %d (body=%s)", status, string(body))
	}
	echo := phase1DecodeGroup(t, body)
	shares, ok = echo["member_shares"].(map[string]any)
	if !ok || shares["cred-A"] != float64(60) || echo["name"] != "Renamed" {
		t.Fatalf("PUT omit echo = %v, want preserved shares + renamed", echo)
	}

	// (2b) PUT with explicit null behaves identically (null ≡ omitted).
	status, _, body = env.doJSON(t, http.MethodPut, "/fe/api/credential-groups/pool-1", map[string]any{
		"name": "Renamed2", "provider": "openai", "members": []string{"cred-A", "cred-B"},
		"member_shares": nil,
	})
	if status != http.StatusOK {
		t.Fatalf("PUT null status = %d (body=%s)", status, string(body))
	}
	echo = phase1DecodeGroup(t, body)
	if _, ok := echo["member_shares"]; !ok {
		t.Fatalf("PUT null echo lost the stored shares: %s", string(body))
	}

	// (3) PUT {} — explicit clear; the response omits the key entirely.
	status, _, body = env.doJSON(t, http.MethodPut, "/fe/api/credential-groups/pool-1", map[string]any{
		"name": "Pool", "provider": "openai", "members": []string{"cred-A", "cred-B"},
		"member_shares": phase1SharesBody(map[string]int{}),
	})
	if status != http.StatusOK {
		t.Fatalf("PUT clear status = %d (body=%s)", status, string(body))
	}
	echo = phase1DecodeGroup(t, body)
	shares = nil
	if v, present := echo["member_shares"]; present {
		shares, _ = v.(map[string]any)
	}
	if shares != nil {
		t.Fatalf("PUT clear echo still carries member_shares: %s", string(body))
	}

	// (4) populated PUT round-trip again for the replace case.
	status, _, body = env.doJSON(t, http.MethodPut, "/fe/api/credential-groups/pool-1", map[string]any{
		"name": "Pool", "provider": "openai", "members": []string{"cred-A", "cred-B"},
		"member_shares": phase1SharesBody(map[string]int{"cred-A": 30, "cred-B": 70}),
	})
	if status != http.StatusOK {
		t.Fatalf("PUT replace status = %d (body=%s)", status, string(body))
	}
	echo = phase1DecodeGroup(t, body)
	shares, _ = echo["member_shares"].(map[string]any)
	if shares["cred-B"] != float64(70) {
		t.Fatalf("PUT replace echo = %v, want {cred-A:30 cred-B:70}", echo["member_shares"])
	}
}

// TestCredentialGroupSharesAPI_LegacyShape pins the legacy echo: a
// group created WITHOUT shares produces exactly the day-1 five-key
// shape — no member_shares key anywhere.
func TestCredentialGroupSharesAPI_LegacyShape(t *testing.T) {
	env := newGroupTestEnv(t)
	env.seedCredential(t, "cred-A", "openai", "http://a")
	env.seedCredential(t, "cred-B", "openai", "http://b")

	status, _, body := env.doJSON(t, http.MethodPost, "/fe/api/credential-groups", map[string]any{
		"id": "legacy-1", "name": "Legacy", "provider": "openai",
		"members": []string{"cred-A", "cred-B"},
	})
	if status != http.StatusCreated {
		t.Fatalf("POST status = %d, want 201 (body=%s)", status, string(body))
	}
	created := phase1DecodeGroup(t, body)
	wantKeys := []string{"id", "name", "provider", "members", "used_by"}
	for _, key := range wantKeys {
		if _, ok := created[key]; !ok {
			t.Fatalf("legacy POST response missing %q: %s", key, string(body))
		}
	}
	if _, present := created["member_shares"]; present {
		t.Fatalf("legacy POST response gained member_shares: %s", string(body))
	}
}

// TestCredentialGroupSharesAPI_Rejections pins the exact 400 strings
// and deterministic order for every share violation.
func TestCredentialGroupSharesAPI_Rejections(t *testing.T) {
	env := newGroupTestEnv(t)
	env.seedCredential(t, "cred-A", "openai", "http://a")
	env.seedCredential(t, "cred-B", "openai", "http://b")

	post := func(id string, shares map[string]int) (int, string) {
		status, _, body := env.doJSON(t, http.MethodPost, "/fe/api/credential-groups", map[string]any{
			"id": id, "name": id, "provider": "openai",
			"members":       []string{"cred-A", "cred-B"},
			"member_shares": phase1SharesBody(shares),
		})
		var envelope struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(body, &envelope)
		return status, envelope.Error
	}

	cases := []struct {
		name    string
		id      string
		shares  map[string]int
		wantSub string
	}{
		{"all zero", "z1", map[string]int{"cred-A": 0, "cred-B": 0},
			"credential group shares sum to zero — at least one member must have a share > 0"},
		{"negative", "z2", map[string]int{"cred-A": -1, "cred-B": 2},
			`credential group share for member "cred-A" must be >= 0, got -1`},
		{"ceiling", "z3", map[string]int{"cred-A": 1000000001, "cred-B": 2},
			`credential group share for member "cred-A" must be <= 1000000000, got 1000000001`},
		{"missing (exact cover)", "z4", map[string]int{"cred-A": 60},
			`credential group member "cred-B" is missing a share (shares must cover exactly the current members)`},
		{"unknown member", "z5", map[string]int{"cred-A": 60, "cred-B": 40, "ghost": 1},
			`credential group shares reference unknown member "ghost"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, msg := post(tc.id, tc.shares)
			if status != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400 (msg=%s)", status, msg)
			}
			if !strings.Contains(msg, tc.wantSub) {
				t.Fatalf("error = %q, want substring %q", msg, tc.wantSub)
			}
			// Nothing persisted.
			if env.mgr.GetCredentialGroup(tc.id) != nil {
				t.Fatalf("rejected group %s was persisted", tc.id)
			}
		})
	}
}
