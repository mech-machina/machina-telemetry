package obs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

const (
	maxPayloadBytes = 4096
	redacted        = "[REDACTED]"
)

// secretNames match the end of a field name, so that access_token and x-api-key are covered and
// max_tokens is not.
const secretNames = `(?:password|passwd|secret|token|api[-_]?key|private[-_]?key|secret[-_]?key|` +
	`access[-_]?key|credentials?|authorization|cookie|mnemonic)`

var (
	secretKey = regexp.MustCompile(`(?i)` + secretNames + `$`)
	// secretHeader takes the whole line, which holds a scheme and a value or several cookies.
	secretHeader = regexp.MustCompile(`(?i)\b((?:proxy-)?authorization|(?:set-)?cookie)(\s*:\s*)[^\r\n]*`)
	// secretField is a name and its value in text that is not valid JSON.
	secretField = regexp.MustCompile(`(?i)([\w-]*` + secretNames + `"?\s*[:=]\s*)` +
		`("(?:[^"\\\r\n]|\\.)*"?|\[REDACTED\]|(?:(?:bearer|basic)\s+)?[^\s,;&"'}\]]+)`)
	bearerToken = regexp.MustCompile(`(?i)\b(bearer\s+)[A-Za-z0-9._~+/=-]{8,}`)
)

// Selector names who a payload belongs to, such as {"account", id}.
type Selector struct{ Key, Value string }

type selectorSet []Selector

func parseSelectors(setting string) (selectorSet, error) {
	if strings.TrimSpace(setting) == "" {
		return nil, nil
	}
	var set selectorSet
	for item := range strings.SplitSeq(setting, ",") {
		key, value, isPair := strings.Cut(item, "=")
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		if !isPair || key == "" || value == "" || value == "*" {
			return nil, fmt.Errorf("obs: payload selector %q is not key=value", item)
		}
		set = append(set, Selector{key, value})
	}
	return set, nil
}

func (set selectorSet) match(candidates []Selector) (Selector, bool) {
	for _, c := range candidates {
		if slices.Contains(set, c) {
			return c, true
		}
	}
	return Selector{}, false
}

func (set selectorSet) String() string {
	items := make([]string, len(set))
	for i, s := range set {
		items[i] = s.Key + "=" + s.Value
	}
	return strings.Join(items, ",")
}

// Payload records the size of body and, when one of selectors is configured, logs body at Debug
// with secrets redacted and cut to 4 KB.
func (o *Op) Payload(ctx context.Context, body []byte, selectors ...Selector) {
	s := o.scope
	s.metrics.payloadSize.Record(ctx, int64(len(body)), metric.WithAttributes(o.metricAttrs()...))
	match, isSelected := s.selectors.match(selectors)
	if !isSelected {
		return
	}
	var pcs [1]uintptr
	runtime.Callers(2, pcs[:]) // skips Callers and Payload
	record := slog.NewRecord(time.Now(), slog.LevelDebug, "payload", pcs[0])
	record.AddAttrs(
		slog.String(keyOperation, o.name),
		slog.String("selector", selectorSet{match}.String()),
		slog.Int("size", len(body)),
		slog.Any("payload", payload(body)),
	)
	record.AddAttrs(o.logAttrs()...)
	// The handler is called directly so that the logger's level does not hide a selected payload.
	// A handler's failure has nowhere else to be reported; slog's own methods ignore it too.
	_ = s.logger.Handler().Handle(trace.ContextWithSpan(ctx, o.span), record)
}

// payload is redacted and cut only when a handler writes it.
type payload []byte

// LogValue implements [slog.LogValuer].
func (p payload) LogValue() slog.Value { return slog.StringValue(truncate(redact(p))) }

// truncate cuts text to the limit without splitting a rune.
func truncate(text string) string {
	if len(text) <= maxPayloadBytes {
		return text
	}
	end := maxPayloadBytes
	for end > 0 && !utf8.RuneStart(text[end]) {
		end--
	}
	return text[:end]
}

func redact(body []byte) string {
	clean, err := redactJSON(body)
	if err != nil {
		return redactText(string(body))
	}
	return clean
}

func redactText(text string) string {
	text = secretHeader.ReplaceAllString(text, "${1}${2}"+redacted)
	text = secretField.ReplaceAllString(text, "${1}"+redacted)
	return bearerToken.ReplaceAllString(text, "${1}"+redacted)
}

// redactJSON redacts one JSON document and fails on anything else.
func redactJSON(body []byte) (string, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return "", fmt.Errorf("obs: payload is not JSON: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return "", errors.New("obs: payload has more than one JSON value")
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(redactValue(doc)); err != nil {
		return "", fmt.Errorf("obs: encoding payload: %w", err)
	}
	return strings.TrimSuffix(out.String(), "\n"), nil
}

func redactValue(value any) any {
	switch v := value.(type) {
	case map[string]any:
		for key, member := range v {
			if secretKey.MatchString(key) {
				v[key] = redacted
			} else {
				v[key] = redactValue(member)
			}
		}
	case []any:
		for i, member := range v {
			v[i] = redactValue(member)
		}
	case string:
		return redactText(v)
	}
	return value
}
