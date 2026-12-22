package gateway

// A Factory account out of its plan's allowance answers 402 ("Factory:
// You've reached your 5-hour standard usage limit (resets in …)…"), which
// magpie already reads as out of quota (failQuota) and rests until the
// window it names. Agents don't retry a 402 the way they retry a 429:
// Claude Code and Codex stop on it, where a 429 is asked again with their
// own backoff. When the last thing an agent would be told is Factory's
// out-of-quota 402, it is told as a 429 in its own error shape instead,
// the vendor's words kept.
//
// Only Factory's quota 402 is rewritten: a 402 out of credit (money words,
// insufficient_quota), Copilot's "payment required", a key's balance, and
// every other vendor's 402 go as they came. magpie keeps what it knows:
// routing still rests the account out of quota, and Recent calls and the
// usage log keep the real status and words (this wraps outside counted
// and headerLogged). No Retry-After is sent, since an agent told to wait
// the window out would wait instead of asking again.
//
// Mibo's fleet (2026-12-22).

import (
	"net/http"

	"github.com/tidwall/gjson"

	"github.com/yetone/magpie/internal/lazyre"
	"github.com/yetone/magpie/internal/provider"
)

// factoryQuotaWords is how Factory's out-of-quota refusal names itself:
// its message prefix, its Standard pool's advice and its usage-limit
// words. Another vendor's 402 with the same words is still not Factory's.
var factoryQuotaWords = lazyre.New(`(?i)Factory:\s|Droid Core|standard usage limit`)

// factoryQuotaOut says status and body are Factory's refusal for a plan's
// allowance used up: a 402 read as out of quota (failure's failQuota, not
// out of credit) and in Factory's words.
func factoryQuotaOut(status int, body []byte) bool {
	if status != http.StatusPaymentRequired || !factoryQuotaWords.Match(wordsOf(body)) {
		return false
	}
	return failure(status, body) == failQuota
}

// factoryQuotaAs429 is next with Factory's out-of-quota 402 told as a 429
// in the agent's own error shape.
func factoryQuotaAs429(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proto, ok := signInProto(r)
		if !ok || magpieAsks(r) {
			// not an agent's error to rewrite: an admin path, or another
			// magpie's request (its rest is read from the 402)
			next.ServeHTTP(w, r)
			return
		}
		qw := &quotaAs429Writer{ResponseWriter: w, proto: proto}
		defer qw.release()
		next.ServeHTTP(qw, r)
	})
}

// quotaAs429Writer holds a 402's status until its body, which is what says
// whether it is Factory's out-of-quota refusal; told so, the body is
// dropped and a 429 with its message takes its place.
type quotaAs429Writer struct {
	http.ResponseWriter
	proto provider.Protocol
	held  int  // a 402's status, waiting for its body
	wrote bool // the status went
	told  bool // the 429 went: the rest of the answer is dropped
}

func (w *quotaAs429Writer) WriteHeader(code int) {
	if w.wrote || w.held != 0 {
		return
	}
	if code == http.StatusPaymentRequired {
		w.held = code
		return
	}
	w.wrote = true
	w.ResponseWriter.WriteHeader(code)
}

func (w *quotaAs429Writer) Write(b []byte) (int, error) {
	n := len(b)
	switch {
	case w.told:
		return n, nil
	case w.held != 0:
		if n == 0 {
			return 0, nil
		}
		code := w.held
		w.held = 0
		msg := ""
		if factoryQuotaOut(code, b) {
			msg = quotaAs429Message(b)
		}
		if msg == "" {
			w.wrote = true
			w.ResponseWriter.WriteHeader(code)
			if _, err := w.ResponseWriter.Write(b); err != nil {
				return 0, err
			}
			return n, nil
		}
		w.told = true
		w.tell(msg)
		return n, nil
	}
	w.wrote = true
	return w.ResponseWriter.Write(b)
}

// tell writes the 429 for a 402 whose status was held: no length, no
// encoding and no Retry-After from the refusal it replaces.
func (w *quotaAs429Writer) tell(msg string) {
	h := w.Header()
	h.Del("Content-Length")
	h.Del("Content-Encoding")
	h.Del("Content-Type")
	h.Del("Retry-After")
	h.Del("Retry-After-Ms")
	w.wrote = true
	writeErrorSaid(w.ResponseWriter, w.proto, http.StatusTooManyRequests, msg, nil, nil)
}

// quotaAs429Message is the message of an error body in the client's shape,
// "" when it has none to say.
func quotaAs429Message(body []byte) string {
	for _, k := range []string{"error.message", "error", "message"} {
		if v := topGet(body, k); v.Type == gjson.String && v.String() != "" {
			return v.String()
		}
	}
	return ""
}

func (w *quotaAs429Writer) Flush() {
	if w.held != 0 {
		w.wrote = true
		w.ResponseWriter.WriteHeader(w.held)
		w.held = 0
	}
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}

// Unwrap lets http.ResponseController and the websocket's Accept reach the
// connection's own writer (deadlines, Hijack).
func (w *quotaAs429Writer) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// release sends a 402 that never got a body, as it is.
func (w *quotaAs429Writer) release() {
	if w.wrote || w.held == 0 {
		return
	}
	code := w.held
	w.held = 0
	w.wrote = true
	w.ResponseWriter.WriteHeader(code)
}
