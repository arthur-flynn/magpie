package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/yetone/magpie/internal/provider"
)

// Factory's out-of-quota 402 is told as a 429 in the agent's own error
// shape, its words kept; every other 402, a served reply, another
// magpie's request and a non-agent path go as they came.
func TestFactoryQuotaToldAs429(t *testing.T) {
	payment := `{"error":{"message":"Factory: Payment required: your subscription payment failed"}}`
	send := func(path, ua string, status int, body string) *httptest.ResponseRecorder {
		t.Helper()
		h := factoryQuotaAs429(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Retry-After", "120")
			w.WriteHeader(status)
			io.WriteString(w, body)
		}))
		req := httptest.NewRequest("POST", path, nil)
		if ua != "" {
			req.Header.Set("User-Agent", ua)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	for _, c := range []struct {
		name, path, ua string
		status         int
		body           string
		want           int
		said           string
	}{
		{"factory standard, chat", "/v1/chat/completions", "", 402, factoryStandardOut, 429, "Factory: You've reached your weekly standard usage limit"},
		{"factory standard, responses", "/v1/responses", "", 402, factoryStandardOut, 429, "Factory: You've reached your weekly standard usage limit"},
		{"factory standard, messages", "/v1/messages", "", 402, factoryStandardOut, 429, "Factory: You've reached your weekly standard usage limit"},
		{"factory standard, gemini", "/v1beta/models/gemini-3:generateContent", "", 402, factoryStandardOut, 429, "Factory: You've reached your weekly standard usage limit"},
		{"factory standard, codex path", CodexPath + "/responses", "", 402, factoryStandardOut, 429, "Factory: You've reached your weekly standard usage limit"},
		{"factory core", "/v1/chat/completions", "", 402, `{"error":{"message":"Factory: You've reached your weekly Droid Core usage limit (resets in 3d 4h)."}}`, 429, "Droid Core usage limit"},
		{"factory payment", "/v1/chat/completions", "", 402, payment, 402, "payment failed"},
		{"a balance 402", "/v1/chat/completions", "", 402, `{"error":{"message":"Insufficient Balance","type":"x"}}`, 402, "Insufficient Balance"},
		{"copilot 402", "/v1/chat/completions", "", 402, `{"error":{"message":"payment required"}}`, 402, "payment required"},
		{"factory words with credit", "/v1/chat/completions", "", 402, `{"error":{"message":"Factory: You've reached your usage limit, please add credits"}}`, 402, "add credits"},
		{"a served reply", "/v1/chat/completions", "", 200, `{"id":"x"}`, 200, `{"id":"x"}`},
		{"another magpie", "/v1/chat/completions", "magpie/0.1.4732", 402, factoryStandardOut, 402, "standard usage limit"},
		{"not an agent API", "/v1/magpie/usage", "", 402, factoryStandardOut, 402, "standard usage limit"},
	} {
		rec := send(c.path, c.ua, c.status, c.body)
		if rec.Code != c.want || !strings.Contains(rec.Body.String(), c.said) {
			t.Errorf("%s: %d %s, want %d saying %q", c.name, rec.Code, rec.Body.String(), c.want, c.said)
		}
		if c.want == 429 && rec.Header().Get("Retry-After") != "" {
			t.Errorf("%s: told to wait %q", c.name, rec.Header().Get("Retry-After"))
		}
	}
}

// The 429 is written in the API's own shape, rate_limit_error for the
// OpenAI- and Anthropic-shaped ones and RESOURCE_EXHAUSTED for Gemini's.
func TestFactoryQuota429Shape(t *testing.T) {
	send := func(path string) *httptest.ResponseRecorder {
		t.Helper()
		h := factoryQuotaAs429(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(402)
			io.WriteString(w, factoryStandardOut)
		}))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("POST", path, nil))
		return rec
	}
	if rec := send("/v1/messages"); rec.Code != 429 || !strings.Contains(rec.Body.String(), `"type":"error"`) || !strings.Contains(rec.Body.String(), `"type":"rate_limit_error"`) {
		t.Errorf("messages: %d %s", rec.Code, rec.Body.String())
	}
	if rec := send("/v1/chat/completions"); rec.Code != 429 || !strings.Contains(rec.Body.String(), `"type":"rate_limit_error"`) || !strings.Contains(rec.Body.String(), `"code":null`) {
		t.Errorf("chat: %d %s", rec.Code, rec.Body.String())
	}
	rec := send("/v1beta/models/gemini-3:generateContent")
	var g struct {
		Error struct {
			Code    int
			Message string
			Status  string
		}
	}
	if json.Unmarshal(rec.Body.Bytes(), &g) != nil || rec.Code != 429 || g.Error.Code != 429 || g.Error.Status != "RESOURCE_EXHAUSTED" || !strings.Contains(g.Error.Message, "standard usage limit") {
		t.Errorf("gemini: %d %s", rec.Code, rec.Body.String())
	}
}

// Factory's out-of-quota 402 at the end of a request reaches the agent as
// a 429 while Recent calls keeps the 402 the vendor gave.
func TestFactoryQuota429EveryAccount(t *testing.T) {
	fresh(t)
	f := &fake{t: t, ctype: "application/json", code: 402, reply: factoryStandardOut}
	setup(t, provider.Chat, f)
	s := New()
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"fake/m1","messages":[{"role":"user","content":"hi"}]}`)))
	if rec.Code != 429 || !strings.Contains(rec.Body.String(), `"type":"rate_limit_error"`) || !strings.Contains(rec.Body.String(), "standard usage limit") {
		t.Fatalf("%d %s, want 429 rate_limit_error", rec.Code, rec.Body.String())
	}
	if r := s.Recent(); len(r) == 0 || r[0].Status != 402 {
		t.Fatalf("Recent calls: %+v, want the vendor's 402 kept", r)
	}
}
