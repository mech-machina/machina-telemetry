package obs_test

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/mech-machina/machina-telemetry/obs"
)

func (h *harness) payload(t *testing.T, body string, selectors ...obs.Selector) []map[string]any {
	t.Helper()
	ctx, op := h.scope.Start(context.Background(), "call_tool", obs.Attrs(slog.String("call", "c-1")))
	op.Payload(ctx, []byte(body), selectors...)
	op.End(ctx, nil)
	return h.records(t, "payload")
}

// R12.
func TestPayloadSelection(t *testing.T) {
	tests := []struct {
		name      string
		setting   string
		selectors []obs.Selector
		logged    bool
	}{
		{"off by default", "", []obs.Selector{{Key: "account", Value: "a1"}}, false},
		{"no selectors passed", "account=a1", nil, false},
		{"other account", "account=a1", []obs.Selector{{Key: "account", Value: "a2"}}, false},
		{"other key", "account=a1", []obs.Selector{{Key: "run", Value: "a1"}}, false},
		{"match among several", "account=a1, run=r1", []obs.Selector{{Key: "account", Value: "a9"}, {Key: "run", Value: "r1"}}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t, slog.LevelInfo, obs.WithPayloads(tt.setting))
			records := h.payload(t, "hello", tt.selectors...)
			if got := len(records) == 1; got != tt.logged {
				t.Fatalf("records = %v", records)
			}
			if tt.logged {
				r := records[0]
				if r["level"] != "DEBUG" || r["payload"] != "hello" || r["selector"] != "run=r1" ||
					r["size"] != float64(5) || r["call"] != "c-1" || r["operation"] != "call_tool" {
					t.Errorf("record = %v", r)
				}
			}
			warns := h.records(t, "payload logging enabled")
			if (tt.setting == "") != (len(warns) == 0) {
				t.Errorf("startup warnings = %v", warns)
			}
			if p := h.one(t, "payload.size"); p.count != 1 || p.value != 5 {
				t.Errorf("size = %+v", p)
			}
		})
	}
}

// R13.
func TestPayloadRedaction(t *testing.T) {
	tests := []struct {
		name, body string
		secrets    []string
		kept       []string
	}{
		{
			"json fields",
			`{"user":"ann","password":"p4ss","nested":[{"access_token":"tok123","apiKey":"k-1","max_tokens":55}],` +
				`"headers":{"Authorization":["Bearer abcdefgh123"],"Set-Cookie":"sid=zzz"},"client_secret":{"v":"s3"}}`,
			[]string{"p4ss", "tok123", "k-1", "abcdefgh123", "zzz", "s3"},
			[]string{"ann", "55"},
		},
		{
			"http headers",
			"GET /x HTTP/1.1\r\nAuthorization: Basic dXNlcjpwYXNz\r\nCookie: a=one; b=two\r\nX-Api-Key: k-2\r\nAccept: text/plain\r\n",
			[]string{"dXNlcjpwYXNz", "one", "two", "k-2"},
			[]string{"text/plain"},
		},
		{"form", "user=ann&password=p4ss&refresh_token=r-9", []string{"p4ss", "r-9"}, []string{"ann"}},
		{"broken json", `{"token": "tok123", "q": "x`, []string{"tok123"}, []string{`"q"`}},
		{"header inside json string", `{"raw":"Authorization: Bearer abcdefgh123"}`, []string{"abcdefgh123"}, []string{"raw"}},
		{"json lines", "{\"secret\":\"s-1\"}\n{\"secret\":\"s-2\"}", []string{"s-1", "s-2"}, nil},
		{"bare bearer", "retry with bearer abcdefgh123", []string{"abcdefgh123"}, []string{"retry"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t, slog.LevelInfo, obs.WithPayloads("run=r1"))
			records := h.payload(t, tt.body, obs.Selector{Key: "run", Value: "r1"})
			got, _ := records[0]["payload"].(string)
			for _, s := range tt.secrets {
				if strings.Contains(got, s) {
					t.Errorf("%q kept in %q", s, got)
				}
			}
			for _, s := range tt.kept {
				if !strings.Contains(got, s) {
					t.Errorf("%q lost from %q", s, got)
				}
			}
		})
	}
}

// R13.
func TestPayloadTruncation(t *testing.T) {
	h := newHarness(t, slog.LevelInfo, obs.WithPayloads("run=r1"))
	body := "a" + strings.Repeat("é", 4000)
	r := h.payload(t, body, obs.Selector{Key: "run", Value: "r1"})[0]
	got, _ := r["payload"].(string)
	if len(got) != 4095 || !utf8.ValidString(got) || strings.ContainsRune(got, utf8.RuneError) {
		t.Errorf("payload is %d bytes", len(got))
	}
	if r["size"] != float64(len(body)) {
		t.Errorf("size = %v", r["size"])
	}
}
